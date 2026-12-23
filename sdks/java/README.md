# Lens for Java

Structured logs for [Lens](https://github.com/yvescomputer/lens). Java 17 or later, no dependencies, works from Kotlin.

## Start in 60 seconds

The library is not on Maven Central yet, so build it once into your local Maven repository:

```sh
git clone --depth 1 https://github.com/yvescomputer/lens
mvn -f lens/sdks/java/pom.xml install -DskipTests
```

```xml
<dependency>
  <groupId>computer.yves</groupId>
  <artifactId>lens</artifactId>
  <version>0.1.0</version>
</dependency>
```

Gradle: `implementation("computer.yves:lens:0.1.0")`, with `mavenLocal()` in `repositories`

```sh
export LENS_TOKEN=lens_...
```

```java
import computer.yves.lens.Lens;
import java.util.Map;

try (Lens log = Lens.builder().service("web").build()) {
    log.info("user signed in", Map.of("user_id", 42));
    log.error("payment failed", exception);
}
```

```kotlin
val log = Lens.builder().service("web").build()
log.info("user signed in", mapOf("user_id" to 42))
```

Create one `Lens` per process. Without a token, events are printed to stderr and nothing is sent.

## Use the logging you have

**Logback**, for example in Spring Boot. Add the appender next to your console appender in `logback.xml` or `logback-spring.xml`:

```xml
<appender name="LENS" class="computer.yves.lens.logback.LensAppender">
  <service>web</service>
</appender>
<root level="info">
  <appender-ref ref="CONSOLE"/>
  <appender-ref ref="LENS"/>
</root>
```

It also takes `token`, `dataset`, `url`, `env` and `redactKey`. MDC entries, markers and the key-value pairs of the SLF4J fluent API become fields.

**SLF4J without Logback.** Add `computer.yves:lens-slf4j:0.1.0` as the only SLF4J provider. It reads the `LENS_` variables, and `LENS_LEVEL` (default `info`).
To configure it in code, call `LensLoggers.use(lens)` first.

**java.util.logging**

```java
Logger.getLogger("").addHandler(new LensHandler(lens)); // computer.yves.lens.jul
```

The Logback appender and the java.util.logging handler do nothing without a token.

## Fields and context

```java
Lens billing = log.with(Map.of("component", "billing"));   // on every event of this logger
billing.warn("retry", Lens.fields("order", 7, "coupon", null)); // Map.of does not allow null

try (var scope = Lens.scope(Map.of("request_id", id))) {   // on every event of this thread
    executor.submit(Lens.wrap(() -> work()));              // carries the scope to another thread
}
```

Maps, collections, arrays, records, dates and exceptions keep their structure. Other objects are sent as `toString()`,
where redaction cannot look inside. That includes Kotlin data classes and Lombok's `@Data`: log a map of the parts you need.

## Settings

| Builder | Variable | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none: print to stderr |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | | `TRACE` |
| `redactKeys`, `redact(false)` | | keys such as `password`, `token`, `cookie`, `api_key` are always redacted |
| `flushInterval` | | 1 s |
| `maxBatchEvents` | | 500 |
| `maxQueue` | | 10,000 |
| `retryBase` | | 500 ms |
| `closeTimeout` | | 5 s |
| `httpClient` | | for proxies or custom TLS |

## What to expect

- Logging never waits for the network and never throws. One daemon thread sends batches with gzip.
- Network errors, 429 and 5xx are tried up to 5 times. When the queue is full, the oldest events go, and an event `lens.dropped` says how many.
- `close()` and the normal end of the JVM send what is queued, for at most `closeTimeout`. `flush()` waits for everything logged so far.
- Redaction looks at field names, not at the text of messages.

## Development

```sh
mvn package   # both modules, with the shared cases in ../conformance
```

MIT license.
