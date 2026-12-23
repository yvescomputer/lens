using System.Collections;
using System.Collections.Concurrent;
using System.Reflection;
using System.Runtime.CompilerServices;
using System.Text.Json.Serialization;

namespace YvesComputer.Lens;

/// <summary>What reflection says about a type, asked once per type.</summary>
internal sealed class Shape
{
    private static readonly ConcurrentDictionary<Type, Shape> Known = new();

    /// <summary>A list that is already in memory. Others may be endless or query a database when read.</summary>
    public bool IsCollection { get; }

    /// <summary>The members to write, or null when the type's text form says it better.</summary>
    public (string Name, PropertyInfo Property)[]? Members { get; }

    private Shape(Type type)
    {
        IsCollection = typeof(ICollection).IsAssignableFrom(type) || type.GetInterfaces().Any(IsGenericCollection);
        // The text form of records and anonymous objects lists every value, secrets included.
        var plain = type.GetMethod(nameof(ToString), Type.EmptyTypes)?.DeclaringType is { } owner
            && owner != typeof(object) && owner != typeof(ValueType);
        if (!plain || IsAnonymous(type) || IsRecord(type))
        {
            Members = type.GetProperties(BindingFlags.Public | BindingFlags.Instance)
                .Where(p => p.GetMethod is { IsPublic: true } && p.GetIndexParameters().Length == 0)
                .Where(p => p.GetCustomAttribute<JsonIgnoreAttribute>() is not { Condition: JsonIgnoreCondition.Always })
                .Select(p => (p.GetCustomAttribute<JsonPropertyNameAttribute>()?.Name ?? p.Name, p))
                .ToArray();
        }
    }

    public static Shape Of(Type type) => Known.GetOrAdd(type, static t => new Shape(t));

    private static bool IsGenericCollection(Type type) => type.IsGenericType
        && (type.GetGenericTypeDefinition() == typeof(ICollection<>) || type.GetGenericTypeDefinition() == typeof(IReadOnlyCollection<>));

    private static bool IsAnonymous(Type type) =>
        type.IsDefined(typeof(CompilerGeneratedAttribute)) && type.Name.Contains("AnonymousType", StringComparison.Ordinal);

    private static bool IsRecord(Type type) =>
        type.GetMethod("PrintMembers", BindingFlags.NonPublic | BindingFlags.Instance, [typeof(System.Text.StringBuilder)]) != null;
}
