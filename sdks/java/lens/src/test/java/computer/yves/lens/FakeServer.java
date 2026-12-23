package computer.yves.lens;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.zip.GZIPInputStream;

/** An ingest server on 127.0.0.1 that keeps what it gets. */
public final class FakeServer implements AutoCloseable {
    public static final ObjectMapper JSON = new ObjectMapper();

    static {
        System.setProperty("sun.net.httpserver.nodelay", "true"); // else every answer takes 40 ms
    }

    /** {@code bytes} is the uncompressed body without lens.dropped events. */
    public record Request(long nanos, String method, String path, Map<String, String> headers, List<JsonNode> events, int bytes,
            boolean delivered) {}

    private final HttpServer server;
    private final ExecutorService threads = Executors.newCachedThreadPool();
    private final JsonNode answers;
    private final List<Request> requests = new ArrayList<>();
    private final List<String> invalid = new ArrayList<>();

    public FakeServer() throws IOException {
        this(JSON.createArrayNode());
    }

    public FakeServer(JsonNode answers) throws IOException {
        this.answers = answers;
        server = HttpServer.create(new InetSocketAddress(InetAddress.getLoopbackAddress(), 0), 0);
        server.setExecutor(threads);
        server.createContext("/", this::handle);
        server.start();
    }

    public String url() {
        return "http://127.0.0.1:" + server.getAddress().getPort();
    }

    private void handle(HttpExchange exchange) throws IOException {
        long now = System.nanoTime();
        byte[] raw = exchange.getRequestBody().readAllBytes();
        List<JsonNode> events = new ArrayList<>();
        int bytes = 0;
        String problem = null;
        try (GZIPInputStream gzip = new GZIPInputStream(new ByteArrayInputStream(raw))) {
            String body = new String(gzip.readAllBytes(), StandardCharsets.UTF_8);
            if (!body.endsWith("\n")) {
                problem = "no newline at the end";
            }
            for (String line : body.split("\n")) {
                JsonNode event = JSON.readTree(line);
                events.add(event);
                if (!event.path("message").asText().equals("lens.dropped")) {
                    bytes += line.getBytes(StandardCharsets.UTF_8).length + 1;
                }
            }
        } catch (IOException e) {
            problem = e.toString();
        }
        Map<String, String> headers = new TreeMap<>(String.CASE_INSENSITIVE_ORDER);
        exchange.getRequestHeaders().forEach((name, values) -> headers.put(name, String.join(",", values)));

        JsonNode answer;
        int status;
        synchronized (this) {
            answer = answers.isEmpty() ? JSON.createObjectNode() : answers.get(Math.min(requests.size(), answers.size() - 1));
            status = answer.path("status").asInt(200);
            if (problem != null) {
                invalid.add(problem);
            }
            boolean delivered = status == 200 && !answer.has("reset") && !answer.has("hang");
            requests.add(new Request(now, exchange.getRequestMethod(), exchange.getRequestURI().getRawPath(), headers, events, bytes,
                    delivered));
        }
        if (answer.has("hang")) {
            return;
        }
        if (answer.has("reset")) {
            exchange.close();
            return;
        }
        answer.path("headers").fields().forEachRemaining(h -> exchange.getResponseHeaders().set(h.getKey(), h.getValue().asText()));
        byte[] reply = ("{\"ingested\":" + events.size() + ",\"failed\":0,\"failures\":[]}").getBytes(StandardCharsets.UTF_8);
        exchange.sendResponseHeaders(status, reply.length);
        exchange.getResponseBody().write(reply);
        exchange.close();
    }

    public synchronized List<Request> requests() {
        return List.copyOf(requests);
    }

    public synchronized List<String> invalid() {
        return List.copyOf(invalid);
    }

    /** Events answered with 200, without lens.dropped. */
    public List<JsonNode> delivered() {
        return delivered(false);
    }

    public List<JsonNode> droppedReports() {
        return delivered(true);
    }

    private List<JsonNode> delivered(boolean reports) {
        List<JsonNode> events = new ArrayList<>();
        for (Request r : requests()) {
            for (JsonNode e : r.delivered() ? r.events() : List.<JsonNode>of()) {
                if (e.path("message").asText().equals("lens.dropped") == reports) {
                    events.add(e);
                }
            }
        }
        return events;
    }

    @Override
    public void close() {
        server.stop(0);
        threads.shutdownNow();
    }
}
