package computer.yves.lens;

import java.net.http.HttpClient;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.time.format.DateTimeFormatter;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.concurrent.Callable;

/**
 * Writes structured logs to Lens.
 *
 * <pre>{@code
 * try (Lens log = Lens.create()) { // token from LENS_TOKEN
 *     log.info("user signed in", Map.of("user_id", 42));
 * }
 * }</pre>
 *
 * <p>Logging never waits for the network and never throws. Without a token, events are printed to stderr.
 * Instances are safe for use by many threads. Create one per process.
 */
public final class Lens implements AutoCloseable {
    /** The SDK version sent in the User-Agent header. */
    public static final String VERSION = "0.1.0";

    private static final DateTimeFormatter CONSOLE_TIME = DateTimeFormatter.ofPattern("HH:mm:ss.SSS").withZone(ZoneOffset.UTC);
    private static final ThreadLocal<Map<String, Object>> CONTEXT = new ThreadLocal<>();

    /** Shared by a logger and everything derived from it with {@link #with}. */
    private record Core(Map<String, Object> base, Level minimum, Redactor redactor) {}

    private final Core core;
    private final Transport transport; // null without a token
    private final Map<String, Object> bound;

    private Lens(Core core, Transport transport, Map<String, Object> bound) {
        this.core = core;
        this.transport = transport;
        this.bound = bound;
    }

    /** A logger configured by the environment: LENS_TOKEN, LENS_DATASET, LENS_URL, LENS_SERVICE and LENS_ENV. */
    public static Lens create() {
        return builder().build();
    }

    public static Builder builder() {
        return new Builder();
    }

    /**
     * Fields from alternating keys and values. Unlike {@code Map.of} it allows null values.
     *
     * <pre>{@code log.info("paid", Lens.fields("order", 7, "coupon", null)); }</pre>
     */
    public static Map<String, Object> fields(Object... keysAndValues) {
        Map<String, Object> fields = new LinkedHashMap<>();
        for (int i = 0; i < keysAndValues.length; i += 2) {
            fields.put(String.valueOf(keysAndValues[i]), i + 1 < keysAndValues.length ? keysAndValues[i + 1] : null);
        }
        return fields;
    }

    /** A logger that adds the fields to every event. This one is unchanged. */
    public Lens with(Map<String, ?> fields) {
        return new Lens(core, transport, merge(List.of(bound, copy(fields))));
    }

    // Scoped fields

    /** Ends a scope of context fields. */
    public interface Scope extends AutoCloseable {
        @Override
        void close();
    }

    /**
     * Adds fields to every event logged by this thread, by any logger, until the scope is closed.
     *
     * <pre>{@code
     * try (var scope = Lens.scope(Map.of("request_id", id))) {
     *     handle(request);
     * }
     * }</pre>
     */
    public static Scope scope(Map<String, ?> fields) {
        Map<String, Object> outer = CONTEXT.get();
        CONTEXT.set(merge(List.of(orEmpty(outer), copy(fields))));
        return () -> restore(outer);
    }

    /** Carries the current scope to the thread that runs the task. */
    public static Runnable wrap(Runnable task) {
        Map<String, Object> captured = CONTEXT.get();
        return () -> {
            Map<String, Object> outer = CONTEXT.get();
            restore(captured);
            try {
                task.run();
            } finally {
                restore(outer);
            }
        };
    }

    /** Carries the current scope to the thread that runs the task. */
    public static <T> Callable<T> wrap(Callable<T> task) {
        Map<String, Object> captured = CONTEXT.get();
        return () -> {
            Map<String, Object> outer = CONTEXT.get();
            restore(captured);
            try {
                return task.call();
            } finally {
                restore(outer);
            }
        };
    }

    private static void restore(Map<String, Object> fields) {
        if (fields == null) {
            CONTEXT.remove();
        } else {
            CONTEXT.set(fields);
        }
    }

    // Logging

    public void trace(String message) {
        log(Level.TRACE, message, null);
    }

    public void trace(String message, Map<String, ?> fields) {
        log(Level.TRACE, message, fields);
    }

    public void trace(String message, Throwable error) {
        log(Level.TRACE, message, error(error));
    }

    public void debug(String message) {
        log(Level.DEBUG, message, null);
    }

    public void debug(String message, Map<String, ?> fields) {
        log(Level.DEBUG, message, fields);
    }

    public void debug(String message, Throwable error) {
        log(Level.DEBUG, message, error(error));
    }

