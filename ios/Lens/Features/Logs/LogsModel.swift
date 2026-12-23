import Foundation
import Observation

/// State of the logs screen: the query, its results, and the live tail.
@MainActor @Observable
final class LogsModel {
    @ObservationIgnored weak var app: AppModel?

    private(set) var query = LogQuery(dataset: "")
    /// Pushed events; cleared when another screen opens the logs with new filters.
    var path: [LogEvent] = []
    /// What is in the search box; applied on submit.
    var searchText = ""
    private(set) var range: TimeRange = .default

    private(set) var events: [LogEvent] = []
    /// Set instead of `events` when the query aggregates or reshapes rows.
    private(set) var table: QueryResult?
    private(set) var loading = false
    private(set) var loadingOlder = false
    private(set) var error: LensError?
    private(set) var truncated = false
    private(set) var stats: QueryStats?
    /// Warnings the server sent with the last result.
    private(set) var warnings: [String] = []
    private(set) var services: [String] = []

    private(set) var live = LiveState()
    private var loadTask: Task<Void, Never>?
    private var tailTask: Task<Void, Never>?
    private var flushTask: Task<Void, Never>?
    private var incoming: [LogEvent] = []
    private var arrivals: [Date] = []

    static let pageSize = 500
    /// Rows kept in memory while tailing; the oldest drop off.
    static let maxRows = 5000

    struct LiveState: Equatable {
        enum Status: Equatable { case connecting, streaming, reconnecting(String) }
        var isOn = false
        var isPaused = false
        var status: Status = .connecting
        var pending = 0
        var perSecond = 0.0
        /// Set when the search can't be applied to the stream (pipelines and full queries).
        var ignoresSearch = false
    }

    var dataset: String { query.dataset }
    var hasFilters: Bool { !query.levels.isEmpty || !query.services.isEmpty || !query.search.isEmpty }
    var lql: String { query.lql }

    // MARK: Inputs

    func setDataset(_ name: String) {
        guard name != query.dataset else { return }
        query = LogQuery(dataset: name, search: query.search, levels: query.levels, services: [])
        services = []
        restart()
        loadServices()
    }

    func apply(search: String, levels: Set<LogLevel>, range: TimeRange?) {
        searchText = search
        query.search = search
        query.levels = levels
        query.services = []
        if let range { self.range = range }
        path = []
        if !query.dataset.isEmpty { restart() }
    }

    func submitSearch() {
        guard searchText != query.search else { return }
        query.search = searchText
        restart()
    }

    /// Runs a query from the editor. Its text already holds the quick filters, so they are cleared.
    func runLQL(_ text: String) {
        searchText = text
        query.search = text
        query.levels = []
        query.services = []
        restart()
    }

    func setRange(_ r: TimeRange) {
        guard r != range else { return }
        range = r
        reload()
    }

    func toggle(_ levels: Set<LogLevel>) {
        if levels.isSubset(of: query.levels) {
            query.levels.subtract(levels)
        } else {
            query.levels.formUnion(levels)
        }
        restart()
    }

    func toggleService(_ s: String) {
        if query.services.contains(s) { query.services.remove(s) } else { query.services.insert(s) }
        restart()
    }

    func clearFilters() {
        searchText = ""
        query.search = ""
        query.levels = []
        query.services = []
        restart()
    }

    func reset() {
        stopLive()
        loadTask?.cancel()
        query = LogQuery(dataset: "")
        searchText = ""
        events = []
        table = nil
        error = nil
        warnings = []
        services = []
    }

    /// Re-runs the query and, when tailing, reconnects with the new filter.
    private func restart() {
        reload()
        if live.isOn { connect() }
    }

    // MARK: Query

    func reload() {
        guard let client = app?.client, !query.dataset.isEmpty else { return }
        loadTask?.cancel()
        let lql = query.lql
        let range = range
        loading = true
        error = nil
        loadTask = Task {
            do {
                let result = try await client.query(QueryInput(query: lql, start: range.start, end: range.end, limit: Self.pageSize))
                guard !Task.isCancelled else { return }
                show(result)
            } catch {
                guard !Task.isCancelled else { return }
                fail(error)
            }
            loading = false
        }
    }

    /// Async variant for pull to refresh.
    func refresh() async {
        reload()
        await loadTask?.value
    }

