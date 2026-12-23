using System.Collections;
using System.Diagnostics;
using System.Globalization;

namespace YvesComputer.Lens;

/// <summary>
/// Writes structured logs to Lens.
/// <code>
/// await using var log = new LensClient(); // token from LENS_TOKEN
/// log.Info("user signed in", new { user_id = 42 });
/// </code>
/// Logging never waits for the network and never throws. Without a token, events are printed to stderr. Instances
/// are safe for use by many threads. Create one per process.
/// </summary>
/// <remarks>
/// Fields can be an anonymous object, a dictionary with string keys, any object with public properties, or an
/// exception, which becomes the field <c>error</c>. When <see cref="Activity.Current"/> is set, events get its
/// <c>trace_id</c> and <c>span_id</c>.
/// </remarks>
public sealed class LensClient : IDisposable, IAsyncDisposable
{
    /// <summary>The SDK version sent in the User-Agent header.</summary>
    public const string Version = "0.1.0";

    private static readonly AsyncLocal<Dictionary<string, object?>?> Scope = new();
    private static readonly Dictionary<string, object?> None = [];

    private readonly Shared shared;
    private readonly Dictionary<string, object?> bound;

    /// <summary>What a client shares with everything derived from it by <see cref="With"/>.</summary>
    private sealed record Shared(Dictionary<string, object?> Base, LensLevel Minimum, Redactor Redactor)
    {
        /// <summary>Null without a token.</summary>
        public Transport? Transport { get; set; }
    }

    /// <summary>A client configured by the LENS_ variables, and by the options when given.</summary>
    public LensClient(LensOptions? options = null)
    {
        options ??= new LensOptions();
        bound = None;
        var fields = new Dictionary<string, object?>();
        if (Or(options.Service, "LENS_SERVICE") is { } service)
        {
            fields["service"] = service;
        }
        if (Or(options.Env, "LENS_ENV") is { } env)
        {
            fields["env"] = env;
        }
        var redactor = new Redactor(options.Redact, options.RedactKeys);
        shared = new Shared(fields, options.Level, redactor);
        if (Or(options.Token, "LENS_TOKEN") is not { } token)
        {
            return;
        }
        try
        {
            shared.Transport = new Transport(
                options,
                token,
                Or(options.Url, "LENS_URL") ?? "https://lens.yves.computer",
                Or(options.Dataset, "LENS_DATASET") ?? "default",
                n => Encoder.Encode(redactor, DateTimeOffset.UtcNow, LensLevel.Warn, "lens.dropped", Merge(fields, new() { ["dropped"] = n })).Bytes);
        }
        catch (FormatException)
        {
            Transport.Warn("the URL or token is not valid, events are only printed here");
        }
    }

    private LensClient(Shared shared, Dictionary<string, object?> bound)
    {
        this.shared = shared;
        this.bound = bound;
    }

    private static string? Or(string? value, string variable)
    {
        value = string.IsNullOrWhiteSpace(value) ? Environment.GetEnvironmentVariable(variable) : value;
        return string.IsNullOrWhiteSpace(value) ? null : value.Trim();
    }

    /// <summary>Whether events go to a server. False without a token, then they are printed to stderr.</summary>
    public bool IsSending => shared.Transport != null;

    /// <summary>Whether events of this level are kept.</summary>
    public bool IsEnabled(LensLevel level) => level >= shared.Minimum;

    /// <summary>A client that adds the fields to every event. This one is unchanged.</summary>
    public LensClient With(object fields) => new(shared, Merge(bound, Fields(fields)));

    /// <summary>
    /// Adds fields to every event that any client writes, until the result is disposed. The scope follows async calls.
    /// </summary>
    public static IDisposable BeginScope(object fields)
    {
        var outer = Scope.Value;
        Scope.Value = Merge(outer ?? None, Fields(fields));
        return new Ending(outer);
    }

    private sealed class Ending(Dictionary<string, object?>? outer) : IDisposable
    {
        public void Dispose() => Scope.Value = outer;
    }

    /// <summary>Logs at level trace.</summary>
    public void Trace(string message, object? fields = null) => Log(LensLevel.Trace, message, fields);

    /// <summary>Logs at level debug.</summary>
    public void Debug(string message, object? fields = null) => Log(LensLevel.Debug, message, fields);

    /// <summary>Logs at level info.</summary>
    public void Info(string message, object? fields = null) => Log(LensLevel.Info, message, fields);

    /// <summary>Logs at level warn.</summary>
    public void Warn(string message, object? fields = null) => Log(LensLevel.Warn, message, fields);

