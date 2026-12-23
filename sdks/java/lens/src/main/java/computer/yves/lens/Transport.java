package computer.yves.lens;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpRequest.BodyPublishers;
import java.net.http.HttpResponse;
import java.net.http.HttpResponse.BodyHandlers;
import java.nio.charset.StandardCharsets;
import java.time.DateTimeException;
import java.time.Duration;
import java.time.Instant;
import java.time.ZonedDateTime;
import java.time.format.DateTimeFormatter;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import java.util.concurrent.locks.Condition;
import java.util.concurrent.locks.ReentrantLock;
import java.util.function.IntFunction;
import java.util.zip.GZIPOutputStream;

/** Owns the queue. One daemon thread sends batches, one at a time and in order. */
final class Transport {
    private static final int MAX_BATCH_BYTES = 1 << 20;
    /** So that huge events cannot exhaust the host's memory. */
    private static final int MAX_QUEUE_BYTES = 64 << 20;

    private static final int MAX_TRIES = 5;
    private static final long REQUEST_SECONDS = 10;
    private static final long MAX_BACKOFF_MS = 30_000;
    private static final long MAX_RETRY_AFTER_MS = 60_000;

    private record Item(long seq, long at, byte[] json) {}

    private record Batch(List<byte[]> events, int dropped) {}

    private enum Result {
        DELIVERED,
        /** The server said no, a retry cannot help. */
        REFUSED,
        /** Given up. */
        LOST
    }

    private final HttpRequest.Builder request;
    private final long intervalNanos;
    private final long retryBaseMs;
    private final Duration closeTimeout;
    private final int maxEvents;
    private final int maxQueue;
    private final IntFunction<byte[]> droppedEvent;
    private final Thread thread = new Thread(this::run, "lens");
    private final Thread atExit = new Thread(this::flushAtExit, "lens-exit");

    private final ReentrantLock lock = new ReentrantLock();
    /** The sender waits here. */
    private final Condition work = lock.newCondition();
    /** flush() waits here. */
    private final Condition progress = lock.newCondition();

    private final ArrayDeque<Item> queue = new ArrayDeque<>();
    private long bytes;
    /** Last number given out. */
    private long seq;
    /** First number of the batch being sent, 0 = none. */
    private long inFlight;
    /** Send without waiting up to this number. */
    private long flushTo;
    private int dropped;
    private boolean closed;
    private boolean stopped;

    // Only used by the sender.
    private HttpClient client;
    private boolean warnedRefused;
    private boolean warnedLost;

    /**
     * @throws IllegalArgumentException when the URL or token cannot be used
     */
    Transport(Lens.Builder config, String token, String url, String dataset, IntFunction<byte[]> droppedEvent) {
        String path = "/v1/ingest/" + URLEncoder.encode(dataset, StandardCharsets.UTF_8).replace("+", "%20");
        request = HttpRequest.newBuilder(URI.create(url.replaceAll("/+$", "") + path))
                .header("Authorization", "Bearer " + token)
                .header("Content-Type", "application/x-ndjson")
                .header("Content-Encoding", "gzip")
                .header("User-Agent", "lens-java/" + Lens.VERSION);
        client = config.httpClient;
        intervalNanos = config.flushInterval.toNanos();
        retryBaseMs = config.retryBase.toMillis();
        closeTimeout = config.closeTimeout;
        maxEvents = config.maxBatchEvents;
        maxQueue = config.maxQueue;
        this.droppedEvent = droppedEvent;
        thread.setDaemon(true);
        thread.start();
        try {
            Runtime.getRuntime().addShutdownHook(atExit);
        } catch (IllegalStateException e) {
            // The JVM is already ending. close() still works.
        }
    }

