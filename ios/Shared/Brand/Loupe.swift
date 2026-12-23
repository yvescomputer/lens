import SwiftUI

/// Loupe, the Lens mascot. The geometry is copied verbatim from `web/src/brand/shapes.ts`,
/// which `brand/build.py` writes; after the brand changes, copy the new path strings into
/// `LoupeShapes` below. Shapes sit on a 64 x 64 grid. Filled shapes use the even-odd rule so
/// the glass and the pupil highlight stay holes; the closed eye of `asleep` is cut out of the body.
struct Loupe: View {
    enum Mood: String, CaseIterable, Sendable {
        case idle, searching, alert, happy, asleep
    }

    var mood: Mood = .idle
    var size: CGFloat = 64

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        TimelineView(.animation(minimumInterval: 1 / 20, paused: reduceMotion || !animates)) { timeline in
            Canvas { context, canvasSize in
                let t = reduceMotion ? 0 : timeline.date.timeIntervalSinceReferenceDate
                context.scaleBy(x: canvasSize.width / 64, y: canvasSize.height / 64)
                draw(in: &context, time: t)
            }
        }
        .frame(width: size, height: size)
        .foregroundStyle(Theme.ink)
        .accessibilityHidden(true)
    }

    private var animates: Bool {
        mood == .idle || mood == .searching || mood == .asleep
    }

    private func draw(in context: inout GraphicsContext, time: TimeInterval) {
        let ink = GraphicsContext.Shading.foreground
        let parts = LoupeShapes.parts(for: mood)
        context.drawLayer { c in
            for part in LoupeShapes.Part.allCases {
                guard let shapes = parts[part] else { continue }
                var layer = c
                switch part {
                case .pupil:
                    // Idle blinks every few seconds; searching looks around inside the glass.
                    if mood == .idle {
                        let phase = time.truncatingRemainder(dividingBy: 4.2)
                        if phase < 0.16 {
                            layer.translateBy(x: 0, y: 31)
                            layer.scaleBy(x: 1, y: 0.12)
                            layer.translateBy(x: 0, y: -31)
                        }
                    } else if mood == .searching {
                        layer.translateBy(x: sin(time * 1.6) * 2.5 + 2.5, y: -abs(sin(time * 0.8)) * 2)
                    }
                case .z:
                    layer.translateBy(x: 0, y: -CGFloat((time * 0.5).truncatingRemainder(dividingBy: 1)) * 2)
                    layer.opacity = 1 - (time * 0.5).truncatingRemainder(dividingBy: 1) * 0.6
                case .eye where mood == .asleep:
                    layer.blendMode = .destinationOut
                default:
                    break
                }
                for shape in shapes {
                    if let width = shape.width {
                        layer.stroke(shape.path, with: ink, style: StrokeStyle(lineWidth: width, lineCap: shape.roundCap ? .round : .butt, lineJoin: .round))
                    } else {
                        layer.fill(shape.path, with: ink, style: FillStyle(eoFill: true))
                    }
                }
            }
        }
    }
}

/// The mood geometry from `web/src/brand/shapes.ts`.
enum LoupeShapes {
    /// Drawing order: later parts paint over earlier ones.
    enum Part: CaseIterable, Sendable {
        case tail, feet, body, pupil, eye, ticks, z
    }

    struct Shape: Sendable {
        let path: Path
        /// Stroke width; without it the shape is filled.
        let width: CGFloat?
        let roundCap: Bool

        init(_ d: String, width: CGFloat? = nil, round: Bool = false) {
            path = SVGPath.parse(d)
            self.width = width
            roundCap = round
        }
    }

    static func parts(for mood: Loupe.Mood) -> [Part: [Shape]] {
        switch mood {
        case .idle: idle
        case .searching: searching
        case .alert: alert
        case .happy: happy
        case .asleep: asleep
        }
    }

    private static let standingFeet = [Shape("M13 60a5 5 0 0 1 5-5v-5h7v10zM30 60a5 5 0 0 1 5-5v-5h7v10z")]

    static let idle: [Part: [Shape]] = [
        .tail: [Shape("M40 22L50 12", width: 5), Shape("M50 12L57 5", width: 8, round: true)],
        .feet: standingFeet,
        .body: [Shape("M5 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0zM10 32a14 14 0 1 0 28 0a14 14 0 1 0-28 0z")],
        .pupil: [Shape("M13 31a8 8 0 1 0 16 0a8 8 0 1 0-16 0zM15.5 28a2.5 2.5 0 1 0 5.0 0a2.5 2.5 0 1 0-5.0 0z")],
    ]

