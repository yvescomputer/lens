import Charts
import SwiftUI

/// Volume and errors over time, top patterns and firing monitors for one dataset.
@MainActor @Observable
final class OverviewModel {
    struct Bucket: Identifiable {
        let id: Int
        let time: Date
        let level: String
        let count: Double
    }

    struct Snapshot {
        var buckets: [Bucket] = []
        var total: Int64 = 0
        var errors: Int64 = 0
        var patterns: [Pattern] = []
        var monitors: [Monitor] = []
    }

    var range: TimeRange.Preset = .h24
    private(set) var state: Loadable<Snapshot> = .idle

    func load(_ app: AppModel) async {
        guard let dataset = app.dataset else { return }
        let client = app.client
        let range = TimeRange.last(range)
        if state.value == nil { state = .loading }
        let volumeLQL = LQL.source(dataset) + " | summarize n = count() by bin(_time, \(range.bin)), level"
        do {
            async let volume = client.query(QueryInput(query: volumeLQL, start: range.start, end: range.end, limit: 5000))
            async let patterns = client.patterns(PatternsInput(dataset: dataset, filter: nil, start: range.start, end: range.end, limit: 5))
            async let monitors = client.monitors()
            var snap = Snapshot()
            let v = try await volume
            let times = v.values(in: v.columns.first { $0.type == "datetime" }?.name ?? "_time")
            let levels = v.values(in: "level")
            let counts = v.values(in: "n")
            for i in 0..<min(times.count, counts.count) {
                guard let t = times[i].stringValue.flatMap(RFC3339.parse), let n = counts[i].doubleValue else { continue }
                let level = i < levels.count ? (levels[i].stringValue ?? "") : ""
                snap.buckets.append(Bucket(id: i, time: t, level: level.isEmpty ? "none" : level, count: n))
                snap.total += Int64(n)
                if LogLevel(rawValue: level)?.isProblem == true { snap.errors += Int64(n) }
            }
            snap.patterns = (try? await patterns)?.patterns ?? []
            snap.monitors = ((try? await monitors) ?? []).filter { $0.enabled && ($0.state == .firing || $0.state == .error) }
            state = .loaded(snap)
        } catch {
            app.handle(error)
            if state.value == nil { state = .failed(error.lens) }
        }
    }
}

struct OverviewView: View {
    @Environment(AppModel.self) private var model
    @State private var overview = OverviewModel()

    var body: some View {
        NavigationStack {
            Group {
                if model.dataset == nil {
                    NoDatasets()
                } else {
                    switch overview.state {
                    case .idle, .loading:
                        MessageView(mood: .searching, title: "Loading")
                    case .failed(let e):
                        ErrorMessage(error: e) { Task { await overview.load(model) } }
                    case .loaded(let snap):
                        content(snap)
                    }
                }
            }
            .background(Theme.paper)
            .navigationTitle("Overview")
            .toolbar {
                ToolbarItem(placement: .topBarLeading) { DatasetMenu() }
                ToolbarItem(placement: .topBarTrailing) {
                    Picker("Range", selection: $overview.range) {
                        ForEach([TimeRange.Preset.h1, .h24, .d7, .d30]) { Text($0.rawValue).tag($0) }
                    }
                    .pickerStyle(.menu)
                    .accessibilityLabel("Time range")
                }
            }
            .navigationDestination(for: Monitor.self) { MonitorDetailView(monitor: $0) }
        }
        .task(id: "\(model.dataset ?? "")|\(overview.range.rawValue)|\(model.orgID ?? "")") {
            await overview.load(model)
        }
    }