    void enqueue(byte[] json) {
        lock.lock();
        try {
            if (closed) {
                return;
            }
            queue.add(new Item(++seq, System.nanoTime(), json));
            bytes += json.length;
            while (queue.size() > maxQueue || (bytes > MAX_QUEUE_BYTES && queue.size() > 1)) {
                bytes -= queue.remove().json.length;
                dropped++;
                progress.signalAll();
            }
            // Only the first event (starts the clock) and a full batch change what the sender does.
            if (queue.size() == 1 || full()) {
                work.signal();
            }
        } finally {
            lock.unlock();
        }
    }

    private boolean full() {
        return queue.size() >= maxEvents || bytes >= MAX_BATCH_BYTES;
    }

    /** Waits until everything queued so far is delivered or dropped. Returns false when the time is over first. */
    boolean flush(Duration timeout) throws InterruptedException {
        long nanos = saturatedNanos(timeout);
        lock.lockInterruptibly();
        try {
            long upTo = seq;
            flushTo = upTo;
            work.signal();
            while (!stopped && oldest() <= upTo) {
                if (nanos <= 0) {
                    return false;
                }
                nanos = progress.awaitNanos(nanos);
            }
            return true;
        } finally {
            lock.unlock();
        }
    }

    private static long saturatedNanos(Duration d) {
        try {
            return d.toNanos();
        } catch (ArithmeticException e) {
            return d.isNegative() ? 0 : Long.MAX_VALUE;
        }
    }

    /** The first number that is still queued or being sent. */
    private long oldest() {
        return inFlight > 0 ? inFlight : queue.isEmpty() ? seq + 1 : queue.element().seq;
    }

    void close() {
        lock.lock();
        try {
            if (closed) {
                return;
            }
            closed = true;
        } finally {
            lock.unlock();
        }
        // Hosts often interrupt a thread to end it. That must not cost its last events.
        boolean interrupted = Thread.interrupted();
        long deadline = System.nanoTime() + closeTimeout.toNanos();
        boolean done = false;
        while (true) {
            try {
                done = flush(Duration.ofNanos(deadline - System.nanoTime()));
                break;
            } catch (InterruptedException e) {
                interrupted = true;
            }
        }
        if (!done) {
            warn("closed before every event was delivered");
        }
        stop();
        try {
            Runtime.getRuntime().removeShutdownHook(atExit);
        } catch (IllegalStateException e) {
            // The JVM is ending and runs the hook already.
        }
        if (interrupted) {
            Thread.currentThread().interrupt();
        }
    }

    private void stop() {
        lock.lock();
        try {
            stopped = true;
            progress.signalAll();
        } finally {
            lock.unlock();
        }
        thread.interrupt();
    }

