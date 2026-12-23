using System.Collections.Concurrent;
using System.Diagnostics;
using System.Globalization;
using System.Numerics;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization;
using Xunit.Abstractions;

namespace YvesComputer.Lens.Tests;

public class LensClientTests(ITestOutputHelper output)
{
    private static LensOptions To(FakeServer server) => new() { Url = server.Url, Token = "lens_test_token" };

    private static async Task<List<JsonObject>> Record(Func<LensClient, Task> body)
    {
        await using var server = FakeServer.Start();
        await using var log = new LensClient(To(server));
        await body(log);
        Assert.True(await log.FlushAsync());
        return server.Delivered;
    }

    private static Task<List<JsonObject>> Record(Action<LensClient> body) => Record(log =>
    {
        body(log);
        return Task.CompletedTask;
    });

    private sealed record Address(string City, string ApiKey);

    private readonly record struct Point(int X, string Secret);

    private sealed class Order
    {
        [JsonPropertyName("order_id")]
        public int Id { get; init; } = 7;

        [JsonIgnore]
        public string Hidden => "x";

        public string Password => "hunter2";

        public string Broken => throw new InvalidOperationException("no");

        public Address Address { get; init; } = new("Bern", "x");

        public Order? Next { get; set; }

        public string this[int i] => "indexer";
    }

    private static IEnumerable<int> Endless()
    {
        for (var i = 0; ; i++)
        {
            yield return i;
        }
    }

    [Fact]
    public async Task DotnetValues()
    {
        var order = new Order();
        order.Next = order;
        var e = (await Record(log => log.Info("dotnet", new
        {
            order,
            point = new Point(1, "x"),
            chr = 'c',
            level = DayOfWeek.Friday,
            big = BigInteger.Pow(2, 70),
            u64 = ulong.MaxValue,
            price = 1.50m,
            f32 = 0.1f,
            small = 1e-9,
            id = Guid.Empty,
            took = TimeSpan.FromSeconds(1.5),
            day = new DateOnly(2026, 1, 2),
            local = new DateTime(2026, 1, 2, 3, 4, 5, DateTimeKind.Unspecified),
            utc = new DateTime(2026, 1, 2, 3, 4, 5, DateTimeKind.Utc),
            maybe = (int?)null,
            set = new HashSet<int> { 1, 2 },
            endless = Endless(),
            map = new Dictionary<int, string> { [1] = "a" },
            element = JsonSerializer.Deserialize<JsonElement>("""{"token":"x","n":[1.0]}"""),
            node = new JsonObject { ["password"] = "x", ["ok"] = true },
            half = "a\ud83c",
            input_tokens = double.NaN,
        }))).Single();
        Assert.Equal(
            """{"order_id":7,"Password":"[redacted]","Broken":"[unserializable]","Address":{"City":"Bern","ApiKey":"[redacted]"},"Next":"[circular]"}""",
            e["order"]!.ToJsonString());
        Assert.Equal("""{"X":1,"Secret":"[redacted]"}""", e["point"]!.ToJsonString());
        Assert.Equal("c", (string?)e["chr"]);
        Assert.Equal("Friday", (string?)e["field_level"]);
        Assert.Equal("1180591620717411303424", (string?)e["big"]);
        Assert.Equal("18446744073709551615", e["u64"]!.ToJsonString());
        Assert.Equal("1.50", e["price"]!.ToJsonString());
        Assert.Equal("0.1", e["f32"]!.ToJsonString());
        Assert.Equal(1e-9, (double)e["small"]!);
        Assert.Equal("00000000-0000-0000-0000-000000000000", (string?)e["id"]);
        Assert.Equal("00:00:01.5000000", (string?)e["took"]);
        Assert.Equal("2026-01-02", (string?)e["day"]);
        Assert.Equal("2026-01-02T03:04:05", (string?)e["local"]);
        Assert.Equal("2026-01-02T03:04:05Z", (string?)e["utc"]);
        Assert.True(e.ContainsKey("maybe") && e["maybe"] == null);
        Assert.Equal("[1,2]", e["set"]!.ToJsonString());
        Assert.Contains("Endless", (string?)e["endless"], StringComparison.Ordinal);
        Assert.Equal("""{"1":"a"}""", e["map"]!.ToJsonString());
        Assert.Equal("""{"token":"[redacted]","n":[1.0]}""", e["element"]!.ToJsonString());
        Assert.Equal("""{"password":"[redacted]","ok":true}""", e["node"]!.ToJsonString());
        Assert.Equal("a\ufffd", (string?)e["half"]);
        Assert.Equal("[redacted]", (string?)e["input_tokens"]);
    }

