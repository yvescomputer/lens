package computer.yves.lens.slf4j;

import computer.yves.lens.Lens;
import java.time.Instant;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.slf4j.MDC;
import org.slf4j.Marker;
import org.slf4j.event.KeyValuePair;
import org.slf4j.event.Level;
import org.slf4j.event.LoggingEvent;
import org.slf4j.helpers.LegacyAbstractLogger;
import org.slf4j.helpers.MessageFormatter;
import org.slf4j.spi.LoggingEventAware;

/** One SLF4J logger. MDC entries and key-value pairs become fields, a last throwable argument becomes the error. */
final class LensSlf4jLogger extends LegacyAbstractLogger implements LoggingEventAware {
    private static final long serialVersionUID = 1L;

    LensSlf4jLogger(String name) {
        this.name = name;
    }

    @Override
    protected String getFullyQualifiedCallerName() {
        return null; // only for loggers that report the calling line
    }

    @Override
    protected void handleNormalizedLoggingCall(Level level, Marker marker, String pattern, Object[] arguments, Throwable error) {
        write(Instant.now(), level, pattern, arguments, error, marker == null ? List.of() : List.of(marker), List.of());
    }

    @Override
    public void log(LoggingEvent event) {
        if (!enabled(event.getLevel())) {
            return;
        }
        Instant at = event.getTimeStamp() > 0 ? Instant.ofEpochMilli(event.getTimeStamp()) : Instant.now();
        write(at, event.getLevel(), event.getMessage(), event.getArgumentArray(), event.getThrowable(), event.getMarkers(),
                event.getKeyValuePairs());
    }

    private void write(Instant at, Level level, String pattern, Object[] arguments, Throwable error, List<Marker> markers,
            List<KeyValuePair> pairs) {
        Map<String, Object> fields = new LinkedHashMap<>();
        Map<String, String> mdc = MDC.getCopyOfContextMap();
        if (mdc != null) {
            fields.putAll(mdc);
        }
        fields.put("logger", name);
        fields.put("thread", Thread.currentThread().getName());
        if (markers != null && !markers.isEmpty()) {
            fields.put("markers", markers.stream().map(Marker::getName).toList());
        }
        if (pairs != null) {
            pairs.forEach(pair -> fields.put(pair.key, pair.value));
        }
        if (error != null) {
            fields.put("error", error);
        }
        // Survives arguments whose toString() throws.
        String message = MessageFormatter.basicArrayFormat(pattern, arguments);
        LensLoggers.current().log(at, lens(level), message, fields);
    }

    private static computer.yves.lens.Level lens(Level level) {
        return computer.yves.lens.Level.valueOf(level.name());
    }

    private static boolean enabled(Level level) {
        Lens lens = LensLoggers.current();
        return lens.isEnabled(lens(level));
    }

    @Override
    public boolean isTraceEnabled() {
        return enabled(Level.TRACE);
    }

    @Override
    public boolean isDebugEnabled() {
        return enabled(Level.DEBUG);
    }

    @Override
    public boolean isInfoEnabled() {
        return enabled(Level.INFO);
    }

    @Override
    public boolean isWarnEnabled() {
        return enabled(Level.WARN);
    }

    @Override
    public boolean isErrorEnabled() {
        return enabled(Level.ERROR);
    }
}
