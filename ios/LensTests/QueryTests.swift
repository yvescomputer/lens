import Foundation
import Testing
@testable import Lens

struct SearchInputTests {
    @Test(arguments: [
        ("", SearchInput.empty),
        ("   ", .empty),
        ("timeout", .text("timeout")),
        ("payment provider timeout", .text("payment provider timeout")),
        ("user signed in", .text("user signed in")),
        ("level == \"error\"", .filter("level == \"error\"")),
        ("http.status >= 500", .filter("http.status >= 500")),
        ("path startswith \"/api\" and duration_ms > 100", .filter("path startswith \"/api\" and duration_ms > 100")),
        ("message has \"timeout\" or x", .filter("message has \"timeout\" or x")),
        ("isnotnull(trace_id)", .filter("isnotnull(trace_id)")),
        ("| summarize count() by service", .pipeline("| summarize count() by service")),
        ("['web'] | take 5", .full("['web'] | take 5")),
        ("web | where level == \"error\"", .full("web | where level == \"error\"")),
    ])
    func classify(input: String, expected: SearchInput) {
        #expect(SearchInput(input) == expected)
    }

    @Test func operatorsInsideQuotesAreText() {
        #expect(SearchInput("\"a == b\"") == .text("\"a == b\""))
    }
}

struct LogQueryTests {
    @Test func emptySearchListsNewestFirst() {
        #expect(LogQuery(dataset: "web").lql == "['web'] | sort by _time desc")
    }

    @Test func textBecomesSearch() {
        let q = LogQuery(dataset: "web", search: "say \"hi\"\\now")
        #expect(q.lql == #"['web'] | search "say \"hi\"\\now" | sort by _time desc"#)
    }

    @Test func quickFiltersAreSortedAndStable() {
        let q = LogQuery(dataset: "web", search: "", levels: [.fatal, .error], services: ["worker", "api"])
        #expect(q.lql == #"['web'] | where level in ("error", "fatal") | where service in ("api", "worker") | sort by _time desc"#)
    }

    @Test func filterExpressionBecomesWhere() {
        let q = LogQuery(dataset: "web", search: "http.status >= 500", levels: [.warn])
        #expect(q.lql == #"['web'] | where http.status >= 500 | where level in ("warn") | sort by _time desc"#)
    }

    @Test func pipelineGetsSortOnlyWhenItDoesNotReshape() {
        #expect(LogQuery(dataset: "web", search: "| where x > 1").lql == "['web'] | where x > 1 | sort by _time desc")
        #expect(LogQuery(dataset: "web", search: "| summarize count() by service").lql == "['web'] | summarize count() by service")
        #expect(LogQuery(dataset: "web", search: "| top 5 by duration_ms").lql == "['web'] | top 5 by duration_ms")
    }

    @Test func fullQueryGetsFiltersAfterTheSource() {
        let q = LogQuery(dataset: "web", search: "['api'] | summarize count() by bin(_time, 5m)", levels: [.error])
        #expect(q.lql == #"['api'] | where level in ("error") | summarize count() by bin(_time, 5m)"#)
    }

    @Test func pipesInsideStringsDoNotSplit() {
        #expect(LQL.stages(#"['web'] | where m == "a | b" | take 1"#) == ["['web']", #"where m == "a | b""#, "take 1"])
        #expect(LQL.stages("['odd|name'] | take 1") == ["['odd|name']", "take 1"])
    }

    @Test func tailFilter() {
        #expect(LogQuery(dataset: "web").tailFilter == nil)
        #expect(LogQuery(dataset: "web", search: "timeout").tailFilter == #"message contains "timeout""#)
        #expect(LogQuery(dataset: "web", search: "status >= 500 or slow", levels: [.error]).tailFilter == #"level in ("error") and (status >= 500 or slow)"#)
        #expect(LogQuery(dataset: "web", search: "| summarize count()", services: ["api"]).tailFilter == #"service in ("api")"#)
        #expect(SearchInput("| take 5").allowsTail == false)
    }

