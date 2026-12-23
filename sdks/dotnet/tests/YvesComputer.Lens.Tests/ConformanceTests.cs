using System.Diagnostics;
using System.Globalization;
using System.Runtime.CompilerServices;
using System.Text.Json.Nodes;
using System.Text.RegularExpressions;

namespace YvesComputer.Lens.Tests;

/// <summary>Plays sdks/conformance/cases.json.</summary>
public class ConformanceTests
{
    private static readonly JsonNode Cases = JsonNode.Parse(File.ReadAllText(CasesFile()))!;

    private static string CasesFile([CallerFilePath] string here = "") =>
        Path.Combine(Path.GetDirectoryName(here)!, "../../../conformance/cases.json");

    private sealed class DemoError(string message, Exception? cause) : Exception(message, cause);

    private sealed class Throws
    {
        public override string ToString() => throw new InvalidOperationException("no");
    }

    private static LensClient Client(FakeServer server, JsonNode? overrides)
    {
        var options = new LensOptions { Url = server.Url };
        foreach (var (key, v) in Cases["defaults"]!.AsObject().Concat(overrides?.AsObject() ?? []))
        {
            switch (key)
            {
                case "token":
                    options.Token = (string?)v;
                    break;
                case "dataset":
                    options.Dataset = (string?)v;
                    break;
                case "service":
                    options.Service = (string?)v;
                    break;
                case "env":
                    options.Env = (string?)v;
                    break;
                case "level":
                    options.Level = Enum.Parse<LensLevel>((string)v!, ignoreCase: true);
                    break;
                case "redact" when v is JsonArray keys:
                    foreach (var extra in keys)
                    {
                        options.RedactKeys.Add((string)extra!);
                    }
                    break;
                case "redact":
                    options.Redact = (bool)v!;
                    break;
                case "flush_interval_ms":
                    options.FlushInterval = TimeSpan.FromMilliseconds((double)v!);
                    break;
                case "max_batch_events":
                    options.MaxBatchEvents = (int)v!;
                    break;
                case "max_queue":
                    options.MaxQueue = (int)v!;
                    break;
                case "retry_base_ms":
                    options.RetryBase = TimeSpan.FromMilliseconds((double)v!);
                    break;
                case "close_timeout_ms":
                    options.CloseTimeout = TimeSpan.FromMilliseconds((double)v!);
                    break;
                default:
                    throw new InvalidOperationException("unknown config key " + key);
            }
        }
        return new LensClient(options);
    }

    /// <summary>Turns case data into .NET values, for fields and for expectations.</summary>
    private static object? Build(JsonNode? v)
    {
        switch (v)
        {
            case null:
                return null;
            case JsonArray list:
                return list.Select(Build).ToList();
            case JsonValue value:
                return value.TryGetValue(out bool b) ? b : value.TryGetValue(out int i) ? i : value.TryGetValue(out double d) ? d : (string)value!;
        }
        switch ((string?)v["$type"])
        {
            case null:
                return v.AsObject().ToDictionary(p => p.Key, p => Build(p.Value));
            case "error":
                return new DemoError((string)v["message"]!, (Exception?)Build(v["cause"]));
            case "circular":
                var loop = new Dictionary<string, object?> { ["id"] = Build(v["id"]) };
                loop["self"] = loop;
                return loop;
            case "shared":
                var shared = Build(v["value"]);
                return new[] { shared, shared };
            case "nan":
                return double.NaN;
            case "inf":
                return double.PositiveInfinity;
            case "-inf":
                return double.NegativeInfinity;
            case "date":
                return DateTimeOffset.Parse((string)v["value"]!, CultureInfo.InvariantCulture).ToOffset(TimeSpan.FromHours(1));
            case "bytes":
                return new byte[(int)v["size"]!];
            case "throws":
                return new Throws();
            case "repeat":
                return string.Concat(Enumerable.Repeat((string)v["value"]!, (int)v["count"]!)) + (string?)v["suffix"];
            case "list":
                return Enumerable.Repeat(Build(v["value"]), (int)v["count"]!).ToList();
            case "nest":
                var leaf = Build(v["leaf"]) ?? 1;
                for (var i = 0; i < (int)v["depth"]!; i++)
                {
                    leaf = new Dictionary<string, object?> { ["n"] = leaf };
                }
                return leaf;
            default:
                throw new InvalidOperationException("unknown $type in " + v.ToJsonString());
        }
    }

