import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @State private var confirmSignOut = false

    var body: some View {
        NavigationStack {
            List {
                Section {
                    NavigationLink {
                        ProfileView()
                    } label: {
                        HStack(spacing: 14) {
                            Loupe(mood: .happy, size: 40)
                            VStack(alignment: .leading, spacing: 2) {
                                Text(model.me?.user.name ?? "Account")
                                    .mono(.headline, weight: .bold)
                                Text(model.me?.user.email ?? "")
                                    .font(.subheadline)
                                    .foregroundStyle(Theme.secondary)
                            }
                        }
                        .padding(.vertical, 4)
                    }
                    if let me = model.me, me.orgs.count > 1 {
                        Picker("Organization", selection: Binding(get: { model.orgID ?? "" }, set: { model.switchOrg($0) })) {
                            ForEach(me.orgs) { Text($0.name).tag($0.id) }
                        }
                    } else if let org = model.org {
                        LabeledContent("Organization", value: org.name)
                    }
                }

                Section("Security") {
                    NavigationLink {
                        TwoFactorSettingsView()
                    } label: {
                        LabeledContent("Two-factor", value: model.me?.user.twoFactor == true ? "On" : "Off")
                    }
                    .accessibilityIdentifier("two-factor-link")
                    NavigationLink("Sessions") { SessionsView() }
                    if AppLock.isAvailable {
                        Toggle("Lock with \(AppLock.methodName)", isOn: Binding(
                            get: { model.lock.enabled },
                            set: { on in Task { await model.lock.setEnabled(on) } }))
                    }
                }

                Section {
                    NavigationLink("API tokens") { TokensView() }
                    NavigationLink("Usage") { UsageView() }
                } header: {
                    Text("Organization")
                } footer: {
                    Text("Tokens let SDKs, the CLI and agents send and read events.")
                }

                Section("Server") {
                    LabeledContent("Address") {
                        Text(model.serverURL.absoluteString).mono(.footnote).lineLimit(1)
                    }
                }

                Section("About") {
                    LabeledContent("Version", value: Bundle.main.shortVersion)
                    Link("Source code", destination: URL(string: "https://github.com/yvescomputer/lens")!)
                    NavigationLink("Licences") { LicencesView() }
                }

                Section {
                    Button("Sign out") { confirmSignOut = true }
                        .accessibilityIdentifier("sign-out")
                    NavigationLink {
                        DeleteAccountView()
                    } label: {
                        Text("Delete account").foregroundStyle(Theme.error)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle("Settings")
            .confirmationDialog("Sign out of Lens?", isPresented: $confirmSignOut, titleVisibility: .visible) {
                Button("Sign out", role: .destructive) { Task { await model.signOut() } }
            } message: {
                Text("The session on this device ends. Your data stays on the server.")
            }
            .task { try? await model.loadAccount() }
        }
    }
}

struct ProfileView: View {
    @Environment(AppModel.self) private var model
    @State private var name = ""
    @State private var busy = false
    @State private var error: LensError?
    @State private var saved = false

    var body: some View {
        Form {
            Section("Name") {
                TextField("Your name", text: $name)
                    .textContentType(.name)
                    .onSubmit(save)
            }
            Section("Email") {
                Text(model.me?.user.email ?? "").foregroundStyle(Theme.secondary)
            }
            if let created = model.me?.user.createdAt {
                Section {
                    LabeledContent("Member since", value: created.formatted(date: .long, time: .omitted))
                }
            }
            if let error { Section { InlineError(error: error) } }
        }
        .navigationTitle("Profile")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .confirmationAction) {
                Button(saved ? "Saved" : "Save", action: save)
                    .disabled(busy || name.trimmingCharacters(in: .whitespaces).isEmpty || name == model.me?.user.name)
            }
        }
        .onAppear { name = model.me?.user.name ?? "" }
    }

    private func save() {
        busy = true
        Task {
            defer { busy = false }
            do {
                model.updateMe(try await model.client.updateName(name.trimmingCharacters(in: .whitespaces)))
                saved = true
                error = nil
            } catch {
                self.error = error.lens
            }
        }
    }
}

struct SessionsView: View {
    @Environment(AppModel.self) private var model
    @State private var state: Loadable<[SessionInfo]> = .idle
    @State private var error: LensError?

    var body: some View {
        List {
            switch state {
            case .idle, .loading:
                ProgressView().frame(maxWidth: .infinity)
            case .failed(let e):
                InlineError(error: e)
            case .loaded(let sessions):
                Section {
                    ForEach(sessions) { s in
                        VStack(alignment: .leading, spacing: 4) {
                            HStack {
                                Text(clientName(s.client)).mono(.subheadline, weight: .bold)
                                if s.current {
                                    Text("This device")
                                        .mono(.caption2, weight: .bold)
                                        .foregroundStyle(Theme.ok)
                                }
                            }
                            if let ua = s.userAgent, !ua.isEmpty {
                                Text(ua).font(.caption).foregroundStyle(Theme.secondary).lineLimit(1)
                            }
                            Text([s.ip, "last active \(Format.ago(s.lastSeenAt ?? s.createdAt))"].compactMap { $0 }.joined(separator: " · "))
                                .mono(.caption2)
                                .foregroundStyle(Theme.tertiary)
                        }
                        .accessibilityElement(children: .combine)
                        .swipeActions {
                            if !s.current {
                                Button("End", role: .destructive) { Task { await revoke(s) } }
                            }
                        }
                    }
                } footer: {
                    Text("Swipe a session to end it.")
                }
            }
            if let error { InlineError(error: error) }
        }
        .navigationTitle("Sessions")
        .navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
    }