    private func content(_ snap: OverviewModel.Snapshot) -> some View {
        ScrollView {
            VStack(spacing: 16) {
                HStack(spacing: 12) {
                    Stat(label: "Events", value: Format.count(snap.total))
                    Stat(label: "Errors", value: Format.count(snap.errors), alert: snap.errors > 0)
                    Stat(label: "Error rate", value: snap.total == 0 ? "0%" : Format.percent(Double(snap.errors) / Double(snap.total)), alert: snap.errors > 0)
                }
                Card(title: "Volume") {
                    if snap.buckets.isEmpty {
                        HStack(spacing: 12) {
                            Loupe(mood: .asleep, size: 40)
                            Text("No events in this range.")
                                .font(.subheadline)
                                .foregroundStyle(Theme.secondary)
                        }
                    } else {
                        VolumeChart(buckets: snap.buckets)
                            .frame(height: 180)
                    }
                }
                if snap.errors > 0 {
                    Button {
                        model.openLogs(levels: [.error, .fatal], range: .last(overview.range))
                    } label: {
                        Label("Show \(Format.count(snap.errors)) errors", systemImage: "exclamationmark.triangle")
                            .mono(.subheadline, weight: .bold)
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(.glass)
                    .controlSize(.large)
                    .accessibilityIdentifier("show-errors")
                }
                Card(title: "Firing monitors") {
                    if snap.monitors.isEmpty {
                        Text("All monitors are OK.")
                            .font(.subheadline)
                            .foregroundStyle(Theme.secondary)
                    } else {
                        ForEach(snap.monitors) { m in
                            NavigationLink(value: m) {
                                HStack {
                                    Text(m.name).mono(.subheadline, weight: .bold).foregroundStyle(Theme.ink)
                                    Spacer()
                                    StateBadge(state: m.state)
                                }
                            }
                        }
                    }
                }
                Card(title: "Top patterns") {
                    if snap.patterns.isEmpty {
                        Text("No patterns in this range.")
                            .font(.subheadline)
                            .foregroundStyle(Theme.secondary)
                    } else {
                        ForEach(snap.patterns) { p in
                            Button {
                                model.openLogs(search: PatternsView.filter(for: p), range: .last(overview.range))
                            } label: {
                                PatternRow(pattern: p, compact: true)
                            }
                            .buttonStyle(.plain)
                            if p.id != snap.patterns.last?.id { Divider() }
                        }
                    }
                }
            }
            .padding(16)
        }
        .refreshable { await overview.load(model) }
    }
}

struct Stat: View {
    let label: String
    let value: String
    var alert = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label.uppercased())
                .mono(.caption2, weight: .bold)
                .foregroundStyle(Theme.secondary)
                .lineLimit(1)
                .minimumScaleFactor(0.8)
            Text(value)
                .mono(.title2, weight: .bold)
                .foregroundStyle(alert ? Theme.error : Theme.ink)
                .lineLimit(1)
                .minimumScaleFactor(0.6)
        }
        .padding(14)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.surface, in: .rect(cornerRadius: 14))
        .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(Theme.line, lineWidth: 1))
        .accessibilityElement(children: .combine)
    }
}

struct VolumeChart: View {
    let buckets: [OverviewModel.Bucket]

    private let order = ["fatal", "error", "warn", "info", "debug", "trace", "none"]

    var body: some View {
        Chart(buckets) { b in
            BarMark(x: .value("Time", b.time), y: .value("Events", b.count))
                .foregroundStyle(by: .value("Level", b.level))
        }
        .chartForegroundStyleScale(domain: domain, range: domain.map(color))
        .chartLegend(position: .bottom, alignment: .leading)
        .chartYAxis {
            AxisMarks(position: .leading) { v in
                AxisGridLine().foregroundStyle(Theme.line)
                AxisValueLabel {
                    if let d = v.as(Double.self) { Text(Format.count(Int64(d))).mono(.caption2) }
                }
            }
        }
        .chartXAxis {
            AxisMarks(values: .automatic(desiredCount: 4)) { _ in
                AxisGridLine().foregroundStyle(Theme.line)
                AxisValueLabel(format: span > 2 * 86400 ? .dateTime.month(.abbreviated).day() : .dateTime.hour(.twoDigits(amPM: .omitted)).minute(.twoDigits))
            }
        }
        .accessibilityLabel("Events over time by level")
    }

    private var span: TimeInterval {
        guard let a = buckets.map(\.time).min(), let b = buckets.map(\.time).max() else { return 0 }
        return b.timeIntervalSince(a)
    }

    private var domain: [String] {
        let present = Set(buckets.map(\.level))
        return order.filter(present.contains) + present.subtracting(order).sorted()
    }

    private func color(_ level: String) -> Color {
        switch level {
        case "fatal", "error": Theme.error
        case "warn": Theme.warn
        case "info": Theme.ink
        case "debug", "trace": Theme.tertiary
        default: Theme.secondary
        }
    }
}
