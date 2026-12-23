using System.Diagnostics.CodeAnalysis;
using System.Globalization;
using System.IO.Compression;
using System.Net.Http.Headers;

namespace YvesComputer.Lens;

/// <summary>Owns the queue. One background task sends batches, one at a time and in order.</summary>
[SuppressMessage("Design", "CA1001", Justification = "CloseAsync() ends everything that needs an end")]
internal sealed class Transport
{
    private const int MaxBatchBytes = 1 << 20;

    /// <summary>So that huge events cannot exhaust the host's memory.</summary>
    private const int MaxQueueBytes = 64 << 20;

    private const int MaxTries = 5;
    private static readonly TimeSpan RequestTimeout = TimeSpan.FromSeconds(10);
    private static readonly TimeSpan MaxBackoff = TimeSpan.FromSeconds(30);
    private static readonly TimeSpan MaxRetryAfter = TimeSpan.FromSeconds(60);

    private readonly record struct Item(long Number, long At, byte[] Json);

    private readonly record struct Waiter(long UpTo, TaskCompletionSource Done);

    private sealed record Batch(List<byte[]> Events, int Dropped);

    private enum Result
    {
        Delivered,

        /// <summary>The server said no, a retry cannot help.</summary>
        Refused,

        /// <summary>Given up.</summary>
        Lost,
    }

    private readonly Uri endpoint;
    private readonly AuthenticationHeaderValue authorization;
    private readonly HttpClient http;
    private readonly Func<int, byte[]> droppedEvent;
    private readonly TimeSpan interval;
    private readonly TimeSpan retryBase;
    private readonly TimeSpan closeTimeout;
    private readonly int maxEvents;
    private readonly int maxQueue;
    private readonly Task sender;

    /// <summary>Ends when close gives up.</summary>
    private readonly CancellationTokenSource stop = new();

    /// <summary>Wakes the sender. Never holds more than one permit.</summary>
    private readonly SemaphoreSlim wake = new(0, 1);

    private readonly object gate = new();
    private readonly Queue<Item> queue = new();
    private readonly List<Waiter> waiters = [];
    private long bytes;
    private long last; // number given out
    private long inFlight; // first number of the batch being sent, 0 = none
    private long flushTo; // send without waiting up to this number
    private int dropped;
    private Task? closing;

    // Only used by the sender.
    private bool warnedRefused;
    private bool warnedLost;

    /// <exception cref="FormatException">The URL or token cannot be used. The message may contain them.</exception>
    public Transport(LensOptions options, string token, string url, string dataset, Func<int, byte[]> droppedEvent)
    {
        endpoint = new Uri(url.TrimEnd('/') + "/v1/ingest/" + Uri.EscapeDataString(dataset));
        if (endpoint.Scheme is not ("http" or "https") || token.Any(c => c is <= ' ' or > '~'))
        {
            throw new FormatException();
        }
        authorization = new AuthenticationHeaderValue("Bearer", token);
        http = new HttpClient(options.HttpHandler ?? new SocketsHttpHandler
        {
            AllowAutoRedirect = false, // a redirect could carry the token to another place
            ActivityHeadersPropagator = null, // the application's trace does not go on in Lens
            ConnectTimeout = RequestTimeout,
            PooledConnectionLifetime = TimeSpan.FromMinutes(5), // notices DNS changes
        }, disposeHandler: options.HttpHandler is null)
        {
            Timeout = Timeout.InfiniteTimeSpan, // each request has its own
        };
        this.droppedEvent = droppedEvent;
        interval = options.FlushInterval;
        retryBase = options.RetryBase;
        closeTimeout = options.CloseTimeout;
        maxEvents = Math.Max(1, options.MaxBatchEvents);
        maxQueue = Math.Max(1, options.MaxQueue);

        // The sender must not keep the scope and activity of whoever creates the client.
        using (ExecutionContext.SuppressFlow())
        {
            sender = Task.Run(RunAsync);
        }
        AppDomain.CurrentDomain.ProcessExit += FlushAtExit;
        AppDomain.CurrentDomain.UnhandledException += FlushAtExit; // a crash does not raise ProcessExit
    }