    private func clientName(_ c: String) -> String {
        switch c {
        case "ios": "iPhone or iPad"
        case "cli": "CLI"
        case "web": "Web"
        default: c
        }
    }

    private func load() async {
        do {
            state = .loaded(try await model.client.sessions())
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }

    private func revoke(_ s: SessionInfo) async {
        do {
            try await model.client.revokeSession(id: s.id)
            await load()
        } catch {
            self.error = error.lens
        }
    }
}

struct UsageView: View {
    @Environment(AppModel.self) private var model
    @State private var state: Loadable<Usage> = .idle

    var body: some View {
        List {
            switch state {
            case .idle, .loading:
                ProgressView().frame(maxWidth: .infinity)
            case .failed(let e):
                InlineError(error: e)
            case .loaded(let u):
                Section(Format.month(u.period)) {
                    Meter(label: "Ingested", value: u.ingestedBytes, limit: u.limits.ingestBytesMonth)
                    LabeledContent("Events") { Text(Format.count(u.ingestedEvents)).mono(.body) }
                    LabeledContent("Stored") { Text(Format.bytes(u.storedBytes)).mono(.body) }
                }
                Section("Limits") {
                    LabeledContent("Retention") {
                        Text(u.limits.retentionDays.map { "\($0) days" } ?? "No limit").mono(.body)
                    }
                    LabeledContent("Datasets") {
                        Text(u.limits.datasets.map { "\(model.datasets.count) of \($0)" } ?? "No limit").mono(.body)
                    }
                }
            }
        }
        .navigationTitle("Usage")
        .navigationBarTitleDisplayMode(.inline)
        .task { await load() }
        .refreshable { await load() }
    }

    private func load() async {
        do {
            state = .loaded(try await model.client.usage())
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }
}

struct Meter: View {
    let label: String
    let value: Int64
    let limit: Int64?

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(label)
                Spacer()
                Text(limit.map { "\(Format.bytes(value)) of \(Format.bytes($0))" } ?? Format.bytes(value))
                    .mono(.body)
            }
            if let limit, limit > 0 {
                let share = min(1, Double(value) / Double(limit))
                ProgressView(value: share)
                    .tint(share >= 0.9 ? Theme.error : share >= 0.75 ? Theme.warn : Theme.ink)
                    .accessibilityLabel("\(Format.percent(share)) used")
            }
        }
    }
}

struct LicencesView: View {
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                Text("Commit Mono")
                    .mono(.headline, weight: .bold)
                Text("By Eigil Nikolajsen. Licensed under the SIL Open Font License 1.1.")
                    .font(.subheadline)
                Text(Self.ofl)
                    .mono(.caption)
                    .foregroundStyle(Theme.secondary)
                    .textSelection(.enabled)
            }
            .padding(20)
        }
        .navigationTitle("Licences")
        .navigationBarTitleDisplayMode(.inline)
    }

    private static let ofl: String = {
        guard let url = Bundle.main.url(forResource: "CommitMono-OFL", withExtension: "txt"),
              let text = try? String(contentsOf: url, encoding: .utf8) else { return "" }
        return text
    }()
}

struct DeleteAccountView: View {
    @Environment(AppModel.self) private var model
    @State private var password = ""
    @State private var code = ""
    @State private var busy = false
    @State private var error: LensError?
    @State private var confirm = false

    var body: some View {
        Form {
            Section {
                Text("This deletes your account and every org you own alone, with all their datasets, monitors and tokens. It cannot be undone.")
                    .font(.subheadline)
            }
            Section {
                SecureField("Password", text: $password)
                    .textContentType(.password)
                if model.me?.user.twoFactor == true {
                    CodeField(code: $code)
                }
            }
            if let error { Section { InlineError(error: error) } }
            Section {
                Button("Delete account", role: .destructive) { confirm = true }
                    .disabled(busy || password.isEmpty || (model.me?.user.twoFactor == true && code.count != 6))
            }
        }
        .navigationTitle("Delete account")
        .navigationBarTitleDisplayMode(.inline)
        .confirmationDialog("Delete your account?", isPresented: $confirm, titleVisibility: .visible) {
            Button("Delete account", role: .destructive) {
                busy = true
                Task {
                    defer { busy = false }
                    do {
                        try await model.client.deleteAccount(password: password, code: code)
                        model.endSession(notice: "Your account was deleted.")
                    } catch {
                        self.error = error.lens
                    }
                }
            }
        }
    }
}
