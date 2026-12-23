import SwiftUI

enum AuthStep: Hashable {
    case signUp
    case verify(email: String)
    case twoFactor(challenge: String)
    case forgot(email: String)
}

struct AuthFlow: View {
    @State private var path: [AuthStep] = []

    var body: some View {
        NavigationStack(path: $path) {
            SignInView(path: $path)
                .navigationDestination(for: AuthStep.self) { step in
                    switch step {
                    case .signUp: SignUpView(path: $path)
                    case .verify(let email): VerifyEmailView(email: email)
                    case .twoFactor(let challenge): TwoFactorView(challenge: challenge)
                    case .forgot(let email): ForgotPasswordView(email: email)
                    }
                }
        }
    }
}

/// Shared look for the auth screens: brand on top, a narrow column of fields.
struct AuthScaffold<Content: View>: View {
    var mood: Loupe.Mood = .idle
    var title: String
    var subtitle: String?
    @ViewBuilder var content: Content

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 24) {
                VStack(alignment: .leading, spacing: 12) {
                    Loupe(mood: mood, size: 64)
                    Text(title)
                        .mono(.title, weight: .bold)
                        .accessibilityAddTraits(.isHeader)
                    if let subtitle {
                        Text(subtitle)
                            .font(.callout)
                            .foregroundStyle(Theme.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                content
            }
            .padding(24)
            .frame(maxWidth: 440)
            .frame(maxWidth: .infinity)
        }
        .scrollDismissesKeyboard(.interactively)
        .background(Theme.paper)
    }
}

/// Plain bordered field with a mono label, used by every auth form.
struct LabeledField<Field: View>: View {
    let label: String
    @ViewBuilder var field: Field

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label.uppercased())
                .mono(.caption, weight: .bold)
                .foregroundStyle(Theme.secondary)
                .accessibilityHidden(true)
            field
                .padding(.horizontal, 14)
                .frame(minHeight: 48)
                .background(Theme.surface, in: .rect(cornerRadius: 12))
                .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Theme.line, lineWidth: 1))
                .accessibilityLabel(label)
        }
    }
}

struct PrimaryButton: View {
    let title: String
    var busy = false
    var disabled = false
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            ZStack {
                Text(title).opacity(busy ? 0 : 1)
                if busy { ProgressView() }
            }
            .mono(.body, weight: .bold)
            .foregroundStyle(Theme.paper)
            .frame(maxWidth: .infinity, minHeight: 30)
        }
        .buttonStyle(.glassProminent)
        .controlSize(.large)
        .disabled(busy || disabled)
        .accessibilityValue(busy ? "Working" : "")
    }
}

/// Six-digit code field with one-time-code autofill.
struct CodeField: View {
    @Binding var code: String
    var allowsRecoveryCode = false

    var body: some View {
        TextField(allowsRecoveryCode ? "123456 or recovery code" : "123456", text: $code)
            .textContentType(.oneTimeCode)
            .keyboardType(allowsRecoveryCode ? .asciiCapable : .numberPad)
            .textInputAutocapitalization(.never)
            .autocorrectionDisabled()
            .mono(.title3, weight: .bold)
            .onChange(of: code) { _, new in
                if !allowsRecoveryCode {
                    let digits = String(new.filter(\.isNumber).prefix(6))
                    if digits != new { code = digits }
                }
            }
            .accessibilityIdentifier("code-field")
    }
}