    static let searching: [Part: [Shape]] = [
        .tail: [Shape("M44 36H52", width: 5), Shape("M53 36H60", width: 8, round: true)],
        .feet: [Shape("M10 60a5 5 0 0 1 5-5v-1h7v6zM27 60a5 5 0 0 1 5-5v-5h7v10z")],
        .body: [Shape("M2 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0zM7 38a14 14 0 1 0 28 0a14 14 0 1 0-28 0z")],
        .pupil: [Shape("M7 40a8 8 0 1 0 16 0a8 8 0 1 0-16 0zM9.5 37a2.5 2.5 0 1 0 5.0 0a2.5 2.5 0 1 0-5.0 0z")],
    ]

    static let alert: [Part: [Shape]] = [
        .tail: [Shape("M41 21L47 11.4", width: 5), Shape("M47 11.4L50 6", width: 8, round: true)],
        .feet: standingFeet,
        .body: [Shape("M5 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0zM9 32a15 15 0 1 0 30 0a15 15 0 1 0-30 0z")],
        .pupil: [Shape("M19 32a5 5 0 1 0 10 0a5 5 0 1 0-10 0z")],
        .ticks: [Shape("M8.5 13L3.5 8", width: 5, round: true), Shape("M18 8.5L16 3", width: 5, round: true)],
    ]

    static let happy: [Part: [Shape]] = [
        .tail: [Shape("M41 23L51 15.5", width: 5), Shape("M51 15.5L59 9.5", width: 8, round: true)],
        .feet: standingFeet,
        .body: [Shape("M5 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0zM10 32a14 14 0 1 0 28 0a14 14 0 1 0-28 0z")],
        .eye: [Shape("M17 34.5a7 7 0 0 1 14 0", width: 5, round: true)],
    ]

    static let asleep: [Part: [Shape]] = [
        .tail: [Shape("M42 56H53", width: 5), Shape("M52 56H59", width: 8, round: true)],
        .body: [Shape("M4 39a23 22 0 0 1 46 0v7a14 14 0 0 1-14 14H18A14 14 0 0 1 4 46z")],
        .eye: [Shape("M13 40a11 11 0 0 0 20 0", width: 5, round: true)],
        .z: [Shape("M51 9h8l-8 10h8", width: 5, round: true)],
    ]
}

/// Reads SVG path data (`M L H V C Q A Z`, absolute and relative) into a SwiftUI `Path`.
/// Arcs become cubic curves, at most a quarter turn each.
enum SVGPath {
    static func parse(_ d: String) -> Path {
        var path = Path()
        var tokens = Tokens(d)
        var current = CGPoint.zero
        var start = CGPoint.zero
        var command: Character = "M"

        while let next = tokens.nextCommand(default: command) {
            command = next
            let relative = command.isLowercase
            func point() -> CGPoint? {
                guard let x = tokens.number(), let y = tokens.number() else { return nil }
                return relative ? CGPoint(x: current.x + x, y: current.y + y) : CGPoint(x: x, y: y)
            }
            switch command.uppercased().first! {
            case "M":
                guard let p = point() else { return path }
                path.move(to: p)
                current = p
                start = p
                // Further pairs after a move are lines.
                command = relative ? "l" : "L"
            case "L":
                guard let p = point() else { return path }
                path.addLine(to: p)
                current = p
            case "H":
                guard let x = tokens.number() else { return path }
                current = CGPoint(x: relative ? current.x + x : x, y: current.y)
                path.addLine(to: current)
            case "V":
                guard let y = tokens.number() else { return path }
                current = CGPoint(x: current.x, y: relative ? current.y + y : y)
                path.addLine(to: current)
            case "C":
                guard let c1 = point(), let c2 = point(), let p = point() else { return path }
                path.addCurve(to: p, control1: c1, control2: c2)
                current = p
            case "Q":
                guard let c = point(), let p = point() else { return path }
                path.addQuadCurve(to: p, control: c)
                current = p
            case "A":
                guard let rx = tokens.number(), let ry = tokens.number(), let rotation = tokens.number(),
                      let large = tokens.flag(), let sweep = tokens.flag(), let p = point() else { return path }
                addArc(to: &path, from: current, to: p, rx: rx, ry: ry, rotation: rotation, large: large, sweep: sweep)
                current = p
            case "Z":
                path.closeSubpath()
                current = start
            default:
                return path
            }
        }
        return path
    }