    public void info(String message) {
        log(Level.INFO, message, null);
    }

    public void info(String message, Map<String, ?> fields) {
        log(Level.INFO, message, fields);
    }

    public void info(String message, Throwable error) {
        log(Level.INFO, message, error(error));
    }

    public void warn(String message) {
        log(Level.WARN, message, null);
    }

    public void warn(String message, Map<String, ?> fields) {
        log(Level.WARN, message, fields);
    }

    public void warn(String message, Throwable error) {
        log(Level.WARN, message, error(error));
    }

    public void error(String message) {
        log(Level.ERROR, message, null);
    }

    public void error(String message, Map<String, ?> fields) {
        log(Level.ERROR, message, fields);
    }

    /** To log an error with other fields, put it under the key {@code error}. */
    public void error(String message, Throwable error) {
        log(Level.ERROR, message, error(error));
    }

    /** Logs at level fatal. It does not end the program. */
    public void fatal(String message) {
        log(Level.FATAL, message, null);
    }

    /** Logs at level fatal. It does not end the program. */
    public void fatal(String message, Map<String, ?> fields) {
        log(Level.FATAL, message, fields);
    }

    /** Logs at level fatal. It does not end the program. */
    public void fatal(String message, Throwable error) {
        log(Level.FATAL, message, error(error));
    }

    private static Map<String, Object> error(Throwable error) {
        return error == null ? null : Map.of("error", error);
    }

    public void log(Level level, String message, Map<String, ?> fields) {
        if (isEnabled(level)) {
            log(Instant.now(), level, message, fields);
        }
    }

    /** Logs something that happened at another time. For bridges from other logging libraries. */
    public void log(Instant at, Level level, String message, Map<String, ?> fields) {
        if (!isEnabled(level)) {
            return;
        }
        try {
            Encoder.Event event = encode(at, level, message, merge(List.of(core.base, orEmpty(CONTEXT.get()), bound, copy(fields))));
            if (transport != null) {
                transport.enqueue(event.bytes());
            } else {
                print(at, level, message, event);
            }
        } catch (RuntimeException e) {
            Transport.warn("an event could not be encoded: " + e.getClass().getName());
        }
    }

    private Encoder.Event encode(Instant at, Level level, String message, Map<String, Object> fields) {
        return Encoder.encode(core.redactor, at, level, message == null ? "" : message, fields);
    }

    private static void print(Instant at, Level level, String message, Encoder.Event event) {
        String fields = event.fields();
        System.err.println(CONSOLE_TIME.format(at) + " " + String.format("%-5s", level) + " " + message
                + (fields.isEmpty() ? "" : " " + fields));
    }

    /** Whether events of this level are kept. */
    public boolean isEnabled(Level level) {
        return level.compareTo(core.minimum) >= 0;
    }

    /** Whether events go to a server. False without a token, then they are printed to stderr. */
    public boolean isSending() {
        return transport != null;
    }

    /** Waits until every event logged before the call is delivered or dropped, or the thread is interrupted. */
    public void flush() {
        flush(Duration.ofNanos(Long.MAX_VALUE));
    }

    /** Like {@link #flush()}, but returns false when the time is over first. */
    public boolean flush(Duration timeout) {
        if (transport == null) {
            return true;
        }
        try {
            return transport.flush(timeout);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return false;
        }
    }

    /**
     * Sends what is queued, waiting at most {@link Builder#closeTimeout}, and stops the background thread.
     * Later calls on this logger and its children do nothing.
     */
    @Override
    public void close() {
        if (transport != null) {
            transport.close();
        }
    }

    private static Map<String, Object> orEmpty(Map<String, Object> fields) {
        return fields == null ? Map.of() : fields;
    }

    /** The caller may change its map in another thread. Then the event goes out without these fields. */
    private static Map<String, Object> copy(Map<String, ?> fields) {
        if (fields == null) {
            return Map.of();
        }
        try {
            Map<String, Object> copy = new LinkedHashMap<>();
            for (Map.Entry<?, ?> e : ((Map<?, ?>) fields).entrySet()) {
                copy.put(String.valueOf(e.getKey()), e.getValue());
            }
            return copy;
        } catch (RuntimeException e) {
            return Map.of("lens_error", "the fields could not be read");
        }
    }

    private static Map<String, Object> merge(List<Map<String, Object>> all) {
        Map<String, Object> merged = new LinkedHashMap<>();
        all.forEach(merged::putAll);
        return merged;
    }

