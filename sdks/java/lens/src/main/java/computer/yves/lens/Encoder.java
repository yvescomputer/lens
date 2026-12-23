package computer.yves.lens;

import java.lang.reflect.Array;
import java.lang.reflect.Method;
import java.lang.reflect.RecordComponent;
import java.math.BigDecimal;
import java.math.BigInteger;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.time.Instant;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.time.ZonedDateTime;
import java.time.format.DateTimeFormatter;
import java.util.Calendar;
import java.util.Collection;
import java.util.Date;
import java.util.HexFormat;
import java.util.Locale;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.LongAdder;

/** Turns one event into JSON. An instance encodes one event and is not reused. */
final class Encoder {
    private static final int MAX_STRING = 65_536;
    private static final int CUT_STRING = 65_000;
    private static final int MAX_DEPTH = 10;
    private static final int MAX_CAUSES = 5;
    private static final int MAX_EVENT_BYTES = 1_000_000;
    /** So that a huge object graph cannot block the application. */
    private static final int MAX_VALUES = 50_000;

    private static final String TOO_BIG = "[too big]";
    private static final String REDACTED = "\"[redacted]\"";
    private static final String HEX = "0123456789abcdef";
    private static final DateTimeFormatter TIME =
            DateTimeFormatter.ofPattern("uuuu-MM-dd'T'HH:mm:ss.SSSSSS'Z'", Locale.ROOT).withZone(ZoneOffset.UTC);
    private static final BigInteger MAX_UNSIGNED = BigInteger.ONE.shiftLeft(64);
    private static final SecureRandom RANDOM = new SecureRandom();

    /** An encoded event. The console prints only the part from {@code fieldsAt} on. */
    record Event(String json, byte[] bytes, int fieldsAt) {
        String fields() {
            return fieldsAt >= json.length() - 1 ? "" : "{" + json.substring(fieldsAt + 1);
        }
    }

    private final Redactor redactor;
    private final StringBuilder out = new StringBuilder(256);
    /** Containers being written, outermost first. */
    private final Object[] open = new Object[MAX_DEPTH + 1];

    private int openCount;
    /** Written inside of containers. */
    private int values;

    private Encoder(Redactor redactor) {
        this.redactor = redactor;
    }

    static Event encode(Redactor redactor, Instant at, Level level, String message, Map<String, Object> fields) {
        String head = new Encoder(redactor).head(at, level, message);
        Encoder e = new Encoder(redactor);
        e.out.append(head);
        fields.forEach((name, value) -> e.member(reserved(name) ? "field_" + name : name, value, 1));
        Event event = e.finish(head.length());
        int size = event.bytes().length;
        if (size <= MAX_EVENT_BYTES) {
            return event;
        }
        Encoder small = new Encoder(redactor);
        small.out.append(head);
        for (String key : new String[] {"service", "env", "trace_id", "span_id"}) {
            Object value = fields.get(key);
            if (value instanceof CharSequence || value instanceof Number) {
                small.member(key, value, 1);
            }
        }
        small.member("lens_truncated", true, 1);
        small.member("lens_bytes", size, 1);
        return small.finish(head.length());
    }

    private static boolean reserved(String name) {
        return name.equals("_id") || name.equals("_time") || name.equals("level") || name.equals("message");
    }

    private String head(Instant at, Level level, String message) {
        out.append("{\"_id\":\"").append(newId(at)).append("\",\"_time\":\"");
        TIME.formatTo(at, out);
        out.append("\",\"level\":\"").append(level.wire).append("\",\"message\":");
        string(message);
        return out.toString();
    }

    private Event finish(int fieldsAt) {
        String json = out.append('}').toString();
        return new Event(json, json.getBytes(StandardCharsets.UTF_8), fieldsAt);
    }

    /** 32 hex characters: milliseconds since the epoch, then 80 random bits. */
    private static String newId(Instant at) {
        byte[] id = new byte[10];
        RANDOM.nextBytes(id);
        HexFormat hex = HexFormat.of();
        return hex.toHexDigits(at.toEpochMilli(), 12) + hex.formatHex(id);
    }

