# SDK conformance cases

`cases.json` is the shared test suite of every Lens SDK. Each SDK has a runner in its own test folder that reads this
file, starts a fake ingest server on `127.0.0.1`, plays the cases through its public API and compares the result.
A case an SDK cannot run must be listed as skipped with the reason, never silently passed.

## Wire format

    POST {url}/v1/ingest/{dataset}
    Authorization: Bearer <token>
    Content-Type: application/x-ndjson
    Content-Encoding: gzip
    User-Agent: lens-<lang>/<version>

The body is one JSON object per line. The answer is `{"ingested":n,"failed":n,"failures":[{"index","error"}]}`.

One event:

    {"_id":"06f3k...","_time":"2026-01-02T03:04:05.678Z","level":"info","message":"user signed in","service":"web","env":"production","user_id":42}

- `_id`: made by the client, unique, `^[0-9A-Za-z_-]{16,64}$`. A retry sends the same `_id`.
- `_time`: when the call was made, RFC 3339 in UTC, at least milliseconds.
- `level`: `trace|debug|info|warn|error|fatal`. `message`: always a string.
- `service` and `env` are left out when not configured.
- Fields sit at the top level of the object, in their original nesting. A dot in a key is just a dot.

## Rules

**Precedence**, low to high: `service`/`env` from config, context-scoped fields, bound fields (`with`), fields of the call. The merge is shallow.
`_id`, `_time`, `level` and `message` inside fields are renamed to `field__id`, `field__time`, `field_level`, `field_message`.

**Values.** Strings, booleans, null, finite numbers, maps and lists stay as they are. NaN and infinities become the strings `NaN`, `Infinity`,
`-Infinity`. Dates become RFC 3339 UTC. Bytes become `[<n> bytes]`. Integers too big for the language's JSON numbers become strings.
A reference to a container that is still open becomes `[circular]`. Other objects use the language's usual plain form (public fields or
string form). A value whose conversion throws becomes `[unserializable]`. The event is always sent.
An SDK may stop after 50,000 values in one event, so that a huge object graph cannot block the app; the first value it leaves out becomes `[too big]`.

**Errors** anywhere in the fields become `{type, message, stack, cause?}`, with at most 5 causes. `type` may be qualified (`app.DemoError`).
`stack` is left out where the language has none. An SDK may add `code` when the error has one.

**Redaction** looks at keys at every depth, not at text. It replaces the whole value with `[redacted]`, whatever its type:

1. Lowercase the key. If it equals one of the user's extra keys (also lowercased): redact.
2. If it does not contain a match of `password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card`: keep.
3. Remove every match of `tokens|token[-_]?(count|usage|limit|budget)` from the key. If the rest still matches the pattern of step 2: redact.
4. The key is a counter. Keep numbers, booleans, null, objects (which are then walked as usual) and strings of only digits
   (`^[0-9]+(\.[0-9]+)?$`). Redact other strings and lists.

`redact: false` turns it off, a list adds keys. `redaction_keys` in `cases.json` lists keys for a quick unit test; use the value `1`.

**Sizes.** A string over 65,536 UTF-8 bytes is cut to the longest prefix of whole characters of at most 65,000 bytes, then `... [cut, <original bytes> bytes]`
is added. The event object is depth 1; a container at depth 11 becomes `[too deep]`. An event still over 1,000,000 bytes of JSON keeps only
`_id, _time, level, message, service, env, trace_id, span_id` plus `lens_truncated: true` and `lens_bytes: <size before>`.

**Transport.** One request at a time per client, in order. A batch goes out when the oldest queued event is 1 s old, at 500 events, or at
1 MB of uncompressed JSON. The queue holds 10,000 events; when it is full the oldest goes. Lost events (full queue, or a batch given up after
its last try) are counted and reported with the next batch as `{level:"warn", message:"lens.dropped", dropped:<n>}`; that event gets the
usual `_id`, `_time`, `service` and `env`, and does not count against batch size or queue.
Batches refused with a 4xx are not part of that count, the local warning covers them.

