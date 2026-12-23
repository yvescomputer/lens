import SwiftUI

/// Server address for self-hosted Lens. Only offered while signed out, so a session token
/// is never sent to a different server than the one that issued it.
struct ServerSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var text = ""
    @State private var problem: String?
    @State private var checking = false

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("https://lens.example.com", text: $text)
                        .keyboardType(.URL)
                        .textContentType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .mono(.body)
                        .onSubmit(save)
                        .accessibilityLabel("Server address")
                        .accessibilityIdentifier("server-field")
                } footer: {
                    if let problem {
                        Text(problem).foregroundStyle(Theme.error)
                    } else {
                        Text(ServerAddress.allowsLocalHTTP
                             ? "Use https. This development build also accepts http://localhost and http://127.0.0.1."
                             : "Use the https address of your Lens server.")
                    }
                }
                if text != SharedSettings.defaultServer.absoluteString {
                    Section {
                        Button("Use \(SharedSettings.defaultServer.host() ?? "default")") {
                            text = SharedSettings.defaultServer.absoluteString
                        }
                    }
                }
            }
            .navigationTitle("Server")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel", systemImage: "xmark") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    if checking {
                        ProgressView()
                    } else {
                        Button("Save", systemImage: "checkmark", action: save)
                            .buttonStyle(.glassProminent)
                            .accessibilityIdentifier("server-save")
                    }
                }
            }
            .onAppear { text = model.serverURL.absoluteString }
        }
        .presentationDetents([.medium, .large])
    }

    private func save() {
        do {
            let url = try ServerAddress.parse(text, allowLocalHTTP: ServerAddress.allowsLocalHTTP)
            checking = true
            problem = nil
            Task {
                defer { checking = false }
                if await reachable(url) {
                    model.setServer(url)
                    dismiss()
                } else {
                    problem = "No Lens server answered at \(url.absoluteString)."
                }
            }
        } catch {
            problem = error.localizedDescription
        }
    }

    /// `GET /healthz` answers 200 on a working server.
    private func reachable(_ url: URL) async -> Bool {
        let client = LensClient(baseURL: url)
        guard let request = try? client.makeRequest("GET", "/healthz") else { return false }
        guard let (_, response) = try? await URLSession.shared.data(for: request) else { return false }
        return (response as? HTTPURLResponse)?.statusCode == 200
    }
}
