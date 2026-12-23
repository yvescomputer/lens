package computer.yves.lens;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;
import static org.junit.jupiter.api.Assertions.fail;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.IOException;
import java.nio.file.Path;
import java.time.Duration;
import java.time.Instant;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.function.Consumer;
import java.util.stream.Stream;
import java.util.stream.StreamSupport;
import org.junit.jupiter.api.Disabled;
import org.junit.jupiter.api.DynamicTest;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestFactory;

/** Plays sdks/conformance/cases.json. */
class ConformanceTest {
    private static final JsonNode CASES = load();

    private static JsonNode load() {
        try {
            return FakeServer.JSON.readTree(Path.of("../../conformance/cases.json").toFile());
        } catch (IOException e) {
            throw new IllegalStateException(e);
        }
    }

    static class DemoError extends RuntimeException {
        private static final long serialVersionUID = 1L;

        DemoError(String message, Throwable cause) {
            super(message, cause);
        }
    }

    private static Lens logger(FakeServer server, JsonNode overrides) {
        ObjectNode config = CASES.get("defaults").deepCopy();
        if (overrides.isObject()) {
            config.setAll((ObjectNode) overrides);
        }
        Lens.Builder b = Lens.builder().url(server.url());
        config.fields().forEachRemaining(option -> {
            JsonNode v = option.getValue();
            switch (option.getKey()) {
                case "token" -> b.token(v.asText());
                case "dataset" -> b.dataset(v.asText());
                case "service" -> b.service(v.asText());
                case "env" -> b.env(v.asText());
                case "level" -> b.level(Level.valueOf(v.asText().toUpperCase(Locale.ROOT)));
                case "redact" -> {
                    if (v.isArray()) {
                        v.forEach(key -> b.redactKeys(key.asText()));
                    } else {
                        b.redact(v.asBoolean());
                    }
                }
                case "flush_interval_ms" -> b.flushInterval(Duration.ofMillis(v.asLong()));
                case "max_batch_events" -> b.maxBatchEvents(v.asInt());
                case "max_queue" -> b.maxQueue(v.asInt());
                case "retry_base_ms" -> b.retryBase(Duration.ofMillis(v.asLong()));
                case "close_timeout_ms" -> b.closeTimeout(Duration.ofMillis(v.asLong()));
                default -> fail("unknown config key " + option.getKey());
            }
        });
        return b.build();
    }

    /** Turns case data into Java values, for fields and for expectations. */
    private static Object build(JsonNode v) {
        if (v.isArray()) {
            List<Object> list = new ArrayList<>();
            v.forEach(item -> list.add(build(item)));
            return list;
        }
        if (!v.isObject()) {
            return FakeServer.JSON.convertValue(v, Object.class);
        }
        if (!v.has("$type")) {
            Map<String, Object> map = new LinkedHashMap<>();
            v.fields().forEachRemaining(e -> map.put(e.getKey(), build(e.getValue())));
            return map;
        }
        switch (v.get("$type").asText()) {
            case "error":
                return new DemoError(v.get("message").asText(), v.has("cause") ? (Throwable) build(v.get("cause")) : null);
            case "circular":
                Map<String, Object> loop = new LinkedHashMap<>();
                loop.put("id", build(v.get("id")));
                loop.put("self", loop);
                return loop;
            case "shared":
                Object shared = build(v.get("value"));
                return List.of(shared, shared);
            case "nan":
                return Double.NaN;
            case "inf":
                return Double.POSITIVE_INFINITY;
            case "-inf":
                return Double.NEGATIVE_INFINITY;
            case "date":
                return OffsetDateTime.parse(v.get("value").asText()).withOffsetSameInstant(ZoneOffset.ofHours(1));
            case "bytes":
                return new byte[v.get("size").asInt()];
            case "throws":
                return new Object() {
                    @Override
                    public String toString() {
                        throw new IllegalStateException("no");
                    }
                };
            case "repeat":
                return v.get("value").asText().repeat(v.get("count").asInt()) + v.path("suffix").asText();
            case "list":
                return Collections.nCopies(v.get("count").asInt(), build(v.get("value")));
            case "nest":
                Object leaf = v.has("leaf") ? build(v.get("leaf")) : 1;
                for (int i = 0; i < v.get("depth").asInt(); i++) {
                    leaf = Map.of("n", leaf);
                }
                return leaf;
            default:
                return fail("unknown $type " + v);
        }
    }

    @SuppressWarnings("unchecked")
    private static Map<String, Object> fields(JsonNode v) {
        return (Map<String, Object>) build(v);
    }

