import SwiftUI

struct LogsView: View {
    @Environment(AppModel.self) private var model
    @State private var showEditor = false

    private var logs: LogsModel { model.logs }

    var body: some View {
        @Bindable var logs = model.logs
        NavigationStack(path: $logs.path) {
            content
                .navigationTitle("Logs")
                .navigationBarTitleDisplayMode(.inline)
                .searchable(text: $logs.searchText, placement: .toolbar, prompt: Text("Search text or LQL"))
                .onSubmit(of: .search) { logs.submitSearch() }
                .onChange(of: logs.searchText) { _, new in
                    if new.isEmpty, !logs.query.search.isEmpty { logs.submitSearch() }
                }
                .toolbar { toolbar }
                .safeAreaInset(edge: .top, spacing: 0) {
                    if model.dataset != nil {
                        VStack(spacing: 0) {
                            FilterBar(logs: logs)
                            if !logs.warnings.isEmpty, logs.error == nil, !logs.live.isOn {
                                QueryWarnings(warnings: logs.warnings)
                            }
                        }
                    }
                }
                .safeAreaInset(edge: .bottom, spacing: 0) {
                    if logs.live.isOn { LiveBar(logs: logs) }
                }
                .navigationDestination(for: LogEvent.self) { event in
                    EventDetailView(event: event, dataset: logs.dataset)
                }
                .sheet(isPresented: $showEditor) {
                    QueryEditor(initial: logs.lql) { logs.runLQL($0) }
                }
        }
        .onAppear {
            if let ds = model.dataset, logs.dataset != ds { logs.setDataset(ds) }
        }
        .onDisappear { logs.stopLive() }
    }

    @ViewBuilder private var content: some View {
        if model.dataset == nil {
            NoDatasets()
        } else if let error = logs.error, !logs.loading, !logs.live.isOn {
            QueryErrorView(error: error, lql: logs.lql, retry: logs.reload)
        } else if let table = logs.table {
            ResultTableView(result: table, lql: logs.lql)
        } else if logs.events.isEmpty {
            if logs.loading {
                MessageView(mood: .searching, title: "Searching")
            } else if logs.live.isOn {
                MessageView(mood: .searching, title: "Waiting for events", message: "New events show up here as they arrive.")
            } else {
                MessageView(mood: .asleep, title: "No events", message: logs.hasFilters ? "Nothing matches in \(logs.range.title.lowercased()). Try a wider range or fewer filters." : "Nothing arrived in \(logs.range.title.lowercased()).") {
                    if logs.hasFilters {
                        Button("Clear filters") { logs.clearFilters() }
                            .buttonStyle(.glass)
                    }
                }
            }
        } else {
            EventList(logs: logs)
        }
    }

    @ToolbarContentBuilder private var toolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) {
            DatasetMenu()
        }
        ToolbarItemGroup(placement: .topBarTrailing) {
            Button {
                if logs.live.isOn { logs.stopLive() } else { logs.startLive() }
            } label: {
                Label(logs.live.isOn ? "Stop live tail" : "Live tail", systemImage: logs.live.isOn ? "stop.fill" : "dot.radiowaves.left.and.right")
            }
            .disabled(model.dataset == nil)
            .accessibilityIdentifier("live-button")
            Menu {
                Button("Edit LQL", systemImage: "chevron.left.forwardslash.chevron.right") { showEditor = true }
                Button("Copy LQL", systemImage: "doc.on.doc") { Clipboard.copy(logs.lql) }
                if logs.hasFilters {
                    Button("Clear filters", systemImage: "xmark.circle") { logs.clearFilters() }
                }
            } label: {
                Label("More", systemImage: "ellipsis")
            }
            .disabled(model.dataset == nil)
        }
    }
}

/// The event rows. A plain List keeps scrolling smooth with thousands of rows.
struct EventList: View {
    let logs: LogsModel

    var body: some View {
        List {
            ForEach(logs.events) { event in
                NavigationLink(value: event) {
                    LogRow(event: event)
                }
                .listRowInsets(EdgeInsets(top: 8, leading: 12, bottom: 8, trailing: 12))
                .listRowBackground(Theme.paper)
                .onAppear {
                    if event.id == logs.events.last?.id { logs.loadOlder() }
                }
            }
            footer
                .listRowBackground(Theme.paper)
                .listRowSeparator(.hidden)
        }
        .listStyle(.plain)
        .scrollContentBackground(.hidden)
        .background(Theme.paper)
        .refreshable { await logs.refresh() }
        .accessibilityIdentifier("event-list")
    }

