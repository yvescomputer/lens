import Foundation
import Network

/// A tiny HTTP/1.1 server on 127.0.0.1 for UI tests and local development.
/// One request per connection; streaming responses stay open until the client leaves.
final class MockHTTPServer: @unchecked Sendable {
    struct Request {
        let method: String
        let path: String
        let query: [String: String]
        let headers: [String: String]
        let body: Data

        var json: [String: Any] {
            (try? JSONSerialization.jsonObject(with: body)) as? [String: Any] ?? [:]
        }

        var bearer: String? {
            guard let h = headers["authorization"], h.hasPrefix("Bearer ") else { return nil }
            return String(h.dropFirst(7))
        }
    }

    enum Response {
        case json(Int, Any)
        case empty(Int)
        /// Server-sent events: `next` is called every `interval` and returns the frames to send.
        case stream(interval: TimeInterval, next: @Sendable () -> [String])
    }

    private let listener: NWListener
    private let queue = DispatchQueue(label: "lens.mock.http")
    private let handler: @Sendable (Request) -> Response

    init(port: UInt16 = 0, handler: @escaping @Sendable (Request) -> Response) throws {
        let params = NWParameters.tcp
        params.requiredLocalEndpoint = .hostPort(host: .ipv4(.loopback), port: NWEndpoint.Port(rawValue: port) ?? .any)
        params.allowLocalEndpointReuse = true
        listener = try NWListener(using: params)
        self.handler = handler
    }

    /// Starts listening and returns the port.
    func start() throws -> UInt16 {
        let ready = DispatchSemaphore(value: 0)
        nonisolated(unsafe) var failure: NWError?
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready: ready.signal()
            case .failed(let e):
                failure = e
                ready.signal()
            default: break
            }
        }
        listener.newConnectionHandler = { [weak self] c in self?.accept(c) }
        listener.start(queue: queue)
        _ = ready.wait(timeout: .now() + 10)
        if let failure { throw failure }
        guard let port = listener.port?.rawValue else { throw NWError.posix(.EADDRNOTAVAIL) }
        return port
    }

    func stop() {
        listener.cancel()
    }

    private func accept(_ c: NWConnection) {
        c.start(queue: queue)
        read(c, buffer: Data())
    }

    private func read(_ c: NWConnection, buffer: Data) {
        c.receive(minimumIncompleteLength: 1, maximumLength: 1 << 20) { [weak self] data, _, done, error in
            guard let self else { return }
            var buffer = buffer
            if let data { buffer.append(data) }
            if let request = Self.parse(buffer) {
                self.respond(c, self.handler(request))
            } else if done || error != nil {
                c.cancel()
            } else {
                self.read(c, buffer: buffer)
            }
        }
    }

    private static func parse(_ data: Data) -> Request? {
        guard let headerEnd = data.range(of: Data("\r\n\r\n".utf8)) else { return nil }
        let head = String(decoding: data[..<headerEnd.lowerBound], as: UTF8.self)
        var lines = head.components(separatedBy: "\r\n")
        let start = lines.removeFirst().split(separator: " ")
        guard start.count >= 2 else { return nil }
        var headers: [String: String] = [:]
        for l in lines {
            guard let colon = l.firstIndex(of: ":") else { continue }
            headers[l[..<colon].lowercased()] = l[l.index(after: colon)...].trimmingCharacters(in: .whitespaces)
        }
        let length = Int(headers["content-length"] ?? "0") ?? 0
        let body = data[headerEnd.upperBound...]
        guard body.count >= length else { return nil }
        let target = String(start[1])
        let comps = URLComponents(string: "http://127.0.0.1" + target)
        var query: [String: String] = [:]
        for item in comps?.queryItems ?? [] { query[item.name] = item.value ?? "" }
        return Request(method: String(start[0]), path: comps?.path ?? target, query: query, headers: headers, body: Data(body.prefix(length)))
    }

    private func respond(_ c: NWConnection, _ response: Response) {
        switch response {
        case .json(let status, let object):
            let body = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
            send(c, status: status, contentType: "application/json", body: body)
        case .empty(let status):
            send(c, status: status, contentType: nil, body: Data())
        case .stream(let interval, let next):
            let head = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nCache-Control: no-cache\r\nConnection: close\r\nX-Request-Id: mock\r\n\r\n"
            c.send(content: Data((head + ": connected\n\n").utf8), completion: .contentProcessed { _ in })
            pump(c, interval: interval, next: next)
        }
    }

    private func pump(_ c: NWConnection, interval: TimeInterval, next: @escaping @Sendable () -> [String]) {
        queue.asyncAfter(deadline: .now() + interval) { [self] in
            guard c.state == .ready else {
                c.cancel()
                return
            }
            let frames = next().joined()
            c.send(content: Data(frames.utf8), completion: .contentProcessed { error in
                if error != nil { c.cancel() } else { self.pump(c, interval: interval, next: next) }
            })
        }
    }

    private func send(_ c: NWConnection, status: Int, contentType: String?, body: Data) {
        var head = "HTTP/1.1 \(status) \(Self.reason(status))\r\nContent-Length: \(body.count)\r\nConnection: close\r\nX-Request-Id: mock\r\n"
        if let contentType { head += "Content-Type: \(contentType)\r\n" }
        if status == 429 { head += "Retry-After: 5\r\n" }
        var out = Data((head + "\r\n").utf8)
        out.append(body)
        c.send(content: out, completion: .contentProcessed { _ in c.cancel() })
    }

    private static func reason(_ s: Int) -> String {
        switch s {
        case 200: "OK"
        case 201: "Created"
        case 202: "Accepted"
        case 204: "No Content"
        case 400: "Bad Request"
        case 401: "Unauthorized"
        case 403: "Forbidden"
        case 404: "Not Found"
        case 429: "Too Many Requests"
        default: "Status"
        }
    }
}