    /// <summary>Logs at level error. Pass an exception as the fields, or put it under the key <c>error</c>.</summary>
    public void Error(string message, object? fields = null) => Log(LensLevel.Error, message, fields);

    /// <summary>Logs at level fatal. It does not end the process.</summary>
    public void Fatal(string message, object? fields = null) => Log(LensLevel.Fatal, message, fields);

    /// <summary>Logs at the given level. <paramref name="at"/> is for bridges from other logging libraries.</summary>
    public void Log(LensLevel level, string message, object? fields = null, DateTimeOffset? at = null)
    {
        if (!IsEnabled(level))
        {
            return;
        }
        try
        {
            var time = at ?? DateTimeOffset.UtcNow;
            message ??= "";
            var all = Merge(shared.Base, TraceIds(), Scope.Value ?? None, bound, Fields(fields));
            var encoded = Encoder.Encode(shared.Redactor, time, level, message, all);
            if (shared.Transport is { } transport)
            {
                transport.Enqueue(encoded.Bytes);
                return;
            }
            var line = string.Create(CultureInfo.InvariantCulture,
                $"{time.UtcDateTime:HH:mm:ss.fff} {level.ToString().ToUpperInvariant(),-5} {message}");
            Transport.Print(encoded.Fields.Length == 0 ? line : line + " " + encoded.Fields);
        }
        catch (Exception e)
        {
            Transport.Warn("an event could not be logged: " + e.GetType());
        }
    }

    private static Dictionary<string, object?> TraceIds() => Activity.Current is { IdFormat: ActivityIdFormat.W3C } activity
        ? new() { ["trace_id"] = activity.TraceId.ToHexString(), ["span_id"] = activity.SpanId.ToHexString() }
        : None;

    /// <summary>Waits until every event logged before the call is delivered or dropped. False when cancelled first.</summary>
    public Task<bool> FlushAsync(CancellationToken cancellationToken = default) =>
        shared.Transport?.FlushAsync(cancellationToken) ?? Task.FromResult(true);

    /// <summary>Like <see cref="FlushAsync"/>, but blocks the thread. False when the time is over first.</summary>
    public bool Flush(TimeSpan? timeout = null)
    {
        if (shared.Transport is not { } transport)
        {
            return true;
        }
        using var deadline = timeout is { } t ? new CancellationTokenSource(t) : new CancellationTokenSource();
        return transport.FlushAsync(deadline.Token).GetAwaiter().GetResult();
    }

    /// <summary>
    /// Sends what is queued, waiting at most <see cref="LensOptions.CloseTimeout"/>, and stops the background task.
    /// Later calls on this client and its children do nothing.
    /// </summary>
    public ValueTask DisposeAsync() => shared.Transport is { } transport ? new ValueTask(transport.CloseAsync()) : ValueTask.CompletedTask;

    /// <summary>Like <see cref="DisposeAsync"/>, but blocks the thread.</summary>
    public void Dispose() => shared.Transport?.CloseAsync().GetAwaiter().GetResult();

    /// <summary>The members of whatever was passed as fields. Values are converted later.</summary>
    private static Dictionary<string, object?> Fields(object? fields)
    {
        var all = new Dictionary<string, object?>();
        try
        {
            switch (fields)
            {
                case null:
                    break;
                case Exception error:
                    all["error"] = error;
                    break;
                case IEnumerable<KeyValuePair<string, object?>> pairs:
                    foreach (var (key, value) in pairs)
                    {
                        all[key] = value;
                    }
                    break;
                case IDictionary map:
                    foreach (DictionaryEntry entry in map)
                    {
                        all[Convert.ToString(entry.Key, CultureInfo.InvariantCulture) ?? ""] = entry.Value;
                    }
                    break;
                default:
                    if (fields is not IEnumerable && Shape.Of(fields.GetType()).Members is { } members)
                    {
                        foreach (var (name, property) in members)
                        {
                            all[name] = Encoder.Read(property, fields);
                        }
                    }
                    else
                    {
                        all["value"] = fields;
                    }
                    break;
            }
        }
        catch (Exception) // for example a dictionary that another thread changes
        {
            all["lens_error"] = "the fields could not be read";
        }
        return all;
    }

    private static Dictionary<string, object?> Merge(params Dictionary<string, object?>[] all)
    {
        var merged = new Dictionary<string, object?>();
        foreach (var fields in all)
        {
            foreach (var (key, value) in fields)
            {
                merged[key] = value;
            }
        }
        return merged;
    }
}