    /// <summary>Every list holds the one before three times.</summary>
    [Fact]
    public async Task HugeObjectGraphsAreCut()
    {
        object graph = Enumerable.Repeat(1, 1000).ToList();
        for (var i = 0; i < 7; i++)
        {
            graph = new[] { graph, graph, new { again = graph } };
        }
        var json = (await Record(log => log.Info("huge", new { graph }))).Single().ToJsonString();
        Assert.Contains("[too big]", json, StringComparison.Ordinal);
        Assert.True(json.Length < 200_000);
    }

    [Fact]
    public async Task CausesAreLimitedAndStacksKept()
    {
        var error = new InvalidOperationException("root");
        for (var i = 0; i < 8; i++)
        {
            error = new InvalidOperationException("e", error);
        }
        var events = await Record(log =>
        {
            log.Error("chain", error);
            try
            {
                throw new AggregateException(new TimeoutException("slow"));
            }
            catch (AggregateException e)
            {
                log.Error("thrown", e);
            }
        });
        var count = 0;
        for (var e = events[0]["error"]; e != null; e = e["cause"])
        {
            count++;
        }
        Assert.Equal(6, count);
        Assert.Contains(nameof(CausesAreLimitedAndStacksKept), (string?)events[1]["error"]!["stack"], StringComparison.Ordinal);
        Assert.Equal("System.TimeoutException", (string?)events[1]["error"]!["cause"]!["type"]);
    }

    [Fact]
    public async Task ScopesFollowAsyncCallsAndStayApart()
    {
        var events = await Record(async log =>
        {
            async Task Handle(int id)
            {
                using var scope = LensClient.BeginScope(new { id });
                await Task.Delay(10);
                await Task.Run(() => log.Info("inside", new { expected = id }));
            }
            await Task.WhenAll(Enumerable.Range(0, 20).Select(Handle));
            log.Info("outside");
        });
        Assert.All(events.SkipLast(1), e => Assert.Equal((int)e["expected"]!, (int)e["id"]!));
        Assert.False(events[^1].ContainsKey("id"));
    }

    [Fact]
    public async Task EventsCarryTheCurrentActivity()
    {
        using var activity = new Activity("request").SetParentId("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01").Start();
        await using var server = FakeServer.Start();
        await using var log = new LensClient(To(server));
        log.Info("traced");
        activity.Stop();
        log.Info("not traced");
        await log.FlushAsync();
        Assert.Equal("4bf92f3577b34da6a3ce929d0e0e4736", (string?)server.Delivered[0]["trace_id"]);
        Assert.Equal(activity.SpanId.ToHexString(), (string?)server.Delivered[0]["span_id"]);
        Assert.False(server.Delivered[1].ContainsKey("trace_id"));
        Assert.All(server.Requests, r => Assert.False(r.Headers.ContainsKey("traceparent")));
    }

    [Fact]
    public async Task ConsoleWithoutToken()
    {
        using var stderr = new Stderr();
        await using var log = new LensClient(new LensOptions { Service = "web" });
        Assert.False(log.IsSending);
        log.Warn("careful", new { password = "hunter2" });
        Assert.True(await log.FlushAsync());
        Assert.Matches("""^[0-9:.]{12} WARN  careful \{"service":"web","password":"\[redacted]"}\n\z""", stderr.Text);
    }

    [Theory]
    [InlineData("not a url", "t")]
    [InlineData("ftp://example.com", "t")]
    [InlineData("https://example.com", "secret\nvalue")]
    public void BadConfigFallsBackToTheConsole(string url, string token)
    {
        using var stderr = new Stderr();
        using var log = new LensClient(new LensOptions { Url = url, Token = token });
        Assert.False(log.IsSending);
        Assert.Equal(1, stderr.Warnings);
        Assert.DoesNotContain("secret", stderr.Text, StringComparison.Ordinal);
    }

