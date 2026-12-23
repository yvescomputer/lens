package computer.yves.lens;

import java.util.Locale;

/** The levels of a Lens event, lowest first. */
public enum Level {
    TRACE,
    DEBUG,
    INFO,
    WARN,
    ERROR,
    FATAL;

    final String wire = name().toLowerCase(Locale.ROOT);
}
