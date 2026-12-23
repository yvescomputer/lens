# Lens for iOS

SwiftUI app for Lens: sign in, search and tail logs, patterns, an overview, monitors and account settings.
iOS 26 or later, Swift 6 with strict concurrency, Liquid Glass through the system APIs. No third-party code.

## Layout

| Path | What |
|---|---|
| `Lens.xcodeproj` | hand-written project with file-system-synchronized folders: add a file to a folder and it is in the target |
| `Lens/` | the app: `App/` (state, lock, entry), `Features/` (one folder per tab), `Intents/`, `Resources/` |
| `Shared/` | compiled into the app and the widget: typed API client, SSE parser, models, keychain, query builder, formatting, brand, fonts |
| `LensWidget/` | widget: errors in the last hour and firing monitors |
| `LensTests/` | unit tests (Swift Testing): client, SSE parser, query building, time formats, models |
| `LensUITests/` | UI tests and the screenshot walk; they start the mock server in the test runner |
| `MockServer/` | dependency-free mock of the Lens API on 127.0.0.1, used by UI tests and for development |
| `Config/` | Info.plist additions and entitlements |

## Build and test

```sh
export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer
xcrun simctl create lens-iphone com.apple.CoreSimulator.SimDeviceType.iPhone-17-Pro com.apple.CoreSimulator.SimRuntime.iOS-27-2
xcodebuild build-for-testing -project Lens.xcodeproj -scheme Lens \
  -destination 'platform=iOS Simulator,name=lens-iphone' -derivedDataPath DerivedData
X=$(ls DerivedData/Build/Products/*.xctestrun)
xcodebuild test-without-building -xctestrun "$X" -destination 'platform=iOS Simulator,name=lens-iphone' -only-testing:LensTests
xcodebuild test-without-building -xctestrun "$X" -destination 'platform=iOS Simulator,name=lens-iphone' -only-testing:LensUITests/SignInFlowTests
```

`LensUITests/ScreenshotTests` walks every screen in light and dark and attaches a screenshot of each to the
result bundle. Run it with `TEST_RUNNER_LENS_SHOTS=/some/dir` in the environment to also write the PNGs there.

`LensUITests/LiveServerTests` runs the same flows against a real server, with an account made for testing that has
a dataset `shop`. It is skipped unless `TEST_RUNNER_LENS_LIVE_EMAIL`, `TEST_RUNNER_LENS_LIVE_PASSWORD`,
`TEST_RUNNER_LENS_LIVE_INGEST` (an ingest token) and `TEST_RUNNER_LENS_LIVE_SESSION` (a session token, for creating
a monitor) are set; `TEST_RUNNER_LENS_LIVE_SERVER` defaults to `https://lens.yves.computer`. The test pastes the
credentials instead of typing them, so they stay out of the test log. `testLiveTwoFactor` turns two-factor on and
off again. `testLiveLock` needs Face ID enrolled in the simulator
(`xcrun simctl spawn <id> notifyutil -s com.apple.BiometricKit.enrollmentChanged 1` and
`... notifyutil -p com.apple.BiometricKit.enrollmentChanged`) and a host loop that reads `match` or `nomatch` from the
file named by `TEST_RUNNER_LENS_LIVE_FACEID` and sends `notifyutil -p com.apple.BiometricKit_Sim.pearl.<result>`.

## Mock server

```sh
scripts/mock-server.sh 8787
```

Then, in a Debug build, set the server to `http://127.0.0.1:8787` on the sign-in screen and sign in as
`demo@example.com` with `lens-demo-pass` (`twofa@example.com` asks for the code `123456`). Debug builds accept
http for localhost only; Release builds accept https only.

## Security

- The session token from `client: "ios"` is stored only in the keychain, `AfterFirstUnlockThisDeviceOnly`, in an
  access group shared with the widget. Nothing else about the account is stored except the server address,
  org and dataset names.
- TLS is the system's: no custom trust evaluation, no pinning overrides. Redirects are not followed, so a token
  is never resent to another origin.
- Optional app lock with Face ID, Touch ID or the device passcode.

## Brand

Colours, Commit Mono (SIL OFL 1.1, from github.com/eigilnikolajsen/commit-mono, licence in `Shared/Fonts`) and
the mascot live in `Shared/Brand`. `Shared/Brand/Loupe.swift` draws Loupe from the path data in
`web/src/brand/shapes.ts`, which `brand/build.py` writes. When the brand changes, copy the new path strings into
`LoupeShapes` and run the tests in `LensTests/LoupeTests.swift`. The app icon is `brand/ios/icon-*.png`, copied into
`Lens/Resources/Assets.xcassets/AppIcon.appiconset`.
