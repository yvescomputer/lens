import Testing
@testable import Lens

struct SSEParserTests {
    private func parse(_ chunks: [String]) -> [SSEMessage] {
        var p = SSEParser()
        return chunks.flatMap { p.feed(Array($0.utf8)) }
    }

    @Test func singleEvent() {
        let out = parse(["event: log\ndata: {\"a\":1}\n\n"])
        #expect(out == [SSEMessage(event: "log", data: "{\"a\":1}", id: nil)])
    }

    @Test func eventSplitAcrossChunksAnywhere() {
        let text = "event: log\ndata: hello\n\nevent: log\ndata: world\n\n"
        let bytes = Array(text.utf8)
        for cut in 1..<bytes.count {
            var p = SSEParser()
            let out = p.feed(bytes[..<cut]) + p.feed(bytes[cut...])
            #expect(out.map(\.data) == ["hello", "world"], "cut at \(cut)")
        }
    }

    @Test func commentsAreHeartbeatsOnly() {
        let out = parse([": heartbeat\n\n", ": connected\n", "data: x\n\n"])
        #expect(out.map(\.data) == ["x"])
    }

    @Test func crlfAndCrLineEndings() {
        #expect(parse(["event: log\r\ndata: a\r\n\r\n"]).map(\.data) == ["a"])
        #expect(parse(["data: b\r\r"]).map(\.data) == ["b"])
        // A CRLF split between chunks is still one line end.
        #expect(parse(["data: c\r", "\n\r\n"]).map(\.data) == ["c"])
    }

    @Test func multiLineDataJoinsWithNewline() {
        #expect(parse(["data: one\ndata: two\n\n"]).first?.data == "one\ntwo")
    }

    @Test func defaultsAndFields() {
        let out = parse(["id: 7\ndata:no-space\nretry: 100\n\n"])
        #expect(out == [SSEMessage(event: "message", data: "no-space", id: "7")])
    }

    @Test func noDispatchWithoutBlankLine() {
        #expect(parse(["event: log\ndata: pending\n"]).isEmpty)
    }

    @Test func eventWithoutDataIsIgnored() {
        #expect(parse(["event: ping\n\n"]).isEmpty)
    }

    @Test func utf8SplitInsideACharacter() {
        let bytes = Array("data: héllo 🔍\n\n".utf8)
        var p = SSEParser()
        let out = p.feed(bytes[..<8]) + p.feed(bytes[8...])
        #expect(out.first?.data == "héllo 🔍")
    }
}
