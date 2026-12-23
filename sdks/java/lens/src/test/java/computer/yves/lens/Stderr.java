package computer.yves.lens;

import java.io.ByteArrayOutputStream;
import java.io.PrintStream;
import java.nio.charset.StandardCharsets;

/** Captures System.err until closed. */
public final class Stderr implements AutoCloseable {
    private final PrintStream original = System.err;
    private final ByteArrayOutputStream captured = new ByteArrayOutputStream();

    public Stderr() {
        System.setErr(new PrintStream(captured, true, StandardCharsets.UTF_8));
    }

    public String text() {
        return captured.toString(StandardCharsets.UTF_8);
    }

    public long warnings() {
        return text().lines().filter(line -> line.startsWith("lens:")).count();
    }

    @Override
    public void close() {
        System.setErr(original);
    }
}
