---
title: Java and Kotlin
description: Log from Java or Kotlin directly, or through SLF4J, Logback and java.util.logging.
order: 170
section: Send logs
---
Java 17 or newer, no dependencies. The library is not on Maven Central yet, so build it once into your local Maven repository:

```sh
git clone --depth 1 https://github.com/yvescomputer/lens
mvn -f lens/sdks/java/pom.xml install -DskipTests
export LENS_TOKEN=lens_...
```

Then add it to your project. For Maven:

```xml
<dependency>
  <groupId>computer.yves</groupId>
  <artifactId>lens</artifactId>
  <version>0.1.0</version>
</dependency>
```

For Gradle, with `mavenLocal()` in `repositories`:

```kotlin
implementation("computer.yves:lens:0.1.0")
```

```java
import computer.yves.lens.Lens;
import java.util.Map;

public class App {
    public static void main(String[] args) {
        try (Lens log = Lens.builder().service("web").build()) {
            log.info("user signed in", Map.of("user_id", 42));
            try {
                throw new IllegalStateException("card declined");
            } catch (IllegalStateException e) {
                log.error("payment failed", Map.of("error", e, "order", 7));
            }
        }
    }
}
```

An exception under the key `error` becomes `error.type`, `error.message` and `error.stack`. `Map.of` does not allow null values, `Lens.fields("order", 7, "coupon", null)` does. Create one logger per process. Without a token, events are printed to stderr and nothing is sent.

In Kotlin:

```kotlin
val log = Lens.builder().service("web").build()
log.info("user signed in", mapOf("user_id" to 42))
```

## SLF4J

If your code logs through SLF4J 2 and has no other backend, use `lens-slf4j` in place of `lens`, with the same version. It needs no code and is configured by the environment. `LENS_LEVEL` sets the lowest level and defaults to `info`, because libraries log a lot below it.

```java
LoggerFactory.getLogger(App.class).atInfo().addKeyValue("user_id", 42).log("user signed in");
```

Key-value pairs and MDC entries become fields. To configure it in code, call `LensLoggers.use(lens)` at the start.

## Logback and Spring Boot

Keep your appenders and add one to `logback.xml` or `logback-spring.xml`:

```xml
<configuration>
  <appender name="LENS" class="computer.yves.lens.logback.LensAppender">
    <service>web</service>
  </appender>
  <root level="INFO">
    <appender-ref ref="LENS"/>
  </root>
</configuration>
```

What is not set comes from the environment. Without a token the appender does nothing.

## java.util.logging

```java
Logger.getLogger("").addHandler(new LensHandler(lens)); // computer.yves.lens.jul.LensHandler
```

Or in `logging.properties`: `handlers = java.util.logging.ConsoleHandler, computer.yves.lens.jul.LensHandler`.

## Bound and scoped fields

```java
Lens db = log.with(Map.of("component", "db")); // every event of this logger

try (var scope = Lens.scope(Map.of("request_id", id))) { // every event of this thread
    db.info("query done");
    executor.submit(Lens.wrap(() -> work())); // carries the scope to another thread
}
```

## Settings

`Lens.builder()` has `token`, `dataset`, `url`, `service`, `env`, `level`, `redactKeys`, `redact`, `flushInterval`, `maxBatchEvents`, `maxQueue`, `retryBase`, `closeTimeout` and `httpClient`. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

The end of the JVM sends what is queued, for at most 5 seconds. `log.flush()` waits until everything logged so far is delivered.
