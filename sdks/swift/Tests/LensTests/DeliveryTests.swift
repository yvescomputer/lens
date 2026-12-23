import Foundation
import XCTest

@testable import Lens

final class DeliveryTests: XCTestCase {
    private var folder: URL!

    override func setUp() {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("lens-" + UUID().uuidString)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
    }

    private func make(_ url: URL, _ change: (inout Lens.Configuration) -> Void = { _ in }) -> Lens {
        var options = Lens.Configuration(token: "lens_test_token", url: url, service: "test")
        options.console = .none
        options.storage = .none
        options.retryBase = .milliseconds(5)
        change(&options)
        return Lens(options)
    }

    private var stored: [String] {
        ((try? FileManager.default.contentsOfDirectory(atPath: folder.path)) ?? []).filter { $0.hasSuffix(".gz") }.sorted()
    }

    /// A port where nobody listens.
    private func deadPort() -> UInt16 {
        let server = Server()
        server.stop()
        return server.port
    }

    private func eventually(_ what: String, _ check: () -> Bool) async {
        for _ in 0..<1000 where !check() { try? await Task.sleep(for: .milliseconds(5)) }
        XCTAssert(check(), what)
    }

    func testOrderPerThreadAndNoLoss() async {
        let server = Server()
        let log = make(server.url)
        await withTaskGroup(of: Void.self) { group in
            for task in 0..<8 {
                group.addTask { for n in 0..<1000 { log.info("m", ["task": task, "n": n]) } }
            }
        }
        let done = await log.close(timeout: .seconds(20))
        server.stop()
        XCTAssert(done)
        let events = server.events
        XCTAssertEqual(events.count, 8000)
        XCTAssertEqual(Set(events.map { $0["_id"] as! String }).count, 8000)
        for task in 0..<8 {
            XCTAssertEqual(events.filter { $0["task"] as? Int == task }.map { $0["n"] as! Int }, Array(0..<1000))
        }
    }

    func testContextFollowsTasks() async {
        let server = Server()
        let log = make(server.url)
        await Lens.withContext(["request_id": "r1"]) {
            await withTaskGroup(of: Void.self) { group in
                group.addTask { log.info("child") }
            }
            await Task.yield()
            Lens.withContext(["n": 2]) { log.with(["b": 1]).info("nested") }
        }
        log.info("outside")
        await log.close()
        server.stop()
        XCTAssertEqual(server.events.map { $0["request_id"] as? String }, ["r1", "r1", nil])
        XCTAssertEqual(server.events[1]["n"] as? Int, 2)
    }

    func testALensNobodyHoldsStillDelivers() async {
        let server = Server()
        make(server.url) { $0.flushInterval = .milliseconds(100) }.info("m")
        let arrived = await server.wait(1)
        server.stop()
        XCTAssert(arrived)
    }

