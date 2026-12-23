import LocalAuthentication
import SwiftUI

/// Optional Face ID (or passcode) lock. The session stays in the keychain either way;
/// the lock only covers the screen until the owner unlocks it.
@MainActor @Observable
final class AppLock {
    var enabled = false
    var isLocked = false
    private(set) var failure: String?
    private var authenticating = false
    /// Set when the app locks; the first automatic prompt uses it up. After a cancel only the button asks
    /// again, because closing the system prompt makes the app active once more.
    private var promptPending = false
    /// The system prompt; tests replace it.
    var authenticate: @MainActor (_ reason: String) async -> Bool = AppLock.systemAuthenticate

    /// "Face ID", "Touch ID", "Optic ID" or "Passcode".
    static var methodName: String {
        let context = LAContext()
        _ = context.canEvaluatePolicy(.deviceOwnerAuthentication, error: nil)
        switch context.biometryType {
        case .faceID: return "Face ID"
        case .touchID: return "Touch ID"
        case .opticID: return "Optic ID"
        default: return "Passcode"
        }
    }

    static var isAvailable: Bool {
        LAContext().canEvaluatePolicy(.deviceOwnerAuthentication, error: nil)
    }

    func lockIfNeeded() {
        guard enabled else { return }
        isLocked = true
        promptPending = true
    }

    /// Prompts once after the app locked, when it comes back or the lock screen appears.
    func unlockAutomatically() async {
        guard promptPending else { return }
        promptPending = false
        await unlock()
    }

    func unlock() async {
        guard isLocked, !authenticating else { return }
        authenticating = true
        defer { authenticating = false }
        if await authenticate("Unlock Lens") {
            isLocked = false
            failure = nil
        } else {
            failure = "Lens is still locked."
        }
    }

    /// Turning the lock on asks once, so nobody locks themselves out by accident.
    func setEnabled(_ on: Bool) async {
        if on {
            guard await authenticate("Turn on the app lock") else { return }
        }
        enabled = on
        SharedSettings.appLock = on
    }

    private static func systemAuthenticate(reason: String) async -> Bool {
        let context = LAContext()
        context.localizedCancelTitle = "Cancel"
        do {
            return try await context.evaluatePolicy(.deviceOwnerAuthentication, localizedReason: reason)
        } catch {
            return false
        }
    }
}

struct LockScreen: View {
    let lock: AppLock

    var body: some View {
        VStack(spacing: 20) {
            Loupe(mood: .asleep, size: 88)
            Text("Lens is locked")
                .mono(.title3, weight: .bold)
            if let failure = lock.failure {
                Text(failure)
                    .font(.subheadline)
                    .foregroundStyle(Theme.secondary)
            }
            Button {
                Task { await lock.unlock() }
            } label: {
                Text("Unlock with \(AppLock.methodName)").foregroundStyle(Theme.paper)
            }
            .buttonStyle(.glassProminent)
            .controlSize(.large)
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.paper)
        .task { await lock.unlockAutomatically() }
    }
}
