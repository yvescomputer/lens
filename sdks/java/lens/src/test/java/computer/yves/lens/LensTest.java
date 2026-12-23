package computer.yves.lens;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import java.math.BigDecimal;
import java.math.BigInteger;
import java.nio.file.Path;
import java.time.Duration;
import java.time.Instant;
import java.time.LocalDate;
import java.time.ZoneOffset;
import java.time.ZonedDateTime;
import java.time.format.DateTimeFormatter;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.function.Consumer;
import org.junit.jupiter.api.Test;

class LensTest {
    private static Lens.Builder to(FakeServer server) {
        return Lens.builder().url(server.url()).token("lens_test_token");
    }

    private static List<JsonNode> record(Consumer<Lens> body) throws Exception {
        try (FakeServer server = new FakeServer(); Lens log = to(server).build()) {
            body.accept(log);
            log.flush();
            return server.delivered();
        }
    }

    private record Address(String city, String apiKey) {}

    private record Order(int id, Address address, List<String> tags, Optional<String> note) {}

    /** Its text form would show the secret, so it must not be used when a part fails. */
    private record Broken(String password) {
        @Override
        public String password() {
            throw new IllegalStateException("no");
        }
    }

    private static final class Endless {
        @Override
        public String toString() {
            return "x" + this;
        }
    }

    @Test
    void javaValues() throws Exception {
        List<Object> loop = new ArrayList<>();
        loop.add(loop);
        Map<String, Object> fields = Lens.fields(
                "order", new Order(7, new Address("Bern", "x"), List.of("a"), Optional.empty()), "broken", new Broken("hunter2"),
                "endless", new Endless(), "loop", loop, "ints", new int[] {1, 2}, "chr", 'c', "level", Level.WARN,
                "big", BigInteger.ONE.shiftLeft(70), "u64", BigInteger.ONE.shiftLeft(64).subtract(BigInteger.ONE),
                "dec", new BigDecimal("1.50"), "f32", 0.1f, "small", 1e-9, "day", LocalDate.of(2026, 1, 2),
                "sql", new java.util.Date(0), "took", Duration.ofMillis(1500), "path", Path.of("a", "b"),
                "half", "a\ud83c", "nokey", null, 5, "number key", "input_tokens", Double.NaN, "odd");
        JsonNode e = record(log -> log.info("java", fields)).get(0);
        ConformanceTest.compare("order", Map.of("id", 7, "address", Map.of("city", "Bern", "apiKey", "[redacted]"), "tags", List.of("a")),
                ((com.fasterxml.jackson.databind.node.ObjectNode) e.get("order")).without("note"));
        assertEquals("[unserializable]", e.get("broken").asText());
        assertEquals("[unserializable]", e.get("endless").asText());
        assertEquals("[\"[circular]\"]", e.get("loop").toString());
        assertEquals("[1,2]", e.get("ints").toString());
        assertEquals("c", e.get("chr").asText());
        assertEquals("WARN", e.get("field_level").asText());
        assertEquals("1180591620717411303424", e.get("big").textValue());
        assertEquals("18446744073709551615", e.get("u64").toString());
        assertEquals(1.5, e.get("dec").doubleValue());
        assertEquals("0.1", e.get("f32").toString());
        assertEquals(1e-9, e.get("small").doubleValue());
        assertEquals("2026-01-02", e.get("day").asText());
        assertEquals("1970-01-01T00:00:00Z", e.get("sql").asText());
        assertEquals("PT1.5S", e.get("took").asText());
        assertEquals("a/b", e.get("path").asText());
        assertEquals("a\ufffd", e.get("half").asText());
        assertTrue(e.get("nokey").isNull() && e.get("odd").isNull());
        assertEquals("number key", e.get("5").asText());
        assertEquals("[redacted]", e.get("input_tokens").asText());
    }

    /** Every list holds the one before three times. */
    @Test
    void hugeObjectGraphsAreCut() throws Exception {
        List<?> graph = java.util.Collections.nCopies(1000, 1);
        for (int i = 0; i < 7; i++) {
            graph = List.of(graph, graph, Map.of("again", graph));
        }
        List<?> huge = graph;
        String json = record(log -> log.info("huge", Map.of("graph", huge))).get(0).get("graph").toString();
        assertTrue(json.contains("[too big]") && json.length() < 200_000, "length " + json.length());
    }

    @Test
    void causesAreLimited() throws Exception {
        Exception error = new Exception("root");
        for (int i = 0; i < 8; i++) {
            error = new Exception("e" + i, error);
        }
        Exception last = error;
        JsonNode e = record(log -> log.error("x", last)).get(0).get("error");
        int errors = 0;
        for (; !e.isMissingNode(); e = e.path("cause")) {
            errors++;
        }
        assertEquals(6, errors);
    }

    @Test
    void scopesStayInTheirThreadAndCanBeCarried() throws Exception {
        ExecutorService other = Executors.newSingleThreadExecutor();
        List<JsonNode> events = record(log -> {
            try (var scope = Lens.scope(Map.of("request_id", "r1"))) {
                Runnable carried = Lens.wrap(() -> log.info("carried"));
                other.submit(() -> log.info("plain")).get();
                other.submit(carried).get();
                other.submit(() -> log.info("after")).get();
                assertEquals(7, Lens.wrap(() -> 7).call());
            } catch (Exception e) {
                throw new AssertionError(e);
            }
            log.info("outside");
        });
        other.shutdown();
        assertEquals(List.of("", "r1", "", ""), events.stream().map(e -> e.path("request_id").asText()).toList());
    }