    func testAnUnusedPipelineIsFreed() async {
        let server = Server()
        weak var pipeline: Pipeline?
        do {
            let settings = Pipeline.Settings(
                interval: .milliseconds(20), maxBatch: 10, maxQueue: 10, retryBase: .milliseconds(5), closeTimeout: .seconds(1))
            let uploader = Uploader(endpoint: server.url, token: "t", encoder: Encoder(redactor: nil), identity: [:])
            let owned = Pipeline(settings: settings, uploader: uploader, disk: DiskStore(folder: folder, maxBytes: 1000))
            owned.push(Array(#"{"message":"m"}"#.utf8))
            pipeline = owned
        }
        await eventually("freed") { pipeline == nil }
        server.stop()
        XCTAssertEqual(server.events.count, 1)
    }

    func testDisabledLevelsAndNoTokenBuildNothing() async {
        func fail() -> Fields {
            XCTFail("evaluated")
            return [:]
        }
        let server = Server()
        let log = make(server.url) { $0.level = .warn }
        log.info("hidden \(fail())", fail())
        let off = make(server.url) { $0.token = "" }
        off.fatal("hidden", fail())
        XCTAssertFalse(off.isEnabled(.fatal))
        let done = await off.close()
        await log.close()
        server.stop()
        XCTAssert(done)
        XCTAssertEqual(server.requests.count, 0)
    }

    func testBadURLWarnsAndDoesNotCrash() async {
        let errors = await capturingStandardError {
            let log = make(URL(string: "ftp://example.com")!)
            log.info("x")
            await log.flush()
        }
        XCTAssertEqual(errors, "lens: the url must start with https:// or http://. Nothing will be sent.\n")
    }

    func testConsole() async throws {
        let errors = await capturingStandardError {
            for style in [Lens.Console.json, .pretty] {
                let log = make(URL(string: "http://x")!) {
                    $0.token = ""
                    $0.console = style
                }
                log.info("one\ntwo", ["n": 1, "password": "x"])
                log.debug("plain")
            }
        }
        let lines = errors.components(separatedBy: "\n")
        let event = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(lines[0].utf8)) as? [String: Any])
        XCTAssertEqual(event["message"] as? String, "one\ntwo")
        XCTAssertEqual(event["password"] as? String, "[redacted]")
        XCTAssert(lines[2].hasSuffix("INFO  one"), lines[2])
        XCTAssertEqual(lines[3], #"two {"n":1,"password":"[redacted]","service":"test"}"#)
    }

    func testRedirectIsNotFollowed() async {
        let other = Server()
        let server = Server([.init(status: 307, headers: ["Location": other.url.absoluteString])])
        let errors = await capturingStandardError {
            let log = make(server.url)
            log.info("x")
            await log.close()
        }
        other.stop()
        server.stop()
        XCTAssertEqual(server.requests.count, 1)
        XCTAssertEqual(other.requests.count, 0)
        XCTAssert(errors.contains("redirected"), errors)
    }

    func testExactlyFiveTries() async {
        let server = Server([.init(status: 500)])
        let errors = await capturingStandardError {
            let log = make(server.url)
            log.info("x")
            await log.flush()
            XCTAssertEqual(server.requests.count, 5)
            await log.close()
        }
        server.stop()
        XCTAssert(errors.contains("status 500"), errors)
    }

    func testFlushAfterCloseReturns() async {
        let server = Server([.init(hang: true)])
        let log = make(server.url)
        log.info("x")
        let closed = await log.close(timeout: .milliseconds(100))
        await log.flush()
        server.stop()
        XCTAssertFalse(closed)
    }

    // With storage.

    func testOfflineEventsWaitOnDiskForTheNextRun() async {
        let port = deadPort()
        let url = URL(string: "http://127.0.0.1:\(port)")!
        let first = make(url) { $0.storage = .directory(folder) }
        first.info("m", ["n": 0])
        let flushed = await first.flush(timeout: .seconds(10))
        XCTAssert(flushed, "stored counts as settled")
        XCTAssertEqual(stored.count, 1)
        first.info("m", ["n": 1])
        await first.close()
        XCTAssertEqual(stored.count, 2)

        let server = Server(port: port)
        let second = make(url) { $0.storage = .directory(folder) }
        let arrived = await server.wait(2)
        XCTAssert(arrived)
        second.info("m", ["n": 2])
        await second.close()
        server.stop()
        XCTAssertEqual(server.events.map { $0["n"] as! Int }, [0, 1, 2])
        XCTAssertEqual(server.dropped, 0)
        XCTAssertEqual(stored, [])
    }

    func testFatalIsOnDiskWhenTheCallReturns() async {
        let server = Server([.init(hang: true)])
        let log = make(server.url) {
            $0.storage = .directory(folder)
            $0.flushInterval = .seconds(60)
        }
        log.info("before")
        log.fatal("crash")
        XCTAssertEqual(stored.count, 1)
        XCTAssert(stored[0].hasSuffix("-2.gz"), "both events are in it")
        await log.close(timeout: .milliseconds(50))
        server.stop()
        XCTAssertEqual(stored.count, 1)
    }

    func testABatchOnItsWayIsSavedAndSentOnce() async {
        let server = Server([.init(hang: true), .init()])
        let log = make(server.url) { $0.storage = .directory(folder) }
        log.info("m", ["n": 0])
        async let flushed = log.flush(timeout: .seconds(20))
        await eventually("request is on its way") { server.requests.count == 1 }
        log.info("m", ["n": 1])
        NotificationCenter.default.post(name: Lifecycle.background, object: nil)
        XCTAssertEqual(stored.count, 2, "the batch on its way and the queue")
        await log.close(timeout: .milliseconds(100))
        _ = await flushed
        XCTAssertEqual(stored.count, 2)

        let next = make(server.url) { $0.storage = .directory(folder) }
        let arrived = await server.wait(2)
        await next.close()
        server.stop()
        XCTAssert(arrived)
        XCTAssertEqual(server.events.map { $0["n"] as! Int }, [0, 1])
        XCTAssertEqual(stored, [])
    }

    func testADeliveredBatchLeavesNoFile() async {
        let server = Server([.init(status: 429, headers: ["Retry-After": "1"]), .init()])
        let log = make(server.url) { $0.storage = .directory(folder) }
        log.info("m")
        async let flushed = log.flush(timeout: .seconds(20))
        await eventually("first try") { server.requests.count == 1 }
        NotificationCenter.default.post(name: Lifecycle.terminate[0], object: nil)
        XCTAssertEqual(stored.count, 1)
        _ = await flushed
        await log.close()
        server.stop()
        XCTAssertEqual(server.events.count, 1)
        XCTAssertEqual(stored, [])
    }

    func testRefusedFilesAreRemoved() async {
        let port = deadPort()
        let url = URL(string: "http://127.0.0.1:\(port)")!
        let first = make(url) { $0.storage = .directory(folder) }
        first.info("m")
        await first.close()
        XCTAssertEqual(stored.count, 1)
        let server = Server([.init(status: 401)], port: port)
        let errors = await capturingStandardError {
            let second = make(url) { $0.storage = .directory(folder) }
            await eventually("removed") { stored.isEmpty }
            await second.close()
        }
        server.stop()
        XCTAssertEqual(server.requests.count, 1)
        XCTAssert(errors.contains("status 401"), errors)
    }

    func testStorageLimitDropsTheOldestAndCountsThem() async {
        let port = deadPort()
        let url = URL(string: "http://127.0.0.1:\(port)")!
        let noise = (0..<8).map { _ in String((0..<2000).map { _ in "abcdefghijklmnopqrstuvwxyz0123456789".randomElement()! }) }
        let first = make(url) {
            $0.storage = .directory(folder)
            $0.maxStorageBytes = 8000
        }
        for n in 0..<8 {
            first.info("m", ["n": n, "noise": noise[n]])
            await first.flush(timeout: .seconds(10))
        }
        let kept = stored.count
        XCTAssert((3...7).contains(kept), "\(kept)")
        let server = Server(port: port)
        NotificationCenter.default.post(name: Lifecycle.foreground, object: nil)
        first.info("m", ["n": 8])
        await first.close(timeout: .seconds(10))
        server.stop()
        XCTAssertEqual(server.events.map { $0["n"] as! Int }, Array((8 - kept)...8))
        XCTAssertEqual(server.dropped, 8 - kept)
    }

    func testTwoLensesDoNotShareAFolder() async {
        let port = deadPort()
        let url = URL(string: "http://127.0.0.1:\(port)")!
        let first = make(url) { $0.storage = .directory(folder) }
        first.info("m", ["n": 0])
        await first.flush()
        let server = Server(port: port)
        let second = make(url) { $0.storage = .directory(folder) }
        second.info("m", ["n": 1])
        await second.close()
        XCTAssertEqual(server.events.map { $0["n"] as! Int }, [1], "the second works from memory")
        await first.close()
        server.stop()
        XCTAssertEqual(server.events.map { $0["n"] as! Int }, [1, 0])
    }

    /// 100,000 events: paced like a busy app nothing is lost, at full speed every event is accounted for.
    func testLoad() async {
        for pace in [20_000.0, nil] {
            let server = Server()
            let log = make(server.url)
            let total = 100_000
            var longest = Duration.zero
            let start = ContinuousClock.now
            for n in 0..<total {
                let before = ContinuousClock.now
                log.info("request finished", ["n": n, "method": "GET", "path": "/api/users", "status": 200, "ms": 12.5])
                longest = max(longest, before.duration(to: .now))
                if let pace, n % 200 == 0 {
                    let ahead = Duration.seconds(Double(n) / pace) - start.duration(to: .now)
                    if ahead > .milliseconds(1) { try? await Task.sleep(for: ahead) }
                }
            }
            let logged = start.duration(to: .now)
            let done = await log.close(timeout: .seconds(60))
            server.stop()
            let numbers = server.events.map { $0["n"] as! Int }
            print(
                "load:", pace.map { "paced \(Int($0))/s" } ?? "burst", "logged in", logged, "longest call", longest,
                "requests", server.requests.count, "delivered", numbers.count, "dropped", server.dropped)
            XCTAssert(done)
            XCTAssertEqual(numbers, numbers.sorted())
            XCTAssertEqual(Set(numbers).count + server.dropped, total)
            if pace != nil { XCTAssertEqual(server.dropped, 0) }
        }
    }
}
