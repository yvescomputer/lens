import SwiftUI

struct EventDetailView: View {
    @Environment(AppModel.self) private var model
    let event: LogEvent
    let dataset: String

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: 10) {
                    HStack(spacing: 10) {
                        LevelBadge(level: event.level)
                        if let service = event.service {
                            Text(service).mono(.caption, weight: .bold)
                        }
                        Spacer()
                        Text(Format.ago(event.time))
                            .mono(.caption)
                            .foregroundStyle(Theme.secondary)
                    }
                    Text(event.message?.isEmpty == false ? event.message! : "No message")
                        .mono(.body)
                        .foregroundStyle(event.message?.isEmpty == false ? Theme.ink : Theme.secondary)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("event-message")
                }
                .padding(.vertical, 4)
            }

            Section("Event") {
                field("Time", Format.fullTime(event.time))
                field("Dataset", dataset)
                field("ID", event.id)
                if let traceID = event.traceID {
                    NavigationLink {
                        TraceView(dataset: dataset, traceID: traceID, highlight: event.id)
                    } label: {
                        field("Trace", traceID)
                    }
                    .accessibilityHint("Shows every event of this trace")
                }
                if let spanID = event.spanID { field("Span", spanID) }
                NavigationLink {
                    SurroundingView(dataset: dataset, anchor: event)
                } label: {
                    Label("Surrounding events", systemImage: "text.line.first.and.arrowtriangle.forward")
                        .font(.subheadline)
                }
                .accessibilityIdentifier("surrounding-link")
            }

            if !event.attrs.isEmpty {
                Section("Attributes") {
                    JSONTree(value: .object(event.attrs)) { path, value in
                        model.openLogs(search: "\(LQL.field(path)) == \(value.lqlLiteral)", range: model.logs.range)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .scrollContentBackground(.hidden)
        .background(Theme.paper)
        .navigationTitle("Event")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItemGroup(placement: .topBarTrailing) {
                Menu {
                    Button("Copy message", systemImage: "text.quote") { Clipboard.copy(event.message ?? "") }
                        .disabled(event.message == nil)
                    Button("Copy JSON", systemImage: "curlybraces") { Clipboard.copy(event.json.prettyJSON) }
                    Button("Copy ID", systemImage: "number") { Clipboard.copy(event.id) }
                } label: {
                    Label("Copy", systemImage: "doc.on.doc")
                }
                .accessibilityIdentifier("copy-menu")
                ShareLink(item: event.json.prettyJSON, subject: Text("Lens event"), preview: SharePreview("Lens event \(event.id)")) {
                    Label("Share", systemImage: "square.and.arrow.up")
                }
            }
        }
    }

    private func field(_ label: String, _ value: String) -> some View {
        LabeledContent {
            Text(value)
                .mono(.footnote)
                .foregroundStyle(Theme.ink)
                .textSelection(.enabled)
                .lineLimit(2)
                .multilineTextAlignment(.trailing)
        } label: {
            Text(label).font(.subheadline).foregroundStyle(Theme.secondary)
        }
        .contextMenu {
            Button("Copy", systemImage: "doc.on.doc") { Clipboard.copy(value) }
        }
    }
}

/// Collapsible tree of a JSON value. Long-press a leaf to copy it or filter by it.
struct JSONTree: View {
    let value: JSONValue
    var filter: ((String, JSONValue) -> Void)?

    var body: some View {
        OutlineGroup(JSONNode.children(of: value, path: ""), children: \.children) { node in
            JSONNodeRow(node: node, filter: filter)
        }
    }
}

struct JSONNode: Identifiable, Hashable {
    let id: String
    let key: String
    let value: JSONValue
    let children: [JSONNode]?

    static func children(of value: JSONValue, path: String) -> [JSONNode] {
        switch value {
        case .object(let o):
            return o.keys.sorted().map { k in
                let p = path.isEmpty ? k : path + "." + k
                return JSONNode(id: p, key: k, value: o[k]!, children: nested(o[k]!, path: p))
            }
        case .array(let a):
            return a.enumerated().map { i, v in
                let p = path + "[\(i)]"
                return JSONNode(id: p, key: "[\(i)]", value: v, children: nested(v, path: p))
            }
        default:
            return []
        }
    }

    private static func nested(_ v: JSONValue, path: String) -> [JSONNode]? {
        switch v {
        case .object(let o) where !o.isEmpty: children(of: v, path: path)
        case .array(let a) where !a.isEmpty: children(of: v, path: path)
        default: nil
        }
    }

    /// The node's path when it can be used as an LQL field (no array index inside).
    var fieldPath: String? { id.contains("[") ? nil : id }
}