    @Test
    void consoleWithoutToken() {
        try (Stderr stderr = new Stderr()) {
            Lens log = Lens.builder().service("web").build();
            assertFalse(log.isSending());
            log.warn("careful", Map.of("password", "hunter2"));
            log.flush();
            log.close();
            assertTrue(stderr.text().matches("[0-9:.]{12} WARN  careful \\{\"service\":\"web\",\"password\":\"\\[redacted]\"}\n"), stderr.text());
        }
    }

    @Test
    void badConfigFallsBackToTheConsole() {
        for (String[] bad : new String[][] {{"not a url", "t"}, {"ftp://example.com", "t"}, {"https://example.com", "secret\nvalue"}}) {
            try (Stderr stderr = new Stderr()) {
                Lens log = Lens.builder().url(bad[0]).token(bad[1]).build();
                assertFalse(log.isSending());
                assertEquals(1, stderr.warnings());
                assertFalse(stderr.text().contains("secret"));
            }
        }
    }

    @Test
    void nothingThrows() throws Exception {
        Map<String, Object> hostile = new java.util.HashMap<>() {
            private static final long serialVersionUID = 1L;

            @Override
            public Set<Entry<String, Object>> entrySet() {
                throw new java.util.ConcurrentModificationException();
            }
        };
        List<JsonNode> events = record(log -> {
            log.info(null, (Map<String, ?>) null);
            log.error("no error", (Throwable) null);
            log.info("hostile", hostile);
        });
        assertEquals(3, events.size());
        assertEquals("", events.get(0).get("message").asText());
        assertTrue(events.get(2).has("lens_error"));
    }

    @Test
    void closeInAnInterruptedThreadStillDelivers() throws Exception {
        try (FakeServer server = new FakeServer()) {
            Lens log = to(server).flushInterval(Duration.ofMinutes(1)).build();
            log.info("last words");
            Thread.currentThread().interrupt();
            log.close();
            assertTrue(Thread.interrupted());
            assertEquals(1, server.delivered().size());
        }
    }

    @Test
    void flushHasADeadline() throws Exception {
        try (FakeServer server = new FakeServer(FakeServer.JSON.readTree("[{\"hang\":true}]"));
                Lens log = to(server).closeTimeout(Duration.ofMillis(100)).build()) {
            log.info("x");
            assertFalse(log.flush(Duration.ofMillis(100)));
        }
    }

    @Test
    void retryAfter() {
        assertEquals(3000, Transport.retryAfter("3"));
        assertEquals(60_000, Transport.retryAfter("3600"));
        assertEquals(-1, Transport.retryAfter(""));
        assertEquals(-1, Transport.retryAfter("soon"));
        String date = DateTimeFormatter.RFC_1123_DATE_TIME.format(ZonedDateTime.now(ZoneOffset.UTC).plusSeconds(20));
        assertTrue(Transport.retryAfter(date) > 15_000 && Transport.retryAfter(date) <= 20_000);
        assertEquals(0, Transport.retryAfter("Tue, 01 Jan 2019 00:00:00 GMT"));
    }

    /** Eight threads, 100,000 events: none is lost, none is doubled, each thread's order is kept. */
    @Test
    void load() throws Exception {
        int threads = 8;
        int each = 12_500;
        try (FakeServer server = new FakeServer(); Lens log = to(server).maxQueue(threads * each).build()) {
            ExecutorService pool = Executors.newFixedThreadPool(threads);
            long start = System.nanoTime();
            for (int t = 0; t < threads; t++) {
                Lens bound = log.with(Map.of("thread", t));
                pool.submit(() -> {
                    for (int n = 0; n < each; n++) {
                        bound.info("request handled", Map.of("n", n, "path", "/api/orders", "status", 200, "duration_ms", 12.5));
                    }
                });
            }
            pool.shutdown();
            assertTrue(pool.awaitTermination(60, TimeUnit.SECONDS));
            long logged = System.nanoTime();
            log.flush();
            long flushed = System.nanoTime();
            System.out.printf("load: %d events logged in %d ms, delivered after %d ms%n", threads * each, (logged - start) / 1_000_000,
                    (flushed - start) / 1_000_000);
            Map<Integer, Integer> next = new LinkedHashMap<>();
            Set<String> ids = new HashSet<>();
            for (JsonNode e : server.delivered()) {
                assertTrue(ids.add(e.get("_id").asText()));
                int expected = next.merge(e.get("thread").asInt(), 1, Integer::sum) - 1;
                assertEquals(expected, e.get("n").asInt());
            }
            assertEquals(threads * each, ids.size());
        }
    }

    /** Run by {@link #theEndOfTheJvmSendsTheLastEvents}. */
    public static final class Forgetful {
        public static void main(String[] args) {
            Lens.builder().url(args[0]).flushInterval(Duration.ofMinutes(1)).build().info("no close", Map.of("at", Instant.now()));
        }
    }

    @Test
    void theEndOfTheJvmSendsTheLastEvents() throws Exception {
        try (FakeServer server = new FakeServer()) {
            ProcessBuilder java = new ProcessBuilder(Path.of(System.getProperty("java.home"), "bin", "java").toString(), "-cp",
                    System.getProperty("java.class.path"), Forgetful.class.getName(), server.url()).inheritIO();
            java.environment().put("LENS_TOKEN", "from_env");
            java.environment().put("LENS_DATASET", "my data");
            assertEquals(0, java.start().waitFor());
            assertEquals(1, server.delivered().size());
            assertEquals("/v1/ingest/my%20data", server.requests().get(0).path());
            assertEquals("Bearer from_env", server.requests().get(0).headers().get("Authorization"));
        }
    }
}