    internal static void Compare(string path, object? want, JsonNode? got)
    {
        switch (want)
        {
            case Dictionary<string, object?> m when m.ContainsKey("$match"):
                Match(path, m, got);
                break;
            case Dictionary<string, object?> m:
                var o = Assert.IsType<JsonObject>(got);
                foreach (var (key, value) in m)
                {
                    if (!o.ContainsKey(key) && value is Dictionary<string, object?> matcher && matcher.GetValueOrDefault("$match") is "stack")
                    {
                        continue;
                    }
                    Assert.True(o.ContainsKey(key), $"{path}.{key} is missing");
                    Compare($"{path}.{key}", value, o[key]);
                }
                Assert.All(o, p => Assert.True(m.ContainsKey(p.Key), $"{path}.{p.Key} is not expected"));
                break;
            case List<object?> list:
                var a = Assert.IsType<JsonArray>(got);
                Assert.Equal(list.Count, a.Count);
                for (var i = 0; i < list.Count; i++)
                {
                    Compare($"{path}[{i}]", list[i], a[i]);
                }
                break;
            case int or double:
                Assert.Equal(Convert.ToDouble(want, CultureInfo.InvariantCulture), (double)got!);
                break;
            case bool b:
                Assert.Equal(b, (bool)got!);
                break;
            default:
                Assert.Equal((string?)want, (string?)got);
                break;
        }
    }

    private static void Match(string path, Dictionary<string, object?> m, JsonNode? got)
    {
        var ok = m["$match"] switch
        {
            "type_name" => Regex.IsMatch((string)got!, @"(^|[.:\\/$+])" + m["value"] + @"\z"),
            "stack" => !string.IsNullOrEmpty((string?)got),
            "time" => ((string)got!).EndsWith('Z') && Time(got).ToUnixTimeMilliseconds() == Time((string)m["value"]!).ToUnixTimeMilliseconds(),
            "number" => got is JsonValue && (int)got! >= (int)m["min"]! && (int)got! <= (int)m["max"]!,
            _ => false,
        };
        Assert.True(ok, $"{path}: {got?.ToJsonString()} does not match");
    }

    private static DateTimeOffset Time(JsonNode text) => DateTimeOffset.Parse((string)text!, CultureInfo.InvariantCulture);

    /// <summary>Checks _id and _time and removes them.</summary>
    internal static JsonObject Bare(JsonObject e)
    {
        Assert.Matches(@"^[0-9A-Za-z_-]{16,64}\z", (string)e["_id"]!);
        Assert.Matches(@"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,}Z\z", (string)e["_time"]!);
        Assert.True((DateTimeOffset.UtcNow - Time(e["_time"]!)).Duration() < TimeSpan.FromMinutes(1));
        var bare = e.DeepClone().AsObject();
        bare.Remove("_id");
        bare.Remove("_time");
        return bare;
    }

    private static TheoryData<string> Names(string section)
    {
        var names = new TheoryData<string>();
        foreach (var c in Cases[section]!.AsArray())
        {
            names.Add((string)c!["name"]!);
        }
        return names;
    }

    private static JsonNode Find(string section, string name) => Cases[section]!.AsArray().Single(c => (string?)c!["name"] == name)!;

    public static TheoryData<string> EventCases => Names("events");

    public static TheoryData<string> TransportCases => Names("transport");

    [Theory]
    [MemberData(nameof(EventCases))]
    public async Task Events(string name)
    {
        var c = Find("events", name);
        await using var server = FakeServer.Start();
        await using var root = Client(server, c["config"]);
        foreach (var call in c["calls"]!.AsArray())
        {
            var scopes = new Stack<IDisposable>();
            foreach (var fields in call!["context"]?.AsArray() ?? [])
            {
                scopes.Push(LensClient.BeginScope(Build(fields)!));
            }
            var log = root;
            foreach (var fields in call["with"]?.AsArray() ?? [])
            {
                log = log.With(Build(fields)!);
            }
            Action<string, object?> write = (string?)call["level"] switch
            {
                "trace" => log.Trace,
                "debug" => log.Debug,
                "info" => log.Info,
                "warn" => log.Warn,
                "error" => log.Error,
                _ => log.Fatal,
            };
            write((string)call["message"]!, Build(call["fields"]));
            while (scopes.TryPop(out var scope))
            {
                scope.Dispose();
            }
        }
        Assert.True(await root.FlushAsync());
        var events = server.Delivered;
        var expect = c["expect"]!.AsArray();
        Assert.Equal(expect.Count, events.Count);
        Assert.Equal(events.Count, events.Select(e => (string)e["_id"]!).Distinct().Count());
        for (var i = 0; i < events.Count; i++)
        {
            Compare("event", Build(expect[i]), Bare(events[i]));
        }
    }

