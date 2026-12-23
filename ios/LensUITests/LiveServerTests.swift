import CryptoKit
import XCTest

/// Runs the app against a real Lens server. Skipped unless these are set (xcodebuild passes
/// `TEST_RUNNER_<NAME>` to the runner as `<NAME>`):
///
/// - `LENS_LIVE_EMAIL`, `LENS_LIVE_PASSWORD`: an account made for testing, with a dataset `shop`
/// - `LENS_LIVE_INGEST`: an ingest token for that account
/// - `LENS_LIVE_SESSION`: a session token of the account, to create a monitor through the API
/// - `LENS_LIVE_SERVER`: optional, defaults to https://lens.yves.computer
///
/// Credentials go in through the pasteboard, so the test log never contains them, and no
/// screenshot is taken of a screen that shows them. `testLiveLock` needs Face ID enrolled in the
/// simulator and something on the host that answers `LENS_LIVE_FACEID` requests; see ios/README.md.
final class LiveServerTests: LensUITestCase {
    private var env: [String: String] { ProcessInfo.processInfo.environment }
    private var server: String { env["LENS_LIVE_SERVER"] ?? "https://lens.yves.computer" }
    private let run = String(UUID().uuidString.prefix(6)).lowercased()

    override func setUpWithError() throws {
        continueAfterFailure = false
        for key in ["LENS_LIVE_EMAIL", "LENS_LIVE_PASSWORD", "LENS_LIVE_INGEST", "LENS_LIVE_SESSION"] where env[key]?.isEmpty ?? true {
            throw XCTSkip("Set TEST_RUNNER_\(key) to run the live tests.")
        }
    }

    // MARK: Walk

