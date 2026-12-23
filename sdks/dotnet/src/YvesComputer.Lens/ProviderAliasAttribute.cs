namespace Microsoft.Extensions.Logging;

/// <summary>
/// The logging library finds this attribute by its name, so that providers need no reference to
/// Microsoft.Extensions.Logging. It makes "Logging:Lens:LogLevel" work in appsettings.json.
/// </summary>
[AttributeUsage(AttributeTargets.Class)]
internal sealed class ProviderAliasAttribute(string alias) : Attribute
{
    public string Alias { get; } = alias;
}
