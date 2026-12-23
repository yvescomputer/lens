using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.DependencyInjection.Extensions;
using YvesComputer.Lens;

namespace Microsoft.Extensions.Logging;

/// <summary>Adds Lens to the logging of an application.</summary>
public static class LensLoggingBuilderExtensions
{
    /// <summary>
    /// Sends the application's logs to Lens. What <paramref name="configure"/> does not set comes from the LENS_
    /// variables. The <see cref="LensClient"/> can be injected for direct use.
    /// </summary>
    public static ILoggingBuilder AddLens(this ILoggingBuilder builder, Action<LensOptions>? configure = null)
    {
        ArgumentNullException.ThrowIfNull(builder);
        var options = new LensOptions();
        configure?.Invoke(options);
        builder.Services.TryAddSingleton(_ => new LensClient(options));
        builder.Services.TryAddEnumerable(ServiceDescriptor.Singleton<ILoggerProvider, LensLoggerProvider>());
        return builder;
    }
}