    /** {@code depth} is the depth of the object that holds the member. */
    private void member(String name, Object value, int depth) {
        if (out.charAt(out.length() - 1) != '{') {
            out.append(',');
        }
        string(name);
        out.append(':');
        Redactor.Verdict verdict = redactor.check(name);
        if (verdict == Redactor.Verdict.REDACT) {
            out.append(REDACTED);
            return;
        }
        int start = out.length();
        value(value, depth);
        if (verdict == Redactor.Verdict.COUNTER && !Redactor.counterAllows(out, start)) {
            out.setLength(start);
            out.append(REDACTED);
        }
    }

    private void value(Object v, int depth) {
        int start = out.length();
        int opened = openCount;
        try {
            write(v, depth);
        } catch (Throwable t) { // also errors: a toString() that recurses for ever must not end the caller
            out.setLength(start);
            out.append("\"[unserializable]\"");
            openCount = opened;
        }
    }

    private void write(Object v, int depth) throws ReflectiveOperationException {
        if (v == null) {
            out.append("null");
        } else if (v instanceof CharSequence || v instanceof Character) {
            string(v.toString());
        } else if (v instanceof Boolean) {
            out.append(v);
        } else if (v instanceof Number n) {
            number(n);
        } else if (v instanceof Enum<?> e) {
            string(e.name());
        } else if (v instanceof Map<?, ?> map) {
            if (open(v, depth, '{')) {
                for (Map.Entry<?, ?> entry : map.entrySet()) {
                    boolean next = next();
                    member(String.valueOf(entry.getKey()), next ? entry.getValue() : TOO_BIG, depth + 1);
                    if (!next) {
                        break;
                    }
                }
                close('}');
            }
        } else if (v instanceof byte[] bytes) {
            string("[" + bytes.length + " bytes]");
        } else if (v instanceof ByteBuffer bytes) {
            string("[" + bytes.remaining() + " bytes]");
        } else if (v instanceof Collection<?> list) {
            if (open(v, depth, '[')) {
                for (Object item : list) {
                    if (!item(item, depth + 1)) {
                        break;
                    }
                }
                close(']');
            }
        } else if (v.getClass().isArray()) {
            if (open(v, depth, '[')) {
                for (int i = 0, n = Array.getLength(v); i < n; i++) {
                    if (!item(Array.get(v, i), depth + 1)) {
                        break;
                    }
                }
                close(']');
            }
        } else if (v instanceof Throwable t) {
            error(t, depth, 0);
        } else if (v instanceof Optional<?> optional) {
            write(optional.orElse(null), depth);
        } else if (v instanceof Record) {
            record(v, depth);
        } else {
            string(text(v));
        }
    }

    /** Dates in UTC, everything else in its own words. */
    private static String text(Object v) {
        if (v instanceof Date date) {
            return Instant.ofEpochMilli(date.getTime()).toString(); // toInstant() throws for java.sql.Date
        }
        if (v instanceof Calendar calendar) {
            return calendar.toInstant().toString();
        }
        if (v instanceof ZonedDateTime time) {
            return time.toInstant().toString();
        }
        if (v instanceof OffsetDateTime time) {
            return time.toInstant().toString();
        }
        return v.toString();
    }

    private void record(Object v, int depth) throws ReflectiveOperationException {
        if (!open(v, depth, '{')) {
            return;
        }
        for (RecordComponent c : v.getClass().getRecordComponents()) {
            Method accessor = c.getAccessor();
            accessor.setAccessible(true); // for records inside private classes
            member(c.getName(), next() ? accessor.invoke(v) : TOO_BIG, depth + 1);
        }
        close('}');
    }

    /** Returns false when the list has to end here. */
    private boolean item(Object v, int depth) {
        if (out.charAt(out.length() - 1) != '[') {
            out.append(',');
        }
        boolean next = next();
        value(next ? v : TOO_BIG, depth);
        return next;
    }

