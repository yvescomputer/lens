import SwiftUI
import UIKit

@main
struct LensApp: App {
    @State private var model = AppModel()
    @Environment(\.scenePhase) private var scenePhase

    init() {
        Self.styleNavigationTitles()
    }

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(model)
                .task {
                    AppIntentBridge.shared.model = model
                    await model.start()
                    AppIntentBridge.shared.flush()
                }
        }
        .onChange(of: scenePhase) { _, phase in
            switch phase {
            case .background: model.lock.lockIfNeeded()
            case .active where model.lock.isLocked: Task { await model.lock.unlockAutomatically() }
            default: break
            }
        }
    }

    /// Navigation titles use Commit Mono, like the rest of the brand's headings.
    private static func styleNavigationTitles() {
        let large = UIFontMetrics(forTextStyle: .largeTitle).scaledFont(for: UIFont(name: "CommitMono-Bold", size: 30) ?? .boldSystemFont(ofSize: 30))
        let inline = UIFontMetrics(forTextStyle: .headline).scaledFont(for: UIFont(name: "CommitMono-Bold", size: 16) ?? .boldSystemFont(ofSize: 16))
        let bar = UINavigationBar.appearance()
        bar.largeTitleTextAttributes = [.font: large]
        bar.titleTextAttributes = [.font: inline]
    }
}

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ZStack {
            switch model.phase {
            case .launching:
                Theme.paper.ignoresSafeArea()
            case .signedOut:
                AuthFlow()
                    .transition(.opacity)
            case .signedIn:
                MainTabs()
                    .transition(.opacity)
            }
            if model.lock.isLocked {
                LockScreen(lock: model.lock)
                    .transition(.opacity)
            }
        }
        .animation(reduceMotion ? nil : .easeInOut(duration: 0.25), value: model.phase)
        .tint(Theme.ink)
    }
}

struct MainTabs: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var model = model
        TabView(selection: $model.tab) {
            Tab("Overview", systemImage: "square.grid.2x2", value: AppTab.overview) {
                OverviewView()
            }
            Tab("Logs", systemImage: "text.alignleft", value: AppTab.logs) {
                LogsView()
            }
            Tab("Patterns", systemImage: "square.stack.3d.up", value: AppTab.patterns) {
                PatternsView()
            }
            Tab("Monitors", systemImage: "waveform.path.ecg", value: AppTab.monitors) {
                MonitorsView()
            }
            Tab("Settings", systemImage: "gearshape", value: AppTab.settings) {
                SettingsView()
            }
        }
        .tabBarMinimizeBehavior(.onScrollDown)
    }
}