    [Fact]
    public async Task RedactionKeys()
    {
        await using var server = FakeServer.Start();
        await using var log = Client(server, null);
        var want = new Dictionary<string, object?> { ["level"] = "info", ["message"] = "keys", ["service"] = "conformance", ["env"] = "test" };
        var fields = new Dictionary<string, object?>();
        foreach (var (kind, value) in new (string, object)[] { ("redacted", "[redacted]"), ("kept", 1) })
        {
            foreach (var key in Cases["redaction_keys"]![kind]!.AsArray())
            {
                fields[(string)key!] = 1;
                want[(string)key!] = value;
            }
        }
        log.Info("keys", fields);
        await log.FlushAsync();
        Compare("event", want, Bare(server.Delivered.Single()));
    }

    [Fact(Skip = "the .NET SDK has no trace context helpers, System.Diagnostics.Activity reads and writes traceparent")]
    public void Traceparent()
    {
    }

    [Theory]
    [MemberData(nameof(TransportCases))]
    public async Task Transport(string name)
    {
        var c = Find("transport", name);
        using var stderr = new Stderr();
        await using var server = FakeServer.Start(c["server"]);
        var log = Client(server, c["config"]);
        var next = 0;
        foreach (var step in c["steps"]!.AsArray())
        {
            var watch = Stopwatch.StartNew();
            for (var i = 0; i < ((int?)step!["log"] ?? 0); i++)
            {
                var fields = new Dictionary<string, object?> { ["n"] = next++ };
                if ((int?)step["size"] is { } size)
                {
                    fields["pad"] = new string('a', size);
                }
                log.Info("m", fields);
            }
            if (step["flush"] != null)
            {
                log.Flush();
            }
            if (step["close"] != null)
            {
                log.Dispose();
            }
            if ((int?)step["wait_delivered"] is { } count)
            {
                while (server.Delivered.Count < count && watch.Elapsed < TimeSpan.FromSeconds(5))
                {
                    await Task.Delay(5);
                }
            }
            Assert.True(watch.ElapsedMilliseconds <= ((int?)step["within_ms"] ?? int.MaxValue), $"{step} took {watch.ElapsedMilliseconds} ms");
        }
        await log.DisposeAsync();
        CheckTransport(c["expect"]!.AsObject(), server, stderr);
    }

    private static void CheckTransport(JsonObject expect, FakeServer server, Stderr stderr)
    {
        var requests = server.Requests;
        Assert.Empty(server.Invalid);
        var lost = 0;
        foreach (var report in server.DroppedReports)
        {
            var dropped = (int)report["dropped"]!;
            lost += dropped;
            Compare("lens.dropped", new Dictionary<string, object?>
            {
                ["level"] = "warn",
                ["message"] = "lens.dropped",
                ["service"] = "conformance",
                ["env"] = "test",
                ["dropped"] = dropped,
            }, Bare(report));
        }
        Assert.Equal((int?)expect["dropped"] ?? 0, lost);
        foreach (var (key, v) in expect)
        {
            switch (key)
            {
                case "requests":
                    Assert.Equal((int)v!, requests.Count);
                    break;
                case "min_requests":
                    Assert.True(requests.Count >= (int)v!);
                    break;
                case "delivered":
                    var (from, to) = ((int)v![0]!, (int)v[1]!);
                    Assert.Equal(Enumerable.Range(from, to - from), server.Delivered.Select(e => (int)e["n"]!));
                    break;
                case "dropped":
                    break;
                case "max_batch_events":
                    Assert.All(requests, r => Assert.True(r.Events.Count <= (int)v!));
                    break;
                case "max_batch_bytes":
                    Assert.All(requests, r => Assert.True(r.Bytes <= (int)v!));
                    break;
                case "same_ids":
                    Assert.All(requests, r => Assert.Equal(Ids(requests[0]), Ids(r)));
                    break;
                case "min_gap_ms":
                    Assert.True(requests[1].AtMs - requests[0].AtMs >= (int)v!);
                    break;
                case "headers":
                    Assert.All(requests, r =>
                    {
                        Assert.Equal(("POST", "/v1/ingest/app"), (r.Method, r.Path));
                        Assert.Equal("Bearer lens_test_token", r.Headers["Authorization"]);
                        Assert.Equal("application/x-ndjson", r.Headers["Content-Type"]);
                        Assert.Equal("gzip", r.Headers["Content-Encoding"]);
                        Assert.Equal("lens-dotnet/" + LensClient.Version, r.Headers["User-Agent"]);
                    });
                    break;
                case "warnings":
                    Assert.Equal((int)v!, stderr.Warnings);
                    break;
                default:
                    Assert.Fail("unknown expectation " + key);
                    break;
            }
        }
        Assert.DoesNotContain("lens_test_token", stderr.Text, StringComparison.Ordinal);
    }

    private static IEnumerable<string?> Ids(FakeServer.Request request) => request.Events.Select(e => (string?)e["_id"]);
}