    @Test func fieldNames() {
        #expect(LQL.field("http.status") == "http.status")
        #expect(LQL.field("odd key") == "['odd key']")
        #expect(LQL.field("it's") == #"['it\'s']"#)
    }

    @Test func literals() {
        #expect(JSONValue.string("a\"b").lqlLiteral == #""a\"b""#)
        #expect(JSONValue.int(500).lqlLiteral == "500")
        #expect(JSONValue.double(1.5).lqlLiteral == "1.5")
        #expect(JSONValue.bool(true).lqlLiteral == "true")
        #expect(LQL.quote("tab\there\nline") == #""tab\there\nline""#)
    }

    @Test func patternFilterEscapesRegex() {
        let json = #"{"template":"GET /a.b?x=<*> in <*> ms","count":3}"#
        let p = try! JSONDecoder.lens.decode(Pattern.self, from: Data(json.utf8))
        #expect(PatternsView.filter(for: p) == #"message matches regex "^GET /a\\.b\\?x=.* in .* ms$""#)
    }
}

struct TimeRangeTests {
    @Test func relativeStrings() {
        #expect(TimeRange.last(.m15).start == "now-15m")
        #expect(TimeRange.last(.h24).start == "now-24h")
        #expect(TimeRange.last(.d7).start == "now-7d")
        #expect(TimeRange.last(.h1).end == "now")
    }

    @Test func absoluteStrings() {
        let a = Date(timeIntervalSince1970: 1_766_448_000)
        let r = TimeRange.between(a, a.addingTimeInterval(90))
        #expect(r.start == "2025-12-23T00:00:00.000Z")
        #expect(r.end == "2025-12-23T00:01:30.000Z")
        #expect(r.duration == 90)
    }

    @Test(arguments: [
        (TimeRange.Preset.m15, "30s"), (.h1, "1m"), (.h6, "10m"), (.h24, "30m"), (.d7, "3h"), (.d30, "12h"),
    ])
    func bins(preset: TimeRange.Preset, bin: String) {
        #expect(TimeRange.last(preset).bin == bin)
    }

    @Test func spans() {
        #expect(SpanText.seconds("5m") == 300)
        #expect(SpanText.seconds("1h") == 3600)
        #expect(SpanText.seconds("2d") == 172_800)
        #expect(SpanText.seconds("m") == nil)
        #expect(SpanText.seconds("5x") == nil)
        #expect(SpanText.isValid("30s", minimum: 60) == false)
    }
}

struct RFC3339Tests {
    @Test func parsesServerForms() {
        let base = Date(timeIntervalSince1970: 1_766_491_387)
        #expect(RFC3339.parse("2025-12-23T12:03:07Z") == base)
        let ms = try! #require(RFC3339.parse("2025-12-23T12:03:07.412Z"))
        #expect(abs(ms.timeIntervalSince(base) - 0.412) < 0.0001)
        let ns = try! #require(RFC3339.parse("2025-12-23T12:03:07.123456789Z"))
        #expect(abs(ns.timeIntervalSince(base) - 0.123456789) < 0.000001)
        #expect(RFC3339.parse("2025-12-23T13:03:07+01:00") == base)
        let offsetFraction = try! #require(RFC3339.parse("2025-12-23T07:03:07.5-05:00"))
        #expect(abs(offsetFraction.timeIntervalSince(base) - 0.5) < 0.0001)
    }

    @Test func rejectsJunk() {
        #expect(RFC3339.parse("") == nil)
        #expect(RFC3339.parse("yesterday") == nil)
        #expect(RFC3339.parse("2025-12-23") == nil)
        #expect(RFC3339.parse("2025-12-23T12:03:07.Z") == nil)
    }

    @Test func roundTrip() {
        let d = Date(timeIntervalSince1970: 1_766_491_387.25)
        #expect(RFC3339.parse(RFC3339.string(d)) == d)
    }
}

