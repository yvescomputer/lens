import Foundation

private let maxQueueBytes = 32_000_000  // so that huge events cannot use up the app's memory

/// The queue between the log calls, which only append to it, and the uploader, which empties it.
final class Pipeline: Sendable {
    struct Settings: Sendable {
        let interval: Duration
        let maxBatch: Int
        let maxQueue: Int
        let retryBase: Duration
        let closeTimeout: Duration
        /// Offline with a disk store, batches are collected this long, so that files stay few.
        var offlineInterval: Duration = .seconds(30)
    }

    struct Batch {
        let lines: [[UInt8]]
        let dropped: Int
    }

    enum Next {
        case nothing, reconnect
        case batch(Batch)
    }

    private struct Item {
        let sequence: UInt64
        let at: ContinuousClock.Instant
        let line: [UInt8]
    }

    private struct Waiter {
        let target: UInt64
        let continuation: CheckedContinuation<Bool, Never>
    }

    private struct State {
        var queue: [Item?] = []
        var head = 0
        var bytes = 0
        var sequence: UInt64 = 0
        /// Number of the first event of the batch on its way.
        var inFlight: UInt64?
        /// That batch as a request body, and its file once it is also on disk.
        var body: (data: Data, events: Int)?
        var bodyFile: String?
        var flushTo: UInt64 = 0
        var flushRequested = false
        var dropped = 0
        var closed = false
        /// Nothing leaves any more, so nobody should wait for it.
        var stopped = false
        var timer = false
        var waiters: [UInt64: Waiter] = [:]
        var waiterCount: UInt64 = 0

        var count: Int { queue.count - head }
        var first: Item? { head < queue.count ? queue[head] : nil }

        mutating func pop() -> [UInt8] {
            let line = queue[head]!.line
            queue[head] = nil
            head += 1
            bytes -= line.count + 1
            if head == queue.count {
                queue.removeAll(keepingCapacity: true)
                head = 0
            } else if head > 1024 && head * 2 > queue.count {
                queue.removeFirst(head)
                head = 0
            }
            return line
        }

        func settled(_ target: UInt64) -> Bool {
            (inFlight ?? first?.sequence ?? sequence + 1) > target
        }

        /// The waiters whose events are all delivered, stored or dropped.
        mutating func release() -> [CheckedContinuation<Bool, Never>] {
            let done = waiters.filter { settled($0.value.target) }
            for id in done.keys { waiters[id] = nil }
            return done.values.map(\.continuation)
        }
    }

    let settings: Settings
    let disk: DiskStore?
    private let state = Locked(State())
    /// Each wake carries the pipeline itself, so that it lives until the loop has served it. Between wakes the loop does
    /// not hold it, so a Lens that nobody uses goes away. The timer holds it as long as events wait.
    private let wakes: AsyncStream<Pipeline>.Continuation
    private let uploader: Uploader
    private let loop: Task<Void, Never>
    private let lifecycle = Lifecycle()

    init(settings: Settings, uploader: Uploader, disk: DiskStore?) {
        self.settings = settings
        self.disk = disk
        self.uploader = uploader
        let (stream, wakes) = AsyncStream<Pipeline>.makeStream(bufferingPolicy: .bufferingNewest(1))
        self.wakes = wakes
        loop = Task.detached(priority: .utility) {
            for await pipeline in stream { await pipeline.pump() }
        }
        if disk != nil {
            lifecycle.observe(self)
            wake()  // sends what an earlier run left behind
        }
    }

    deinit {
        wakes.finish()
    }

    // Called by the app's threads.

    func push(_ line: [UInt8]) {
        enum Action { case nothing, timer, wake }
        let (action, released) = state.withLock { state -> (Action, [CheckedContinuation<Bool, Never>]) in
            if state.closed { return (.nothing, []) }
            state.sequence += 1
            state.queue.append(Item(sequence: state.sequence, at: .now, line: line))
            state.bytes += line.count + 1
            var released: [CheckedContinuation<Bool, Never>] = []
            while state.count > settings.maxQueue || (state.bytes > maxQueueBytes && state.count > 1) {
                _ = state.pop()
                state.dropped += 1
                if !state.waiters.isEmpty { released += state.release() }
            }
            if isFull(state) { return (.wake, released) }
            if state.timer { return (.nothing, released) }
            state.timer = true
            return (.timer, released)
        }
        for waiter in released { waiter.resume(returning: true) }
        switch action {
        case .nothing: break
        case .wake: wake()
        case .timer: startTimer(settings.interval)
        }
    }

    /// False when `timeout` ran out before everything queued so far was delivered, stored on disk or dropped.
    func flush(timeout: Duration?) async -> Bool {
        await withCheckedContinuation { continuation in
            let (id, done) = state.withLock { state -> (UInt64?, Bool) in
                let settled = state.settled(state.sequence)
                if state.stopped { return (nil, settled) }
                if settled && disk?.isEmpty ?? true { return (nil, true) }
                state.flushTo = state.sequence
                state.flushRequested = true
                state.waiterCount += 1
                state.waiters[state.waiterCount] = Waiter(target: state.sequence, continuation: continuation)
                return (state.waiterCount, false)
            }
            guard let id else { return continuation.resume(returning: done) }
            wake()
            guard let timeout else { return }
            Task.detached { [weak self] in
                try? await Task.sleep(for: timeout)
                self?.state.withLock { $0.waiters.removeValue(forKey: id) }?.continuation.resume(returning: false)
            }
        }
    }

