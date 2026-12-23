import SwiftUI

struct TokensView: View {
    @Environment(AppModel.self) private var model
    @State private var state: Loadable<[APIToken]> = .idle
    @State private var creating = false
    @State private var revealed: CreatedToken?
    @State private var revoking: APIToken?
    @State private var error: LensError?

    var body: some View {
        List {
            switch state {
            case .idle, .loading:
                ProgressView().frame(maxWidth: .infinity)
            case .failed(let e):
                InlineError(error: e)
            case .loaded(let tokens) where tokens.isEmpty:
                Text("No tokens yet. Create one for an SDK, the CLI or an agent.")
                    .foregroundStyle(Theme.secondary)
            case .loaded(let tokens):
                Section {
                    ForEach(tokens) { t in
                        TokenRow(token: t)
                            .swipeActions {
                                Button("Revoke", role: .destructive) { revoking = t }
                            }
                            .contextMenu {
                                Button("Revoke", systemImage: "trash", role: .destructive) { revoking = t }
                            }
                    }
                } footer: {
                    Text("Swipe a token to revoke it. Anything using it stops working at once.")
                }
            }
            if let error { InlineError(error: error) }
        }
        .navigationTitle("API tokens")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("New token", systemImage: "plus") { creating = true }
                    .accessibilityIdentifier("new-token")
            }
        }
        .sheet(isPresented: $creating) {
            NewTokenForm { created in
                revealed = created
                Task { await load() }
            }
        }
        .sheet(item: $revealed) { TokenReveal(token: $0) }
        .confirmationDialog("Revoke \(revoking?.name ?? "token")?", isPresented: Binding(get: { revoking != nil }, set: { if !$0 { revoking = nil } }),
                            titleVisibility: .visible, presenting: revoking) { t in
            Button("Revoke", role: .destructive) { Task { await revoke(t) } }
        } message: { _ in
            Text("Anything using it stops working at once.")
        }
        .task { await load() }
        .refreshable { await load() }
    }

    private func load() async {
        do {
            state = .loaded(try await model.client.tokens())
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }

    private func revoke(_ t: APIToken) async {
        do {
            try await model.client.revokeToken(id: t.id)
            await load()
        } catch {
            self.error = error.lens
        }
    }
}

extension CreatedToken: Identifiable {}

struct TokenRow: View {
    let token: APIToken

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Text(token.name).mono(.subheadline, weight: .bold)
                Spacer()
                Text(token.prefix + "…").mono(.caption).foregroundStyle(Theme.secondary)
            }
            Text(token.scopes.joined(separator: ", ") + (token.datasets.isEmpty ? " · all datasets" : " · " + token.datasets.joined(separator: ", ")))
                .mono(.caption)
                .foregroundStyle(Theme.secondary)
            Text(detail)
                .mono(.caption2)
                .foregroundStyle(Theme.tertiary)
        }
        .padding(.vertical, 2)
        .accessibilityElement(children: .combine)
    }

    private var detail: String {
        var parts = ["created \(token.createdAt.formatted(date: .abbreviated, time: .omitted))"]
        parts.append(token.lastUsedAt.map { "used \(Format.ago($0))" } ?? "never used")
        if let e = token.expiresAt { parts.append(e < .now ? "expired" : "expires \(e.formatted(date: .abbreviated, time: .omitted))") }
        return parts.joined(separator: " · ")
    }
}

struct NewTokenForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let created: (CreatedToken) -> Void

    @State private var name = ""
    @State private var scopes: Set<TokenScope> = [.ingest]
    @State private var allDatasets = true
    @State private var datasets: Set<String> = []
    @State private var expiry = 0
    @State private var busy = false
    @State private var error: LensError?

    private let expiries = [0, 7, 30, 90, 365]

    var body: some View {
        NavigationStack {
            Form {
                Section("Name") {
                    TextField("Production backend", text: $name)
                        .accessibilityLabel("Name")
                }
                Section("Scopes") {
                    ForEach(TokenScope.allCases, id: \.self) { s in
                        Toggle(isOn: Binding(get: { scopes.contains(s) }, set: { on in if on { scopes.insert(s) } else { scopes.remove(s) } })) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(s.rawValue).mono(.body, weight: .bold)
                                Text(s.summary).font(.caption).foregroundStyle(Theme.secondary)
                            }
                        }
                    }
                }
                Section("Datasets") {
                    Toggle("All datasets", isOn: $allDatasets)
                    if !allDatasets {
                        ForEach(model.datasets) { ds in
                            Toggle(ds.name, isOn: Binding(get: { datasets.contains(ds.name) }, set: { on in if on { datasets.insert(ds.name) } else { datasets.remove(ds.name) } }))
                                .mono(.body)
                        }
                    }
                }
                Section {
                    Picker("Expires", selection: $expiry) {
                        ForEach(expiries, id: \.self) { d in
                            Text(d == 0 ? "Never" : d == 365 ? "In a year" : "In \(d) days").tag(d)
                        }
                    }
                    .pickerStyle(.menu)
                }
                if let error { Section { InlineError(error: error) } }
            }
            .navigationTitle("New token")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel", systemImage: "xmark") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    if busy {
                        ProgressView()
                    } else {
                        Button("Create", systemImage: "checkmark", action: create)
                            .buttonStyle(.glassProminent)
                            .disabled(name.trimmingCharacters(in: .whitespaces).isEmpty || scopes.isEmpty || (!allDatasets && datasets.isEmpty))
                    }
                }
            }
        }
    }

    private func create() {
        busy = true
        error = nil
        let input = TokenInput(name: name.trimmingCharacters(in: .whitespaces),
                               scopes: TokenScope.allCases.filter(scopes.contains).map(\.rawValue),
                               datasets: allDatasets ? nil : datasets.sorted(),
                               expiresInDays: expiry == 0 ? nil : expiry)
        Task {
            defer { busy = false }
            do {
                let t = try await model.client.createToken(input)
                dismiss()
                created(t)
            } catch {
                self.error = error.lens
            }
        }
    }
}

/// The only time the full token is visible.
struct TokenReveal: View {
    let token: CreatedToken
    @Environment(\.dismiss) private var dismiss
    @State private var copied = false

    var body: some View {
        NavigationStack {
            VStack(alignment: .leading, spacing: 20) {
                Loupe(mood: .alert, size: 56)
                Text("Copy your token now")
                    .mono(.title3, weight: .bold)
                Text("It is shown once. Lens stores only a hash, so it cannot show it again.")
                    .font(.subheadline)
                    .foregroundStyle(Theme.secondary)
                Text(token.token)
                    .mono(.callout, weight: .bold)
                    .textSelection(.enabled)
                    .padding(14)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.surface, in: .rect(cornerRadius: 12))
                    .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Theme.line, lineWidth: 1))
                    .accessibilityIdentifier("token-value")
                Button {
                    Clipboard.copy(token.token)
                    copied = true
                } label: {
                    Label(copied ? "Copied" : "Copy token", systemImage: copied ? "checkmark" : "doc.on.doc")
                        .mono(.body, weight: .bold)
                        .foregroundStyle(Theme.paper)
                        .frame(maxWidth: .infinity, minHeight: 30)
                }
                .buttonStyle(.glassProminent)
                .controlSize(.large)
                Spacer()
            }
            .padding(24)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Done") { dismiss() }
                }
            }
        }
        .interactiveDismissDisabled(!copied)
    }
}
