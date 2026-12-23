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
        if enabled { isLocked = true }
    }

    func unlock() async {
        guard isLocked, !authenticating else { return }
        authenticating = true
        defer { authenticating = false }
        if await authenticate(reason: "Unlock Lens") {
            isLocked = false
            failure = nil
        } else {
            failure = "Lens is still locked."
        }
    }

    /// Turning the lock on asks once, so nobody locks themselves out by accident.
    func setEnabled(_ on: Bool) async {
        if on {
            guard await authenticate(reason: "Turn on the app lock") else { return }
        }
        enabled = on
        SharedSettings.appLock = on
    }

    private func authenticate(reason: String) async -> Bool {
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
        .task { await lock.unlock() }
    }
}