- Retry on network errors, timeouts (10 s per request), 408, 429 and 5xx: at most 5 tries. Wait `min(30 s, 0.5 s * 2^n)` times a random factor
  between 0.5 and 1, or `Retry-After` (seconds or HTTP date, at most 60 s) when the server sends it.
- Any other 4xx: no retry. The batch is dropped and one warning per client goes to stderr. Later batches are still tried, silently.
- `flush()` returns when everything queued before the call is delivered or dropped. `close()` flushes with a deadline (default 5 s), stops
  the background work and ignores later calls. Neither throws.
- No token: no request, no background thread, console output only.
- The SDK's own warnings start with `lens:`, go to stderr and never contain the token.

## How to read a case

`defaults` is the base config of every case, `config` in the case overrides it. The runner adds `url`. Config keys map to the SDK's own options:
`token dataset service env level redact flush_interval_ms max_batch_events max_queue retry_base_ms close_timeout_ms`.
`requires` names a language feature: `context` (context-scoped fields), `error_argument`, `error_cause`, `circular`, `shared`, `nonfinite`,
`date`, `bytes`, `throws`. Skip the case if the language or the SDK's value type cannot express it, and print that it was skipped.

### events

Run `calls` in order, flush, compare all received events with `expect`: same count, same order, equal after removing `_id` and `_time`
(check those two for form). Extra keys are a failure. Numbers compare by value.

A call logs `message` at `level` with `fields`. `context` is a list of nested context scopes around the call, outermost first. `with` is a list of
chained `with()` calls. In input and in `expect`, objects with `$type` stand for built values:

| `$type` | Value |
|---|---|
| `error` | an error object of a class called `name`, with `message` and optional `cause`. If the whole `fields` is one, pass the error in place of fields |
| `circular` | a map with `id` and a key `self` that points to the map |
| `shared` | a list with the same `value` object twice |
| `nan`, `inf`, `-inf` | the float |
| `date` | the language's date or time value |
| `bytes` | `size` bytes, any content |
| `throws` | an object whose conversion to JSON and to a string throws |
| `repeat` | `value` repeated `count` times, then `suffix` if given |
| `list` | a list of `count` times `value` |
| `nest` | `depth` nested maps, each under the key `n`; the innermost is `{"n": leaf}`, `leaf` is `1` by default. `depth: 2` is `{"n":{"n":1}}` |

Matchers in `expect`:

| `$match` | Passes when |
|---|---|
| `type_name` | equal to `value`, or ends with `.`, `:`, `\`, `/` or `$` followed by `value` |
| `stack` | a non-empty string; the key may also be missing if the language has no stacks |
| `time` | parses to the same instant as `value`, to the millisecond |
| `number` | a number between `min` and `max` |

### traceparent

Only for SDKs with W3C trace context helpers. Parse `header`; compare, or expect "none" when `invalid`.

### transport

`server` lists the fake server's answers in order; the last one repeats, no list means always 200. An answer is `status` with optional
`headers`, `reset: true` (close the connection without an answer), or `hang: true` (never answer). A 200 body is `{"ingested":<lines>,"failed":0,"failures":[]}`.

Steps: `log: n` sends n info events with message `m` and a field `n` that counts up from 0 over the whole case; `size` adds a field `pad`
of that many `a`. `flush` and `close` call the method and wait, `within_ms` limits the time it may take. `wait_delivered` waits until that many
events got a 200, without calling flush.

Expect:

| Key | Meaning |
|---|---|
| `requests`, `min_requests` | number of requests the server saw |
| `delivered: [from, to]` | the events answered with 200, without `lens.dropped`, are exactly `n` = from..to-1, once each and in order |
| `dropped` | sum of `dropped` over delivered `lens.dropped` events; when the key is missing there must be none |
| `max_batch_events`, `max_batch_bytes` | upper bound for every request, body uncompressed, `lens.dropped` not counted |
| `same_ids` | every request carries the same `_id` list |
| `min_gap_ms` | time between the first and second request |
| `headers` | method, path and headers match the wire format above |
| `warnings` | number of lines starting with `lens:` on stderr |

Every request must be valid gzip and NDJSON. After each case the client is closed.
