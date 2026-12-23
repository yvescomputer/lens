import SwiftUI
import UIKit

/// The Lens palette: monochrome ink on paper, plus three colours that only ever mean
/// something about data (error, warn, ok).
enum Theme {
    static let ink = Color(light: 0x0A0A0A, dark: 0xFAFAFA)
    static let paper = Color(light: 0xFAFAFA, dark: 0x0A0A0A)
    /// Raised surfaces such as cards and grouped rows.
    static let surface = Color(light: 0xFFFFFF, dark: 0x161616)
    static let line = Color(light: 0xE4E4E4, dark: 0x262626)
    static let secondary = Color(light: 0x5C5C5C, dark: 0xA3A3A3)
    static let tertiary = Color(light: 0x8A8A8A, dark: 0x6E6E6E)

    static let error = Color(light: 0xC62828, dark: 0xFF6B6B)
    static let warn = Color(light: 0xA15C00, dark: 0xF5B041)
    static let ok = Color(light: 0x2E7D32, dark: 0x5FD38D)

    static func color(for level: LogLevel?) -> Color {
        switch level {
        case .error, .fatal: error
        case .warn: warn
        case .info: ink
        default: secondary
        }
    }

    static func color(for state: MonitorState) -> Color {
        switch state {
        case .firing, .error: error
        case .ok: ok
        case .pending: secondary
        }
    }
}

extension Color {
    init(light: UInt32, dark: UInt32) {
        self.init(uiColor: UIColor { traits in
            let hex = traits.userInterfaceStyle == .dark ? dark : light
            return UIColor(red: CGFloat((hex >> 16) & 0xFF) / 255, green: CGFloat((hex >> 8) & 0xFF) / 255,
                           blue: CGFloat(hex & 0xFF) / 255, alpha: 1)
        })
    }
}

/// Commit Mono for headings, labels, numbers and logs. Scales with Dynamic Type.
enum Mono {
    static func font(_ style: Font.TextStyle, weight: Font.Weight = .regular) -> Font {
        let name = weight == .bold || weight == .semibold || weight == .heavy ? "CommitMono-Bold" : "CommitMono-Regular"
        return .custom(name, size: size(for: style), relativeTo: style)
    }

    static func size(for style: Font.TextStyle) -> CGFloat {
        switch style {
        case .largeTitle: 30
        case .title: 24
        case .title2: 20
        case .title3: 18
        case .headline: 15
        case .body: 15
        case .callout: 14
        case .subheadline: 13
        case .footnote: 12
        case .caption: 11
        case .caption2: 10
        default: 15
        }
    }
}

extension View {
    func mono(_ style: Font.TextStyle = .body, weight: Font.Weight = .regular) -> some View {
        font(Mono.font(style, weight: weight))
    }
}
