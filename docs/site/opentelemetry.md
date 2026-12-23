---
title: OpenTelemetry
description: Send logs and traces over OTLP from an SDK or a Collector, without a Lens SDK.
order: 210
section: Send logs
---
Lens accepts OTLP over HTTP at `/v1/logs` and `/v1/traces`, as protobuf or JSON. Metrics and OTLP over gRPC are not supported.

## From an SDK

The standard variables are enough for most languages:

```sh
OTEL_SERVICE_NAME=checkout
OTEL_EXPORTER_OTLP_ENDPOINT=https://lens.yves.computer
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20lens_...,X-Lens-Dataset=web"
OTEL_METRICS_EXPORTER=none
```

The space after `Bearer` is written `%20`, because the header variable is percent-encoded. Without `X-Lens-Dataset` events go to the dataset `default`.

## From a Collector

```yaml
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 127.0.0.1:4317
      http:
        endpoint: 127.0.0.1:4318

exporters:
  otlp_http/lens:
    endpoint: https://lens.yves.computer
    headers:
      Authorization: Bearer ${env:LENS_TOKEN}
      X-Lens-Dataset: web

service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [otlp_http/lens]
    traces:
      receivers: [otlp]
      exporters: [otlp_http/lens]
```

Older Collector versions call the exporter `otlphttp`.

## What it looks like in Lens

| OTLP | Lens |
|---|---|
| resource `service.name` | `service` |
| other resource attributes | `resource.*`, like `resource.host.name` |
| log severity number, else its text | `level` |
| log body | `message` when it is text, else `body` |
| log and span attributes | fields of the event, under their own names |
| trace and span ids | `trace_id`, `span_id` as hex |
| instrumentation scope name | `scope.name` |

A span becomes one event with `kind: "span"`, `name`, `duration_ms`, `parent_span_id`, `span_kind` and `status` (`ok`, `error` or `unset`). Its span events and links are in `events` and `links`. A failed span has the level `error`, every other span `info`.

```lql
['web']
| where kind == "span" and duration_ms > 500
| summarize count(), percentile(duration_ms, 95) by name
```

Open any event with a `trace_id` to see its whole trace with the logs in between.
