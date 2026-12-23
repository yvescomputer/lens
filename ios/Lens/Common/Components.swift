import SwiftUI

/// Loading state of one screen's data.
enum Loadable<Value> {
    case idle
    case loading
    case loaded(Value)
    case failed(LensError)

    var value: Value? {
        if case .loaded(let v) = self { return v }
        return nil
    }

    var error: LensError? {
        if case .failed(let e) = self { return e }
        return nil
    }

    var isLoading: Bool {
        if case .loading = self { return true }
        return false
    }
}

/// Centered message with Loupe, for empty and failed states.
struct MessageView<Actions: View>: View {
    var mood: Loupe.Mood
    var title: String
    var message: String?
    @ViewBuilder var actions: Actions

    var body: some View {
        VStack(spacing: 14) {
            Loupe(mood: mood, size: 72)
            Text(title)
                .mono(.headline, weight: .bold)
                .multilineTextAlignment(.center)
            if let message {
                Text(message)
                    .font(.subheadline)
                    .foregroundStyle(Theme.secondary)
                    .multilineTextAlignment(.center)
                    .textSelection(.enabled)
            }
            actions
                .padding(.top, 4)
        }
        .padding(32)
        .frame(maxWidth: 420)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .accessibilityElement(children: .contain)
    }
}

extension MessageView where Actions == EmptyView {
    init(mood: Loupe.Mood, title: String, message: String? = nil) {
        self.init(mood: mood, title: title, message: message) { EmptyView() }
    }
}

struct ErrorMessage: View {
    let error: LensError
    var retry: (() -> Void)?

    var body: some View {
        MessageView(mood: .alert, title: error.errorDescription ?? "Something went wrong.", message: error.hint) {
            if let retry {
                Button("Try again", action: retry)
                    .buttonStyle(.glass)
            }
        }
    }
}

/// Inline error under a form or a query box.
struct InlineError: View {
    let error: LensError

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .foregroundStyle(Theme.error)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text(AttributedString(inline: error.errorDescription ?? "Something went wrong."))
                    .font(.subheadline)
                if let hint = error.hint {
                    Text(AttributedString(inline: hint))
                        .font(.footnote)
                        .foregroundStyle(Theme.secondary)
                }
            }
            .textSelection(.enabled)
        }
        .accessibilityElement(children: .combine)
    }
}

struct LevelBadge: View {
    let level: LogLevel?

    var body: some View {
        Text(level?.label ?? "-----")
            .mono(.caption2, weight: .bold)
            .foregroundStyle(Theme.color(for: level))
            .frame(minWidth: 38, alignment: .leading)
            .accessibilityLabel(level.map { "Level \($0.rawValue)" } ?? "No level")
    }
}

struct StateBadge: View {
    let state: MonitorState
    var enabled = true

    var body: some View {
        HStack(spacing: 6) {
            Circle()
                .fill(enabled ? Theme.color(for: state) : Theme.tertiary)
                .frame(width: 8, height: 8)
            Text(enabled ? state.label : "Off")
                .mono(.caption, weight: .bold)
                .foregroundStyle(enabled && state != .pending ? Theme.color(for: state) : Theme.secondary)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(enabled ? "State \(state.label)" : "Turned off")
    }
}

/// Flat surface for grouped content. Content stays flat; glass is only for controls.
struct Card<Content: View>: View {
    var title: String?
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let title {
                Text(title.uppercased())
                    .mono(.caption, weight: .bold)
                    .foregroundStyle(Theme.secondary)
                    .accessibilityAddTraits(.isHeader)
            }
            content
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.surface, in: .rect(cornerRadius: 16))
        .overlay(RoundedRectangle(cornerRadius: 16).strokeBorder(Theme.line, lineWidth: 1))
    }
}

/// The dataset switcher used in the toolbars of the data screens.
struct DatasetMenu: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Menu {
            Picker("Dataset", selection: Binding(get: { model.dataset ?? "" }, set: { model.dataset = $0 })) {
                ForEach(model.datasets) { ds in
                    Text(ds.name).tag(ds.name)
                }
            }
            Button("Reload datasets", systemImage: "arrow.clockwise") {
                Task { await model.refreshDatasets() }
            }
        } label: {
            HStack(spacing: 4) {
                Text(model.dataset ?? "No dataset")
                    .mono(.subheadline, weight: .bold)
                    .lineLimit(1)
                Image(systemName: "chevron.down")
                    .font(.caption2.weight(.bold))
                    .accessibilityHidden(true)
            }
            .padding(.horizontal, 6)
        }
        .accessibilityLabel("Dataset \(model.dataset ?? "none")")
        .accessibilityHint("Choose which dataset to show")
        .accessibilityIdentifier("dataset-menu")
    }
}

/// Shown on data screens when the org has no datasets yet.
struct NoDatasets: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if let error = model.datasetsError {
            ErrorMessage(error: error) { Task { await model.refreshDatasets() } }
        } else {
            MessageView(mood: .asleep, title: "No datasets yet",
                        message: "Send your first events with an SDK, the CLI or a POST to /v1/ingest/<dataset>. The dataset is created on first use.") {
                Button("Check again") { Task { await model.refreshDatasets() } }
                    .buttonStyle(.glass)
            }
        }
    }
}

@MainActor
enum Clipboard {
    /// Copies text and announces it for VoiceOver.
    static func copy(_ text: String) {
        UIPasteboard.general.string = text
        UIAccessibility.post(notification: .announcement, argument: "Copied")
    }
}

extension AttributedString {
    /// Server messages mark names as `code`; this shows them in a monospaced font instead of with backticks.
    init(inline text: String) {
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        self = (try? AttributedString(markdown: text, options: options)) ?? AttributedString(text)
    }
}
