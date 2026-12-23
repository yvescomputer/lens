import Charts
import SwiftUI

/// Multi-line LQL editor for queries that don't fit the search box.
struct QueryEditor: View {
    let initial: String
    let run: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var text = ""

    private let examples = [
        "| where level == \"error\" | summarize count() by service",
        "| summarize count() by bin(_time, 5m), level",
        "| where duration_ms > 1000 | top 20 by duration_ms",
    ]

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextEditor(text: $text)
                        .mono(.callout)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .frame(minHeight: 160)
                        .accessibilityLabel("LQL query")
                } footer: {
                    Text("Start with | to run operators on the current dataset, or write a full query with ['dataset'].")
                }
                Section("Examples") {
                    ForEach(examples, id: \.self) { ex in
                        Button {
                            text = ex
                        } label: {
                            Text(ex).mono(.footnote).foregroundStyle(Theme.ink)
                        }
                    }
                }
            }
            .navigationTitle("LQL")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel", systemImage: "xmark") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Run", systemImage: "play.fill") {
                        run(text.trimmingCharacters(in: .whitespacesAndNewlines))
                        dismiss()
                    }
                    .buttonStyle(.glassProminent)
                    .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }
            .onAppear { text = initial }
        }
    }
}

/// Rows of an aggregating query, with a chart when there is a time column and a number.
struct ResultTableView: View {
    let result: QueryResult
    let lql: String

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                Text(lql)
                    .mono(.caption)
                    .foregroundStyle(Theme.secondary)
                    .textSelection(.enabled)
                    .padding(.horizontal, 16)
                if let chart = ChartSeries(result) {
                    ResultChart(series: chart)
                        .frame(height: 200)
                        .padding(.horizontal, 16)
                }
                table
                Text("\(result.rows.count) rows" + (result.truncated ? ", more matched" : ""))
                    .mono(.caption)
                    .foregroundStyle(Theme.tertiary)
                    .padding(.horizontal, 16)
            }
            .padding(.vertical, 12)
        }
        .background(Theme.paper)
    }

    private var widths: [CGFloat] {
        result.columns.enumerated().map { i, c in
            let longest = result.rows.prefix(200).map { i < $0.count ? $0[i].displayText.count : 0 }.max() ?? 0
            return CGFloat(min(max(longest, c.name.count), 36)) * 8 + 20
        }
    }

    private var table: some View {
        let widths = widths
        return ScrollView(.horizontal) {
            LazyVStack(alignment: .leading, spacing: 0, pinnedViews: [.sectionHeaders]) {
                Section {
                    ForEach(Array(result.rows.enumerated()), id: \.offset) { _, row in
                        HStack(spacing: 0) {
                            ForEach(Array(result.columns.enumerated()), id: \.offset) { i, column in
                                Text(i < row.count ? cell(row[i], column) : "")
                                    .mono(.caption)
                                    .lineLimit(1)
                                    .frame(width: widths[i], alignment: isNumeric(column) ? .trailing : .leading)
                                    .padding(.horizontal, 6)
                            }
                        }
                        .padding(.vertical, 6)
                        .padding(.horizontal, 10)
                        .overlay(alignment: .bottom) { Theme.line.frame(height: 1) }
                        .accessibilityElement(children: .combine)
                    }
                } header: {
                    HStack(spacing: 0) {
                        ForEach(Array(result.columns.enumerated()), id: \.offset) { i, column in
                            Text(column.name)
                                .mono(.caption, weight: .bold)
                                .foregroundStyle(Theme.secondary)
                                .lineLimit(1)
                                .frame(width: widths[i], alignment: isNumeric(column) ? .trailing : .leading)
                                .padding(.horizontal, 6)
                        }
                    }
                    .padding(.vertical, 8)
                    .padding(.horizontal, 10)
                    .background(Theme.paper)
                    .overlay(alignment: .bottom) { Theme.ink.frame(height: 1) }
                    .accessibilityAddTraits(.isHeader)
                }
            }
        }
    }

    private func isNumeric(_ c: Column) -> Bool { ["long", "real", "int", "timespan"].contains(c.type) }

    private func cell(_ v: JSONValue, _ c: Column) -> String {
        if c.type == "datetime", let s = v.stringValue, let d = RFC3339.parse(s) {
            return d.formatted(.dateTime.month(.abbreviated).day().hour().minute().second())
        }
        if let d = v.doubleValue, isNumeric(c) { return Format.number(d) }
        return v.displayText
    }
}

/// A time series pulled out of a query result: first datetime column, first numeric column,
/// and an optional string column for series.
struct ChartSeries {
    struct Point: Identifiable {
        let id: Int
        let time: Date
        let value: Double
        let series: String
    }
    let points: [Point]
    let valueName: String
    let hasSeries: Bool

    init?(_ r: QueryResult) {
        guard let t = r.columns.firstIndex(where: { $0.type == "datetime" }),
              let v = r.columns.firstIndex(where: { ["long", "real", "int"].contains($0.type) }) else { return nil }
        let s = r.columns.firstIndex { $0.type == "string" }
        var pts: [Point] = []
        for (i, row) in r.rows.enumerated() where row.count > max(t, v) {
            guard let time = row[t].stringValue.flatMap(RFC3339.parse), let value = row[v].doubleValue else { continue }
            let series = s.flatMap { $0 < row.count ? row[$0].displayText : nil } ?? r.columns[v].name
            pts.append(Point(id: i, time: time, value: value, series: series))
        }
        guard pts.count > 1 else { return nil }
        points = pts
        valueName = r.columns[v].name
        hasSeries = s != nil
    }
}

struct ResultChart: View {
    let series: ChartSeries

    var body: some View {
        Chart(series.points) { p in
            LineMark(x: .value("Time", p.time), y: .value(series.valueName, p.value))
                .foregroundStyle(by: .value("Series", p.series))
                .symbol(by: .value("Series", p.series))
                .symbolSize(20)
        }
        .chartForegroundStyleScale(domain: domain, range: domain.map(color))
        .chartLegend(series.hasSeries ? .visible : .hidden)
        .accessibilityLabel("Chart of \(series.valueName) over time")
    }

    private var domain: [String] {
        var seen: [String] = []
        for p in series.points where !seen.contains(p.series) { seen.append(p.series) }
        return seen
    }

    /// Level series get their level colour; anything else stays in greys.
    private func color(_ name: String) -> Color {
        if let level = LogLevel(rawValue: name) { return Theme.color(for: level) }
        let greys = [Theme.ink, Theme.secondary, Theme.tertiary]
        return greys[(domain.firstIndex(of: name) ?? 0) % greys.count]
    }
}
