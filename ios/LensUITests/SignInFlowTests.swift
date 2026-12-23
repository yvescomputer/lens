import XCTest

final class SignInFlowTests: LensUITestCase {
    @MainActor
    func testSignInThenLogsThenEventDetail() throws {
        launch()
        signIn()
        waitForTabs()

        openTab("Logs")
        let list = app.collectionViews["event-list"]
        XCTAssertTrue(list.waitForExistence(timeout: 20), "Event list did not load")
        let firstRow = list.cells.element(boundBy: 0)
        XCTAssertTrue(firstRow.waitForExistence(timeout: 10))
        firstRow.tap()

        let message = app.staticTexts["event-message"]
        XCTAssertTrue(message.waitForExistence(timeout: 10), "Event detail did not open")
        XCTAssertFalse(message.label.isEmpty)
        XCTAssertTrue(app.buttons["copy-menu"].exists, "Copy menu is missing")

        app.buttons["surrounding-link"].tap()
        XCTAssertTrue(app.navigationBars["Surrounding"].waitForExistence(timeout: 10))
        XCTAssertTrue(app.collectionViews.cells.element(boundBy: 0).waitForExistence(timeout: 10), "Surrounding events did not load")
    }

    @MainActor
    func testErrorsFilterAndLiveTail() throws {
        launch()
        signIn()
        waitForTabs()
        openTab("Logs")
        XCTAssertTrue(app.collectionViews["event-list"].waitForExistence(timeout: 20))

        app.buttons["errors-chip"].tap()
        let firstRow = app.collectionViews["event-list"].cells.element(boundBy: 0)
        XCTAssertTrue(firstRow.waitForExistence(timeout: 10))
        let problem = NSPredicate(format: "label BEGINSWITH 'error,' OR label BEGINSWITH 'fatal,'")
        let other = NSPredicate(format: "label BEGINSWITH 'info,' OR label BEGINSWITH 'warn,' OR label BEGINSWITH 'debug,'")
        XCTAssertTrue(firstRow.descendants(matching: .any).matching(problem).firstMatch.waitForExistence(timeout: 10), "First row is not an error")
        XCTAssertFalse(app.collectionViews["event-list"].descendants(matching: .any).matching(other).firstMatch.exists, "A non-error row is shown")

        app.buttons["live-button"].tap()
        let pause = app.buttons["pause-button"]
        XCTAssertTrue(pause.waitForExistence(timeout: 10), "Live tail controls did not appear")
        XCTAssertTrue(app.staticTexts["Live"].waitForExistence(timeout: 10), "Live tail did not connect")
        pause.tap()
        XCTAssertTrue(pause.wait(for: \.label, toEqual: "Resume", timeout: 5), "Pause did not toggle: \(pause.label)")
    }

    @MainActor
    func testTwoFactorSignIn() throws {
        launch()
        signIn(email: "twofa@example.com")
        let code = app.textFields["code-field"]
        XCTAssertTrue(code.waitForExistence(timeout: 20), "Two-factor screen did not appear")
        code.tap()
        code.typeText(MockLens.code)
        waitForTabs()
    }

    @MainActor
    func testWrongPasswordShowsServerMessage() throws {
        launch()
        let field = app.textFields["email-field"]
        XCTAssertTrue(field.waitForExistence(timeout: 20))
        field.tap()
        field.typeText("demo@example.com")
        app.secureTextFields["password-field"].tap()
        app.secureTextFields["password-field"].typeText("wrong")
        app.buttons["sign-in-button"].tap()
        XCTAssertTrue(app.staticTexts["Wrong email or password."].waitForExistence(timeout: 10))
    }
}
