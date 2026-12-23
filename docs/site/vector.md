---
title: Vector
description: Ship files, journald, Docker and Kubernetes logs with Vector.
order: 220
section: Send logs
---
[Vector](https://vector.dev) reads logs from many places and sends them to Lens with its `http` sink.

```toml
[sources.app]
type = "file"
include = ["/var/log/app/*.log"]

[sinks.lens]
type = "http"
inputs = ["app"]
uri = "https://lens.yves.computer/v1/ingest/web"
method = "post"
compression = "gzip"
encoding.codec = "json"
framing.method = "newline_delimited"
auth.strategy = "bearer"
auth.token = "${LENS_TOKEN}"
batch.max_events = 500
batch.timeout_secs = 1
```

Vector 0.60 and later fill in `${LENS_TOKEN}` only when `VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true` is set in Vector's environment. Without it the literal text is sent, and Lens answers 401.

Vector's `timestamp` and `message` map to `_time` and `message`. Change `sources.app` for other inputs, for example `type = "docker_logs"`, `"journald"` or `"kubernetes_logs"`.

## JSON logs

If your program logs JSON, unpack it first, so that its fields can be searched. Lines that are not JSON pass through unchanged.

```toml
[transforms.parsed]
type = "remap"
inputs = ["app"]
source = '''
parsed, err = parse_json(.message)
if err == null && is_object(parsed) {
  . = merge(., object!(parsed))
}
.service = .service || "api"
'''
```

Then set `inputs = ["parsed"]` in the sink.

## Other shippers

Anything that can POST JSON with a header works the same way, for example Fluent Bit's `http` output with `Format json_lines`. The rules are on the [HTTP](/docs/http) page. If the tool speaks OTLP, use [OpenTelemetry](/docs/opentelemetry).
