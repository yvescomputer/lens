package computer.yves.lens.jul;

import computer.yves.lens.Lens;
import computer.yves.lens.Level;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.logging.Handler;
import java.util.logging.LogRecord;
import java.util.logging.SimpleFormatter;

/**
 * Sends {@code java.util.logging} records to Lens, next to the handlers you already have.
 *
 * <p>In code: {@code Logger.getLogger("").addHandler(new LensHandler(lens))}. In {@code logging.properties}:
 * {@code handlers = java.util.logging.ConsoleHandler, computer.yves.lens.jul.LensHandler}, configured by the
 * LENS_ variables. It does nothing without a token.
 */
public final class LensHandler extends Handler {
    private final Lens lens;
    private final SimpleFormatter messages = new SimpleFormatter();

    /** For {@code logging.properties}. */
    public LensHandler() {
        this(Lens.create());
    }

    /** Closing the handler closes the logger. */
    public LensHandler(Lens lens) {
        this.lens = lens;
    }

    @Override
    public boolean isLoggable(LogRecord record) {
        return record != null && lens.isSending() && super.isLoggable(record) && !ownTraffic(record.getLoggerName());
    }

    /** Sending an event would log again, for ever. */
    private static boolean ownTraffic(String logger) {
        return logger != null && (logger.startsWith("jdk.httpclient.") || logger.startsWith("jdk.internal.httpclient."));
    }

    @Override
    public void publish(LogRecord record) {
        Level level = record == null ? Level.TRACE : level(record.getLevel().intValue());
        if (!isLoggable(record) || !lens.isEnabled(level)) {
            return;
        }
        Map<String, Object> fields = new LinkedHashMap<>();
        if (record.getLoggerName() != null && !record.getLoggerName().isEmpty()) {
            fields.put("logger", record.getLoggerName());
        }
        if (record.getThrown() != null) {
            fields.put("error", record.getThrown());
        }
        lens.log(record.getInstant(), level, message(record), fields);
    }

    private String message(LogRecord record) {
        try {
            return messages.formatMessage(record);
        } catch (RuntimeException e) {
            return record.getMessage(); // a parameter's toString() failed
        }
    }

    private static Level level(int value) {
        if (value < java.util.logging.Level.FINE.intValue()) {
            return Level.TRACE;
        } else if (value < java.util.logging.Level.INFO.intValue()) {
            return Level.DEBUG;
        } else if (value < java.util.logging.Level.WARNING.intValue()) {
            return Level.INFO;
        } else if (value < java.util.logging.Level.SEVERE.intValue()) {
            return Level.WARN;
        }
        return Level.ERROR;
    }

    /** Asks for a batch now, without waiting for it. */
    @Override
    public void flush() {
        lens.flush(java.time.Duration.ZERO);
    }

    @Override
    public void close() {
        lens.close();
    }
}
