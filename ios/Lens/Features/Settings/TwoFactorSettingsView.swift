import CoreImage.CIFilterBuiltins
import SwiftUI

/// Turn two-factor on (password, scan, confirm, save recovery codes), off, or get new codes.
struct TwoFactorSettingsView: View {
    @Environment(AppModel.self) private var model

    enum Step {
        case start
        case scan(TwoFactorSetup)
        case codes([String])
    }

    @State private var step: Step = .start
    @State private var password = ""
    @State private var code = ""
    @State private var busy = false
    @State private var error: LensError?

    private var isOn: Bool { model.me?.user.twoFactor == true }

    var body: some View {
        Form {
            switch step {
            case .start:
                if isOn { onSection } else { offSection }
            case .scan(let setup):
                scanSection(setup)
            case .codes(let codes):
                codesSection(codes)
            }
            if let error { Section { InlineError(error: error) } }
        }
        .navigationTitle("Two-factor")
        .navigationBarTitleDisplayMode(.inline)
    }

    // MARK: Off: set up

    @ViewBuilder private var offSection: some View {
        Section {
            Text("Two-factor is off. With it on, signing in also needs a code from an authenticator app.")
                .font(.subheadline)
        }
        Section("Confirm with your password") {
            SecureField("Password", text: $password)
                .textContentType(.password)
            Button("Set up two-factor") {
                run {
                    step = .scan(try await model.client.twoFactorSetup(password: password))
                    password = ""
                }
            }
            .disabled(password.isEmpty || busy)
        }
    }

    @ViewBuilder private func scanSection(_ setup: TwoFactorSetup) -> some View {
        Section {
            VStack(spacing: 14) {
                if let qr = QRCode.image(setup.otpauthURI) {
                    Image(uiImage: qr)
                        .interpolation(.none)
                        .resizable()
                        .frame(width: 200, height: 200)
                        .padding(12)
                        .background(Color.white, in: .rect(cornerRadius: 12))
                        .accessibilityLabel("QR code for your authenticator app")
                }
                if let url = URL(string: setup.otpauthURI) {
                    Link("Open in authenticator app", destination: url)
                        .font(.subheadline.weight(.medium))
                }
            }
            .frame(maxWidth: .infinity)
        } footer: {
            Text("Scan the code with another device, or open it in an app on this one.")
        }
        Section("Or enter this key") {
            Text(setup.secret)
                .mono(.callout, weight: .bold)
                .textSelection(.enabled)
            Button("Copy key", systemImage: "doc.on.doc") { Clipboard.copy(setup.secret) }
        }
        Section("Enter the 6-digit code it shows") {
            CodeField(code: $code)
            Button("Turn on") {
                run {
                    let codes = try await model.client.twoFactorEnable(code: code)
                    code = ""
                    step = .codes(codes.recoveryCodes)
                    try? await model.loadAccount()
                }
            }
            .disabled(code.count != 6 || busy)
        }
    }

    @ViewBuilder private func codesSection(_ codes: [String]) -> some View {
        Section {
            Text("Save these recovery codes somewhere safe. Each works once if you lose your authenticator. They are not shown again.")
                .font(.subheadline)
        }
        Section("Recovery codes") {
            ForEach(codes, id: \.self) { Text($0).mono(.body).textSelection(.enabled) }
            Button("Copy all", systemImage: "doc.on.doc") { Clipboard.copy(codes.joined(separator: "\n")) }
        }
        Section {
            Button("Done") { step = .start }
        }
    }

    // MARK: On: disable or new codes

    @ViewBuilder private var onSection: some View {
        Section {
            Text("Two-factor is on.").font(.subheadline)
        }
        Section {
            SecureField("Password", text: $password)
                .textContentType(.password)
            CodeField(code: $code)
        } header: {
            Text("Confirm with password and code")
        }
        Section {
            Button("New recovery codes") {
                run {
                    let codes = try await model.client.newRecoveryCodes(password: password, code: code)
                    clear()
                    step = .codes(codes.recoveryCodes)
                }
            }
            .disabled(!ready)
            Button("Turn off two-factor", role: .destructive) {
                run {
                    try await model.client.twoFactorDisable(password: password, code: code)
                    clear()
                    try? await model.loadAccount()
                }
            }
            .disabled(!ready)
        } footer: {
            Text("New codes replace the old ones.")
        }
    }

    private var ready: Bool { !password.isEmpty && code.count == 6 && !busy }

    private func clear() {
        password = ""
        code = ""
    }

    private func run(_ work: @escaping @MainActor () async throws -> Void) {
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do {
                try await work()
            } catch {
                self.error = error.lens
            }
        }
    }
}

enum QRCode {
    static func image(_ text: String) -> UIImage? {
        let filter = CIFilter.qrCodeGenerator()
        filter.message = Data(text.utf8)
        filter.correctionLevel = "M"
        guard let output = filter.outputImage?.transformed(by: CGAffineTransform(scaleX: 8, y: 8)),
              let cg = CIContext().createCGImage(output, from: output.extent) else { return nil }
        return UIImage(cgImage: cg)
    }
}
