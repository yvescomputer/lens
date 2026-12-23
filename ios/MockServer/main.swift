import Foundation

// Runs the mock Lens API for development: `ios/scripts/mock-server.sh [port]`.
setvbuf(stdout, nil, _IONBF, 0)
let port = CommandLine.arguments.dropFirst().first.flatMap(UInt16.init) ?? 8787
let lens = MockLens()
let server = try MockHTTPServer(port: port) { lens.handle($0) }
let bound = try server.start()
print("Mock Lens on http://127.0.0.1:\(bound). Sign in as demo@example.com / \(MockLens.password). Ctrl-C stops it.")
dispatchMain()
