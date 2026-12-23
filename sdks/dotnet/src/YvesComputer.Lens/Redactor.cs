using System.Text.RegularExpressions;

namespace YvesComputer.Lens;

/// <summary>Decides by key whether a value is a secret.</summary>
internal sealed partial class Redactor(bool on, IEnumerable<string> keys)
{
    internal enum Verdict
    {
        Keep,
        Redact,

        /// <summary>Looks like a secret but counts something, such as max_tokens.</summary>
        Counter,
    }

    private readonly HashSet<string> extra = keys.Select(key => key.ToLowerInvariant()).ToHashSet();

    [GeneratedRegex("password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card")]
    private static partial Regex Secret();

    [GeneratedRegex("tokens|token[-_]?(count|usage|limit|budget)")]
    private static partial Regex Counters();

    [GeneratedRegex("""^"[0-9]+(\.[0-9]+)?"\z""")]
    private static partial Regex Digits();

    public Verdict Check(string key)
    {
        if (!on)
        {
            return Verdict.Keep;
        }
        key = key.ToLowerInvariant();
        if (extra.Contains(key))
        {
            return Verdict.Redact;
        }
        if (!Secret().IsMatch(key))
        {
            return Verdict.Keep;
        }
        return Secret().IsMatch(Counters().Replace(key, "")) ? Verdict.Redact : Verdict.Counter;
    }

    /// <summary>Whether the encoded value of a counter key is safe to send.</summary>
    public static bool CounterAllows(string json) => json[0] switch
    {
        '[' => false,
        '"' => Digits().IsMatch(json),
        _ => true,
    };
}