    public void Enqueue(byte[] json)
    {
        lock (gate)
        {
            if (closing != null)
            {
                return;
            }
            queue.Enqueue(new Item(++last, Environment.TickCount64, json));
            bytes += json.Length;
            var full = Full;
            if (queue.Count > maxQueue || bytes > MaxQueueBytes)
            {
                while (queue.Count > maxQueue || (bytes > MaxQueueBytes && queue.Count > 1))
                {
                    bytes -= queue.Dequeue().Json.Length;
                    dropped++;
                }
                Release();
            }
            // Only the first event (starts the clock) and a full batch change what the sender does.
            if (queue.Count == 1 || full)
            {
                Wake();
            }
        }
    }

    private bool Full => queue.Count >= maxEvents || bytes >= MaxBatchBytes;

    private void Wake()
    {
        if (wake.CurrentCount == 0)
        {
            wake.Release();
        }
    }

    /// <summary>Ends every flush whose events are no longer queued or being sent.</summary>
    private void Release()
    {
        var oldest = inFlight > 0 ? inFlight : queue.Count > 0 ? queue.Peek().Number : last + 1;
        waiters.RemoveAll(w => w.UpTo < oldest && w.Done.TrySetResult());
    }

    /// <summary>Ends when everything queued so far is delivered or dropped, or the client is closed. False when cancelled first.</summary>
    public async Task<bool> FlushAsync(CancellationToken cancel)
    {
        var waiter = new Waiter(0, new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously));
        lock (gate)
        {
            waiter = waiter with { UpTo = last };
            waiters.Add(waiter);
            flushTo = last;
            Release();
            Wake();
        }
        var cancelled = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        await using var registration = cancel.UnsafeRegister(static s => ((TaskCompletionSource)s!).TrySetResult(), cancelled)
            .ConfigureAwait(false);
        var first = await Task.WhenAny(waiter.Done.Task, sender, cancelled.Task).ConfigureAwait(false);
        lock (gate)
        {
            waiters.Remove(waiter);
        }
        return first != cancelled.Task || waiter.Done.Task.IsCompleted;
    }

    public Task CloseAsync()
    {
        lock (gate)
        {
            return closing ??= Task.Run(async () =>
            {
                using var deadline = new CancellationTokenSource(closeTimeout);
                if (!await FlushAsync(deadline.Token).ConfigureAwait(false))
                {
                    Warn("closed before every event was delivered");
                }
                await stop.CancelAsync().ConfigureAwait(false);
                await Task.WhenAny(sender).ConfigureAwait(false); // never throws
                AppDomain.CurrentDomain.ProcessExit -= FlushAtExit;
                AppDomain.CurrentDomain.UnhandledException -= FlushAtExit;
                http.Dispose();
            });
        }
    }

    /// <summary>Does not close, because other exit handlers may still log.</summary>
    private void FlushAtExit(object? sender, EventArgs e)
    {
        using var deadline = new CancellationTokenSource(closeTimeout);
        FlushAsync(deadline.Token).GetAwaiter().GetResult();
    }

    private async Task RunAsync()
    {
        while (!stop.IsCancellationRequested)
        {
            var batch = Next(out var wait);
            if (batch == null)
            {
                try
                {
                    await wake.WaitAsync(wait, stop.Token).ConfigureAwait(false);
                }
                catch (OperationCanceledException)
                {
                }
                continue;
            }
            Result result;
            try
            {
                result = await SendAsync(Body(batch)).ConfigureAwait(false);
            }
            catch (Exception)
            {
                result = Result.Lost;
            }
            lock (gate)
            {
                inFlight = 0;
                if (result != Result.Delivered)
                {
                    dropped += batch.Dropped;
                }
                if (result == Result.Lost)
                {
                    dropped += batch.Events.Count;
                }
                Release();
            }
        }
    }

    /// <summary>Takes a batch when one is due, else says how long to wait for one.</summary>
    private Batch? Next(out TimeSpan wait)
    {
        lock (gate)
        {
            wait = Timeout.InfiniteTimeSpan;
            if (queue.Count == 0)
            {
                return null;
            }
            var first = queue.Peek();
            var age = TimeSpan.FromMilliseconds(Environment.TickCount64 - first.At);
            if (!Full && age < interval && first.Number > flushTo)
            {
                wait = interval - age;
                return null;
            }
            var events = new List<byte[]>();
            var size = 0;
            while (events.Count < maxEvents && queue.TryPeek(out var item))
            {
                size += item.Json.Length + 1;
                if (events.Count > 0 && size > MaxBatchBytes)
                {
                    break;
                }
                events.Add(item.Json);
                queue.Dequeue();
                bytes -= item.Json.Length;
            }
            inFlight = first.Number;
            var batch = new Batch(events, dropped);
            dropped = 0;
            return batch;
        }
    }

    private byte[] Body(Batch batch)
    {
        var buffer = new MemoryStream();
        using (var gzip = new GZipStream(buffer, CompressionLevel.Fastest))
        {
            if (batch.Dropped > 0)
            {
                gzip.Write(droppedEvent(batch.Dropped));
                gzip.WriteByte((byte)'\n');
            }
            foreach (var json in batch.Events)
            {
                gzip.Write(json);
                gzip.WriteByte((byte)'\n');
            }
        }
        return buffer.ToArray();
    }

    private async Task<Result> SendAsync(byte[] body)
    {
        for (var attempt = 0; ; attempt++)
        {
            var (status, retryAfter) = await PostAsync(body).ConfigureAwait(false);
            if (status is >= 200 and < 300)
            {
                return Result.Delivered;
            }
            if (status is > 0 and < 500 and not 408 and not 429)
            {
                if (!warnedRefused)
                {
                    warnedRefused = true;
                    Warn(string.Create(CultureInfo.InvariantCulture,
                        $"the server refused a batch with status {status}, its events are dropped. Check the token, dataset and URL."));
                }
                return Result.Refused;
            }
            if (attempt == MaxTries - 1)
            {
                if (!warnedLost)
                {
                    warnedLost = true;
                    Warn(string.Create(CultureInfo.InvariantCulture,
                        $"a batch could not be delivered after {MaxTries} tries, its events are dropped"));
                }
                return Result.Lost;
            }
            var backoff = Math.Min(MaxBackoff.TotalMilliseconds, retryBase.TotalMilliseconds * Math.Pow(2, attempt));
            var wait = retryAfter ?? TimeSpan.FromMilliseconds(backoff * (0.5 + (Random.Shared.NextDouble() / 2)));
            await Task.Delay(wait, stop.Token).ConfigureAwait(false);
        }
    }

    /// <summary>The status is 0 when no answer came.</summary>
    private async Task<(int Status, TimeSpan? RetryAfter)> PostAsync(byte[] body)
    {
        using var timeout = CancellationTokenSource.CreateLinkedTokenSource(stop.Token);
        timeout.CancelAfter(RequestTimeout);
        using var request = new HttpRequestMessage(HttpMethod.Post, endpoint) { Content = new ByteArrayContent(body) };
        request.Headers.Authorization = authorization;
        request.Headers.TryAddWithoutValidation("User-Agent", "lens-dotnet/" + LensClient.Version);
        request.Content.Headers.ContentType = new MediaTypeHeaderValue("application/x-ndjson");
        request.Content.Headers.ContentEncoding.Add("gzip");
        HttpResponseMessage response;
        try
        {
            response = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, timeout.Token).ConfigureAwait(false);
        }
        catch (Exception) when (!stop.IsCancellationRequested)
        {
            return (0, null);
        }
        using (response)
        {
            try
            {
                // Read to the end, so that the connection is used again.
                await response.Content.CopyToAsync(Stream.Null, timeout.Token).ConfigureAwait(false);
            }
            catch (Exception)
            {
                // The status is known, the rest does not matter.
            }
            return ((int)response.StatusCode, RetryAfter(response.Headers.RetryAfter));
        }
    }

    private static TimeSpan? RetryAfter(RetryConditionHeaderValue? header)
    {
        var wait = header?.Delta ?? (header?.Date - DateTimeOffset.UtcNow);
        return wait is not { } w ? null : w < TimeSpan.Zero ? TimeSpan.Zero : w > MaxRetryAfter ? MaxRetryAfter : w;
    }

    public static void Warn(string message) => Print("lens: " + message);

    public static void Print(string line)
    {
        try
        {
            Console.Error.WriteLine(line);
        }
        catch (Exception)
        {
            // stderr is closed. There is no other place to tell.
        }
    }
}
