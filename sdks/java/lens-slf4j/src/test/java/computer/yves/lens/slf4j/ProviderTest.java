package computer.yves.lens.slf4j;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import computer.yves.lens.FakeServer;
import computer.yves.lens.Lens;
import computer.yves.lens.Level;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.slf4j.MDC;
import org.slf4j.MarkerFactory;

class ProviderTest {
    @Test
    void writesToLens() throws Exception {
        try (FakeServer server = new FakeServer();
                Lens lens = Lens.builder().url(server.url()).token("t").service("web").level(Level.INFO).build()) {
            LensLoggers.use(lens);
            Logger logger = LoggerFactory.getLogger("com.example.shop");
            assertEquals(LensSlf4jLogger.class, logger.getClass());
            assertFalse(logger.isDebugEnabled());
            assertTrue(logger.isInfoEnabled());

            try (var closing = MDC.putCloseable("request_id", "r1")) {
                logger.warn("order {} of {}", 7, "ann");
            }
            logger.error(MarkerFactory.getMarker("AUDIT"), "failed {}", 1, new IllegalStateException("boom"));
            logger.atInfo().addKeyValue("password", "hunter2").addKeyValue("total", 9.5).setCause(new RuntimeException("c")).log("fluent {}", 1);
            logger.debug("hidden");
            logger.atDebug().log("hidden");
            lens.flush();

            List<JsonNode> events = server.delivered();
            assertEquals(List.of("order 7 of ann", "failed 1", "fluent 1"), events.stream().map(e -> e.get("message").asText()).toList());
            assertEquals(List.of("warn", "error", "info"), events.stream().map(e -> e.get("level").asText()).toList());
            assertEquals("r1", events.get(0).get("request_id").asText());
            assertEquals("com.example.shop", events.get(0).get("logger").asText());
            assertFalse(events.get(1).has("request_id"));
            assertEquals("boom", events.get(1).at("/error/message").asText());
            assertEquals("[\"AUDIT\"]", events.get(1).get("markers").toString());
            assertEquals("[redacted]", events.get(2).get("password").asText());
            assertEquals(9.5, events.get(2).get("total").asDouble());
            assertEquals("c", events.get(2).at("/error/message").asText());
        }
    }

    @Test
    void levelNames() {
        assertEquals(Level.INFO, LensLoggers.level(null));
        assertEquals(Level.INFO, LensLoggers.level("loud"));
        assertEquals(Level.DEBUG, LensLoggers.level(" debug "));
    }
}
