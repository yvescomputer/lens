using System.Diagnostics;
using System.IO.Compression;
using System.Text;
using System.Text.Json.Nodes;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.Logging;

namespace YvesComputer.Lens.Tests;

/// <summary>An ingest server on 127.0.0.1 that keeps what it gets.</summary>
internal sealed class FakeServer : IAsyncDisposable
{
    /// <param name="Bytes">Size of the uncompressed body without lens.dropped events.</param>
    internal sealed record Request(
        double AtMs, string Method, string Path, Dictionary<string, string> Headers, List<JsonObject> Events, int Bytes, bool Delivered);

    private readonly WebApplication app;
    private readonly JsonArray answers;
    private readonly List<Request> requests = [];
    private readonly List<string> invalid = [];
    private readonly CancellationTokenSource ended = new();

    public string Url { get; }

    private FakeServer(JsonArray answers)
    {
        this.answers = answers;
        var builder = WebApplication.CreateSlimBuilder();
        builder.Logging.ClearProviders();
        builder.WebHost.UseUrls("http://127.0.0.1:0");
        app = builder.Build();
        app.Run(HandleAsync);
        app.StartAsync().GetAwaiter().GetResult();
        Url = app.Urls.Single();
    }

    public static FakeServer Start(JsonNode? answers = null) => new(answers?.AsArray() ?? []);

    private async Task HandleAsync(HttpContext context)
    {
        var at = Stopwatch.GetTimestamp() * 1000.0 / Stopwatch.Frequency;
        var events = new List<JsonObject>();
        var bytes = 0;
        string? problem = null;
        try
        {
            using var gzip = new GZipStream(context.Request.Body, CompressionMode.Decompress);
            using var reader = new StreamReader(gzip, new UTF8Encoding(false, true));
            var body = await reader.ReadToEndAsync();
            Assert.EndsWith("\n", body, StringComparison.Ordinal);
            foreach (var line in body[..^1].Split('\n'))
            {
                var e = JsonNode.Parse(line)!.AsObject();
                events.Add(e);
                bytes += (string?)e["message"] == "lens.dropped" ? 0 : Encoding.UTF8.GetByteCount(line) + 1;
            }
        }
        catch (Exception e)
        {
            problem = e.ToString();
        }

        JsonNode answer;
        lock (requests)
        {
            answer = answers.Count == 0 ? new JsonObject() : answers[Math.Min(requests.Count, answers.Count - 1)]!;
            if (problem != null)
            {
                invalid.Add(problem);
            }
            var delivered = (int?)answer["status"] is null or 200 && answer["reset"] == null && answer["hang"] == null;
            requests.Add(new Request(
                at, context.Request.Method, context.Request.Path.ToUriComponent(), Headers(context), events, bytes, delivered));
        }
        if (answer["reset"] != null)
        {
            context.Abort();
            return;
        }
        if (answer["hang"] != null)
        {
            using var both = CancellationTokenSource.CreateLinkedTokenSource(ended.Token, context.RequestAborted);
            await Task.Delay(Timeout.Infinite, both.Token).ContinueWith(_ => { }, TaskScheduler.Default);
            return;
        }
        context.Response.StatusCode = (int?)answer["status"] ?? 200;
        foreach (var (name, value) in answer["headers"]?.AsObject() ?? [])
        {
            context.Response.Headers[name] = (string?)value;
        }
        await context.Response.WriteAsync($$"""{"ingested":{{events.Count}},"failed":0,"failures":[]}""");
    }

    private static Dictionary<string, string> Headers(HttpContext context) =>
        context.Request.Headers.ToDictionary(h => h.Key, h => h.Value.ToString(), StringComparer.OrdinalIgnoreCase);

    public List<Request> Requests
    {
        get
        {
            lock (requests)
            {
                return [.. requests];
            }
        }
    }

    public List<string> Invalid
    {
        get
        {
            lock (requests)
            {
                return [.. invalid];
            }
        }
    }

    /// <summary>Events answered with 200, without lens.dropped.</summary>
    public List<JsonObject> Delivered => Answered().Where(e => (string?)e["message"] != "lens.dropped").ToList();

    public List<JsonObject> DroppedReports => Answered().Where(e => (string?)e["message"] == "lens.dropped").ToList();

    private IEnumerable<JsonObject> Answered() => Requests.Where(r => r.Delivered).SelectMany(r => r.Events);

    public async ValueTask DisposeAsync()
    {
        await ended.CancelAsync();
        await app.DisposeAsync();
        ended.Dispose();
    }
}
