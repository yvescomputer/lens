import SwiftUI
import WidgetKit

enum AppTab: Hashable {
    case overview, logs, patterns, monitors, settings
}

/// Session, server, org and dataset state shared by every screen.
@MainActor @Observable
final class AppModel {
    enum Phase: Equatable {
        case launching, signedOut, signedIn
    }

    private(set) var phase: Phase = .launching
    private(set) var serverURL: URL
    private(set) var client: LensClient
    private(set) var me: Me?
    private(set) var datasets: [Dataset] = []
    private(set) var datasetsError: LensError?
    var tab: AppTab = .overview
    /// Shown on the sign-in screen after the server ended the session.
    var signedOutNotice: String?

    let lock = AppLock()
    let logs: LogsModel

    var orgID: String? { client.orgID }
    var org: Org? { me?.orgs.first { $0.id == orgID } ?? me?.orgs.first }

    var dataset: String? {
        didSet {
            SharedSettings.dataset = dataset
            if let dataset, dataset != oldValue { logs.setDataset(dataset) }
            WidgetCenter.shared.reloadAllTimelines()
        }
    }

    init() {
        #if DEBUG
        DebugLaunch.apply()
        #endif
        serverURL = SharedSettings.serverURL
        client = LensClient(baseURL: SharedSettings.serverURL)
        logs = LogsModel()
        logs.app = self
    }

    // MARK: Session

    func start() async {
        guard let token = SharedSettings.sessionToken else {
            phase = .signedOut
            return
        }
        client = LensClient(baseURL: serverURL, token: token, orgID: SharedSettings.orgID)
        lock.enabled = SharedSettings.appLock
        lock.lockIfNeeded()
        phase = .signedIn
        do {
            try await loadAccount()
        } catch {
            handle(error)
        }
    }

    /// Stores the session from a successful sign-in and loads the account.
    func complete(_ result: AuthResult) async throws {
        guard let token = result.sessionToken else {
            throw LensError.badResponse("The server did not return a session for this app.")
        }
        try Keychain.save(token, account: Keychain.sessionAccount)
        let org = result.orgs?.first?.id
        SharedSettings.orgID = org
        client = LensClient(baseURL: serverURL, token: token, orgID: org)
        if let user = result.user, let orgs = result.orgs { me = Me(user: user, orgs: orgs) }
        signedOutNotice = nil
        tab = .overview
        phase = .signedIn
        WidgetCenter.shared.reloadAllTimelines()
        Task { try? await loadAccount() }
    }

    func loadAccount() async throws {
        let me = try await client.me()
        self.me = me
        if orgID == nil || !me.orgs.contains(where: { $0.id == orgID }), let first = me.orgs.first {
            switchOrg(first.id)
        }
        await refreshDatasets()
    }

    func refreshDatasets() async {
        do {
            let list = try await client.datasets().sorted { $0.name < $1.name }
            datasets = list
            datasetsError = nil
            // Lets Siri and Spotlight offer "Show errors in <dataset>" for these datasets.
            LensShortcuts.updateAppShortcutParameters()
            let saved = SharedSettings.dataset
            if dataset == nil || !list.contains(where: { $0.name == dataset }) {
                dataset = list.first { $0.name == saved }?.name ?? list.first?.name
            }
        } catch {
            datasetsError = error.lens
            handle(error)
        }
    }

    func switchOrg(_ id: String) {
        guard id != orgID else { return }
        SharedSettings.orgID = id
        client = client.with(token: client.token, orgID: id)
        datasets = []
        dataset = nil
        logs.reset()
        Task { await refreshDatasets() }
    }

    func updateMe(_ me: Me) { self.me = me }

    func signOut(notice: String? = nil) async {
        let old = client
        endSession(notice: notice)
        try? await old.logout()
    }

    /// Clears everything stored for the account. Used after sign-out and account deletion.
    func endSession(notice: String? = nil) {
        logs.reset()
        SharedSettings.clearAccount()
        client = LensClient(baseURL: serverURL)
        me = nil
        datasets = []
        dataset = nil
        lock.enabled = false
        lock.isLocked = false
        signedOutNotice = notice
        phase = .signedOut
        WidgetCenter.shared.reloadAllTimelines()
        LensShortcuts.updateAppShortcutParameters()
    }

    /// Ends the session when the server no longer accepts it; other errors are left to the screen.
    func handle(_ error: any Error) {
        if error.lens.isUnauthorized, phase == .signedIn {
            endSession(notice: "Your session ended. Sign in again.")
        }
    }

    func setServer(_ url: URL) {
        serverURL = url
        SharedSettings.serverURL = url
        client = LensClient(baseURL: url)
    }

    // MARK: Navigation

    /// Opens the logs tab on a dataset with the given filters, from overview, patterns or an App Intent.
    func openLogs(dataset: String? = nil, search: String = "", levels: Set<LogLevel> = [], range: TimeRange? = nil) {
        if let dataset, datasets.isEmpty || datasets.contains(where: { $0.name == dataset }) {
            self.dataset = dataset
        }
        logs.apply(search: search, levels: levels, range: range)
        tab = .logs
    }
}

#if DEBUG
/// Launch arguments for UI tests and screenshots against the local mock server.
enum DebugLaunch {
    static func apply() {
        let args = UserDefaults.standard
        if args.bool(forKey: "LensResetState") {
            SharedSettings.clearAccount()
            SharedSettings.serverURL = SharedSettings.defaultServer
        }
        if let s = args.string(forKey: "LensServerURL"), let url = try? ServerAddress.parse(s, allowLocalHTTP: true) {
            SharedSettings.serverURL = url
        }
    }
}
#endif
