import XCTest

/// Walks every screen and keeps a screenshot of each, in light and dark.
/// Set `TEST_RUNNER_LENS_SHOTS=<dir>` to also write the PNGs to a folder.
final class ScreenshotTests: LensUITestCase {
    @MainActor func testScreensLight() throws { try walk(.light) }
    @MainActor func testScreensDark() throws { try walk(.dark) }

    private var prefix = ""

    @MainActor
    private func walk(_ appearance: XCUIDevice.Appearance) throws {
        prefix = appearance == .dark ? "dark" : "light"
        launch(appearance: appearance)

        // Signed out.
        XCTAssertTrue(app.textFields["email-field"].waitForExistence(timeout: 20))
        shot("01-sign-in")
        app.buttons["server-button"].tap()
        XCTAssertTrue(app.textFields["server-field"].waitForExistence(timeout: 5))
        shot("02-server")
        app.buttons["Cancel"].firstMatch.tap()
        app.buttons["create-account-button"].tap()
        XCTAssertTrue(app.staticTexts["Create account"].firstMatch.waitForExistence(timeout: 5))
        shot("03-sign-up")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["Forgot password"].tap()
        sleep(1)
        shot("04-forgot-password")
        app.navigationBars.buttons.element(boundBy: 0).tap()

        signIn(email: "twofa@example.com")
        XCTAssertTrue(app.textFields["code-field"].waitForExistence(timeout: 20))
        shot("05-two-factor")
        app.textFields["code-field"].tap()
        app.textFields["code-field"].typeText("123456")
        waitForTabs()

        // Overview.
        XCTAssertTrue(app.staticTexts["EVENTS"].waitForExistence(timeout: 20))
        sleep(2)
        shot("06-overview")
        app.swipeUp()
        sleep(1)
        shot("07-overview-patterns")

        // Logs.
        openTab("Logs")
        let list = app.collectionViews["event-list"]
        XCTAssertTrue(list.waitForExistence(timeout: 20))
        sleep(1)
        shot("08-logs")
        app.buttons["errors-chip"].tap()
        sleep(2)
        shot("09-logs-errors")
        list.cells.element(boundBy: 0).tap()
        XCTAssertTrue(app.staticTexts["event-message"].waitForExistence(timeout: 10))
        shot("10-event-detail")
        app.swipeUp()
        sleep(1)
        shot("11-event-attributes")
        app.swipeDown()
        let trace = app.buttons.matching(NSPredicate(format: "label BEGINSWITH 'Trace'")).firstMatch
        if trace.waitForExistence(timeout: 3) {
            trace.tap()
            XCTAssertTrue(app.navigationBars["Trace"].waitForExistence(timeout: 10))
            sleep(1)
            shot("12-trace")
            app.navigationBars.buttons.element(boundBy: 0).tap()
        }
        app.buttons["surrounding-link"].tap()
        XCTAssertTrue(app.navigationBars["Surrounding"].waitForExistence(timeout: 10))
        sleep(1)
        shot("13-surrounding")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()

        app.buttons["live-button"].tap()
        XCTAssertTrue(app.buttons["pause-button"].waitForExistence(timeout: 10))
        sleep(3)
        shot("14-live-tail")
        app.buttons["live-button"].tap()

        app.buttons["More"].tap()
        app.buttons["Edit LQL"].tap()
        sleep(1)
        shot("15-lql-editor")
        app.buttons["| summarize count() by bin(_time, 5m), level"].firstMatch.tap()
        app.buttons["Run"].firstMatch.tap()
        sleep(3)
        shot("16-lql-table")

        let search = app.searchFields.firstMatch
        XCTAssertTrue(search.waitForExistence(timeout: 5))
        search.tap()
        clear(search)
        search.typeText("| whre x\n")
        sleep(3)
        shot("17-lql-error")
        search.tap()
        clear(search)
        search.typeText("\n")
        for name in ["Close", "Cancel"] where app.buttons[name].firstMatch.exists {
            app.buttons[name].firstMatch.tap()
            break
        }

        // Patterns.
        openTab("Patterns")
        sleep(3)
        shot("18-patterns")

        // Monitors.
        openTab("Monitors")
        XCTAssertTrue(app.staticTexts["Checkout errors"].waitForExistence(timeout: 20))
        shot("19-monitors")
        app.staticTexts["Checkout errors"].tap()
        sleep(3)
        shot("20-monitor-detail")
        app.buttons["Edit"].tap()
        sleep(1)
        shot("21-monitor-edit")
        app.buttons["Cancel"].firstMatch.tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()

        // Settings.
        openTab("Settings")
        XCTAssertTrue(app.navigationBars["Settings"].waitForExistence(timeout: 10))
        sleep(1)
        shot("22-settings")
        app.buttons["two-factor-link"].firstMatch.tap()
        sleep(1)
        shot("23-two-factor-settings")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["Sessions"].tap()
        sleep(2)
        shot("24-sessions")
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["API tokens"].tap()
        sleep(2)
        shot("25-tokens")
        app.buttons["new-token"].tap()
        sleep(1)
        shot("26-new-token")
        app.textFields["Name"].tap()
        app.textFields["Name"].typeText("Screenshot token")
        app.buttons["Create"].firstMatch.tap()
        XCTAssertTrue(app.staticTexts["token-value"].waitForExistence(timeout: 10))
        shot("27-token-reveal")
        app.buttons["Copy token"].tap()
        app.buttons["Done"].tap()
        app.navigationBars.buttons.element(boundBy: 0).tap()
        app.buttons["Usage"].tap()
        sleep(2)
        shot("28-usage")
        app.navigationBars.buttons.element(boundBy: 0).tap()

        app.swipeUp()
        app.swipeUp()
        XCTAssertTrue(app.buttons["sign-out"].waitForExistence(timeout: 5))
        shot("29-settings-bottom")
        app.buttons["sign-out"].tap()
        app.buttons["Sign out"].firstMatch.tap()
        XCTAssertTrue(app.textFields["email-field"].waitForExistence(timeout: 10))
    }

    /// Empties a search field with its clear button.
    @MainActor
    private func clear(_ field: XCUIElement) {
        let button = field.buttons.firstMatch
        if button.exists { button.tap() }
    }

    @MainActor
    private func shot(_ name: String) {
        let png = XCUIScreen.main.screenshot().pngRepresentation
        let attachment = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
        attachment.name = "\(prefix)-\(name)"
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["LENS_SHOTS"] {
            let url = URL(fileURLWithPath: dir).appendingPathComponent("\(prefix)-\(name).png")
            try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try? png.write(to: url)
        }
    }
}
