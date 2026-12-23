namespace YvesComputer.Lens;

/// <summary>Configures a <see cref="LensClient"/>. Every setting is optional.</summary>
public sealed class LensOptions
{
    /// <summary>Default LENS_TOKEN. Without one, events are printed to stderr and nothing is sent.</summary>
    public string? Token { get; set; }

    /// <summary>Default LENS_DATASET, then <c>default</c>.</summary>
    public string? Dataset { get; set; }

    /// <summary>Default LENS_URL, then <c>https://lens.yves.computer</c>.</summary>
    public string? Url { get; set; }

    /// <summary>Default LENS_SERVICE.</summary>
    public string? Service { get; set; }

    /// <summary>Default LENS_ENV.</summary>
    public string? Env { get; set; }

    /// <summary>The lowest level that is sent.</summary>
    public LensLevel Level { get; set; } = LensLevel.Trace;

    /// <summary>Keys to redact besides the built-in ones. They match the whole key, in any case.</summary>
    public ICollection<string> RedactKeys { get; } = [];

    /// <summary>Set to false to send every value as it is.</summary>
    public bool Redact { get; set; } = true;

    /// <summary>How long an event waits for others.</summary>
    public TimeSpan FlushInterval { get; set; } = TimeSpan.FromSeconds(1);

    /// <summary>A batch goes out at this many events, or at 1 MB.</summary>
    public int MaxBatchEvents { get; set; } = 500;

    /// <summary>When the queue is full, the oldest event is dropped and counted.</summary>
    public int MaxQueue { get; set; } = 10_000;

    /// <summary>The first retry delay. It doubles each time.</summary>
    public TimeSpan RetryBase { get; set; } = TimeSpan.FromMilliseconds(500);

    /// <summary>How long disposing and the end of the process wait for the last events.</summary>
    public TimeSpan CloseTimeout { get; set; } = TimeSpan.FromSeconds(5);

    /// <summary>
    /// Replaces the default handler, for proxies or custom TLS. It is not disposed. Leave redirects off, they could
    /// carry the token away.
    /// </summary>
    public HttpMessageHandler? HttpHandler { get; set; }
}