    [Fact]
    public async Task OddFieldsNeverThrow()
    {
        var events = await Record(log =>
        {
            log.Info(null!);
            log.Info("scalar", 42);
            log.Info("list", new[] { 1 });
            log.Info("map", new System.Collections.Hashtable { ["a"] = 1 });
            log.Info("typed map", new Dictionary<string, int> { ["a"] = 1 });
        });
        Assert.Equal("", (string?)events[0]["message"]);
        Assert.Equal(42, (int)events[1]["value"]!);
        Assert.Equal("[1]", events[2]["value"]!.ToJsonString());
        Assert.Equal(1, (int)events[3]["a"]!);
        Assert.Equal(1, (int)events[4]["a"]!);
    }

    [Fact]
    public async Task FlushHasADeadlineAndClosedClientsReturnAtOnce()
    {
        await using var server = FakeServer.Start(JsonNode.Parse("""[{"hang":true}]"""));
        var options = To(server);
        options.CloseTimeout = TimeSpan.FromMilliseconds(100);
        using var stderr = new Stderr();
        var log = new LensClient(options);
        log.Info("x");
        Assert.False(log.Flush(TimeSpan.FromMilliseconds(100)));
        log.Dispose();
        await log.DisposeAsync();
        log.Info("y");
        Assert.True(log.Flush());
        Assert.Equal(1, stderr.Warnings);
    }

    [Fact]
    public async Task RetryAfterCanBeADate()
    {
        var at = DateTimeOffset.UtcNow.AddSeconds(2);
        await using var server = FakeServer.Start(new JsonArray(
            new JsonObject { ["status"] = 503, ["headers"] = new JsonObject { ["Retry-After"] = at.ToString("R", CultureInfo.InvariantCulture) } },
            new JsonObject { ["status"] = 200 }));
        await using var log = new LensClient(To(server));
        log.Info("x");
        await log.FlushAsync();
        Assert.InRange(server.Requests[1].AtMs - server.Requests[0].AtMs, 600, 2500);
    }

    [Theory]
    [InlineData("")]
    [InlineData("crash")]
    public async Task TheEndOfTheProcessSendsTheLastEvents(string how)
    {
        await using var server = FakeServer.Start();
        var start = new ProcessStartInfo("dotnet") { RedirectStandardError = true };
        start.ArgumentList.Add(Path.Combine(AppContext.BaseDirectory, "Forgetful.dll"));
        if (how.Length > 0)
        {
            start.ArgumentList.Add(how);
        }
        start.Environment["LENS_TOKEN"] = "from_env";
        start.Environment["LENS_URL"] = server.Url;
        start.Environment["LENS_DATASET"] = "my data";
        start.Environment["DOTNET_DbgEnableMiniDump"] = "0";
        using var process = Process.Start(start)!;
        await process.StandardError.ReadToEndAsync();
        await process.WaitForExitAsync();
        Assert.Equal("last words", (string?)server.Delivered.Single()["message"]);
        Assert.Equal("/v1/ingest/my%20data", server.Requests[0].Path);
        Assert.Equal("Bearer from_env", server.Requests[0].Headers["Authorization"]);
    }

    /// <summary>Eight threads, 100,000 events: none is lost, none is doubled, each thread's order is kept.</summary>
    [Fact]
    public async Task Load()
    {
        const int Threads = 8, Each = 12_500;
        await using var server = FakeServer.Start();
        var options = To(server);
        options.MaxQueue = Threads * Each;
        await using var log = new LensClient(options);
        var watch = Stopwatch.StartNew();
        var threads = Enumerable.Range(0, Threads).Select(t => new Thread(() =>
        {
            var bound = log.With(new { thread = t });
            for (var n = 0; n < Each; n++)
            {
                bound.Info("request handled", new { n, path = "/api/orders", status = 200, duration_ms = 12.5 });
            }
        })).ToList();
        threads.ForEach(t => t.Start());
        threads.ForEach(t => t.Join());
        var logged = watch.ElapsedMilliseconds;
        await log.FlushAsync();
        output.WriteLine($"load: {Threads * Each} events logged in {logged} ms, delivered after {watch.ElapsedMilliseconds} ms");
        var next = new int[Threads];
        var ids = new ConcurrentDictionary<string, bool>();
        foreach (var e in server.Delivered)
        {
            Assert.True(ids.TryAdd((string)e["_id"]!, true));
            Assert.Equal(next[(int)e["thread"]!]++, (int)e["n"]!);
        }
        Assert.Equal(Threads * Each, ids.Count);
    }
}