    func close(timeout: Duration?) async -> Bool {
        let first = state.withLock { state in
            defer { state.closed = true }
            return !state.closed
        }
        let done = await flush(timeout: timeout ?? settings.closeTimeout)
        if first {
            persist()
            disk?.release()
            let waiting = state.withLock { state in
                defer { state.waiters = [:] }
                state.stopped = true
                return state.waiters.values.map(\.continuation)
            }
            loop.cancel()  // ends a request that hangs, too
            wakes.finish()
            for waiter in waiting { waiter.resume(returning: false) }
        }
        return done
    }

    /// Writes everything that is not delivered to disk, now. For the moments after which the app may not run again.
    func persist() {
        guard let disk else { return }
        let released = state.withLock { state -> [CheckedContinuation<Bool, Never>] in
            if let body = state.body, state.bodyFile == nil, let saved = disk.save(body.data, events: body.events) {
                state.bodyFile = saved.name
                state.dropped += saved.evicted
            }
            while state.count > 0 {
                let before = state
                let batch = take(&state)
                guard let body = uploader.body(batch), let saved = disk.save(body, events: batch.lines.count) else {
                    state = before
                    break
                }
                state.dropped += saved.evicted
            }
            return state.release()
        }
        for waiter in released { waiter.resume(returning: true) }
    }

    func wake() {
        wakes.yield(self)
    }

    // Called by the loop.

    private func pump() async {
        let retryIn = await uploader.run(self)
        let (wait, released) = state.withLock { state -> (Duration?, [CheckedContinuation<Bool, Never>]) in
            let released = state.release()
            // An uncollected backlog on disk needs the timer as well.
            guard !state.timer, state.first != nil || retryIn != nil else { return (nil, released) }
            state.timer = true
            let due = state.first.map { settings.interval - $0.at.duration(to: .now) }
            return (max(.milliseconds(1), retryIn ?? due ?? settings.interval), released)
        }
        for waiter in released { waiter.resume(returning: true) }
        if let wait { startTimer(wait) }
    }

    /// True once after each flush(), which is a reason to try an unreachable server at once.
    func takeFlushRequest() -> Bool {
        state.withLock { state in
            defer { state.flushRequested = false }
            return state.flushRequested
        }
    }

    /// The next batch when it is time for one.
    func next(offline: Bool) -> Next {
        state.withLock { state in
            // Checked under the same lock as the batch, so that a flush never finds its events put aside untried.
            if offline && state.flushRequested { return .reconnect }
            guard let first = state.first else { return .nothing }
            let age = first.at.duration(to: .now)
            let due =
                isFull(state) || first.sequence <= state.flushTo
                || age >= (offline ? settings.offlineInterval : settings.interval)
            guard due else { return .nothing }
            state.inFlight = first.sequence
            state.flushRequested = false
            return .batch(take(&state))
        }
    }

    /// From here until `finish`, persist() covers this batch.
    func sending(_ body: Data, events: Int) {
        state.withLock { $0.body = (body, events) }
    }

    /// Settles the batch on its way. True when its events were dropped.
    func finish(_ batch: Batch, _ result: Uploader.Result) -> Bool {
        let (dropped, released) = state.withLock { state in
            defer {
                state.inFlight = nil
                state.body = nil
                state.bodyFile = nil
            }
            var dropped = false
            switch result {
            case .delivered, .refused:
                if let file = state.bodyFile { disk?.remove(file) }
                if result == .refused { state.dropped += batch.dropped }
            case .lost where state.bodyFile == nil:
                if let body = state.body, let saved = disk?.save(body.data, events: body.events) {
                    state.dropped += saved.evicted
                } else {
                    state.dropped += batch.dropped + batch.lines.count
                    dropped = true
                }
            case .lost: break  // persist() has saved it
            }
            state.inFlight = nil
            return (dropped, state.release())
        }
        for waiter in released { waiter.resume(returning: true) }
        return dropped
    }

    // Private.

    private func isFull(_ state: State) -> Bool {
        state.count >= settings.maxBatch || state.bytes >= maxEventBytes
    }

    private func take(_ state: inout State) -> Batch {
        var lines: [[UInt8]] = []
        var size = 0
        while lines.count < settings.maxBatch, let next = state.first {
            size += next.line.count + 1
            if !lines.isEmpty && size > maxEventBytes { break }
            lines.append(state.pop())
        }
        defer { state.dropped = 0 }
        return Batch(lines: lines, dropped: state.dropped)
    }

    private func startTimer(_ wait: Duration) {
        Task.detached(priority: .utility) { [self] in
            try? await Task.sleep(for: wait)
            state.withLock { $0.timer = false }
            wake()
        }
    }
}
