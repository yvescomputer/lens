---
title: .NET
description: Log from C# directly or through Microsoft.Extensions.Logging, as used by ASP.NET Core.
order: 190
section: Send logs
---
.NET 8 or newer. The package is not on NuGet yet, so build it and keep it in your repository, where CI finds it too:

```sh
git clone --depth 1 https://github.com/yvescomputer/lens /tmp/lens
dotnet pack /tmp/lens/sdks/dotnet/src/YvesComputer.Lens -o vendor
dotnet new nugetconfig
dotnet nuget add source ./vendor --name vendor --configfile nuget.config
dotnet add package YvesComputer.Lens
export LENS_TOKEN=lens_...
```

If you already have a `nuget.config`, skip `dotnet new nugetconfig`.

```csharp
using YvesComputer.Lens;

await using var log = new LensClient(new LensOptions { Service = "web" });

log.Info("user signed in", new { user_id = 42 });

try
{
    throw new InvalidOperationException("card declined");
}
catch (InvalidOperationException e)
{
    log.Error("payment failed", new { error = e, order = 7 });
}
```

Fields can be an anonymous object, a dictionary, any object with public properties, or an exception. An exception becomes `error.type`, `error.message` and `error.stack`. Create one client per process. Without a token, events are printed to stderr and nothing is sent.

## ASP.NET Core and Microsoft.Extensions.Logging

```csharp
var builder = WebApplication.CreateBuilder(args);
builder.Logging.AddLens(o => o.Service = "web");
```

Your code logs as before, and the providers you have stay:

```csharp
logger.LogInformation("Order {OrderId} placed in {Region}", 7, "eu");
```

The values of the template become fields, here `OrderId` and `Region`, and so do scopes. The template itself is the field `template`, which is handy for grouping, and the category is `logger`. `LensClient` can be injected where you want to log fields directly.

To send less to Lens than to the console, set levels for it in `appsettings.json`:

```json
{
  "Logging": {
    "Lens": { "LogLevel": { "Default": "Information", "Microsoft.AspNetCore": "Warning" } }
  }
}
```

Without a token the provider does nothing.

## Traces

When an `Activity` is running, as during every ASP.NET Core request, events carry its `trace_id` and `span_id`. `HttpClient` passes the trace on to the services you call.

## Bound and scoped fields

```csharp
var db = log.With(new { component = "db" }); // every event of this client

using (LensClient.BeginScope(new { request_id = "r1" })) // every event inside, also after await
{
    db.Info("query done", new { duration_ms = 3.2 });
}
```

## Settings

`LensOptions` has `Token`, `Dataset`, `Url`, `Service`, `Env`, `Level`, `RedactKeys`, `Redact`, `FlushInterval`, `MaxBatchEvents`, `MaxQueue`, `RetryBase`, `CloseTimeout` and `HttpHandler`. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

`await log.FlushAsync()` waits until everything logged so far is delivered. Disposing the client sends what is queued, for at most 5 seconds.
