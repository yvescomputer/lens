import SwiftUI

extension MonitorInput: Identifiable {
    var id: String { name + query }
}

/// Create or edit a monitor.
struct MonitorForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let id: String?
    @State var input: MonitorInput
    let saved: (Monitor) -> Void

    @State private var thresholdText = ""
    @State private var emailsText = ""
    @State private var webhookText = ""
    @State private var busy = false
    @State private var error: LensError?

    static let windows = ["1m", "5m", "15m", "30m", "1h", "6h", "24h"]
    static let intervals = ["1m", "5m", "15m", "30m", "1h"]

    static func blank(dataset: String?) -> MonitorInput {
        MonitorInput(name: "", query: LQL.source(dataset ?? "default") + " | where level == \"error\" | count",
                     window: "5m", interval: "1m", op: .greater, threshold: 0, notify: MonitorNotify(), enabled: true)
    }

    static func input(from m: Monitor) -> MonitorInput {
        MonitorInput(name: m.name, query: m.query, window: m.window, interval: m.interval, op: m.op,
                     threshold: m.threshold, notify: m.notify, enabled: m.enabled)
    }

    private var threshold: Double? { Double(thresholdText.replacingOccurrences(of: ",", with: ".")) }

    private var emails: [String] {
        emailsText.split(whereSeparator: { $0 == "," || $0 == " " || $0 == "\n" }).map(String.init)
    }

    private var problem: String? {
        if input.name.trimmingCharacters(in: .whitespaces).isEmpty { return "Give the monitor a name." }
        if input.query.trimmingCharacters(in: .whitespaces).isEmpty { return "Write the query to check." }
        if threshold == nil { return "The threshold must be a number." }
        if let bad = emails.first(where: { !$0.contains("@") }) { return "\(bad) is not an email address." }
        let hook = webhookText.trimmingCharacters(in: .whitespaces)
        if !hook.isEmpty, !hook.lowercased().hasPrefix("https://") { return "The webhook must use https." }
        return nil
    }

    var body: some View {
        NavigationStack {
            Form {
                Section("Name") {
                    TextField("Checkout errors", text: $input.name)
                        .accessibilityLabel("Name")
                }
                Section {
                    TextEditor(text: $input.query)
                        .mono(.callout)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .frame(minHeight: 90)
                        .accessibilityLabel("Query")
                } header: {
                    Text("Query")
                } footer: {
                    Text("The value is the first number in the last row, or the row count when the query does not aggregate.")
                }
                Section("Condition") {
                    Picker("Fires when value is", selection: $input.op) {
                        ForEach(ComparisonOp.allCases, id: \.self) { Text($0.rawValue).mono(.body).tag($0) }
                    }
                    LabeledContent("Threshold") {
                        TextField("0", text: $thresholdText)
                            .keyboardType(.numbersAndPunctuation)
                            .multilineTextAlignment(.trailing)
                            .mono(.body)
                            .accessibilityLabel("Threshold")
                    }
                    Picker("Window", selection: $input.window) {
                        ForEach(options(Self.windows, current: input.window), id: \.self) { Text($0).tag($0) }
                    }
                    Picker("Check every", selection: $input.interval) {
                        ForEach(options(Self.intervals, current: input.interval), id: \.self) { Text($0).tag($0) }
                    }
                }
                Section {
                    TextField("Emails, separated by commas", text: $emailsText, axis: .vertical)
                        .keyboardType(.emailAddress)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .accessibilityLabel("Emails")
                    TextField("https://example.com/hook", text: $webhookText)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .accessibilityLabel("Webhook")
                } header: {
                    Text("Notify")
                } footer: {
                    Text("Emails must belong to verified members of this org. Webhook calls are signed with X-Lens-Signature.")
                }
                Section {
                    Toggle("Enabled", isOn: $input.enabled)
                }
                if let problem, !input.name.isEmpty {
                    Section { Text(problem).foregroundStyle(Theme.secondary) }
                }
                if let error {
                    Section { InlineError(error: error) }
                }
            }
            .navigationTitle(id == nil ? "New monitor" : "Edit monitor")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel", systemImage: "xmark") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    if busy {
                        ProgressView()
                    } else {
                        Button("Save", systemImage: "checkmark", action: save)
                            .buttonStyle(.glassProminent)
                            .disabled(problem != nil)
                    }
                }
            }
            .onAppear {
                thresholdText = Format.number(input.threshold).replacingOccurrences(of: ",", with: "")
                emailsText = input.notify.emails.joined(separator: ", ")
                webhookText = input.notify.webhook ?? ""
            }
        }
        .interactiveDismissDisabled(busy)
    }

    /// Keeps a value set elsewhere (web, CLI) selectable even if it is not a preset.
    private func options(_ presets: [String], current: String) -> [String] {
        presets.contains(current) ? presets : [current] + presets
    }

    private func save() {
        guard let threshold else { return }
        var body = input
        body.name = body.name.trimmingCharacters(in: .whitespaces)
        body.threshold = threshold
        let hook = webhookText.trimmingCharacters(in: .whitespaces)
        body.notify = MonitorNotify(emails: emails, webhook: hook.isEmpty ? nil : hook)
        busy = true
        error = nil
        Task {
            defer { busy = false }
            do {
                let m = if let id {
                    try await model.client.updateMonitor(id: id, body)
                } else {
                    try await model.client.createMonitor(body)
                }
                saved(m)
                dismiss()
            } catch {
                self.error = error.lens
            }
        }
    }
}
