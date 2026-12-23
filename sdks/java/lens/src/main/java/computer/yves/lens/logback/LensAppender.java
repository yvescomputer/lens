package computer.yves.lens.logback;

import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.classic.spi.IThrowableProxy;
import ch.qos.logback.classic.spi.ThrowableProxy;
import ch.qos.logback.core.UnsynchronizedAppenderBase;
import computer.yves.lens.Lens;
import computer.yves.lens.Level;
import java.time.Instant;
import java.util.LinkedHashMap;
import java.util.Map;
import org.slf4j.event.KeyValuePair;

/**
 * Sends Logback events to Lens, next to the appenders you already have. MDC entries and the key-value pairs of the
 * SLF4J 2 fluent API become fields.
 *
 * <pre>{@code
 * <appender name="LENS" class="computer.yves.lens.logback.LensAppender">
 *   <service>web</service>
 * </appender>
 * }</pre>
 *
 * <p>What is not set comes from the LENS_ variables. It does nothing without a token.
 */
public final class LensAppender extends UnsynchronizedAppenderBase<ILoggingEvent> {
    private final Lens.Builder config = Lens.builder();
    private Lens lens;

    public void setToken(String token) {
        config.token(token);
    }

    public void setDataset(String dataset) {
        config.dataset(dataset);
    }

    public void setUrl(String url) {
        config.url(url);
    }

    public void setService(String service) {
        config.service(service);
    }

    public void setEnv(String env) {
        config.env(env);
    }

    /** One more key to redact. Can be given many times. */
    public void addRedactKey(String key) {
        config.redactKeys(key);
    }

    @Override
    public void start() {
        lens = config.build();
        if (!lens.isSending()) {
            addInfo("No LENS_TOKEN, nothing is sent to Lens");
        }
        super.start();
    }

    @Override
    public void stop() {
        super.stop();
        if (lens != null) {
            lens.close();
        }
    }

    @Override
    protected void append(ILoggingEvent event) {
        if (!lens.isSending()) {
            return;
        }
        Map<String, Object> fields = new LinkedHashMap<>(event.getMDCPropertyMap());
        fields.put("logger", event.getLoggerName());
        fields.put("thread", event.getThreadName());
        if (event.getMarkerList() != null) {
            fields.put("markers", event.getMarkerList().stream().map(Object::toString).toList());
        }
        if (event.getKeyValuePairs() != null) {
            for (KeyValuePair pair : event.getKeyValuePairs()) {
                fields.put(pair.key, pair.value);
            }
        }
        IThrowableProxy thrown = event.getThrowableProxy();
        if (thrown instanceof ThrowableProxy proxy) {
            fields.put("error", proxy.getThrowable());
        }
        Instant at = event.getInstant() != null ? event.getInstant() : Instant.ofEpochMilli(event.getTimeStamp());
        lens.log(at, level(event.getLevel().toInt()), event.getFormattedMessage(), fields);
    }

    private static Level level(int value) {
        if (value < ch.qos.logback.classic.Level.DEBUG_INT) {
            return Level.TRACE;
        } else if (value < ch.qos.logback.classic.Level.INFO_INT) {
            return Level.DEBUG;
        } else if (value < ch.qos.logback.classic.Level.WARN_INT) {
            return Level.INFO;
        } else if (value < ch.qos.logback.classic.Level.ERROR_INT) {
            return Level.WARN;
        }
        return Level.ERROR;
    }
}