struct FormatTests {
    @Test func counts() {
        #expect(Format.count(0) == "0")
        #expect(Format.month("2026-12", locale: Locale(identifier: "en_US")) == "December 2026")
        #expect(Format.month("2026-13") == "2026-13")
        #expect(Format.month("this month") == "this month")
        #expect(Format.count(9_999) == "9,999")
        #expect(Format.count(12_345) == "12.3k")
        #expect(Format.count(250_000) == "250k")
        #expect(Format.count(4_500_000) == "4.5M")
        #expect(Format.count(1_200_000_000) == "1.2B")
    }

    @Test func bytes() {
        #expect(Format.bytes(512) == "512 B")
        #expect(Format.bytes(1_500) == "1.5 KB")
        #expect(Format.bytes(1_840_000_000) == "1.8 GB")
        #expect(Format.bytes(5_000_000_000) == "5 GB")
    }

    @Test func ago() {
        let now = Date()
        #expect(Format.ago(now.addingTimeInterval(-3), now: now) == "just now")
        #expect(Format.ago(now.addingTimeInterval(-45), now: now) == "45s ago")
        #expect(Format.ago(now.addingTimeInterval(-600), now: now) == "10m ago")
        #expect(Format.ago(now.addingTimeInterval(-7200), now: now) == "2h ago")
        #expect(Format.ago(now.addingTimeInterval(-3 * 86400), now: now) == "3d ago")
    }

    @Test func logTimeAndFullTime() {
        let d = Date(timeIntervalSince1970: 1_766_491_387.412)
        let utc = TimeZone(identifier: "UTC")!
        #expect(Format.fullTime(d, timeZone: utc) == "2025-12-23 12:03:07.412 +00:00")
        #expect(Format.logTime(d).hasSuffix(".412"))
    }

    @Test func percentAndNumbers() {
        #expect(Format.percent(0.25) == "25%")
        #expect(Format.percent(0.0004) == "<0.1%")
        #expect(Format.number(1234) == "1,234")
        #expect(Format.number(1.5) == "1.5")
    }
}

struct ServerAddressTests {
    @Test func acceptsHTTPSOrigins() throws {
        #expect(try ServerAddress.parse("https://lens.example.com", allowLocalHTTP: false).absoluteString == "https://lens.example.com")
        #expect(try ServerAddress.parse("  Lens.Example.com/ ", allowLocalHTTP: false).absoluteString == "https://lens.example.com")
        #expect(try ServerAddress.parse("https://lens.example.com:8443", allowLocalHTTP: false).absoluteString == "https://lens.example.com:8443")
    }

    @Test func rejectsTheRest() {
        #expect(throws: ServerAddress.Problem.empty) { try ServerAddress.parse(" ", allowLocalHTTP: true) }
        #expect(throws: ServerAddress.Problem.insecure) { try ServerAddress.parse("http://lens.example.com", allowLocalHTTP: true) }
        #expect(throws: ServerAddress.Problem.insecure) { try ServerAddress.parse("http://localhost:8080", allowLocalHTTP: false) }
        #expect(throws: ServerAddress.Problem.hasCredentials) { try ServerAddress.parse("https://a:b@lens.example.com", allowLocalHTTP: false) }
        #expect(throws: ServerAddress.Problem.hasPathOrQuery) { try ServerAddress.parse("https://lens.example.com/app", allowLocalHTTP: false) }
        #expect(throws: ServerAddress.Problem.hasPathOrQuery) { try ServerAddress.parse("https://lens.example.com?x=1", allowLocalHTTP: false) }
        #expect(throws: ServerAddress.Problem.notAURL) { try ServerAddress.parse("ftp://lens.example.com", allowLocalHTTP: true) }
    }

    @Test func localHTTPOnlyWhenAllowed() throws {
        #expect(try ServerAddress.parse("http://127.0.0.1:8787", allowLocalHTTP: true).absoluteString == "http://127.0.0.1:8787")
        #expect(try ServerAddress.parse("http://localhost:8787", allowLocalHTTP: true).absoluteString == "http://localhost:8787")
    }
}
