import Charts
import SwiftUI

struct MonitorsView: View {
    @Environment(AppModel.self) private var model
    @State private var state: Loadable<[Monitor]> = .idle
    @State private var editing: MonitorInput?

    var body: some View {
        NavigationStack {
            Group {
                switch state {
                case .idle, .loading:
                    MessageView(mood: .searching, title: "Loading monitors")
                case .failed(let e):
                    ErrorMessage(error: e) { Task { await load() } }
                case .loaded(let monitors) where monitors.isEmpty:
                    // Scrollable so pull to refresh finds monitors made elsewhere.
                    ScrollView {
                        MessageView(mood: .asleep, title: "No monitors",
                                    message: "A monitor runs an LQL query on a schedule and emails you when the result crosses a threshold.") {
                            Button { editing = MonitorForm.blank(dataset: model.dataset) } label: {
                                Text("New monitor").foregroundStyle(Theme.paper)
                            }
                            .buttonStyle(.glassProminent)
                        }
                        .containerRelativeFrame(.vertical)
                    }
                    .refreshable { await load() }
                case .loaded(let monitors):
                    list(monitors)
                }
            }
            .background(Theme.paper)
            .navigationTitle("Monitors")
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("New monitor", systemImage: "plus") { editing = MonitorForm.blank(dataset: model.dataset) }
                        .accessibilityIdentifier("new-monitor")
                }
            }
            .navigationDestination(for: Monitor.self) { m in
                MonitorDetailView(monitor: m, onChange: { Task { await load() } })
            }
            .sheet(item: $editing) { input in
                MonitorForm(id: nil, input: input) { _ in Task { await load() } }
            }
        }
        .task(id: model.orgID) { await load() }
    }

    private func list(_ monitors: [Monitor]) -> some View {
        let order: [MonitorState] = [.firing, .error, .pending, .ok]
        let sorted = monitors.sorted {
            let a = $0.enabled ? (order.firstIndex(of: $0.state) ?? 4) : 5
            let b = $1.enabled ? (order.firstIndex(of: $1.state) ?? 4) : 5
            return a == b ? $0.name.localizedStandardCompare($1.name) == .orderedAscending : a < b
        }
        return List(sorted) { m in
            NavigationLink(value: m) { MonitorRow(monitor: m) }
                .listRowBackground(Theme.paper)
                .swipeActions(edge: .trailing) {
                    Button(m.enabled ? "Turn off" : "Turn on") { Task { await setEnabled(m, !m.enabled) } }
                        .tint(Theme.secondary)
                }
        }
        .listStyle(.plain)
        .refreshable { await load() }
    }

    private func load() async {
        if state.value == nil { state = .loading }
        do {
            state = .loaded(try await model.client.monitors())
        } catch {
            model.handle(error)
            if state.value == nil { state = .failed(error.lens) }
        }
    }

    private func setEnabled(_ m: Monitor, _ on: Bool) async {
        _ = try? await model.client.setMonitor(id: m.id, enabled: on)
        await load()
    }
}

struct MonitorRow: View {
    let monitor: Monitor

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text(monitor.name)
                    .mono(.subheadline, weight: .bold)
                    .lineLimit(1)
                Spacer()
                StateBadge(state: monitor.state, enabled: monitor.enabled)
            }
            Text(monitor.query)
                .mono(.caption)
                .foregroundStyle(Theme.secondary)
                .lineLimit(1)
            HStack(spacing: 6) {
                if let value = monitor.lastValue {
                    Text("value \(Format.number(value)) \(monitor.op.rawValue) \(Format.number(monitor.threshold))")
                } else {
                    Text("fires when \(monitor.op.rawValue) \(Format.number(monitor.threshold))")
                }
                if let t = monitor.lastCheckedAt { Text("· \(Format.ago(t))") }
            }
            .mono(.caption2)
            .foregroundStyle(Theme.tertiary)
        }
        .padding(.vertical, 4)
        .accessibilityElement(children: .combine)
    }
}