    @ViewBuilder private var footer: some View {
        HStack {
            if logs.loadingOlder {
                ProgressView()
            } else {
                Text(summary)
                    .mono(.caption)
                    .foregroundStyle(Theme.tertiary)
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 12)
    }

    private var summary: String {
        var s = "\(Format.count(Int64(logs.events.count))) events"
        if let stats = logs.stats, !logs.live.isOn {
            s += " · \(Format.number(stats.elapsedMS.rounded())) ms · \(Format.bytes(stats.bytesScanned)) scanned"
        }
        if !logs.truncated, !logs.live.isOn { s += " · end of range" }
        return s
    }
}

struct LogRow: View {
    let event: LogEvent

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            Rectangle()
                .fill(event.level?.isProblem == true || event.level == .warn ? Theme.color(for: event.level) : Theme.line)
                .frame(width: 3)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 8) {
                    Text(Format.logTime(event.time))
                        .foregroundStyle(Theme.secondary)
                    LevelBadge(level: event.level)
                    if let service = event.service {
                        Text(service)
                            .foregroundStyle(Theme.secondary)
                            .lineLimit(1)
                    }
                }
                .mono(.caption)
                Text(event.summary)
                    .mono(.footnote)
                    .foregroundStyle(Theme.ink)
                    .lineLimit(3)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(accessibilityText)
    }

    private var accessibilityText: String {
        [event.level?.rawValue, event.service, event.time.formatted(date: .omitted, time: .standard), event.summary]
            .compactMap { $0 }.joined(separator: ", ")
    }
}

/// Quick filters, floating over the list in a glass container.
struct FilterBar: View {
    let logs: LogsModel

    var body: some View {
        ScrollView(.horizontal) {
            GlassEffectContainer(spacing: 8) {
                HStack(spacing: 8) {
                    rangeMenu
                    chip("Errors", on: logs.query.levels.isSuperset(of: [.error, .fatal])) { logs.toggle([.error, .fatal]) }
                        .accessibilityIdentifier("errors-chip")
                    chip("Warnings", on: logs.query.levels.contains(.warn)) { logs.toggle([.warn]) }
                    levelMenu
                    if !logs.services.isEmpty { serviceMenu }
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 8)
            }
        }
        .scrollIndicators(.hidden)
    }

    private func chip(_ title: String, on: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title)
                .mono(.caption, weight: .bold)
                .padding(.horizontal, 4)
        }
        .buttonStyle(.glass(on ? .regular.tint(Theme.ink.opacity(0.85)) : .regular))
        .foregroundStyle(on ? Theme.paper : Theme.ink)
        .accessibilityAddTraits(on ? .isSelected : [])
    }

    private var rangeMenu: some View {
        Menu {
            ForEach(TimeRange.Preset.allCases) { p in
                Button {
                    logs.setRange(.last(p))
                } label: {
                    if logs.range == .last(p) { Label(p.title, systemImage: "checkmark") } else { Text(p.title) }
                }
            }
        } label: {
            Label(logs.range.shortLabel, systemImage: "clock")
                .mono(.caption, weight: .bold)
        }
        .buttonStyle(.glass)
        .accessibilityLabel("Time range, \(logs.range.title)")
    }

    private var levelMenu: some View {
        Menu {
            ForEach(LogLevel.allCases.reversed(), id: \.self) { level in
                Toggle(level.label, isOn: Binding(get: { logs.query.levels.contains(level) }, set: { _ in logs.toggle([level]) }))
            }
        } label: {
            Text(levelTitle).mono(.caption, weight: .bold)
        }
        .buttonStyle(.glass)
        .accessibilityLabel("Levels, \(levelTitle)")
    }

    private var levelTitle: String {
        let n = logs.query.levels.count
        return n == 0 ? "Level" : "Level · \(n)"
    }

    private var serviceMenu: some View {
        Menu {
            ForEach(logs.services, id: \.self) { s in
                Toggle(s, isOn: Binding(get: { logs.query.services.contains(s) }, set: { _ in logs.toggleService(s) }))
            }
        } label: {
            Text(logs.query.services.isEmpty ? "Service" : logs.query.services.sorted().joined(separator: ","))
                .mono(.caption, weight: .bold)
                .lineLimit(1)
        }
        .buttonStyle(.glass)
    }
}

