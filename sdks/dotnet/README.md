# Lens for .NET

Structured logs for [Lens](https://github.com/yvescomputer/lens). .NET 8 or later. The only dependency is `Microsoft.Extensions.Logging.Abstractions`.

## Start in 60 seconds

The package is not on NuGet yet, so build it and keep it in your repository:

```sh
git clone --depth 1 https://github.com/yvescomputer/lens /tmp/lens
dotnet pack /tmp/lens/sdks/dotnet/src/YvesComputer.Lens -o vendor
dotnet new nugetconfig   # not needed if you have one
dotnet nuget add source ./vendor --name vendor --configfile nuget.config
dotnet add package YvesComputer.Lens
export LENS_TOKEN=lens_...
```

ASP.NET Core and other hosts:

```csharp
var builder = WebApplication.CreateBuilder(args);
builder.Logging.AddLens(o => o.Service = "web");
```

Everything written through `ILogger` now also goes to Lens. Template values and scopes become fields, exceptions get type, message, stack and cause.

```csharp
logger.LogInformation("Order {OrderId} paid", 7);
```

Without a host:

```csharp
using YvesComputer.Lens;

await using var log = new LensClient(new LensOptions { Service = "web" });
log.Info("user signed in", new { user_id = 42 });
log.Error("payment failed", exception);
```

Create one client per process. With `AddLens` you can inject `LensClient` for direct use.

Without a token, the direct API prints to stderr and the `ILogger` provider does nothing.

## Fields and context

```csharp
var billing = log.With(new { component = "billing" });          // on every event of this client

using (LensClient.BeginScope(new { request_id = id }))          // on every event, follows async calls
{
    await HandleAsync();
}
```

Fields can be an anonymous object, a dictionary, any object with public properties, or an exception. Dictionaries, collections, records and `System.Text.Json`
values keep their structure. `[JsonIgnore]` and `[JsonPropertyName]` are respected. Types with their own `ToString()` are sent as text,
where redaction cannot look inside.

Events get `trace_id` and `span_id` from `Activity.Current`, which ASP.NET Core sets for each request.

## Filter levels

`appsettings.json` works as for every provider:

```json
{ "Logging": { "Lens": { "LogLevel": { "Default": "Information", "Microsoft.AspNetCore": "Warning" } } } }
```

## Settings

| Option | Variable | Default |
|---|---|---|
| `Token` | `LENS_TOKEN` | none |
| `Dataset` | `LENS_DATASET` | `default` |
| `Url` | `LENS_URL` | `https://lens.yves.computer` |
| `Service` | `LENS_SERVICE` | |
| `Env` | `LENS_ENV` | |
| `Level` | | `Trace` |
| `RedactKeys`, `Redact = false` | | keys such as `password`, `token`, `cookie`, `api_key` are always redacted |
| `FlushInterval` | | 1 s |
| `MaxBatchEvents` | | 500 |
| `MaxQueue` | | 10,000 |
| `RetryBase` | | 500 ms |
| `CloseTimeout` | | 5 s |
| `HttpHandler` | | for proxies or custom TLS |

## What to expect

- Logging never waits for the network and never throws. One background task sends batches with gzip.
- Network errors, 429 and 5xx are tried up to 5 times. When the queue is full, the oldest events go, and an event `lens.dropped` says how many.
- Disposing the client, the end of the process and an unhandled exception send what is queued, for at most `CloseTimeout`. `FlushAsync()` waits for everything logged so far.
- Redaction looks at field names, not at the text of messages.

## Development

```sh
dotnet test   # with the shared cases in ../conformance
dotnet pack src/YvesComputer.Lens
```

MIT license.