    static void compare(String path, Object want, JsonNode got) {
        if (want instanceof Map<?, ?> map && map.containsKey("$match")) {
            match(path, map, got);
        } else if (want instanceof Map<?, ?> map) {
            assertTrue(got.isObject(), path + " is not an object");
            Set<Object> keys = new HashSet<>(map.keySet());
            got.fieldNames().forEachRemaining(key -> assertTrue(keys.remove(key), path + "." + key + " is not expected"));
            keys.removeIf(key -> map.get(key) instanceof Map<?, ?> m && "stack".equals(m.get("$match")));
            assertEquals(Set.of(), keys, path + " misses keys");
            got.fields().forEachRemaining(e -> compare(path + "." + e.getKey(), map.get(e.getKey()), e.getValue()));
        } else if (want instanceof List<?> list) {
            assertTrue(got.isArray() && got.size() == list.size(), path + " is not a list of " + list.size());
            for (int i = 0; i < list.size(); i++) {
                compare(path + "[" + i + "]", list.get(i), got.get(i));
            }
        } else if (want instanceof Number n) {
            assertTrue(got.isNumber() && got.doubleValue() == n.doubleValue(), path + ": want " + n + ", got " + got);
        } else {
            assertEquals(want, FakeServer.JSON.convertValue(got, Object.class), path);
        }
    }

    private static void match(String path, Map<?, ?> m, JsonNode got) {
        String text = got.asText();
        boolean ok = switch ((String) m.get("$match")) {
            case "type_name" -> text.matches("(.*[.:\\\\/$])?" + m.get("value"));
            case "stack" -> got.isTextual() && !text.isEmpty();
            case "time" -> text.endsWith("Z")
                    && Instant.parse(text).toEpochMilli() == Instant.parse((String) m.get("value")).toEpochMilli();
            case "number" -> got.isNumber() && got.asLong() >= ((Number) m.get("min")).longValue()
                    && got.asLong() <= ((Number) m.get("max")).longValue();
            default -> false;
        };
        assertTrue(ok, path + ": " + got + " does not match " + m);
    }

    private static void checkIdAndTime(JsonNode event, Set<String> seen) {
        String id = event.path("_id").asText();
        assertTrue(id.matches("[0-9A-Za-z_-]{16,64}") && seen.add(id), "bad _id " + id);
        Duration age = Duration.between(Instant.parse(event.path("_time").asText()), Instant.now()).abs();
        assertTrue(age.toSeconds() < 60, "bad _time");
    }

    private static Stream<JsonNode> stream(JsonNode list) {
        return StreamSupport.stream(list.spliterator(), false);
    }

    @TestFactory
    Stream<DynamicTest> events() {
        return stream(CASES.get("events")).map(c -> DynamicTest.dynamicTest(c.get("name").asText(), () -> playEvents(c)));
    }

    private static void playEvents(JsonNode c) throws IOException {
        try (FakeServer server = new FakeServer(); Lens root = logger(server, c.path("config"))) {
            for (JsonNode call : c.get("calls")) {
                List<Lens.Scope> scopes = new ArrayList<>();
                call.path("context").forEach(f -> scopes.add(0, Lens.scope(fields(f))));
                Lens log = root;
                for (JsonNode f : call.path("with")) {
                    log = log.with(fields(f));
                }
                write(log, call.get("level").asText(), call.get("message").asText(), call.has("fields") ? build(call.get("fields")) : null);
                scopes.forEach(Lens.Scope::close);
            }
            root.flush();
            List<JsonNode> events = server.delivered();
            assertEquals(c.get("expect").size(), events.size());
            Set<String> seen = new HashSet<>();
            for (int i = 0; i < events.size(); i++) {
                ObjectNode event = (ObjectNode) events.get(i);
                checkIdAndTime(event, seen);
                compare("event", build(c.get("expect").get(i)), event.remove(List.of("_id", "_time")));
            }
        }
    }

    /** Calls the public method of the level, not log(). */
    @SuppressWarnings("unchecked")
    private static void write(Lens log, String level, String message, Object fields) {
        Consumer<String> plain;
        java.util.function.BiConsumer<String, Map<String, ?>> withFields;
        java.util.function.BiConsumer<String, Throwable> withError;
        switch (level) {
            case "trace" -> {
                plain = log::trace;
                withFields = log::trace;
                withError = log::trace;
            }
            case "debug" -> {
                plain = log::debug;
                withFields = log::debug;
                withError = log::debug;
            }
            case "info" -> {
                plain = log::info;
                withFields = log::info;
                withError = log::info;
            }
            case "warn" -> {
                plain = log::warn;
                withFields = log::warn;
                withError = log::warn;
            }
            case "error" -> {
                plain = log::error;
                withFields = log::error;
                withError = log::error;
            }
            default -> {
                plain = log::fatal;
                withFields = log::fatal;
                withError = log::fatal;
            }
        }
        if (fields == null) {
            plain.accept(message);
        } else if (fields instanceof Throwable error) {
            withError.accept(message, error);
        } else {
            withFields.accept(message, (Map<String, ?>) fields);
        }
    }