/// Floating live-tail controls.
struct LiveBar: View {
    let logs: LogsModel
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        HStack(spacing: 12) {
            Circle()
                .fill(dotColor)
                .frame(width: 8, height: 8)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 1) {
                Text(title)
                    .mono(.caption, weight: .bold)
                Text(detail)
                    .mono(.caption2)
                    .foregroundStyle(Theme.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: 8)
            Button(logs.live.isPaused ? "Resume" : "Pause", systemImage: logs.live.isPaused ? "play.fill" : "pause.fill") {
                logs.togglePause()
            }
            .labelStyle(.titleAndIcon)
            .mono(.caption, weight: .bold)
            .buttonStyle(.glass)
            .accessibilityIdentifier("pause-button")
        }
        .padding(.leading, 18)
        .padding(.trailing, 8)
        .padding(.vertical, 8)
        .glassEffect(.regular, in: .capsule)
        .padding(.horizontal, 16)
        .padding(.bottom, 8)
        .accessibilityElement(children: .contain)
    }

    private var dotColor: Color {
        switch logs.live.status {
        case .streaming: logs.live.isPaused ? Theme.warn : Theme.ok
        case .connecting: Theme.secondary
        case .reconnecting: Theme.error
        }
    }

    private var title: String {
        switch logs.live.status {
        case .connecting: "Connecting"
        case .streaming: logs.live.isPaused ? "Paused · \(Format.count(Int64(logs.live.pending))) new" : "Live"
        case .reconnecting: "Reconnecting"
        }
    }

    private var detail: String {
        if case .reconnecting(let why) = logs.live.status { return why }
        if logs.live.ignoresSearch { return "Live rows skip the LQL pipeline" }
        return String(format: "%.1f events/s", logs.live.perSecond)
    }
}

struct QueryErrorView: View {
    let error: LensError
    let lql: String
    let retry: () -> Void

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                Loupe(mood: .alert, size: 56)
                Text(AttributedString(inline: error.errorDescription ?? "The query failed."))
                    .mono(.headline, weight: .bold)
                if let hint = error.hint {
                    Text(AttributedString(inline: hint)).font(.subheadline).foregroundStyle(Theme.secondary)
                }
                if let position = error.position {
                    PositionedQuery(lql: lql, position: position)
                }
                Button("Try again", action: retry)
                    .buttonStyle(.glass)
            }
            .textSelection(.enabled)
            .padding(24)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .background(Theme.paper)
    }
}

/// Likely mistakes the server found in a query that still ran.
struct QueryWarnings: View {
    let warnings: [String]

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            ForEach(warnings, id: \.self) { warning in
                Label {
                    Text(AttributedString(inline: warning))
                } icon: {
                    Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Theme.warn)
                }
                .font(.footnote)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 16)
        .padding(.bottom, 8)
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Warning: " + warnings.map { String(AttributedString(inline: $0).characters) }.joined(separator: " "))
        .accessibilityIdentifier("query-warnings")
    }
}

/// The query with a caret under the byte offset the server reported.
struct PositionedQuery: View {
    let lql: String
    let position: Int

    var body: some View {
        let utf8 = Array(lql.utf8)
        let p = min(max(0, position), utf8.count)
        let before = String(decoding: utf8[..<p], as: UTF8.self)
        let after = String(decoding: utf8[p...], as: UTF8.self)
        Text(marked(before: before, after: after))
            .mono(.footnote)
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.surface, in: .rect(cornerRadius: 10))
            .accessibilityLabel("Query, error at character \(before.count + 1)")
    }

    private func marked(before: String, after: String) -> AttributedString {
        var at = AttributedString(after.isEmpty ? " " : String(after.prefix(1)))
        at.foregroundColor = Theme.error
        at.underlineStyle = .single
        at.backgroundColor = Theme.error.opacity(0.15)
        return AttributedString(before) + at + AttributedString(String(after.dropFirst()))
    }
}
