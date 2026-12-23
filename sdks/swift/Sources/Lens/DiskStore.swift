import Foundation

#if canImport(Darwin)
    import Darwin
#elseif canImport(Glibc)
    import Glibc
#elseif canImport(Musl)
    import Musl
#endif

/// Batches that wait for a connection, one gzipped file each, named so that they sort by age.
final class DiskStore: Sendable {
    struct Batch {
        let name: String
        let events: Int
        let body: Data
    }

    private struct File {
        let name: String
        let events: Int
        let bytes: Int
    }

    private struct State {
        /// Nil until first use, because opening means disk access that the app's launch should not wait for.
        var files: [File]?
        var lock: Int32 = -1
        var saved = 0
        var released = false
    }

    private let folder: URL
    private let maxBytes: Int
    private let state = Locked(State())

    init(folder: URL, maxBytes: Int) {
        self.folder = folder
        self.maxBytes = maxBytes
    }

    deinit {
        release()
    }

    /// Leaves the files to the next owner of the folder.
    func release() {
        state.withLock { state in
            if state.lock >= 0 { close(state.lock) }
            state = State()
            state.released = true
        }
    }

    /// Saves a batch and returns how many events of older batches had to go for it. Nil when it could not be saved.
    func save(_ body: Data, events: Int) -> (name: String, evicted: Int)? {
        state.withLock { state in
            guard open(&state), body.count <= maxBytes else { return nil }
            state.saved += 1
            let milliseconds = String(Int(Date().timeIntervalSince1970 * 1000))
            let counter = String(state.saved % 1_000_000)
            let name = "\(milliseconds)-\(String(repeating: "0", count: 6 - counter.count))\(counter)-\(events).gz"
            var options: Data.WritingOptions = .atomic
            #if os(iOS)
                // Encrypted by the system, but still writable when the app logs in the background on a locked phone.
                options.insert(.completeFileProtectionUntilFirstUserAuthentication)
            #endif
            do {
                try body.write(to: folder.appendingPathComponent(name), options: options)
            } catch {
                return nil
            }
            state.files!.append(File(name: name, events: events, bytes: body.count))
            var evicted = 0
            var total = state.files!.reduce(0) { $0 + $1.bytes }
            while total > maxBytes {
                let oldest = state.files!.removeFirst()
                try? FileManager.default.removeItem(at: folder.appendingPathComponent(oldest.name))
                total -= oldest.bytes
                evicted += oldest.events
            }
            return (name, evicted)
        }
    }

    /// The oldest batch. Nil when there is none, or when the phone is still locked after a restart.
    func oldest() -> Batch? {
        state.withLock { state in
            guard open(&state) else { return nil }
            while let file = state.files!.first {
                let url = folder.appendingPathComponent(file.name)
                if let body = try? Data(contentsOf: url) { return Batch(name: file.name, events: file.events, body: body) }
                if FileManager.default.fileExists(atPath: url.path) { return nil }
                state.files!.removeFirst()
            }
            return nil
        }
    }

    func remove(_ name: String) {
        state.withLock { state in
            state.files?.removeAll { $0.name == name }
            try? FileManager.default.removeItem(at: folder.appendingPathComponent(name))
        }
    }

    var isEmpty: Bool {
        state.withLock { $0.files?.isEmpty ?? true }
    }

    /// True when this store owns the folder.
    private func open(_ state: inout State) -> Bool {
        if state.files != nil { return true }
        if state.released { return false }
        do {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        } catch {
            return false
        }
        #if canImport(Darwin)
            var folder = folder
            var values = URLResourceValues()
            values.isExcludedFromBackup = true
            try? folder.setResourceValues(values)
        #endif
        // Two owners would send every batch twice. The system drops the lock when the process ends.
        if state.lock < 0 {
            state.lock = Self.openFile(folder.appendingPathComponent("lock").path)
            guard state.lock >= 0 else { return false }
        }
        guard flock(state.lock, LOCK_EX | LOCK_NB) == 0,
            let found = try? FileManager.default.contentsOfDirectory(at: folder, includingPropertiesForKeys: [.fileSizeKey])
        else { return false }
        state.files = found.compactMap { url in
            let name = url.lastPathComponent
            guard name.hasSuffix(".gz"), let events = Int(name.dropLast(3).split(separator: "-").last ?? "") else { return nil }
            return File(name: name, events: events, bytes: (try? url.resourceValues(forKeys: [.fileSizeKey]))?.fileSize ?? 0)
        }.sorted { $0.name < $1.name }
        return true
    }

    private static func openFile(_ path: String) -> Int32 {
        #if canImport(Darwin)
            Darwin.open(path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        #elseif canImport(Glibc)
            Glibc.open(path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        #else
            Musl.open(path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        #endif
    }
}