    /** Counts a value of a container. When it returns false, TOO_BIG takes the value's place and the container ends. */
    private boolean next() {
        return ++values <= MAX_VALUES;
    }

    private boolean open(Object v, int depth, char bracket) {
        for (int i = 0; i < openCount; i++) {
            if (open[i] == v) {
                out.append("\"[circular]\"");
                return false;
            }
        }
        if (depth >= MAX_DEPTH) {
            out.append("\"[too deep]\"");
            return false;
        }
        open[openCount++] = v;
        out.append(bracket);
        return true;
    }

    private void close(char bracket) {
        out.append(bracket);
        open[--openCount] = null;
    }

    private void error(Throwable t, int depth, int causes) {
        if (!open(t, depth, '{')) {
            return;
        }
        out.append("\"type\":");
        string(t.getClass().getName());
        out.append(",\"message\":");
        string(t.getMessage() == null ? "" : t.getMessage());
        StackTraceElement[] frames = t.getStackTrace();
        if (frames.length > 0) {
            StringBuilder stack = new StringBuilder(t.getClass().getName());
            for (StackTraceElement frame : frames) {
                stack.append("\n\tat ").append(frame);
            }
            out.append(",\"stack\":");
            string(stack.toString());
        }
        if (t.getCause() != null && causes < MAX_CAUSES) {
            out.append(",\"cause\":");
            error(t.getCause(), depth + 1, causes + 1);
        }
        close('}');
    }

    private void number(Number n) {
        if (n instanceof Double || n instanceof Float) {
            double d = n.doubleValue();
            if (Double.isNaN(d) || Double.isInfinite(d)) {
                out.append('"').append(d).append('"');
            } else {
                out.append(n);
            }
        } else if (n instanceof Integer || n instanceof Long || n instanceof Short || n instanceof Byte
                || n instanceof AtomicInteger || n instanceof AtomicLong || n instanceof LongAdder) {
            out.append(n.longValue());
        } else if (n instanceof BigInteger big && (big.bitLength() < 64 || (big.signum() > 0 && big.compareTo(MAX_UNSIGNED) < 0))) {
            out.append(big);
        } else if (n instanceof BigDecimal big && !Double.isInfinite(big.doubleValue())) {
            out.append(big);
        } else {
            string(n.toString());
        }
    }

    /** Appends a JSON string, cut to the size limit. Half a surrogate pair becomes U+FFFD. */
    private void string(String s) {
        String note = "";
        if (s.length() > MAX_STRING / 3) {
            long bytes = 0;
            int end = 0;
            for (int i = 0; i < s.length(); ) {
                int c = s.codePointAt(i);
                bytes += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4;
                i += Character.charCount(c);
                if (bytes <= CUT_STRING) {
                    end = i;
                }
            }
            if (bytes > MAX_STRING) {
                s = s.substring(0, end);
                note = "... [cut, " + bytes + " bytes]";
            }
        }
        out.append('"');
        int from = 0;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            String escaped;
            if (c >= ' ' && c != '"' && c != '\\') {
                if (!Character.isSurrogate(c)) {
                    continue;
                }
                if (Character.isHighSurrogate(c) && i + 1 < s.length() && Character.isLowSurrogate(s.charAt(i + 1))) {
                    i++;
                    continue;
                }
                escaped = "\ufffd";
            } else {
                escaped = switch (c) {
                    case '"' -> "\\\"";
                    case '\\' -> "\\\\";
                    case '\n' -> "\\n";
                    case '\r' -> "\\r";
                    case '\t' -> "\\t";
                    default -> "\\u00" + HEX.charAt(c >> 4) + HEX.charAt(c & 15);
                };
            }
            out.append(s, from, i).append(escaped);
            from = i + 1;
        }
        out.append(s, from, s.length()).append(note).append('"');
    }
}