    @MainActor
    func testLiveWalk() async throws {
        let trace = Self.hex(32)
        var seed: [[String: Any]] = []
        for i in 0..<12 {
            let level = ["info", "info", "warn", "error"][i % 4]
            let status = level == "error" ? 502 : 200
            let event: [String: Any] = ["level": level, "service": i % 2 == 0 ? "checkout" : "payments",
                                        "message": "ios check \(run) step \(i)", "trace_id": trace, "span_id": Self.hex(16),
                                        "http": ["status": status], "duration_ms": 10 + i]
            seed.append(event)
        }
        try await ingest(seed)

        launchLive()
        signInLive()

        openTab("Overview")
        XCTAssertTrue(app.staticTexts["EVENTS"].waitForExistence(timeout: 30), "Overview did not load")
        sleep(2)
        shot("01-overview")

        openTab("Logs")
        let list = app.collectionViews["event-list"]
        XCTAssertTrue(list.waitForExistence(timeout: 30), "Logs did not load")
        shot("02-logs")
        app.buttons["errors-chip"].tap()
        let problem = NSPredicate(format: "label BEGINSWITH 'error,' OR label BEGINSWITH 'fatal,'")
        let other = NSPredicate(format: "label BEGINSWITH 'info,' OR label BEGINSWITH 'warn,' OR label BEGINSWITH 'debug,'")
        XCTAssertTrue(list.cells.element(boundBy: 0).descendants(matching: .any).matching(problem).firstMatch.waitForExistence(timeout: 20), "Errors filter shows no error")
        XCTAssertFalse(list.descendants(matching: .any).matching(other).firstMatch.exists, "Errors filter shows a non-error row")
        shot("03-logs-errors")
        app.buttons["errors-chip"].tap()

        // Plain text search, then the event, its trace and the events around it.
        search("ios check \(run)")
        let marked = list.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "ios check \(run)"))
        XCTAssertTrue(marked.firstMatch.waitForExistence(timeout: 20), "Text search found nothing")
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH '12 events'")).firstMatch.waitForExistence(timeout: 10),
                      "Text search should find the 12 events of this run")
        shot("04-search")
        list.cells.element(boundBy: 0).tap()
        XCTAssertTrue(app.staticTexts["event-message"].waitForExistence(timeout: 10), "Event detail did not open")
        shot("05-event-detail")
        app.buttons.matching(NSPredicate(format: "label BEGINSWITH 'Trace'")).firstMatch.tap()
        XCTAssertTrue(app.navigationBars["Trace"].waitForExistence(timeout: 10))
        XCTAssertTrue(app.staticTexts["Events, 12"].waitForExistence(timeout: 20), "Trace does not count 12 events")
        shot("06-trace")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["surrounding-link"].tap()
        XCTAssertTrue(app.navigationBars["Surrounding"].waitForExistence(timeout: 10))
        XCTAssertTrue(app.collectionViews.cells.element(boundBy: 0).waitForExistence(timeout: 20), "Surrounding events did not load")
        shot("07-surrounding")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()

        // A query that runs with a warning, then one that fails.
        search("| where nosuchfield == 1")
        XCTAssertTrue(app.descendants(matching: .any)["query-warnings"].waitForExistence(timeout: 20), "The query warning is not shown")
        shot("08-query-warning")
        search("| whre x")
        XCTAssertTrue(app.staticTexts["Unknown operator whre."].waitForExistence(timeout: 20), "The query error is not shown without backticks")
        shot("09-query-error")
        search("")

        // Live tail picks up an event sent now.
        XCTAssertTrue(list.waitForExistence(timeout: 20))
        app.buttons["live-button"].tap()
        XCTAssertTrue(app.staticTexts["Live"].waitForExistence(timeout: 20), "Live tail did not connect")
        sleep(2)
        try await ingest([["level": "error", "service": "checkout", "message": "ios live \(run)"]])
        let live = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "ios live \(run)")).firstMatch
        XCTAssertTrue(live.waitForExistence(timeout: 30), "The new event did not arrive in the live tail")
        shot("10-live-tail")
        let pause = app.buttons["pause-button"]
        pause.tap()
        XCTAssertTrue(pause.wait(for: \.label, toEqual: "Resume", timeout: 5))
        app.buttons["live-button"].tap()

        openTab("Patterns")
        XCTAssertTrue(app.collectionViews.cells.element(boundBy: 0).waitForExistence(timeout: 30), "Patterns did not load")
        sleep(1)
        shot("11-patterns")

        // Monitors: empty, then one made through the API, which fires.
        openTab("Monitors")
        XCTAssertTrue(app.staticTexts["No monitors"].waitForExistence(timeout: 20), "Expected no monitors yet")
        shot("12-monitors-empty")
        let name = "iOS check \(run)"
        try await createMonitor(name: name)
        let row = app.staticTexts[name]
        for _ in 0..<5 where !row.exists {
            pullToRefresh()
            _ = row.waitForExistence(timeout: 3)
        }
        XCTAssertTrue(row.exists, "The new monitor is not listed")
        let firing = app.staticTexts["State Firing"]
        let deadline = Date().addingTimeInterval(240)
        while !firing.exists, Date() < deadline {
            sleep(15)
            pullToRefresh()
            _ = firing.waitForExistence(timeout: 5)
        }
        XCTAssertTrue(firing.exists, "The monitor did not fire within 4 minutes")
        shot("13-monitors-firing")
        row.tap()
        XCTAssertTrue(app.switches["monitor-enabled"].waitForExistence(timeout: 10))
        sleep(2)
        shot("14-monitor-detail")
        let enabled = app.switches["monitor-enabled"]
        enabled.switches.firstMatch.tap()
        XCTAssertTrue(value(of: enabled, becomes: "0", timeout: 10), "Disabling did not stick")
        enabled.switches.firstMatch.tap()
        XCTAssertTrue(value(of: enabled, becomes: "1", timeout: 10), "Enabling did not stick")
        app.buttons["Edit"].tap()
        XCTAssertTrue(app.navigationBars["Edit monitor"].waitForExistence(timeout: 10))
        app.buttons["Save"].firstMatch.tap()
        XCTAssertTrue(app.switches["monitor-enabled"].waitForExistence(timeout: 15), "Saving the edit failed")
        app.swipeUp()
        app.buttons["Delete monitor"].tap()
        app.buttons["Delete"].firstMatch.tap()
        XCTAssertTrue(app.staticTexts["No monitors"].waitForExistence(timeout: 20), "Deleting the monitor failed")

        // Settings. Screens that show the email address or the token prefix are checked, not photographed.
        // Scrolling minimised the tab bar to the current tab; tapping it brings the others back.
        if !app.tabBars.buttons["Settings"].waitForExistence(timeout: 3) { app.tabBars.buttons.firstMatch.tap() }
        openTab("Settings")
        XCTAssertTrue(app.navigationBars["Settings"].waitForExistence(timeout: 10))
        app.buttons["Sessions"].tap()
        XCTAssertTrue(app.staticTexts["This device"].waitForExistence(timeout: 20), "This session is not marked")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["API tokens"].tap()
        XCTAssertTrue(app.staticTexts["ios-test"].waitForExistence(timeout: 20), "The ingest token is not listed")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["Usage"].tap()
        XCTAssertTrue(app.staticTexts["Ingested"].waitForExistence(timeout: 20), "Usage did not load")
        shot("15-usage")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.swipeUp()
        app.swipeUp()
        XCTAssertTrue(app.buttons["sign-out"].waitForExistence(timeout: 5))
        shot("16-settings-bottom")
        signOut()
    }

    // MARK: Two-factor

    @MainActor
    func testLiveTwoFactor() throws {
        // RFC 6238 appendix B, SHA-1 at 59 s, last six digits.
        XCTAssertEqual(Self.totp("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", step: 1), "287082")
        launchLive()
        signInLive()
        openTab("Settings")
        app.buttons["two-factor-link"].firstMatch.tap()
        paste(env["LENS_LIVE_PASSWORD"]!, into: app.secureTextFields["Password"])
        app.buttons["Set up two-factor"].tap()
        let key = app.staticTexts.matching(NSPredicate(format: "label MATCHES '^[A-Z2-7]{16,}$'")).firstMatch
        XCTAssertTrue(key.waitForExistence(timeout: 20), "The setup key is not shown")
        let secret = key.label
        var used = enterCode(secret, into: app.textFields["code-field"])
        app.buttons["Turn on"].tap()
        XCTAssertTrue(app.staticTexts["Recovery codes"].waitForExistence(timeout: 20) || app.staticTexts["RECOVERY CODES"].exists, "Two-factor did not turn on")
        app.buttons["Done"].tap()
        XCTAssertTrue(app.staticTexts["Two-factor is on."].waitForExistence(timeout: 10))
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.swipeUp()
        app.swipeUp()
        signOut()

        // Sign in again with a code.
        paste(env["LENS_LIVE_EMAIL"]!, into: app.textFields["email-field"])
        paste(env["LENS_LIVE_PASSWORD"]!, into: app.secureTextFields["password-field"])
        app.buttons["sign-in-button"].tap()
        let code = app.textFields["code-field"]
        XCTAssertTrue(code.waitForExistence(timeout: 20), "The two-factor step did not appear")
        shot("17-two-factor-sign-in")
        used = enterCode(secret, into: code, after: used)
        waitForTabs()

        // Turn it off again, so the account ends as it started.
        openTab("Settings")
        app.buttons["two-factor-link"].firstMatch.tap()
        XCTAssertTrue(app.staticTexts["Two-factor is on."].waitForExistence(timeout: 10))
        paste(env["LENS_LIVE_PASSWORD"]!, into: app.secureTextFields["Password"])
        _ = enterCode(secret, into: app.textFields["code-field"], after: used)
        app.buttons["Turn off two-factor"].tap()
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH 'Two-factor is off'")).firstMatch.waitForExistence(timeout: 20), "Two-factor did not turn off")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.swipeUp()
        app.swipeUp()
        signOut()
    }

    // MARK: Lock, widget, shortcut

    @MainActor
    func testLiveLock() throws {
        launchLive()
        signInLive()
        openTab("Settings")
        let toggle = app.switches.matching(NSPredicate(format: "label BEGINSWITH 'Lock with'")).firstMatch
        XCTAssertTrue(toggle.waitForExistence(timeout: 10), "No lock toggle: is Face ID enrolled?")
        toggle.switches.firstMatch.tap()
        faceID("match")
        XCTAssertTrue(value(of: toggle, becomes: "1", timeout: 15), "The lock did not turn on")

        XCUIDevice.shared.press(.home)
        sleep(2)
        app.activate()
        let unlock = app.buttons.matching(NSPredicate(format: "label BEGINSWITH 'Unlock with'")).firstMatch
        XCTAssertTrue(unlock.waitForExistence(timeout: 10), "The lock screen did not appear")
        faceID("nomatch")
        // iOS offers another try first; cancelling it leaves the app on its lock screen.
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for root in [springboard, app!] where root.buttons["Cancel"].firstMatch.waitForExistence(timeout: 3) {
            root.buttons["Cancel"].firstMatch.tap()
            break
        }
        XCTAssertTrue(app.staticTexts["Lens is still locked."].waitForExistence(timeout: 15), "A failed match did not keep the app locked")
        sleep(1)
        shot("18-locked")
        unlock.tap()
        faceID("match")
        XCTAssertTrue(app.tabBars.buttons["Settings"].waitForExistence(timeout: 15), "Face ID did not unlock the app")
        XCTAssertFalse(unlock.exists)

        toggle.switches.firstMatch.tap()
        XCTAssertTrue(value(of: toggle, becomes: "0", timeout: 10), "The lock did not turn off")
    }

    /// Adds the widget to the home screen while signed in and checks what it shows.
    @MainActor
    func testLiveWidget() throws {
        launchLive()
        signInLive()
        openTab("Overview")
        XCTAssertTrue(app.staticTexts["EVENTS"].waitForExistence(timeout: 30))
        XCUIDevice.shared.press(.home)
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        sleep(2)
        springboard.press(forDuration: 1.5)
        let edit = springboard.buttons["Edit"]
        if edit.waitForExistence(timeout: 5) {
            edit.tap()
            springboard.buttons["Add Widget"].firstMatch.tap()
        } else {
            springboard.buttons["Add Widget"].firstMatch.tap()
        }
        let searchField = springboard.searchFields.firstMatch
        XCTAssertTrue(searchField.waitForExistence(timeout: 10), "Widget gallery did not open")
        searchField.tap()
        searchField.typeText("Lens")
        let entry = springboard.cells.matching(NSPredicate(format: "label CONTAINS 'Lens'")).firstMatch
        let fallback = springboard.buttons.matching(NSPredicate(format: "label CONTAINS 'Lens'")).firstMatch
        if entry.waitForExistence(timeout: 10) { entry.tap() } else { XCTAssertTrue(fallback.waitForExistence(timeout: 5), "Lens is not in the widget gallery"); fallback.tap() }
        sleep(2)
        shot("19-widget-gallery")
        let add = springboard.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'Add Widget'")).firstMatch
        XCTAssertTrue(add.waitForExistence(timeout: 10))
        add.tap()
        sleep(2)
        if springboard.buttons["Done"].exists { springboard.buttons["Done"].tap() }
        let shown = springboard.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS 'errors in 1h' OR label CONTAINS 'Monitors OK' OR label CONTAINS 'firing'")).firstMatch
        XCTAssertTrue(shown.waitForExistence(timeout: 60), "The widget shows no data")
        sleep(3)
        shot("20-widget-home")
    }

    /// Runs the App Shortcut from Spotlight and checks that the app opens on errors.
    @MainActor
    func testLiveShortcut() throws {
        launchLive()
        signInLive()
        openTab("Overview")
        XCUIDevice.shared.press(.home)
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        sleep(2)
        let pill = springboard.descendants(matching: .any).matching(NSPredicate(format: "label == 'Search'")).firstMatch
        if pill.waitForExistence(timeout: 5) { pill.tap() } else { springboard.swipeDown() }
        let spotlight = XCUIApplication(bundleIdentifier: "com.apple.Spotlight")
        var field = springboard.textFields["SpotlightSearchField"]
        if !field.waitForExistence(timeout: 5) { field = spotlight.textFields["SpotlightSearchField"] }
        XCTAssertTrue(field.waitForExistence(timeout: 10), "Spotlight did not open")
        field.typeText("Lens")
        sleep(3)
        shot("21-spotlight")
        let offered = NSPredicate(format: "label BEGINSWITH 'Show Errors' OR label BEGINSWITH 'Show errors'")
        var shortcut = springboard.descendants(matching: .any).matching(offered).firstMatch
        if !shortcut.waitForExistence(timeout: 5) { shortcut = spotlight.descendants(matching: .any).matching(offered).firstMatch }
        XCTAssertTrue(shortcut.waitForExistence(timeout: 10), "The shortcut is not offered")
        shortcut.tap()
        let pick = NSPredicate(format: "label == 'shop'")
        for root in [springboard, spotlight] where root.descendants(matching: .any).matching(pick).firstMatch.waitForExistence(timeout: 5) {
            shot("22-shortcut-dataset")
            root.descendants(matching: .any).matching(pick).firstMatch.tap()
            break
        }
        XCTAssertTrue(app.wait(for: .runningForeground, timeout: 20), "The app did not open")
        let list = app.collectionViews["event-list"]
        XCTAssertTrue(list.waitForExistence(timeout: 30), "The app did not open the logs")
        let other = NSPredicate(format: "label BEGINSWITH 'info,' OR label BEGINSWITH 'warn,' OR label BEGINSWITH 'debug,'")
        XCTAssertTrue(list.cells.element(boundBy: 0).waitForExistence(timeout: 20))
        XCTAssertFalse(list.descendants(matching: .any).matching(other).firstMatch.exists, "The logs are not limited to errors")
        sleep(1)
        shot("23-shortcut-errors")
    }

    // MARK: Helpers

    @MainActor
    private func launchLive() {
        app = XCUIApplication()
        app.launchArguments = ["-LensServerURL", server, "-LensResetState", "YES"]
        app.launch()
    }

    @MainActor
    private func signInLive() {
        let email = app.textFields["email-field"]
        XCTAssertTrue(email.waitForExistence(timeout: 30))
        paste(env["LENS_LIVE_EMAIL"]!, into: email)
        paste(env["LENS_LIVE_PASSWORD"]!, into: app.secureTextFields["password-field"])
        app.buttons["sign-in-button"].tap()
        waitForTabs()
        // The offer to save the password can come several seconds after the tabs.
        let notNow = XCUIApplication(bundleIdentifier: "com.apple.springboard").buttons["Not Now"]
        if notNow.waitForExistence(timeout: 8) { notNow.tap() }
        if app.buttons["Not Now"].exists { app.buttons["Not Now"].tap() }
    }

    @MainActor
    private func signOut() {
        XCTAssertTrue(app.buttons["sign-out"].waitForExistence(timeout: 10))
        app.buttons["sign-out"].tap()
        app.buttons["Sign out"].firstMatch.tap()
        XCTAssertTrue(app.textFields["email-field"].waitForExistence(timeout: 20), "Sign out did not return to sign in")
    }

    /// Puts a secret in the field through the edit menu, so it is never typed into the log.
    @MainActor
    private func paste(_ value: String, into field: XCUIElement) {
        XCTAssertTrue(field.waitForExistence(timeout: 10))
        UIPasteboard.general.string = value
        defer { UIPasteboard.general.items = [] }
        field.tap()
        let paste = app.menuItems["Paste"]
        for _ in 0..<3 where !paste.exists {
            field.tap()
            if paste.waitForExistence(timeout: 2) { break }
            field.press(forDuration: 1.2)
            _ = paste.waitForExistence(timeout: 2)
        }
        XCTAssertTrue(paste.exists, "No Paste in the edit menu")
        paste.tap()
        sleep(1)
        let allow = XCUIApplication(bundleIdentifier: "com.apple.springboard").buttons["Allow Paste"]
        if allow.waitForExistence(timeout: 2) { allow.tap() }
    }

    /// A slow drag from the upper third down, which a quick swipe is not.
    @MainActor
    private func pullToRefresh() {
        let start = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3))
        let end = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.85))
        start.press(forDuration: 0.2, thenDragTo: end, withVelocity: .slow, thenHoldForDuration: 0.5)
    }

    @MainActor
    private func search(_ text: String) {
        let field = app.searchFields.firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 10))
        field.tap()
        let clear = field.buttons.firstMatch
        if clear.exists { clear.tap() }
        field.typeText(text + "\n")
        sleep(2)
        if text.isEmpty {
            for name in ["Close", "Cancel"] where app.buttons[name].firstMatch.exists {
                app.buttons[name].firstMatch.tap()
                break
            }
        }
    }

    /// Types the current code, waiting for a fresh 30 s step when the last one was used already.
    @MainActor
    private func enterCode(_ secret: String, into field: XCUIElement, after used: UInt64? = nil) -> UInt64 {
        var step = UInt64(Date().timeIntervalSince1970 / 30)
        while let used, step <= used {
            sleep(1)
            step = UInt64(Date().timeIntervalSince1970 / 30)
        }
        // Leave time for the request inside the same step.
        if Date().timeIntervalSince1970.truncatingRemainder(dividingBy: 30) > 25 {
            sleep(6)
            step = UInt64(Date().timeIntervalSince1970 / 30)
        }
        field.tap()
        field.typeText(Self.totp(secret, step: step))
        return step
    }

    /// Asks the host to send a simulated Face ID result, by writing a file it watches.
    private func faceID(_ result: String) {
        guard let path = env["LENS_LIVE_FACEID"] else { return XCTFail("Set TEST_RUNNER_LENS_LIVE_FACEID to a file the host watches") }
        sleep(2)
        try? result.write(toFile: path, atomically: true, encoding: .utf8)
        sleep(3)
    }

    @MainActor
    private func ingest(_ events: [[String: Any]]) async throws {
        let status = try await request("POST", "/v1/ingest/shop", token: env["LENS_LIVE_INGEST"]!, body: events)
        XCTAssertEqual(status, 200, "Ingest failed")
    }

    @MainActor
    private func createMonitor(name: String) async throws {
        let body: [String: Any] = ["name": name, "query": "['shop'] | where level == \"error\" | count",
                                   "window": "15m", "interval": "1m", "op": ">", "threshold": 0]
        let status = try await request("POST", "/v1/monitors", token: env["LENS_LIVE_SESSION"]!, body: body)
        XCTAssertEqual(status, 201, "Creating the monitor failed")
    }

    @MainActor
    private func request(_ method: String, _ path: String, token: String, body: Any) async throws -> Int {
        var r = URLRequest(url: URL(string: server + path)!)
        r.httpMethod = method
        r.setValue("Bearer " + token, forHTTPHeaderField: "Authorization")
        r.setValue("application/json", forHTTPHeaderField: "Content-Type")
        r.httpBody = try JSONSerialization.data(withJSONObject: body)
        let (_, response) = try await URLSession.shared.data(for: r)
        return (response as? HTTPURLResponse)?.statusCode ?? 0
    }

    private func value(of element: XCUIElement, becomes value: String, timeout: TimeInterval) -> Bool {
        let expectation = XCTNSPredicateExpectation(predicate: NSPredicate(format: "value == %@", value), object: element)
        return XCTWaiter().wait(for: [expectation], timeout: timeout) == .completed
    }

    @MainActor
    private func shot(_ name: String) {
        let png = XCUIScreen.main.screenshot().pngRepresentation
        let attachment = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
        attachment.name = "live-\(name)"
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = env["LENS_SHOTS"] {
            try? png.write(to: URL(fileURLWithPath: dir).appendingPathComponent("live-\(name).png"))
        }
    }

    private static func hex(_ digits: Int) -> String {
        String((0..<digits).map { _ in "0123456789abcdef".randomElement()! })
    }

    /// RFC 6238 code (SHA-1, 30 s, 6 digits) for a base32 secret.
    static func totp(_ secret: String, step: UInt64) -> String {
        var bits = 0, value = 0
        var key = [UInt8]()
        for c in secret.uppercased() {
            guard let i = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".firstIndex(of: c) else { continue }
            value = (value << 5) | "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".distance(from: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".startIndex, to: i)
            bits += 5
            if bits >= 8 {
                key.append(UInt8((value >> (bits - 8)) & 0xff))
                bits -= 8
            }
        }
        var counter = step.bigEndian
        let mac = Array(HMAC<Insecure.SHA1>.authenticationCode(for: Data(bytes: &counter, count: 8), using: SymmetricKey(data: key)))
        let o = Int(mac[19] & 0x0f)
        let v = (UInt32(mac[o] & 0x7f) << 24) | (UInt32(mac[o + 1]) << 16) | (UInt32(mac[o + 2]) << 8) | UInt32(mac[o + 3])
        return String(format: "%06u", v % 1_000_000)
    }
}
