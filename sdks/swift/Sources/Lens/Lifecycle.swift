import Foundation

/// Saves and sends events when the app leaves the screen or ends. The notifications are named by their raw values, so
/// that this works in apps and extensions alike and needs neither UIKit nor AppKit.
final class Lifecycle: @unchecked Sendable {
    static let background = Notification.Name("UIApplicationDidEnterBackgroundNotification")
    static let foreground = Notification.Name("UIApplicationWillEnterForegroundNotification")
    static let terminate = [
        Notification.Name("UIApplicationWillTerminateNotification"), Notification.Name("NSApplicationWillTerminateNotification"),
    ]

    private var observers: [any NSObjectProtocol] = []

    func observe(_ pipeline: Pipeline) {
        on(Self.background) { [weak pipeline] in
            guard let pipeline else { return }
            pipeline.persist()
            sendInBackground(pipeline)
        }
        on(Self.foreground) { [weak pipeline] in
            guard let pipeline else { return }
            Task { _ = await pipeline.flush(timeout: .seconds(30)) }
        }
        for name in Self.terminate {
            on(name) { [weak pipeline] in pipeline?.persist() }
        }
    }

    private func on(_ name: Notification.Name, _ action: @escaping @Sendable () -> Void) {
        observers.append(NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { _ in action() })
    }

    deinit {
        for observer in observers { NotificationCenter.default.removeObserver(observer) }
    }
}

/// iOS suspends the app soon after it leaves the screen, unless it asks for time.
private func sendInBackground(_ pipeline: Pipeline) {
    #if os(iOS)
        let done = DispatchSemaphore(value: 0)
        ProcessInfo.processInfo.performExpiringActivity(withReason: "Sending logs") { expired in
            if expired {
                done.signal()  // the first call, below, must return now
                return
            }
            Task.detached {
                _ = await pipeline.flush(timeout: .seconds(15))
                done.signal()
            }
            done.wait()
        }
    #else
        pipeline.wake()
    #endif
}
