import SwiftUI

struct SignInView: View {
    @Environment(AppModel.self) private var model
    @Binding var path: [AuthStep]
    @State private var email = ""
    @State private var password = ""
    @State private var busy = false
    @State private var error: LensError?
    @State private var showServer = false
    @FocusState private var focus: FocusField?

    enum FocusField { case email, password }

    var body: some View {
        AuthScaffold(mood: busy ? .searching : .idle, title: "Sign in to Lens", subtitle: "Logs for you and your agents.") {
            if let notice = model.signedOutNotice {
                Text(notice)
                    .font(.subheadline)
                    .padding(12)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.surface, in: .rect(cornerRadius: 12))
            }
            LabeledField(label: "Email") {
                TextField("you@example.com", text: $email)
                    .textContentType(.username)
                    .keyboardType(.emailAddress)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .focused($focus, equals: .email)
                    .submitLabel(.next)
                    .onSubmit { focus = .password }
                    .accessibilityIdentifier("email-field")
            }
            LabeledField(label: "Password") {
                SecureField("Password", text: $password)
                    .textContentType(.password)
                    .focused($focus, equals: .password)
                    .submitLabel(.go)
                    .onSubmit(signIn)
                    .accessibilityIdentifier("password-field")
            }
            if let error { InlineError(error: error) }
            PrimaryButton(title: "Sign in", busy: busy, disabled: email.isEmpty || password.isEmpty, action: signIn)
                .accessibilityIdentifier("sign-in-button")
            HStack {
                Button("Forgot password") { path.append(.forgot(email: email)) }
                Spacer()
                Button("Create account") { path.append(.signUp) }
                    .accessibilityIdentifier("create-account-button")
            }
            .font(.subheadline.weight(.medium))
            Divider()
            Button {
                showServer = true
            } label: {
                HStack {
                    VStack(alignment: .leading, spacing: 2) {
                        Text("Server")
                            .font(.footnote)
                            .foregroundStyle(Theme.secondary)
                        Text(model.serverURL.host() ?? model.serverURL.absoluteString)
                            .mono(.subheadline)
                            .lineLimit(1)
                    }
                    Spacer()
                    Text("Change")
                        .font(.subheadline.weight(.medium))
                }
            }
            .accessibilityLabel("Server \(model.serverURL.absoluteString)")
            .accessibilityHint("Change the server for self-hosted Lens")
            .accessibilityIdentifier("server-button")
        }
        .toolbar(.hidden, for: .navigationBar)
        .sheet(isPresented: $showServer) { ServerSheet() }
    }

    private func signIn() {
        guard !email.isEmpty, !password.isEmpty, !busy else { return }
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do {
                let result = try await model.client.login(email: email.trimmingCharacters(in: .whitespaces), password: password)
                switch result.status {
                case "2fa_required":
                    guard let challenge = result.challenge else { throw LensError.badResponse("The server asked for a code but sent no challenge.") }
                    password = ""
                    path.append(.twoFactor(challenge: challenge))
                default:
                    try await model.complete(result)
                }
            } catch {
                let e = error.lens
                if e.code == "email_unverified" {
                    try? await model.client.resendVerification(email: email)
                    path.append(.verify(email: email))
                } else {
                    self.error = e
                }
            }
        }
    }
}

struct SignUpView: View {
    @Environment(AppModel.self) private var model
    @Binding var path: [AuthStep]
    @State private var name = ""
    @State private var email = ""
    @State private var password = ""
    @State private var busy = false
    @State private var error: LensError?

    var body: some View {
        AuthScaffold(mood: .happy, title: "Create account", subtitle: "One account for the web app, the CLI and this app.") {
            LabeledField(label: "Name") {
                TextField("Your name", text: $name)
                    .textContentType(.name)
            }
            LabeledField(label: "Email") {
                TextField("you@example.com", text: $email)
                    .textContentType(.username)
                    .keyboardType(.emailAddress)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
            }
            LabeledField(label: "Password") {
                SecureField("New password", text: $password)
                    .textContentType(.newPassword)
            }
            if let error { InlineError(error: error) }
            PrimaryButton(title: "Create account", busy: busy,
                          disabled: name.isEmpty || email.isEmpty || password.isEmpty, action: signUp)
            Text("We send a code to confirm your address.")
                .font(.footnote)
                .foregroundStyle(Theme.secondary)
        }
        .navigationBarTitleDisplayMode(.inline)
    }