    /** Configures a logger. Every setting is optional. */
    public static final class Builder {
        private String token;
        private String dataset;
        private String url;
        private String service;
        private String env;
        private Level level = Level.TRACE;
        private boolean redact = true;
        private final List<String> redactKeys = new ArrayList<>();
        Duration flushInterval = Duration.ofSeconds(1);
        int maxBatchEvents = 500;
        int maxQueue = 10_000;
        Duration retryBase = Duration.ofMillis(500);
        Duration closeTimeout = Duration.ofSeconds(5);
        HttpClient httpClient;

        private Builder() {}

        /** Default LENS_TOKEN. Without one, events are printed to stderr and nothing is sent. */
        public Builder token(String token) {
            this.token = token;
            return this;
        }

        /** Default LENS_DATASET, then {@code default}. */
        public Builder dataset(String dataset) {
            this.dataset = dataset;
            return this;
        }

        /** Default LENS_URL, then {@code https://lens.yves.computer}. */
        public Builder url(String url) {
            this.url = url;
            return this;
        }

        /** Default LENS_SERVICE. */
        public Builder service(String service) {
            this.service = service;
            return this;
        }

        /** Default LENS_ENV. */
        public Builder env(String env) {
            this.env = env;
            return this;
        }

        /** The lowest level that is sent. Default {@link Level#TRACE}. */
        public Builder level(Level level) {
            this.level = Objects.requireNonNullElse(level, Level.TRACE);
            return this;
        }

        /** Adds keys to the built-in redaction. They match the whole key, in any case. */
        public Builder redactKeys(String... keys) {
            redactKeys.addAll(List.of(keys));
            return this;
        }

        /** Pass false to send every value as it is. */
        public Builder redact(boolean redact) {
            this.redact = redact;
            return this;
        }

        /** How long an event waits for others. Default 1 s. */
        public Builder flushInterval(Duration interval) {
            this.flushInterval = positive(interval, flushInterval);
            return this;
        }

        /** Default 500. */
        public Builder maxBatchEvents(int events) {
            this.maxBatchEvents = events > 0 ? events : maxBatchEvents;
            return this;
        }

        /** Default 10,000. When the queue is full, the oldest event is dropped and counted. */
        public Builder maxQueue(int events) {
            this.maxQueue = events > 0 ? events : maxQueue;
            return this;
        }

        /** The first retry delay, it doubles each time. Default 500 ms. */
        public Builder retryBase(Duration delay) {
            this.retryBase = positive(delay, retryBase);
            return this;
        }

        /** How long {@link Lens#close()} and the end of the JVM wait for the last events. Default 5 s. */
        public Builder closeTimeout(Duration timeout) {
            this.closeTimeout = positive(timeout, closeTimeout);
            return this;
        }

        /** Replaces the default client, for proxies or custom TLS. Leave redirects off, they could carry the token away. */
        public Builder httpClient(HttpClient client) {
            this.httpClient = client;
            return this;
        }

        private static Duration positive(Duration value, Duration otherwise) {
            return value == null || value.isNegative() || value.isZero() ? otherwise : value;
        }

        public Lens build() {
            Map<String, Object> base = new LinkedHashMap<>();
            String serviceName = or(service, "LENS_SERVICE", "");
            if (!serviceName.isEmpty()) {
                base.put("service", serviceName);
            }
            String envName = or(env, "LENS_ENV", "");
            if (!envName.isEmpty()) {
                base.put("env", envName);
            }
            Core core = new Core(base, level, new Redactor(redact, redactKeys));
            Lens console = new Lens(core, null, Map.of());
            String secret = or(token, "LENS_TOKEN", "");
            if (secret.isEmpty()) {
                return console;
            }
            try {
                Transport transport = new Transport(this, secret, or(url, "LENS_URL", "https://lens.yves.computer"),
                        or(dataset, "LENS_DATASET", "default"), n -> console.encode(Instant.now(), Level.WARN, "lens.dropped",
                                merge(List.of(base, Map.of("dropped", n)))).bytes());
                return new Lens(core, transport, Map.of());
            } catch (IllegalArgumentException e) {
                Transport.warn("the URL or token is not valid, events are only printed here"); // e could contain the token
                return console;
            }
        }

        private static String or(String value, String variable, String otherwise) {
            if (value == null || value.isBlank()) {
                value = System.getenv(variable);
            }
            return value == null || value.isBlank() ? otherwise : value.strip();
        }
    }
}
