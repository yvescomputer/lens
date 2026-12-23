package computer.yves.lens;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import ch.qos.logback.classic.LoggerContext;
import ch.qos.logback.classic.joran.JoranConfigurator;
import com.fasterxml.jackson.databind.JsonNode;
import computer.yves.lens.jul.LensHandler;
import java.io.ByteArrayInputStream;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.logging.LogRecord;
import java.util.logging.Logger;
import org.junit.jupiter.api.Test;
import org.slf4j.MarkerFactory;

class BridgeTest {
    @Test
    void javaUtilLogging() throws Exception {
        try (FakeServer server = new FakeServer()) {
            Lens lens = Lens.builder().url(server.url()).token("t").service("web").level(Level.DEBUG).build();
            Logger logger = Logger.getLogger("com.example.shop");
            logger.setUseParentHandlers(false);
            logger.setLevel(java.util.logging.Level.ALL);
            LensHandler handler = new LensHandler(lens);
            logger.addHandler(handler);
            logger.log(java.util.logging.Level.WARNING, "order {0} is late", 7);
            logger.log(java.util.logging.Level.SEVERE, "failed", new IllegalStateException("boom"));
            logger.finest("hidden");
            logger.fine("debug");
            handler.publish(own("jdk.httpclient.HttpClient"));
            handler.close();
            logger.info("after close");
            logger.removeHandler(handler);

            List<JsonNode> events = server.delivered();
            assertEquals(List.of("order 7 is late", "failed", "debug"), events.stream().map(e -> e.get("message").asText()).toList());
            assertEquals(List.of("warn", "error", "debug"), events.stream().map(e -> e.get("level").asText()).toList());
            assertEquals("com.example.shop", events.get(0).get("logger").asText());
            assertEquals("boom", events.get(1).at("/error/message").asText());
        }
    }

    private static LogRecord own(String logger) {
        LogRecord record = new LogRecord(java.util.logging.Level.SEVERE, "own traffic");
        record.setLoggerName(logger);
        return record;
    }

    @Test
    void logback() throws Exception {
        try (FakeServer server = new FakeServer()) {
            LoggerContext context = new LoggerContext();
            context.setMDCAdapter(new ch.qos.logback.classic.util.LogbackMDCAdapter());
            JoranConfigurator joran = new JoranConfigurator();
            joran.setContext(context);
            joran.doConfigure(new ByteArrayInputStream("""
                    <configuration>
                      <appender name="LENS" class="computer.yves.lens.logback.LensAppender">
                        <token>t</token>
                        <url>%s</url>
                        <service>web</service>
                        <redactKey>ssn</redactKey>
                      </appender>
                      <root level="info"><appender-ref ref="LENS"/></root>
                    </configuration>
                    """.formatted(server.url()).getBytes(StandardCharsets.UTF_8)));
            var logger = context.getLogger("com.example.shop");
            context.getMDCAdapter().put("trace_id", "4bf92f3577b34da6a3ce929d0e0e4736");
            logger.atWarn().addKeyValue("order", 7).addKeyValue("ssn", "1").addMarker(MarkerFactory.getMarker("AUDIT"))
                    .log("order {} is late", 7);
            logger.error("failed", new IllegalStateException("boom"));
            logger.debug("hidden");
            context.stop();

            List<JsonNode> events = server.delivered();
            assertEquals(2, events.size());
            JsonNode late = events.get(0);
            assertEquals("order 7 is late", late.get("message").asText());
            assertEquals("warn", late.get("level").asText());
            assertEquals("web", late.get("service").asText());
            assertEquals(7, late.get("order").intValue());
            assertEquals("[redacted]", late.get("ssn").asText());
            assertEquals("[\"AUDIT\"]", late.get("markers").toString());
            assertEquals("com.example.shop", late.get("logger").asText());
            assertEquals("4bf92f3577b34da6a3ce929d0e0e4736", late.get("trace_id").asText());
            assertEquals("java.lang.IllegalStateException", events.get(1).at("/error/type").asText());
        }
    }

    @Test
    void handlersPrintNothingWithoutToken() {
        try (Stderr stderr = new Stderr()) {
            LensHandler handler = new LensHandler(Lens.builder().build());
            LogRecord record = new LogRecord(java.util.logging.Level.SEVERE, "x");
            assertFalse(handler.isLoggable(record));
            handler.publish(record);
            assertTrue(stderr.text().isEmpty());
        }
    }
}