    @Test
    void redactionKeys() throws IOException {
        try (FakeServer server = new FakeServer(); Lens log = logger(server, CASES.path("none"))) {
            Map<String, Object> fields = new LinkedHashMap<>();
            Map<String, Object> want = new LinkedHashMap<>(
                    Map.of("level", "info", "message", "keys", "service", "conformance", "env", "test"));
            CASES.at("/redaction_keys/redacted").forEach(key -> {
                fields.put(key.asText(), 1);
                want.put(key.asText(), "[redacted]");
            });
            CASES.at("/redaction_keys/kept").forEach(key -> {
                fields.put(key.asText(), 1);
                want.put(key.asText(), 1);
            });
            log.info("keys", fields);
            log.flush();
            compare("event", want, ((ObjectNode) server.delivered().get(0)).remove(List.of("_id", "_time")));
        }
    }

    @Test
    @Disabled("the Java SDK has no trace context helpers, tracing agents put the ids into the MDC")
    void traceparent() {}

    @TestFactory
    Stream<DynamicTest> transport() {
        return stream(CASES.get("transport")).map(c -> DynamicTest.dynamicTest(c.get("name").asText(), () -> playTransport(c)));
    }

    private static void playTransport(JsonNode c) throws Exception {
        try (Stderr stderr = new Stderr(); FakeServer server = new FakeServer(c.path("server"))) {
            Lens log = logger(server, c.path("config"));
            int next = 0;
            for (JsonNode step : c.get("steps")) {
                long start = System.nanoTime();
                for (int i = 0; i < step.path("log").asInt(); i++) {
                    Map<String, Object> fields = new LinkedHashMap<>(Map.of("n", next++));
                    if (step.has("size")) {
                        fields.put("pad", "a".repeat(step.get("size").asInt()));
                    }
                    log.info("m", fields);
                }
                if (step.has("flush")) {
                    log.flush();
                }
                if (step.has("close")) {
                    log.close();
                }
                if (step.has("wait_delivered")) {
                    while (server.delivered().size() < step.get("wait_delivered").asInt() && System.nanoTime() - start < 5e9) {
                        Thread.sleep(5);
                    }
                }
                double ms = (System.nanoTime() - start) / 1e6;
                assertTrue(ms <= step.path("within_ms").asDouble(Double.MAX_VALUE), step + " took " + ms + " ms");
            }
            log.close();
            checkTransport(c.get("expect"), server, stderr);
        }
    }

    private static void checkTransport(JsonNode expect, FakeServer server, Stderr stderr) {
        List<FakeServer.Request> requests = server.requests();
        assertEquals(List.of(), server.invalid());
        int lost = 0;
        for (JsonNode report : server.droppedReports()) {
            checkIdAndTime(report, new HashSet<>());
            lost += report.get("dropped").asInt();
            compare("lens.dropped",
                    Map.of("level", "warn", "message", "lens.dropped", "service", "conformance", "env", "test", "dropped",
                            report.get("dropped").asInt()),
                    ((ObjectNode) report).remove(List.of("_id", "_time")));
        }
        assertEquals(expect.path("dropped").asInt(0), lost, "dropped");
        expect.fields().forEachRemaining(e -> {
            JsonNode v = e.getValue();
            switch (e.getKey()) {
                case "requests" -> assertEquals(v.asInt(), requests.size(), "requests");
                case "min_requests" -> assertTrue(requests.size() >= v.asInt(), "requests: " + requests.size());
                case "delivered" -> {
                    List<Integer> want = new ArrayList<>();
                    for (int n = v.get(0).asInt(); n < v.get(1).asInt(); n++) {
                        want.add(n);
                    }
                    assertEquals(want, server.delivered().stream().map(d -> d.get("n").asInt()).toList());
                }
                case "dropped" -> { }
                case "max_batch_events" -> requests.forEach(r -> assertTrue(r.events().size() <= v.asInt()));
                case "max_batch_bytes" -> requests.forEach(r -> assertTrue(r.bytes() <= v.asInt()));
                case "same_ids" -> requests.forEach(r -> assertEquals(ids(requests.get(0)), ids(r)));
                case "min_gap_ms" -> assertTrue((requests.get(1).nanos() - requests.get(0).nanos()) / 1e6 >= v.asDouble());
                case "headers" -> requests.forEach(r -> {
                    assertEquals("POST", r.method());
                    assertEquals("/v1/ingest/app", r.path());
                    assertEquals("Bearer lens_test_token", r.headers().get("Authorization"));
                    assertEquals("application/x-ndjson", r.headers().get("Content-Type"));
                    assertEquals("gzip", r.headers().get("Content-Encoding"));
                    assertEquals("lens-java/" + Lens.VERSION, r.headers().get("User-Agent"));
                });
                case "warnings" -> assertEquals(v.asInt(), stderr.warnings(), stderr.text());
                default -> fail("unknown expectation " + e.getKey());
            }
        });
        assertFalse(stderr.text().contains("lens_test_token"), "the token was printed");
    }

    private static List<String> ids(FakeServer.Request r) {
        return r.events().stream().map(event -> event.get("_id").asText()).toList();
    }
}