    /// Endpoint to centre conversion from the SVG specification, appendix B.2.4.
    private static func addArc(to path: inout Path, from p0: CGPoint, to p1: CGPoint, rx: CGFloat, ry: CGFloat,
                               rotation: CGFloat, large: Bool, sweep: Bool) {
        var rx = abs(rx), ry = abs(ry)
        guard rx > 0, ry > 0, p0 != p1 else {
            path.addLine(to: p1)
            return
        }
        let phi = rotation * .pi / 180
        let cosPhi = cos(phi), sinPhi = sin(phi)
        let dx = (p0.x - p1.x) / 2, dy = (p0.y - p1.y) / 2
        let x1 = cosPhi * dx + sinPhi * dy
        let y1 = -sinPhi * dx + cosPhi * dy
        let lambda = (x1 * x1) / (rx * rx) + (y1 * y1) / (ry * ry)
        if lambda > 1 {
            rx *= lambda.squareRoot()
            ry *= lambda.squareRoot()
        }
        let num = rx * rx * ry * ry - rx * rx * y1 * y1 - ry * ry * x1 * x1
        let den = rx * rx * y1 * y1 + ry * ry * x1 * x1
        var factor = (max(0, num) / den).squareRoot()
        if large == sweep { factor = -factor }
        let cx1 = factor * rx * y1 / ry
        let cy1 = -factor * ry * x1 / rx
        let cx = cosPhi * cx1 - sinPhi * cy1 + (p0.x + p1.x) / 2
        let cy = sinPhi * cx1 + cosPhi * cy1 + (p0.y + p1.y) / 2

        func angle(_ ux: CGFloat, _ uy: CGFloat, _ vx: CGFloat, _ vy: CGFloat) -> CGFloat {
            let a = atan2(ux * vy - uy * vx, ux * vx + uy * vy)
            return a
        }
        let theta1 = angle(1, 0, (x1 - cx1) / rx, (y1 - cy1) / ry)
        var delta = angle((x1 - cx1) / rx, (y1 - cy1) / ry, (-x1 - cx1) / rx, (-y1 - cy1) / ry)
        if !sweep && delta > 0 { delta -= 2 * .pi }
        if sweep && delta < 0 { delta += 2 * .pi }

        let segments = max(1, Int((abs(delta) / (.pi / 2)).rounded(.up)))
        let step = delta / CGFloat(segments)
        let k = 4 / 3 * tan(step / 4)
        func ellipsePoint(_ t: CGFloat) -> CGPoint {
            let x = rx * cos(t), y = ry * sin(t)
            return CGPoint(x: cx + cosPhi * x - sinPhi * y, y: cy + sinPhi * x + cosPhi * y)
        }
        func derivative(_ t: CGFloat) -> CGPoint {
            let x = -rx * sin(t), y = ry * cos(t)
            return CGPoint(x: cosPhi * x - sinPhi * y, y: sinPhi * x + cosPhi * y)
        }
        var t = theta1
        for i in 0..<segments {
            let t2 = t + step
            let a = ellipsePoint(t), b = ellipsePoint(t2)
            let da = derivative(t), db = derivative(t2)
            let end = i == segments - 1 ? p1 : b
            path.addCurve(to: end,
                          control1: CGPoint(x: a.x + k * da.x, y: a.y + k * da.y),
                          control2: CGPoint(x: b.x - k * db.x, y: b.y - k * db.y))
            t = t2
        }
    }

    private struct Tokens {
        let chars: [Character]
        var index = 0

        init(_ s: String) { chars = Array(s) }

        mutating func skipSeparators() {
            while index < chars.count, chars[index] == " " || chars[index] == "," || chars[index].isNewline || chars[index] == "\t" {
                index += 1
            }
        }

        /// The next command letter, or the previous command repeated when numbers follow.
        mutating func nextCommand(default previous: Character) -> Character? {
            skipSeparators()
            guard index < chars.count else { return nil }
            let c = chars[index]
            if c.isLetter && c != "e" && c != "E" {
                index += 1
                return c
            }
            return previous
        }

        mutating func number() -> CGFloat? {
            skipSeparators()
            var text = ""
            var seenDot = false
            var seenExp = false
            while index < chars.count {
                let c = chars[index]
                if c.isNumber {
                    text.append(c)
                } else if (c == "-" || c == "+") && (text.isEmpty || text.last == "e" || text.last == "E") {
                    text.append(c)
                } else if c == "." && !seenDot && !seenExp {
                    seenDot = true
                    text.append(c)
                } else if (c == "e" || c == "E") && !seenExp && !text.isEmpty {
                    seenExp = true
                    text.append(c)
                } else {
                    break
                }
                index += 1
            }
            return Double(text).map { CGFloat($0) }
        }

        /// Arc flags may be written without separators, as in `a5 5 0 1 0` or `a5 5 0 10`.
        mutating func flag() -> Bool? {
            skipSeparators()
            guard index < chars.count else { return nil }
            let c = chars[index]
            guard c == "0" || c == "1" else { return nil }
            index += 1
            return c == "1"
        }
    }
}

#Preview {
    HStack {
        ForEach(Loupe.Mood.allCases, id: \.self) { Loupe(mood: $0, size: 64) }
    }
    .padding()
}
