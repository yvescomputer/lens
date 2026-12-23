import CLensZlib
import Foundation

#if canImport(Darwin)
    import Darwin
    private let streamSocket = SOCK_STREAM
#elseif canImport(Glibc)
    import Glibc
    private let streamSocket = Int32(SOCK_STREAM.rawValue)
#endif

/// A fake ingest server on 127.0.0.1 that answers from a script and remembers what it saw.
final class Server: @unchecked Sendable {
    struct Answer {
        var status = 200
        var headers: [String: String] = [:]
        var reset = false
        var hang = false
        var body: String?
    }

    struct Request {
        let at = ContinuousClock.now
        let method: String
        let path: String
        let headers: [String: String]
        let text: [UInt8]
        let events: [[String: Any]]
        let status: Int
    }

    let port: UInt16
    var url: URL { URL(string: "http://127.0.0.1:\(port)")! }

    private let socket: Int32
    private let lock = NSCondition()
    private var answers: [Answer]
    private var seen: [Request] = []
    private var stopped = false

    init(_ answers: [Answer] = [Answer()], port wanted: UInt16 = 0) {
        self.answers = answers.isEmpty ? [Answer()] : answers
        socket = makeSocket()
        var yes: Int32 = 1
        setsockopt(socket, SOL_SOCKET, SO_REUSEADDR, &yes, socklen_t(MemoryLayout<Int32>.size))
        var address = sockaddr_in()
        address.sin_family = sa_family_t(AF_INET)
        address.sin_port = wanted.bigEndian
        address.sin_addr.s_addr = inet_addr("127.0.0.1")
        var size = socklen_t(MemoryLayout<sockaddr_in>.size)
        port = withUnsafeMutablePointer(to: &address) { [socket] pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                precondition(bind(socket, $0, size) == 0 && listen(socket, 64) == 0)
                getsockname(socket, $0, &size)
            }
            return UInt16(bigEndian: pointer.pointee.sin_port)
        }
        Thread.detachNewThread { [self] in
            while true {
                let client = accept(socket, nil, nil)
                if client < 0 { return }
                Thread.detachNewThread { [self] in serve(client) }
            }
        }
    }

    func stop() {
        lock.withLock {
            stopped = true
            lock.broadcast()
        }
        shutdown(socket, Int32(SHUT_RDWR))
        close(socket)
    }

    var requests: [Request] { lock.withLock { seen } }

    /// Every event answered with 200, in order.
    var accepted: [[String: Any]] { requests.filter { $0.status == 200 }.flatMap(\.events) }
    var events: [[String: Any]] { accepted.filter { $0["message"] as? String != "lens.dropped" } }
    var dropped: Int { accepted.filter { $0["message"] as? String == "lens.dropped" }.reduce(0) { $0 + ($1["dropped"] as! Int) } }

    func wait(_ count: Int, seconds: Double = 5) async -> Bool {
        let end = ContinuousClock.now + .seconds(seconds)
        while events.count < count {
            if ContinuousClock.now > end { return false }
            try? await Task.sleep(for: .milliseconds(5))
        }
        return true
    }

    private func serve(_ client: Int32) {
        defer { close(client) }
        var buffer: [UInt8] = []
        func fill() -> Bool {
            var chunk = [UInt8](repeating: 0, count: 65_536)
            let count = recv(client, &chunk, chunk.count, 0)
            if count > 0 { buffer.append(contentsOf: chunk[..<count]) }
            return count > 0
        }
        func reply(_ text: String) {
            var left = Array(text.utf8)[...]
            while !left.isEmpty {
                let sent = left.withUnsafeBytes { send(client, $0.baseAddress, $0.count, 0) }
                if sent <= 0 { return }
                left = left.dropFirst(sent)
            }
        }
        while true {
            var end: Range<Int>?
            while true {
                end = Data(buffer).range(of: Data("\r\n\r\n".utf8)).map { $0.lowerBound..<$0.upperBound }
                if end != nil { break }
                if !fill() { return }
            }
            var lines = String(decoding: buffer[..<end!.lowerBound], as: UTF8.self).components(separatedBy: "\r\n")
            let start = lines.removeFirst().components(separatedBy: " ")
            var headers: [String: String] = [:]
            for line in lines {
                let parts = line.split(separator: ":", maxSplits: 1).map { $0.trimmingCharacters(in: .whitespaces) }
                headers[parts[0].lowercased()] = parts.count > 1 ? parts[1] : ""
            }
            buffer.removeSubrange(..<end!.upperBound)
            if headers["expect"] != nil { reply("HTTP/1.1 100 Continue\r\n\r\n") }
            let length = Int(headers["content-length"] ?? "0")!
            while buffer.count < length { if !fill() { return } }
            let text = gunzip(Array(buffer[..<length]))
            buffer.removeSubrange(..<length)

            let events = text.split(separator: UInt8(ascii: "\n")).map {
                try! JSONSerialization.jsonObject(with: Data($0)) as! [String: Any]
            }
            let answer = lock.withLock {
                let answer = answers[min(seen.count, answers.count - 1)]
                let silent = answer.reset || answer.hang
                seen.append(
                    Request(
                        method: start[0], path: start[1], headers: headers, text: text, events: events,
                        status: silent ? 0 : answer.status))
                while answer.hang && !stopped { lock.wait() }
                return answer
            }
            if answer.reset || answer.hang {
                var hard = linger(l_onoff: 1, l_linger: 0)
                setsockopt(client, SOL_SOCKET, SO_LINGER, &hard, socklen_t(MemoryLayout<linger>.size))
                return
            }
            let body = answer.body ?? (answer.status == 200 ? #"{"ingested":\#(events.count),"failed":0,"failures":[]}"# : "{}")
            let extra = answer.headers.map { "\($0): \($1)\r\n" }.joined()
            reply("HTTP/1.1 \(answer.status) X\r\nContent-Length: \(body.utf8.count)\r\n\(extra)\r\n\(body)")
        }
    }
}

private func makeSocket() -> Int32 {
    socket(AF_INET, streamSocket, 0)
}

private func gunzip(_ input: [UInt8]) -> [UInt8] {
    var stream = z_stream()
    precondition(lens_inflate_init(&stream) == Z_OK)
    defer { inflateEnd(&stream) }
    var input = input
    var output: [UInt8] = []
    var chunk = [UInt8](repeating: 0, count: 65_536)
    input.withUnsafeMutableBufferPointer { from in
        stream.next_in = from.baseAddress
        stream.avail_in = uInt(from.count)
        var status = Z_OK
        while status == Z_OK {
            chunk.withUnsafeMutableBufferPointer { to in
                stream.next_out = to.baseAddress
                stream.avail_out = uInt(to.count)
                status = inflate(&stream, Z_NO_FLUSH)
            }
            output.append(contentsOf: chunk[..<(chunk.count - Int(stream.avail_out))])
        }
        precondition(status == Z_STREAM_END, "not gzip")
    }
    return output
}

/// What `body` writes to stderr.
func capturingStandardError(_ body: () async throws -> Void) async rethrows -> String {
    let file = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    let saved = dup(2)
    let target = open(file.path, O_RDWR | O_CREAT | O_TRUNC, 0o600)
    dup2(target, 2)
    close(target)
    defer {
        try? FileManager.default.removeItem(at: file)
    }
    do {
        try await body()
    } catch {
        dup2(saved, 2)
        close(saved)
        throw error
    }
    dup2(saved, 2)
    close(saved)
    return (try? String(contentsOf: file, encoding: .utf8)) ?? ""
}
