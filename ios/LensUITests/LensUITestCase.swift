import XCTest

/// Starts the mock Lens API inside the test runner on 127.0.0.1 and launches the app against it.
class LensUITestCase: XCTestCase {
    private static let lens = MockLens()
    nonisolated(unsafe) private static var server: MockHTTPServer?
    nonisolated(unsafe) private static var port: UInt16 = 0

    var app: XCUIApplication!

    override class func setUp() {
        super.setUp()
        let lens = Self.lens
        guard server == nil, let s = try? MockHTTPServer(handler: { lens.handle($0) }), let p = try? s.start() else { return }
        server = s
        port = p
    }

    override func setUpWithError() throws {
        continueAfterFailure = false
        XCTAssertNotEqual(Self.port, 0, "The mock server did not start")
    }

    @MainActor
    func launch(appearance: XCUIDevice.Appearance = .light) {
        XCUIDevice.shared.appearance = appearance
        app = XCUIApplication()
        app.launchArguments = ["-LensServerURL", "http://127.0.0.1:\(Self.port)", "-LensResetState", "YES"]
        app.launch()
    }

    @MainActor
    func signIn(email: String = "demo@example.com") {
        let field = app.textFields["email-field"]
        XCTAssertTrue(field.waitForExistence(timeout: 20))
        field.tap()
        field.typeText(email)
        let password = app.secureTextFields["password-field"]
        password.tap()
        password.typeText(MockLens.password)
        app.buttons["sign-in-button"].tap()
    }

    /// Taps a tab until it is selected; a tap during the sign-in transition can be dropped.
    @MainActor
    func openTab(_ name: String) {
        let tab = app.tabBars.buttons[name]
        XCTAssertTrue(tab.waitForExistence(timeout: 20))
        for _ in 0..<5 where !tab.isSelected {
            tab.tap()
            _ = tab.wait(for: \.isSelected, toEqual: true, timeout: 3)
        }
        XCTAssertTrue(tab.isSelected, "Could not open the \(name) tab")
    }

    /// iOS offers to save the password after a sign-in; the tests decline.
    @MainActor
    func dismissSavePassword() {
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for root in [app!, springboard] {
            let notNow = root.buttons["Not Now"]
            if notNow.waitForExistence(timeout: 3) {
                notNow.tap()
                return
            }
        }
    }

    @MainActor
    func waitForTabs() {
        XCTAssertTrue(app.tabBars.buttons["Logs"].waitForExistence(timeout: 20), "Main tabs did not appear")
        dismissSavePassword()
    }
}
