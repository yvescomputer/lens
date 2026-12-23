import CoreGraphics
import SwiftUI
import Testing
@testable import Lens

struct LoupeTests {
    private func near(_ a: CGRect, _ b: CGRect, _ tolerance: CGFloat = 0.01) -> Bool {
        abs(a.minX - b.minX) < tolerance && abs(a.minY - b.minY) < tolerance
            && abs(a.width - b.width) < tolerance && abs(a.height - b.height) < tolerance
    }

    @Test func circleArcsMatchTheBrandGeometry() {
        // brand/README.md: body radius 22 at (27, 35), glass radius 14 at (24, 32).
        let body = SVGPath.parse("M5 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0z")
        #expect(near(body.boundingRect, CGRect(x: 5, y: 13, width: 44, height: 44)))
        let glass = SVGPath.parse("M10 32a14 14 0 1 0 28 0a14 14 0 1 0-28 0z")
        #expect(near(glass.boundingRect, CGRect(x: 10, y: 18, width: 28, height: 28)))
        #expect(body.contains(CGPoint(x: 27, y: 35)))
        #expect(!body.contains(CGPoint(x: 4, y: 35)))
    }

    @Test func evenOddLeavesTheGlassOpen() {
        let ring = SVGPath.parse("M5 35a22 22 0 1 0 44 0a22 22 0 1 0-44 0zM10 32a14 14 0 1 0 28 0a14 14 0 1 0-28 0z")
        #expect(!ring.contains(CGPoint(x: 24, y: 32), eoFill: true))
        #expect(ring.contains(CGPoint(x: 45, y: 35), eoFill: true))
    }

    @Test func ellipticalArcsAndAbsoluteCommands() {
        // The asleep body: a 23 x 22 half ellipse, straight sides and rounded bottom corners.
        let asleep = SVGPath.parse("M4 39a23 22 0 0 1 46 0v7a14 14 0 0 1-14 14H18A14 14 0 0 1 4 46z")
        #expect(near(asleep.boundingRect, CGRect(x: 4, y: 17, width: 46, height: 43)))
    }

    @Test func relativeLinesAndRepeatedCoordinates() {
        let z = SVGPath.parse("M51 9h8l-8 10h8")
        #expect(near(z.boundingRect, CGRect(x: 51, y: 9, width: 8, height: 10)))
        let feet = SVGPath.parse("M13 60a5 5 0 0 1 5-5v-5h7v10zM30 60a5 5 0 0 1 5-5v-5h7v10z")
        #expect(near(feet.boundingRect, CGRect(x: 13, y: 50, width: 29, height: 10)))
        let pair = SVGPath.parse("M0 0 10 0 10 10")
        #expect(near(pair.boundingRect, CGRect(x: 0, y: 0, width: 10, height: 10)))
    }

    @Test(arguments: Loupe.Mood.allCases)
    func everyMoodHasABodyInsideTheGrid(mood: Loupe.Mood) {
        let parts = LoupeShapes.parts(for: mood)
        #expect(parts[.body] != nil)
        #expect(parts[.tail]?.count == 2)
        let grid = CGRect(x: 0, y: 0, width: 64, height: 64)
        for shape in parts.values.flatMap({ $0 }) {
            #expect(grid.contains(shape.path.boundingRect))
        }
    }
}
