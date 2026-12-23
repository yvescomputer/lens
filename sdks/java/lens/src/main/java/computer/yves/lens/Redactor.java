package computer.yves.lens;

import java.util.Collection;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Pattern;

/** Decides by key whether a value is a secret. */
final class Redactor {
    enum Verdict {
        KEEP,
        REDACT,
        /** Looks like a secret but counts something, such as max_tokens. */
        COUNTER
    }

    private static final Pattern SECRET = Pattern.compile(
            "password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card");
    private static final Pattern COUNTER = Pattern.compile("tokens|token[-_]?(count|usage|limit|budget)");
    private static final Pattern DIGITS = Pattern.compile("\"[0-9]+(\\.[0-9]+)?\"");

    private final boolean on;
    private final Set<String> extra = new HashSet<>();

    Redactor(boolean on, Collection<String> keys) {
        this.on = on;
        for (String key : keys) {
            extra.add(key.toLowerCase(Locale.ROOT));
        }
    }

    Verdict check(String key) {
        if (!on) {
            return Verdict.KEEP;
        }
        key = key.toLowerCase(Locale.ROOT);
        if (extra.contains(key)) {
            return Verdict.REDACT;
        }
        if (!SECRET.matcher(key).find()) {
            return Verdict.KEEP;
        }
        return SECRET.matcher(COUNTER.matcher(key).replaceAll("")).find() ? Verdict.REDACT : Verdict.COUNTER;
    }

    /** Whether the encoded value of a counter key, starting at {@code from}, is safe to send. */
    static boolean counterAllows(StringBuilder json, int from) {
        return switch (json.charAt(from)) {
            case '[' -> false;
            case '"' -> DIGITS.matcher(json).region(from, json.length()).matches();
            default -> true;
        };
    }
}