struct JSONNodeRow: View {
    let node: JSONNode
    var filter: ((String, JSONValue) -> Void)?

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text(node.key)
                .mono(.footnote, weight: .bold)
                .foregroundStyle(Theme.secondary)
            Spacer(minLength: 8)
            Text(valueText)
                .mono(.footnote)
                .foregroundStyle(valueColor)
                .multilineTextAlignment(.trailing)
                .lineLimit(8)
                .textSelection(.enabled)
        }
        .accessibilityElement(children: .combine)
        .contextMenu {
            Button("Copy value", systemImage: "doc.on.doc") {
                Clipboard.copy(node.value.stringValue ?? node.value.prettyJSON)
            }
            Button("Copy path", systemImage: "point.topleft.down.to.point.bottomright.curvepath") { Clipboard.copy(node.id) }
            if let filter, let path = node.fieldPath, node.children == nil {
                Button("Show events with this value", systemImage: "line.3.horizontal.decrease") { filter(path, node.value) }
            }
        }
    }

    private var valueText: String {
        switch node.value {
        case .object(let o): o.isEmpty ? "{}" : "{\(o.count)}"
        case .array(let a): a.isEmpty ? "[]" : "[\(a.count)]"
        case .string(let s): s
        default: node.value.displayText
        }
    }

    private var valueColor: Color {
        switch node.value {
        case .null, .object, .array: Theme.tertiary
        default: Theme.ink
        }
    }
}

/// Events just before and after one event, in time order.
struct SurroundingView: View {
    @Environment(AppModel.self) private var model
    let dataset: String
    let anchor: LogEvent
    @State private var state: Loadable<[LogEvent]> = .idle

    var body: some View {
        Group {
            switch state {
            case .idle, .loading:
                MessageView(mood: .searching, title: "Loading")
            case .failed(let e):
                ErrorMessage(error: e) { Task { await load() } }
            case .loaded(let events):
                ScrollViewReader { proxy in
                    List(events) { event in
                        NavigationLink(value: event) {
                            LogRow(event: event)
                        }
                        .listRowBackground(event.id == anchor.id ? Theme.surface : Theme.paper)
                        .accessibilityAddTraits(event.id == anchor.id ? .isSelected : [])
                        .id(event.id)
                    }
                    .listStyle(.plain)
                    .onAppear { proxy.scrollTo(anchor.id, anchor: .center) }
                }
            }
        }
        .background(Theme.paper)
        .navigationTitle("Surrounding")
        .navigationBarTitleDisplayMode(.inline)
        .task { if case .idle = state { await load() } }
    }

    private func load() async {
        state = .loading
        do {
            state = .loaded(try await model.client.surrounding(dataset: dataset, eventID: anchor.id))
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }
}

/// Every event of one trace, with offsets from the first and span durations when present.
struct TraceView: View {
    @Environment(AppModel.self) private var model
    let dataset: String
    let traceID: String
    let highlight: String
    @State private var state: Loadable<[LogEvent]> = .idle

    var body: some View {
        Group {
            switch state {
            case .idle, .loading:
                MessageView(mood: .searching, title: "Loading trace")
            case .failed(let e):
                ErrorMessage(error: e) { Task { await load() } }
            case .loaded(let events) where events.isEmpty:
                MessageView(mood: .asleep, title: "No events for this trace", message: "It may be older than the retention window.")
            case .loaded(let events):
                list(events)
            }
        }
        .background(Theme.paper)
        .navigationTitle("Trace")
        .navigationBarTitleDisplayMode(.inline)
        .task { if case .idle = state { await load() } }
    }

    private func list(_ events: [LogEvent]) -> some View {
        let start = events.first?.time ?? .now
        let end = events.map { $0.time.addingTimeInterval(($0.attrs["duration_ms"]?.doubleValue ?? 0) / 1000) }.max() ?? start
        let total = max(end.timeIntervalSince(start), 0.001)
        return List {
            Section {
                LabeledContent("Trace ID") { Text(traceID).mono(.caption).textSelection(.enabled) }
                LabeledContent("Events") { Text("\(events.count)").mono(.caption) }
                LabeledContent("Span") { Text(Format.number((total * 1000).rounded()) + " ms").mono(.caption) }
            }
            .listRowBackground(Theme.paper)
            Section {
                ForEach(events) { event in
                    NavigationLink(value: event) {
                        TraceRow(event: event, start: start, total: total)
                    }
                    .listRowBackground(event.id == highlight ? Theme.surface : Theme.paper)
                }
            }
        }
        .listStyle(.plain)
        .scrollContentBackground(.hidden)
    }

    private func load() async {
        state = .loading
        do {
            state = .loaded(try await model.client.trace(dataset: dataset, traceID: traceID).sorted { $0.time < $1.time })
        } catch {
            model.handle(error)
            state = .failed(error.lens)
        }
    }
}

struct TraceRow: View {
    let event: LogEvent
    let start: Date
    let total: TimeInterval

    var body: some View {
        let offset = event.time.timeIntervalSince(start)
        let duration = (event.attrs["duration_ms"]?.doubleValue ?? 0) / 1000
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                Text("+" + Format.number((offset * 1000).rounded()) + " ms")
                    .foregroundStyle(Theme.secondary)
                LevelBadge(level: event.level)
                if let s = event.service { Text(s).foregroundStyle(Theme.secondary).lineLimit(1) }
            }
            .mono(.caption)
            Text(event.attrs["name"]?.stringValue ?? event.summary)
                .mono(.footnote)
                .lineLimit(2)
            GeometryReader { geo in
                let x = geo.size.width * offset / total
                let w = max(2, geo.size.width * duration / total)
                Capsule()
                    .fill(event.level?.isProblem == true ? Theme.error : Theme.ink)
                    .frame(width: min(w, geo.size.width - x), height: 4)
                    .offset(x: x)
            }
            .frame(height: 4)
            .accessibilityHidden(true)
        }
        .accessibilityElement(children: .combine)
    }
}
