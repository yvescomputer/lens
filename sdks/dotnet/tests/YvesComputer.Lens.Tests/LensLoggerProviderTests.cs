using System.Text.Json.Nodes;
using Microsoft.Extensions.Configuration;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Logging;

namespace YvesComputer.Lens.Tests;

public class LensLoggerProviderTests
{
    private static ServiceProvider Services(FakeServer server) => new ServiceCollection()
        .AddLogging(logging => logging
            .AddConfiguration(new ConfigurationBuilder()
                .AddInMemoryCollection([new("Lens:LogLevel:Default", "Debug"), new("Lens:LogLevel:Noisy", "Error")])
                .Build())
            .AddLens(o =>
            {
                o.Url = server.Url;
                o.Token = "t";
                o.Service = "web";
            }))
        .BuildServiceProvider();

    [Fact]
    public async Task WritesTemplatesScopesAndErrors()
    {
        await using var server = FakeServer.Start();
        await using (var services = Services(server))
        {
            var logger = services.GetRequiredService<ILogger<LensLoggerProviderTests>>();
            using (logger.BeginScope(new Dictionary<string, object?> { ["request_id"] = "r1", ["order"] = 1 }))
            using (logger.BeginScope("import {File}", "a.csv"))
            using (logger.BeginScope("step two"))
            {
                logger.LogWarning(new EventId(3, "Late"), "Order {order} of {user} is late, {token}", 7, "ann", "secret-value");
            }
            logger.LogError(new InvalidOperationException("boom"), "failed");
            logger.LogCritical("dead");
            logger.LogTrace("hidden");
            services.GetRequiredService<ILoggerFactory>().CreateLogger("Noisy.Library").LogWarning("hidden by its category");
            services.GetRequiredService<LensClient>().Info("direct");
        }

        var events = server.Delivered;
        Assert.Equal(["warn", "error", "fatal", "info"], events.Select(e => (string?)e["level"]));
        ConformanceTests.Compare("event", new Dictionary<string, object?>
        {
            ["level"] = "warn",
            ["message"] = "Order 7 of ann is late, secret-value",
            ["service"] = "web",
            ["logger"] = typeof(LensLoggerProviderTests).FullName,
            ["event_id"] = 3,
            ["event_name"] = "Late",
            ["template"] = "Order {order} of {user} is late, {token}",
            ["order"] = 7,
            ["user"] = "ann",
            ["token"] = "[redacted]",
            ["request_id"] = "r1",
            ["File"] = "a.csv",
            ["scope"] = new List<object?> { "step two" },
        }, ConformanceTests.Bare(events[0]));
        Assert.Equal("System.InvalidOperationException", (string?)events[1]["error"]!["type"]);
    }

    private sealed class Bad
    {
        public override string ToString() => throw new InvalidOperationException("no");
    }

    [Fact]
    public async Task AValueThatThrowsCostsOnlyItself()
    {
        await using var server = FakeServer.Start();
        await using (var services = Services(server))
        {
            services.GetRequiredService<ILogger<Bad>>().LogInformation("got {thing} and {count}", new Bad(), 2);
        }
        var e = server.Delivered.Single();
        Assert.Equal("got {thing} and {count}", (string?)e["message"]);
        Assert.Equal("[unserializable]", (string?)e["thing"]);
        Assert.Equal(2, (int)e["count"]!);
    }

    [Fact]
    public void DoesNothingWithoutToken()
    {
        using var stderr = new Stderr();
        using var client = new LensClient();
        using var provider = new LensLoggerProvider(client);
        var logger = provider.CreateLogger("x");
        Assert.False(logger.IsEnabled(LogLevel.Critical));
        logger.LogCritical("x");
        Assert.Equal("", stderr.Text);
    }
}
