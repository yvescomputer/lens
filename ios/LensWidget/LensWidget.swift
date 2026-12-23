import SwiftUI
import WidgetKit

@main
struct LensWidgetBundle: WidgetBundle {
    var body: some Widget {
        StatusWidget()
    }
}

struct StatusEntry: TimelineEntry {
    enum Content {
        case signedOut
        case noDataset
        case status(dataset: String, errors: Int64, firing: [String])
        case failed(String)
    }

    let date: Date
    let content: Content
}

/// Errors of the last hour in the app's current dataset, and the monitors firing now.
/// Reads the session from the shared keychain and the dataset from the app group.
struct StatusProvider: TimelineProvider {
    func placeholder(in context: Context) -> StatusEntry {
        StatusEntry(date: .now, content: .status(dataset: "web", errors: 12, firing: ["Checkout errors"]))
    }

    func getSnapshot(in context: Context, completion: @escaping @Sendable (StatusEntry) -> Void) {
        if context.isPreview {
            completion(placeholder(in: context))
            return
        }
        Task { completion(await Self.load()) }
    }

    func getTimeline(in context: Context, completion: @escaping @Sendable (Timeline<StatusEntry>) -> Void) {
        Task {
            let entry = await Self.load()
            completion(Timeline(entries: [entry], policy: .after(.now.addingTimeInterval(15 * 60))))
        }
    }

    static func load() async -> StatusEntry {
        guard let client = SharedSettings.signedInClient() else { return StatusEntry(date: .now, content: .signedOut) }
        guard let dataset = SharedSettings.dataset else { return StatusEntry(date: .now, content: .noDataset) }
        do {
            let lql = LQL.source(dataset) + " | where level in (\"error\", \"fatal\") | summarize n = count()"
            async let result = client.query(QueryInput(query: lql, start: "now-1h", end: "now", limit: 1))
            async let monitors = client.monitors()
            let errors = Int64(try await result.values(in: "n").first?.doubleValue ?? 0)
            let firing = try await monitors.filter { $0.enabled && $0.state == .firing }.map(\.name)
            return StatusEntry(date: .now, content: .status(dataset: dataset, errors: errors, firing: firing))
        } catch {
            if error.lens.isUnauthorized { return StatusEntry(date: .now, content: .signedOut) }
            return StatusEntry(date: .now, content: .failed(error.lens.errorDescription ?? "Could not load."))
        }
    }
}

struct StatusWidget: Widget {
    var body: some WidgetConfiguration {
        StaticConfiguration(kind: "computer.yves.lens.status", provider: StatusProvider()) { entry in
            StatusWidgetView(entry: entry)
                .containerBackground(Theme.paper, for: .widget)
        }
        .configurationDisplayName("Lens status")
        .description("Errors in the last hour and firing monitors.")
        .supportedFamilies([.systemSmall, .systemMedium, .accessoryRectangular, .accessoryInline])
    }
}

struct StatusWidgetView: View {
    @Environment(\.widgetFamily) private var family
    let entry: StatusEntry

    var body: some View {
        switch entry.content {
        case .signedOut:
            message("Sign in to Lens")
        case .noDataset:
            message("Open Lens to pick a dataset")
        case .failed(let text):
            message(text)
        case .status(let dataset, let errors, let firing):
            switch family {
            case .accessoryInline:
                Text("\(Format.count(errors)) errors · \(firing.count) firing")
            case .accessoryRectangular:
                VStack(alignment: .leading, spacing: 1) {
                    Text(dataset).font(Mono.font(.caption, weight: .bold))
                    Text("\(Format.count(errors)) errors in 1h")
                    Text(firing.isEmpty ? "Monitors OK" : "\(firing.count) firing")
                }
                .font(Mono.font(.caption))
                .widgetAccentable()
            case .systemMedium:
                HStack(alignment: .top, spacing: 16) {
                    errorsBlock(dataset: dataset, errors: errors)
                    Divider()
                    firingBlock(firing, limit: 4)
                }
            default:
                VStack(alignment: .leading, spacing: 8) {
                    errorsBlock(dataset: dataset, errors: errors)
                    Spacer(minLength: 0)
                    Text(firing.isEmpty ? "Monitors OK" : "\(firing.count) firing")
                        .font(Mono.font(.caption, weight: .bold))
                        .foregroundStyle(firing.isEmpty ? Theme.secondary : Theme.error)
                }
            }
        }
    }

    private func errorsBlock(dataset: String, errors: Int64) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(dataset)
                .font(Mono.font(.caption, weight: .bold))
                .foregroundStyle(Theme.secondary)
                .lineLimit(1)
            Text(Format.count(errors))
                .font(Mono.font(.largeTitle, weight: .bold))
                .foregroundStyle(errors > 0 ? Theme.error : Theme.ink)
                .minimumScaleFactor(0.5)
                .lineLimit(1)
                .contentTransition(.numericText())
            Text("errors in 1h")
                .font(Mono.font(.caption))
                .foregroundStyle(Theme.secondary)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func firingBlock(_ firing: [String], limit: Int) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("FIRING")
                .font(Mono.font(.caption, weight: .bold))
                .foregroundStyle(Theme.secondary)
            if firing.isEmpty {
                Text("All monitors OK")
                    .font(Mono.font(.caption))
            } else {
                ForEach(firing.prefix(limit), id: \.self) { name in
                    HStack(spacing: 6) {
                        Circle().fill(Theme.error).frame(width: 6, height: 6)
                        Text(name).font(Mono.font(.caption)).lineLimit(1)
                    }
                }
                if firing.count > limit {
                    Text("+\(firing.count - limit) more").font(Mono.font(.caption2)).foregroundStyle(Theme.secondary)
                }
            }
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func message(_ text: String) -> some View {
        HStack(spacing: 10) {
            if family == .systemSmall || family == .systemMedium {
                Loupe(mood: .asleep, size: 36)
            }
            Text(text)
                .font(Mono.font(.caption))
                .foregroundStyle(Theme.secondary)
        }
    }
}

#Preview(as: .systemSmall) {
    StatusWidget()
} timeline: {
    StatusEntry(date: .now, content: .status(dataset: "web", errors: 42, firing: ["Checkout errors", "Slow API"]))
    StatusEntry(date: .now, content: .signedOut)
}