    /** Does not close, because other exit hooks may still log. */
    private void flushAtExit() {
        try {
            flush(closeTimeout);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    private void run() {
        try {
            while (true) {
                Batch batch = next();
                Result result;
                try {
                    result = send(body(batch));
                } catch (IOException | RuntimeException | Error e) { // also when memory is short, logging goes on
                    result = Result.LOST;
                }
                settle(batch, result);
            }
        } catch (InterruptedException e) {
            // stopped
        }
    }

    /** Waits until a batch is due. */
    private Batch next() throws InterruptedException {
        lock.lockInterruptibly();
        try {
            while (true) {
                if (stopped) {
                    throw new InterruptedException();
                }
                if (queue.isEmpty()) {
                    work.await();
                    continue;
                }
                Item first = queue.element();
                long wait = intervalNanos - (System.nanoTime() - first.at);
                if (full() || first.seq <= flushTo || wait <= 0) {
                    return take(first);
                }
                work.awaitNanos(wait);
            }
        } finally {
            lock.unlock();
        }
    }

    private Batch take(Item first) {
        List<byte[]> events = new ArrayList<>();
        int size = 0;
        while (!queue.isEmpty() && events.size() < maxEvents) {
            byte[] json = queue.element().json;
            size += json.length + 1;
            if (!events.isEmpty() && size > MAX_BATCH_BYTES) {
                break;
            }
            events.add(json);
            queue.remove();
            bytes -= json.length;
        }
        inFlight = first.seq;
        Batch batch = new Batch(events, dropped);
        dropped = 0;
        return batch;
    }

    private void settle(Batch batch, Result result) {
        lock.lock();
        try {
            inFlight = 0;
            if (result != Result.DELIVERED) {
                dropped += batch.dropped;
            }
            if (result == Result.LOST) {
                dropped += batch.events.size();
            }
            progress.signalAll();
        } finally {
            lock.unlock();
        }
    }

    private byte[] body(Batch batch) throws IOException {
        ByteArrayOutputStream buffer = new ByteArrayOutputStream(8192);
        try (GZIPOutputStream gzip = new GZIPOutputStream(buffer, 8192)) {
            if (batch.dropped > 0) {
                gzip.write(droppedEvent.apply(batch.dropped));
                gzip.write('\n');
            }
            for (byte[] json : batch.events) {
                gzip.write(json);
                gzip.write('\n');
            }
        }
        return buffer.toByteArray();
    }

    private Result send(byte[] body) throws InterruptedException {
        for (int attempt = 0; ; attempt++) {
            HttpResponse<Void> response = post(body);
            int status = response == null ? 0 : response.statusCode();
            if (status >= 200 && status < 300) {
                return Result.DELIVERED;
            }
            if (status > 0 && status != 408 && status != 429 && status < 500) {
                if (!warnedRefused) {
                    warnedRefused = true;
                    warn("the server refused a batch with status " + status
                            + ", its events are dropped. Check the token, dataset and URL.");
                }
                return Result.REFUSED;
            }
            if (attempt == MAX_TRIES - 1) {
                if (!warnedLost) {
                    warnedLost = true;
                    warn("a batch could not be delivered after " + MAX_TRIES + " tries, its events are dropped");
                }
                return Result.LOST;
            }
            long wait = response == null ? -1 : retryAfter(response.headers().firstValue("Retry-After").orElse(""));
            if (wait < 0) {
                wait = (long) (Math.min(MAX_BACKOFF_MS, retryBaseMs << attempt)
                        * ThreadLocalRandom.current().nextDouble(0.5, 1));
            }
            Thread.sleep(wait);
        }
    }

    /** Returns null when no answer came. */
    private HttpResponse<Void> post(byte[] body) throws InterruptedException {
        if (client == null) {
            client = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(REQUEST_SECONDS)).build();
        }
        // HTTP/1.1, because on plain http the client would first try an upgrade that some proxies refuse.
        HttpRequest post = request.copy().version(HttpClient.Version.HTTP_1_1).POST(BodyPublishers.ofByteArray(body)).build();
        // HttpRequest.timeout() ends with the headers, this one covers the body too.
        CompletableFuture<HttpResponse<Void>> answer = client.sendAsync(post, BodyHandlers.discarding());
        try {
            return answer.get(REQUEST_SECONDS, TimeUnit.SECONDS);
        } catch (ExecutionException e) {
            return null;
        } catch (TimeoutException e) {
            answer.cancel(true);
            return null;
        } catch (InterruptedException e) {
            answer.cancel(true);
            throw e;
        }
    }

    /** Milliseconds, or -1 when the header is missing or not valid. */
    static long retryAfter(String value) {
        if (value.matches("[0-9]{1,9}")) {
            return Math.min(Long.parseLong(value) * 1000, MAX_RETRY_AFTER_MS);
        }
        try {
            Instant at = ZonedDateTime.parse(value, DateTimeFormatter.RFC_1123_DATE_TIME).toInstant();
            return Math.max(0, Math.min(Duration.between(Instant.now(), at).toMillis(), MAX_RETRY_AFTER_MS));
        } catch (DateTimeException e) {
            return -1;
        }
    }

    static void warn(String message) {
        System.err.println("lens: " + message);
    }
}