struct MonitorDetailView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State var monitor: Monitor
    var onChange: (() -> Void)?
    @State private var history: Loadable<[MonitorCheck]> = .idle
    @State private var test: MonitorTestResult?
    @State private var testing = false
    @State private var error: LensError?
    @State private var editing = false
    @State private var confirmDelete = false

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: 10) {
                    StateBadge(state: monitor.state, enabled: monitor.enabled)
                    Text(monitor.lastValue.map(Format.number) ?? "No value yet")
                        .mono(.largeTitle, weight: .bold)
                        .foregroundStyle(monitor.enabled && monitor.state == .firing ? Theme.error : Theme.ink)
                    Text("Fires when the value is \(monitor.conditionText).")
                        .font(.subheadline)
                        .foregroundStyle(Theme.secondary)
                    if let since = monitor.stateSince {
                        Text("\(monitor.state.label) since \(since.formatted(date: .abbreviated, time: .shortened))")
                            .font(.footnote)
                            .foregroundStyle(Theme.secondary)
                    }
                    if let lastError = monitor.lastError {
                        Text(lastError).font(.footnote).foregroundStyle(Theme.error)
                    }
                }
                .padding(.vertical, 4)
                Toggle("Enabled", isOn: Binding(get: { monitor.enabled }, set: { on in Task { await setEnabled(on) } }))
                    .accessibilityIdentifier("monitor-enabled")
            }

            Section("History") {
                switch history {
                case .idle, .loading:
                    ProgressView().frame(maxWidth: .infinity)
                case .failed(let e):
                    InlineError(error: e)
                case .loaded(let checks) where checks.isEmpty:
                    Text("Not checked yet.").foregroundStyle(Theme.secondary)
                case .loaded(let checks):
                    HistoryChart(checks: checks, threshold: monitor.threshold)
                        .frame(height: 160)
                        .padding(.vertical, 8)
                    ForEach(checks.sorted { $0.time > $1.time }.prefix(30)) { c in
                        HStack {
                            StateBadge(state: c.state)
                            Spacer()
                            Text(c.value.map(Format.number) ?? (c.error ?? "none"))
                                .mono(.caption)
                                .lineLimit(1)
                            Text(c.time.formatted(.dateTime.hour(.twoDigits(amPM: .omitted)).minute(.twoDigits)))
                                .mono(.caption)
                                .foregroundStyle(Theme.secondary)
                            if c.notified {
                                Image(systemName: "envelope")
                                    .font(.caption)
                                    .accessibilityLabel("Notified")
                            }
                        }
                        .accessibilityElement(children: .combine)
                    }
                }
            }

            Section("Query") {
                Text(monitor.query)
                    .mono(.footnote)
                    .textSelection(.enabled)
                Button("Run query in Logs", systemImage: "text.alignleft") {
                    model.openLogs(search: monitor.query, range: .last(.h1))
                }
                Button(action: runTest) {
                    HStack {
                        Label("Test now", systemImage: "play")
                        Spacer()
                        if testing { ProgressView() }
                    }
                }
                .disabled(testing)
                if let test {
                    Text(testText(test))
                        .mono(.footnote)
                        .foregroundStyle(test.state == "ok" ? Theme.ok : Theme.error)
                }
            }

            Section("Notify") {
                if monitor.notify.emails.isEmpty, monitor.notify.webhook == nil {
                    Text("Nobody. Add an email or a webhook.").foregroundStyle(Theme.secondary)
                }
                ForEach(monitor.notify.emails, id: \.self) { Label($0, systemImage: "envelope").font(.subheadline) }
                if let hook = monitor.notify.webhook { Label(hook, systemImage: "link").font(.subheadline).lineLimit(1) }
            }

            if let error {
                Section { InlineError(error: error) }
            }

            Section {
                Button("Delete monitor", role: .destructive) { confirmDelete = true }
            }
        }
        .listStyle(.insetGrouped)
        .scrollContentBackground(.hidden)
        .background(Theme.paper)
        .navigationTitle(monitor.name)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button("Edit") { editing = true }
            }
        }
        .sheet(isPresented: $editing) {
            MonitorForm(id: monitor.id, input: MonitorForm.input(from: monitor)) { saved in
                monitor = saved
                onChange?()
                Task { await loadHistory() }
            }
        }
        .confirmationDialog("Delete \(monitor.name)?", isPresented: $confirmDelete, titleVisibility: .visible) {
            Button("Delete", role: .destructive) { Task { await delete() } }
        } message: {
            Text("Its history is deleted too.")
        }
        .task { await refresh() }
        .refreshable { await refresh() }
    }

    private func refresh() async {
        if let m = try? await model.client.monitor(id: monitor.id) { monitor = m }
        await loadHistory()
    }

    private func loadHistory() async {
        do {
            history = .loaded(try await model.client.monitorHistory(id: monitor.id))
        } catch {
            model.handle(error)
            history = .failed(error.lens)
        }
    }

    private func setEnabled(_ on: Bool) async {
        do {
            monitor = try await model.client.setMonitor(id: monitor.id, enabled: on)
            error = nil
            onChange?()
        } catch {
            self.error = error.lens
        }
    }

    private func runTest() {
        testing = true
        Task {
            defer { testing = false }
            do {
                test = try await model.client.testMonitor(id: monitor.id)
            } catch {
                self.error = error.lens
            }
        }
    }

    private func delete() async {
        do {
            try await model.client.deleteMonitor(id: monitor.id)
            onChange?()
            dismiss()
        } catch {
            self.error = error.lens
        }
    }

    private func testText(_ t: MonitorTestResult) -> String {
        if let e = t.error { return e }
        let v = t.value.map(Format.number) ?? "none"
        return "Value \(v) \(t.op) \(Format.number(t.threshold)): \(t.state == "firing" ? "would fire" : "OK")"
    }
}

struct HistoryChart: View {
    let checks: [MonitorCheck]
    let threshold: Double

    var body: some View {
        Chart {
            ForEach(checks.filter { $0.value != nil }) { c in
                LineMark(x: .value("Time", c.time), y: .value("Value", c.value ?? 0))
                    .foregroundStyle(Theme.ink)
                    .interpolationMethod(.stepEnd)
                if c.state == .firing {
                    PointMark(x: .value("Time", c.time), y: .value("Value", c.value ?? 0))
                        .foregroundStyle(Theme.error)
                        .symbolSize(18)
                }
            }
            RuleMark(y: .value("Threshold", threshold))
                .foregroundStyle(Theme.error.opacity(0.6))
                .lineStyle(StrokeStyle(lineWidth: 1, dash: [4, 3]))
        }
        .chartYAxis {
            AxisMarks(position: .leading) { _ in
                AxisGridLine().foregroundStyle(Theme.line)
                AxisValueLabel().font(Mono.font(.caption2))
            }
        }
        .chartXAxis {
            AxisMarks { _ in AxisValueLabel().font(Mono.font(.caption2)) }
        }
        .accessibilityLabel("Monitor value over time, threshold \(Format.number(threshold))")
    }
}
