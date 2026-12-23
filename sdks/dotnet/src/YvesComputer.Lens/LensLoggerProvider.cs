using Microsoft.Extensions.Logging;

namespace YvesComputer.Lens;

/// <summary>
/// Sends Microsoft.Extensions.Logging entries to Lens, next to the providers you already have. Template values and
/// scopes become fields, the category becomes <c>logger</c>. It does nothing without a token.
/// </summary>
/// <remarks>Most applications call <c>builder.Logging.AddLens()</c>. Disposing the provider does not dispose the client.</remarks>
[ProviderAlias("Lens")]
public sealed class LensLoggerProvider(LensClient client) : ILoggerProvider, ISupportExternalScope
{
    private IExternalScopeProvider scopes = new LoggerExternalScopeProvider();

    /// <inheritdoc/>
    public ILogger CreateLogger(string categoryName) => new Logger(this, client, categoryName);

    /// <inheritdoc/>
    public void SetScopeProvider(IExternalScopeProvider scopeProvider) => scopes = scopeProvider;

    /// <summary>Sends what is queued.</summary>
    public void Dispose() => client.Flush(TimeSpan.FromSeconds(5));

    private sealed class Logger(LensLoggerProvider provider, LensClient client, string category) : ILogger
    {
        public IDisposable? BeginScope<TState>(TState state) where TState : notnull => provider.scopes.Push(state);

        public bool IsEnabled(LogLevel logLevel) => logLevel != LogLevel.None && client.IsSending && client.IsEnabled(Level(logLevel));

        public void Log<TState>(
            LogLevel logLevel, EventId eventId, TState state, Exception? exception, Func<TState, Exception?, string> formatter)
        {
            if (!IsEnabled(logLevel))
            {
                return;
            }
            var fields = new Dictionary<string, object?>();
            string message;
            try
            {
                provider.scopes.ForEachScope(AddScope, fields);
                fields["logger"] = category;
                if (eventId.Id != 0)
                {
                    fields["event_id"] = eventId.Id;
                }
                if (eventId.Name != null)
                {
                    fields["event_name"] = eventId.Name;
                }
                if (state is IEnumerable<KeyValuePair<string, object?>> values)
                {
                    foreach (var (key, value) in values)
                    {
                        fields[key == "{OriginalFormat}" ? "template" : key] = value;
                    }
                }
                if (exception != null)
                {
                    fields["error"] = exception;
                }
                message = formatter(state, exception);
            }
            catch (Exception) // a value's ToString() failed
            {
                message = fields.GetValueOrDefault("template") as string ?? "";
            }
            client.Log(Level(logLevel), message, fields);
        }

        private static void AddScope(object? scope, Dictionary<string, object?> fields)
        {
            if (scope is IEnumerable<KeyValuePair<string, object?>> values)
            {
                foreach (var (key, value) in values)
                {
                    if (key != "{OriginalFormat}")
                    {
                        fields[key] = value;
                    }
                }
            }
            else if (scope != null)
            {
                if (fields.GetValueOrDefault("scope") is not List<string?> names)
                {
                    fields["scope"] = names = [];
                }
                names.Add(scope.ToString());
            }
        }

        private static LensLevel Level(LogLevel level) => level switch
        {
            LogLevel.Trace => LensLevel.Trace,
            LogLevel.Debug => LensLevel.Debug,
            LogLevel.Information => LensLevel.Info,
            LogLevel.Warning => LensLevel.Warn,
            LogLevel.Error => LensLevel.Error,
            _ => LensLevel.Fatal,
        };
    }
}
