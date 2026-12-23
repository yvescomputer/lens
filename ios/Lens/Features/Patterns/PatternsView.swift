import SwiftUI

/// Messages clustered into templates, most common first.
struct PatternsView: View {
    @Environment(AppModel.self) private var model
    @State private var state: Loadable<PatternResult> = .idle
    @State private var range: TimeRange.Preset = .h24
    @State private var errorsOnly = false

    var body: some View {
        NavigationStack {
            Group {
                if model.dataset == nil {
                    NoDatasets()
                } else {
                    switch state {
                    case .idle, .loading:
                        MessageView(mood: .searching, title: "Finding patterns")
                    case .failed(let e):
                        ErrorMessage(error: e) { Task { await load() } }
                    case .loaded(let r) where r.patterns.isEmpty:
                        MessageView(mood: .asleep, title: "No patterns", message: "No events in \(range.title.lowercased())\(errorsOnly ? " with level error or fatal" : "").")
                    case .loaded(let r):
                        list(r)
                    }
                }
            }
            .background(Theme.paper)
            .navigationTitle("Patterns")
            .toolbar {
                ToolbarItem(placement: .topBarLeading) { DatasetMenu() }
                ToolbarItemGroup(placement: .topBarTrailing) {
                    Toggle(isOn: $errorsOnly) {
                        Label("Errors only", systemImage: "exclamationmark.triangle")
                    }
                    .toggleStyle(.button)
                    Picker("Range", selection: $range) {
                        ForEach([TimeRange.Preset.h1, .h24, .d7, .d30]) { Text($0.rawValue).tag($0) }
                    }
                    .pickerStyle(.menu)
                    .accessibilityLabel("Time range")
                }
            }
        }
        .task(id: "\(model.dataset ?? "")|\(range.rawValue)|\(errorsOnly)|\(model.orgID ?? "")") { await load() }
    }

    private func list(_ r: PatternResult) -> some View {
        List {
            Section {
                ForEach(r.patterns) { p in
                    Button {
                        model.openLogs(search: Self.filter(for: p), levels: errorsOnly ? [.error, .fatal] : [], range: .last(range))
                    } label: {
                        PatternRow(pattern: p, compact: false)
                    }
                    .buttonStyle(.plain)
                    .listRowBackground(Theme.paper)
                    .accessibilityHint("Shows the matching events")
                }
                Text("\(Format.count(r.matched)) events\(r.sampled ? ", clustered from a sample" : "")")
                    .mono(.caption)
                    .foregroundStyle(Theme.tertiary)
                    .listRowBackground(Theme.paper)
                    .listRowSeparator(.hidden)
            }
        }
        .listStyle(.plain)
        .scrollContentBackground(.hidden)
        .refreshable { await load() }
    }

    private func load() async {
        guard let dataset = model.dataset else { return }
        if state.value == nil { state = .loading }
        let r = TimeRange.last(range)
        do {
            let filter = errorsOnly ? "level in (\"error\", \"fatal\")" : nil
            state = .loaded(try await model.client.patterns(PatternsInput(dataset: dataset, filter: filter, start: r.start, end: r.end, limit: 50)))
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }

    /// An LQL filter matching a template: literal parts escaped, `<*>` as a wildcard.
    nonisolated static func filter(for p: Pattern) -> String {
        let parts = p.template.components(separatedBy: "<*>").map(LQL.regexEscaped)
        return "message matches regex " + LQL.quote("^" + parts.joined(separator: ".*") + "$")
    }
}

struct PatternRow: View {
    let pattern: Pattern
    var compact: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(Format.count(pattern.count))
                    .mono(.subheadline, weight: .bold)
                Text(Format.percent(pattern.share))
                    .mono(.caption)
                    .foregroundStyle(Theme.secondary)
                if let level = pattern.worstLevel, level >= .warn {
                    LevelBadge(level: level)
                }
                Spacer()
                if !compact {
                    Sparkline(values: pattern.histogram, problem: pattern.worstLevel?.isProblem == true)
                        .frame(width: 72, height: 20)
                }
            }
            Text(highlighted)
                .mono(.footnote)
                .lineLimit(compact ? 2 : 4)
                .frame(maxWidth: .infinity, alignment: .leading)
            if !compact, !pattern.services.isEmpty {
                Text(pattern.services.joined(separator: ", "))
                    .mono(.caption2)
                    .foregroundStyle(Theme.secondary)
                    .lineLimit(1)
            }
        }
        .padding(.vertical, 4)
        .contentShape(.rect)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(pattern.count) events, \(Format.percent(pattern.share)). \(pattern.template.replacingOccurrences(of: "<*>", with: "something"))")
    }

    /// Variable parts shown dimmed so the fixed text stands out.
    private var highlighted: AttributedString {
        var out = AttributedString()
        let parts = pattern.template.components(separatedBy: "<*>")
        for (i, part) in parts.enumerated() {
            out += AttributedString(part)
            if i < parts.count - 1 {
                var star = AttributedString("<*>")
                star.foregroundColor = Theme.tertiary
                out += star
            }
        }
        return out
    }
}

struct Sparkline: View {
    let values: [Int64]
    var problem = false

    var body: some View {
        GeometryReader { geo in
            let maxV = max(1, values.max() ?? 1)
            let w = geo.size.width / CGFloat(max(1, values.count))
            HStack(alignment: .bottom, spacing: 0) {
                ForEach(Array(values.enumerated()), id: \.offset) { _, v in
                    Rectangle()
                        .fill(v == 0 ? Theme.line : problem ? Theme.error : Theme.ink)
                        .frame(width: max(1, w - 1), height: max(1, geo.size.height * CGFloat(v) / CGFloat(maxV)))
                        .frame(width: w, alignment: .bottom)
                }
            }
            .frame(height: geo.size.height, alignment: .bottom)
        }
        .accessibilityHidden(true)
    }
}
