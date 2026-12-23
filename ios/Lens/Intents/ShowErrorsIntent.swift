import AppIntents
import SwiftUI

struct DatasetEntity: AppEntity {
    static let typeDisplayRepresentation: TypeDisplayRepresentation = "Dataset"
    static let defaultQuery = DatasetQuery()

    let id: String

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(id)")
    }
}

struct DatasetQuery: EntityStringQuery {
    func entities(for identifiers: [String]) async throws -> [DatasetEntity] {
        identifiers.map(DatasetEntity.init)
    }

    func entities(matching string: String) async throws -> [DatasetEntity] {
        try await suggestedEntities().filter { $0.id.localizedCaseInsensitiveContains(string) }
    }

    func suggestedEntities() async throws -> [DatasetEntity] {
        guard let client = SharedSettings.signedInClient() else { return [] }
        return try await client.datasets().map { DatasetEntity(id: $0.name) }
    }
}

/// "Show errors in web": opens Lens on the error and fatal events of the last hour.
struct ShowErrorsIntent: AppIntent {
    static let title: LocalizedStringResource = "Show Errors"
    static let description = IntentDescription("Opens Lens on the errors of a dataset from the last hour.")
    static let openAppWhenRun = true

    @Parameter(title: "Dataset")
    var dataset: DatasetEntity

    static var parameterSummary: some ParameterSummary {
        Summary("Show errors in \(\.$dataset)")
    }

    init() {}

    init(dataset: String) {
        self.dataset = DatasetEntity(id: dataset)
    }

    @MainActor
    func perform() async throws -> some IntentResult {
        AppIntentBridge.shared.showErrors(in: dataset.id)
        return .result()
    }
}

struct LensShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(intent: ShowErrorsIntent(),
                    phrases: ["Show errors in \(\.$dataset) in \(.applicationName)",
                              "Show \(.applicationName) errors in \(\.$dataset)",
                              // Without a dataset in the phrase, the shortcut asks for one.
                              "Show errors in \(.applicationName)"],
                    shortTitle: "Show Errors",
                    systemImageName: "exclamationmark.triangle")
    }
}

/// Hands intent requests to the running app, holding them until the session is ready.
@MainActor
final class AppIntentBridge {
    static let shared = AppIntentBridge()
    weak var model: AppModel?
    private var pending: String?

    func showErrors(in dataset: String) {
        pending = dataset
        flush()
    }

    func flush() {
        guard let model, model.phase == .signedIn, let dataset = pending else { return }
        pending = nil
        model.openLogs(dataset: dataset, levels: [.error, .fatal], range: .last(.h1))
    }
}