    private func signUp() {
        busy = true
        error = nil
        let address = email.trimmingCharacters(in: .whitespaces)
        Task {
            defer { busy = false }
            do {
                try await model.client.signUp(email: address, password: password, name: name.trimmingCharacters(in: .whitespaces))
                path.append(.verify(email: address))
            } catch {
                self.error = error.lens
            }
        }
    }
}

struct VerifyEmailView: View {
    @Environment(AppModel.self) private var model
    let email: String
    @State private var code = ""
    @State private var busy = false
    @State private var error: LensError?
    @State private var resent = false

    var body: some View {
        AuthScaffold(mood: .searching, title: "Check your email", subtitle: "Enter the 6-digit code we sent to \(email). It works for 15 minutes.") {
            LabeledField(label: "Code") {
                CodeField(code: $code)
            }
            if let error { InlineError(error: error) }
            PrimaryButton(title: "Verify", busy: busy, disabled: code.count != 6, action: verify)
            Button(resent ? "Sent. Check your inbox." : "Send a new code") {
                Task {
                    do {
                        try await model.client.resendVerification(email: email)
                        resent = true
                    } catch {
                        self.error = error.lens
                    }
                }
            }
            .disabled(resent)
            .font(.subheadline.weight(.medium))
        }
        .navigationBarTitleDisplayMode(.inline)
        .onChange(of: code) { _, new in
            if new.count == 6 { verify() }
        }
    }

    private func verify() {
        guard !busy, code.count == 6 else { return }
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do {
                try await model.complete(try await model.client.verifyEmail(email: email, code: code))
            } catch {
                self.error = error.lens
            }
        }
    }
}

struct TwoFactorView: View {
    @Environment(AppModel.self) private var model
    let challenge: String
    @State private var code = ""
    @State private var useRecovery = false
    @State private var busy = false
    @State private var error: LensError?

    var body: some View {
        AuthScaffold(mood: .alert, title: "Two-factor code",
                     subtitle: useRecovery ? "Enter one of your recovery codes. Each works once." : "Enter the code from your authenticator app.") {
            LabeledField(label: useRecovery ? "Recovery code" : "Code") {
                CodeField(code: $code, allowsRecoveryCode: useRecovery)
            }
            if let error { InlineError(error: error) }
            PrimaryButton(title: "Continue", busy: busy, disabled: useRecovery ? code.count < 6 : code.count != 6, action: submit)
                .accessibilityIdentifier("two-factor-continue")
            Button(useRecovery ? "Use authenticator code" : "Use a recovery code") {
                useRecovery.toggle()
                code = ""
            }
            .font(.subheadline.weight(.medium))
        }
        .navigationBarTitleDisplayMode(.inline)
        .onChange(of: code) { _, new in
            if !useRecovery, new.count == 6 { submit() }
        }
    }

    private func submit() {
        guard !busy else { return }
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do {
                try await model.complete(try await model.client.loginTwoFactor(challenge: challenge, code: code.trimmingCharacters(in: .whitespaces)))
            } catch {
                self.error = error.lens
            }
        }
    }
}

struct ForgotPasswordView: View {
    @Environment(AppModel.self) private var model
    @State var email: String
    @State private var busy = false
    @State private var sent = false
    @State private var error: LensError?

    var body: some View {
        AuthScaffold(mood: sent ? .happy : .searching, title: "Reset password",
                     subtitle: sent ? "If an account uses \(email), it gets a link to set a new password. Open it on any device, then sign in here."
                         : "We send a link to set a new password. Two-factor stays on.") {
            if !sent {
                LabeledField(label: "Email") {
                    TextField("you@example.com", text: $email)
                        .textContentType(.username)
                        .keyboardType(.emailAddress)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                }
                if let error { InlineError(error: error) }
                PrimaryButton(title: "Send link", busy: busy, disabled: !email.contains("@")) {
                    busy = true
                    Task {
                        defer { busy = false }
                        do {
                            try await model.client.forgotPassword(email: email.trimmingCharacters(in: .whitespaces))
                            sent = true
                        } catch {
                            self.error = error.lens
                        }
                    }
                }
            }
        }
        .navigationBarTitleDisplayMode(.inline)
    }
}
