package computer.yves.lens.slf4j;

import computer.yves.lens.Lens;
import computer.yves.lens.Level;
import java.util.Locale;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentMap;
import org.slf4j.ILoggerFactory;
import org.slf4j.Logger;

/**
 * The Lens logger behind SLF4J.
 *
 * <p>Without any code it is configured by the LENS_ variables. LENS_LEVEL sets the lowest level and defaults to
 * {@code info}, because libraries log a lot below it.
 */
public final class LensLoggers {
    private static volatile Lens current;

    private LensLoggers() {}

    /** Makes SLF4J write to this logger from now on. The previous one is not closed. */
    public static void use(Lens lens) {
        current = lens;
    }

    /** The logger SLF4J writes to. Close it at the end of the program to send the last events early. */
    public static Lens current() {
        Lens lens = current;
        if (lens == null) {
            synchronized (LensLoggers.class) {
                lens = current;
                if (lens == null) {
                    lens = current = Lens.builder().level(level(System.getenv("LENS_LEVEL"))).build();
                }
            }
        }
        return lens;
    }

    static Level level(String name) {
        try {
            return Level.valueOf(String.valueOf(name).strip().toUpperCase(Locale.ROOT));
        } catch (IllegalArgumentException e) {
            return Level.INFO;
        }
    }

    static final class Factory implements ILoggerFactory {
        private final ConcurrentMap<String, Logger> loggers = new ConcurrentHashMap<>();

        @Override
        public Logger getLogger(String name) {
            return loggers.computeIfAbsent(name, LensSlf4jLogger::new);
        }
    }
}