    private func show(_ result: QueryResult) {
        stats = result.stats
        truncated = result.truncated
        warnings = result.warnings ?? []
        if result.isEventList {
            table = nil
            events = result.events
        } else {
            table = result
            events = []
        }
    }

    private func fail(_ error: any Error) {
        app?.handle(error)
        self.error = error.lens
        warnings = []
    }

    /// Loads the page before the oldest row shown.
    func loadOlder() {
        guard let client = app?.client, truncated, !loadingOlder, let oldest = events.last else { return }
        loadingOlder = true
        let lql = query.lql
        let start = range.start
        let end = RFC3339.string(oldest.time)
        Task {
            defer { loadingOlder = false }
            do {
                let result = try await client.query(QueryInput(query: lql, start: start, end: end, limit: Self.pageSize))
                let known = Set(events.map(\.id))
                events.append(contentsOf: result.events.filter { !known.contains($0.id) })
                truncated = result.truncated
            } catch {
                // The rows already shown stay; scrolling to the end again retries.
                app?.handle(error)
            }
        }
    }

    /// Up to 20 services seen in the range, for the quick filter.
    func loadServices() {
        guard let client = app?.client, !query.dataset.isEmpty else { return }
        let lql = LQL.source(query.dataset) + " | summarize n = count() by service | sort by n desc | take 20"
        let range = range
        Task {
            guard let result = try? await client.query(QueryInput(query: lql, start: range.start, end: range.end, limit: 20)) else { return }
            services = result.values(in: "service").compactMap { $0.stringValue }.filter { !$0.isEmpty }
        }
    }

    // MARK: Live tail

    func startLive() {
        guard !live.isOn else { return }
        live = LiveState(isOn: true)
        connect()
        flushTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .milliseconds(250))
                self?.flush()
            }
        }
    }

    func stopLive() {
        tailTask?.cancel()
        flushTask?.cancel()
        tailTask = nil
        flushTask = nil
        if !incoming.isEmpty, live.isOn { insert(incoming) }
        incoming = []
        arrivals = []
        live = LiveState()
    }

    func togglePause() {
        live.isPaused.toggle()
        if !live.isPaused { flush() }
    }

    private func connect() {
        guard let client = app?.client, !query.dataset.isEmpty else { return }
        tailTask?.cancel()
        live.ignoresSearch = !query.input.allowsTail
        let dataset = query.dataset
        let filter = query.tailFilter
        live.status = .connecting
        tailTask = Task { [weak self] in
            var delay = 1.0
            while !Task.isCancelled {
                do {
                    let stream = client.tail(dataset: dataset, filter: filter)
                    self?.live.status = .streaming
                    for try await event in stream {
                        self?.receive(event)
                        delay = 1
                    }
                    guard !Task.isCancelled else { return }
                    self?.live.status = .reconnecting("The stream closed.")
                } catch {
                    guard !Task.isCancelled else { return }
                    let e = error.lens
                    if e.isUnauthorized || e.status == 400 || e.status == 404 {
                        self?.fail(e)
                        self?.stopLive()
                        return
                    }
                    self?.live.status = .reconnecting(e.errorDescription ?? "Connection lost.")
                }
                try? await Task.sleep(for: .seconds(delay))
                delay = min(delay * 2, 30)
            }
        }
    }

    private func receive(_ event: LogEvent) {
        incoming.append(event)
        arrivals.append(.now)
        if incoming.count > Self.maxRows { incoming.removeFirst(incoming.count - Self.maxRows) }
    }

    private func flush() {
        let cutoff = Date.now.addingTimeInterval(-5)
        arrivals.removeAll { $0 < cutoff }
        live.perSecond = Double(arrivals.count) / 5
        if live.isPaused {
            live.pending = incoming.count
            return
        }
        guard !incoming.isEmpty else { return }
        insert(incoming)
        incoming = []
        live.pending = 0
    }

    private func insert(_ batch: [LogEvent]) {
        table = nil
        let known = Set(events.prefix(batch.count * 2 + 50).map(\.id))
        events.insert(contentsOf: batch.reversed().filter { !known.contains($0.id) }, at: 0)
        if events.count > Self.maxRows { events.removeLast(events.count - Self.maxRows) }
    }
}
