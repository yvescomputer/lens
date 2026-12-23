using System.Collections;
using System.Globalization;
using System.Numerics;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;

namespace YvesComputer.Lens;

/// <summary>An encoded event. The console prints only the fields.</summary>
internal readonly record struct EncodedEvent(string Json, byte[] Bytes, int FieldsAt)
{
    public string Fields => FieldsAt >= Json.Length - 1 ? "" : string.Concat("{", Json.AsSpan(FieldsAt + 1));
}

/// <summary>Turns one event into JSON. An instance encodes one event and is not reused.</summary>
internal sealed class Encoder
{
    private const int MaxString = 65_536;
    private const int CutString = 65_000;
    private const int MaxDepth = 10;
    private const int MaxCauses = 5;
    private const int MaxEventBytes = 1_000_000;

    /// <summary>So that a huge object graph cannot block the application.</summary>
    private const int MaxValues = 50_000;

    private const string TooBig = "[too big]";
    private const string Redacted = "\"[redacted]\"";
    private const string Unserializable = "[unserializable]";
    private static readonly string[] Core = ["service", "env", "trace_id", "span_id"];

    private readonly Redactor redactor;
    private readonly StringBuilder json = new(256);

    /// <summary>Containers being written, outermost first.</summary>
    private readonly List<object> open = [];

    /// <summary>Written inside of containers.</summary>
    private int values;

    private Encoder(Redactor redactor) => this.redactor = redactor;

    public static EncodedEvent Encode(
        Redactor redactor, DateTimeOffset at, LensLevel level, string message, IReadOnlyDictionary<string, object?> fields)
    {
        var head = new Encoder(redactor).Head(at, level, message);
        var encoder = new Encoder(redactor);
        encoder.json.Append(head);
        foreach (var (name, value) in fields)
        {
            encoder.Member(name is "_id" or "_time" or "level" or "message" ? "field_" + name : name, value, 1);
        }
        var all = encoder.Finish(head.Length);
        if (all.Bytes.Length <= MaxEventBytes)
        {
            return all;
        }
        var small = new Encoder(redactor);
        small.json.Append(head);
        foreach (var name in Core)
        {
            if (fields.TryGetValue(name, out var value) && (value is string || value?.GetType().IsPrimitive == true))
            {
                small.Member(name, value, 1);
            }
        }
        small.Member("lens_truncated", true, 1);
        small.Member("lens_bytes", all.Bytes.Length, 1);
        return small.Finish(head.Length);
    }

    private string Head(DateTimeOffset at, LensLevel level, string message)
    {
        json.Append("{\"_id\":\"").Append(NewId(at)).Append("\",\"_time\":\"").Append(Time(at, "ffffff"))
            .Append("\",\"level\":\"").Append(Name(level)).Append("\",\"message\":");
        String(message);
        return json.ToString();
    }

    private EncodedEvent Finish(int fieldsAt)
    {
        var text = json.Append('}').ToString();
        return new EncodedEvent(text, Encoding.UTF8.GetBytes(text), fieldsAt); // half a surrogate pair becomes U+FFFD here
    }

    private static string Name(LensLevel level) => level switch
    {
        LensLevel.Trace => "trace",
        LensLevel.Debug => "debug",
        LensLevel.Info => "info",
        LensLevel.Warn => "warn",
        LensLevel.Error => "error",
        _ => "fatal",
    };

    /// <summary>32 hex characters: milliseconds since the epoch, then 80 random bits.</summary>
    private static string NewId(DateTimeOffset at) =>
        at.ToUnixTimeMilliseconds().ToString("x12", CultureInfo.InvariantCulture) + Convert.ToHexString(RandomNumberGenerator.GetBytes(10)).ToLowerInvariant();

    private static string Time(DateTimeOffset at, string fraction) =>
        at.UtcDateTime.ToString($"yyyy-MM-dd'T'HH:mm:ss.{fraction}'Z'", CultureInfo.InvariantCulture);

    /// <summary><paramref name="depth"/> is the depth of the object that holds the member.</summary>
    private void Member(string name, object? value, int depth)
    {
        if (json[^1] != '{')
        {
            json.Append(',');
        }
        String(name);
        json.Append(':');
        var verdict = redactor.Check(name);
        if (verdict == Redactor.Verdict.Redact)
        {
            json.Append(Redacted);
            return;
        }
        var start = json.Length;
        Value(value, depth);
        if (verdict == Redactor.Verdict.Counter && !Redactor.CounterAllows(json.ToString(start, json.Length - start)))
        {
            json.Length = start;
            json.Append(Redacted);
        }
    }

    private void Value(object? value, int depth)
    {
        var start = json.Length;
        var opened = open.Count;
        try
        {
            Write(value, depth);
        }
        catch (Exception)
        {
            json.Length = start;
            json.Append('"').Append(Unserializable).Append('"');
            open.RemoveRange(opened, open.Count - opened);
        }
    }

    private void Write(object? value, int depth)
    {
        switch (value)
        {
            case null:
                json.Append("null");
                break;
            case string text:
                String(text);
                break;
            case bool yes:
                json.Append(yes ? "true" : "false");
                break;
            case sbyte or byte or short or ushort or int or uint or long or ulong or decimal:
                json.Append(CultureInfo.InvariantCulture, $"{value}");
                break;
            case double or float or Half:
                Float((IFormattable)value);
                break;
            case BigInteger or Int128 or UInt128:
                Big((IFormattable)value);
                break;
            case byte[] bytes:
                Bytes(bytes.Length);
                break;
            case ReadOnlyMemory<byte> bytes:
                Bytes(bytes.Length);
                break;
            case Memory<byte> bytes:
                Bytes(bytes.Length);
                break;
            case ArraySegment<byte> bytes:
                Bytes(bytes.Count);
                break;
            case DateTimeOffset time:
                String(Time(time, "FFFFFFF"));
                break;
            case DateTime { Kind: DateTimeKind.Unspecified } time: // nobody knows its zone, so it gets none
                String(time.ToString("yyyy-MM-dd'T'HH:mm:ss.FFFFFFF", CultureInfo.InvariantCulture));
                break;
            case DateTime time:
                String(Time(time, "FFFFFFF"));
                break;
            case DateOnly or TimeOnly:
                String(((IFormattable)value).ToString("O", CultureInfo.InvariantCulture));
                break;
            case Exception error:
                Error(error, depth, 0);
                break;
            case JsonElement element:
                Json(element, depth);
                break;
            case JsonDocument document:
                Json(document.RootElement, depth);
                break;
            case JsonNode node:
                Json(JsonSerializer.SerializeToElement(node), depth);
                break;
            case IDictionary map:
                Object(map, depth, Entries(map));
                break;
            case IEnumerable<KeyValuePair<string, object?>> pairs:
                Object(pairs, depth, pairs);
                break;
            case IEnumerable list when Shape.Of(value.GetType()).IsCollection:
                List(list, depth);
                break;
            default:
                if (value is not IEnumerable && Shape.Of(value.GetType()).Members is { Length: > 0 } members)
                {
                    Object(value, depth, members.Select(m => KeyValuePair.Create(m.Name, Read(m.Property, value))));
                }
                else
                {
                    String(value is IFormattable f ? f.ToString(null, CultureInfo.InvariantCulture) : value.ToString() ?? "");
                }
                break;
        }
    }

    private static IEnumerable<KeyValuePair<string, object?>> Entries(IDictionary map)
    {
        foreach (DictionaryEntry entry in map)
        {
            yield return KeyValuePair.Create(Convert.ToString(entry.Key, CultureInfo.InvariantCulture) ?? "", entry.Value);
        }
    }

    /// <summary>A getter that throws costs only its own property.</summary>
    internal static object? Read(System.Reflection.PropertyInfo property, object owner)
    {
        try
        {
            return property.GetValue(owner);
        }
        catch (Exception)
        {
            return Unserializable;
        }
    }

    private bool Open(object container, int depth, char bracket)
    {
        if (open.Any(o => ReferenceEquals(o, container)))
        {
            json.Append("\"[circular]\"");
            return false;
        }
        if (depth >= MaxDepth)
        {
            json.Append("\"[too deep]\"");
            return false;
        }
        open.Add(container);
        json.Append(bracket);
        return true;
    }

    private void Close(char bracket)
    {
        json.Append(bracket);
        open.RemoveAt(open.Count - 1);
    }

    private void Object(object container, int depth, IEnumerable<KeyValuePair<string, object?>> members)
    {
        if (!Open(container, depth, '{'))
        {
            return;
        }
        foreach (var (name, value) in members)
        {
            if (++values > MaxValues)
            {
                Member(name, TooBig, depth + 1);
                break;
            }
            Member(name, value, depth + 1);
        }
        Close('}');
    }

    private void List(IEnumerable list, int depth)
    {
        if (!Open(list, depth, '['))
        {
            return;
        }
        foreach (var item in list)
        {
            if (json[^1] != '[')
            {
                json.Append(',');
            }
            if (++values > MaxValues)
            {
                Value(TooBig, depth + 1);
                break;
            }
            Value(item, depth + 1);
        }
        Close(']');
    }

    private void Json(JsonElement element, int depth)
    {
        switch (element.ValueKind)
        {
            case JsonValueKind.Object:
                Object(new object(), depth, element.EnumerateObject().Select(p => KeyValuePair.Create(p.Name, (object?)p.Value)));
                break;
            case JsonValueKind.Array:
                List(element.EnumerateArray().Select(item => (object)item).ToArray(), depth);
                break;
            case JsonValueKind.String:
                String(element.GetString() ?? "");
                break;
            case JsonValueKind.Undefined:
                json.Append("null");
                break;
            default:
                json.Append(element.GetRawText());
                break;
        }
    }

    private void Error(Exception error, int depth, int causes)
    {
        if (!Open(error, depth, '{'))
        {
            return;
        }
        json.Append("\"type\":");
        String(error.GetType().FullName ?? error.GetType().Name);
        json.Append(",\"message\":");
        String(error.Message);
        if (!string.IsNullOrEmpty(error.StackTrace))
        {
            json.Append(",\"stack\":");
            String(error.StackTrace);
        }
        if (error.InnerException is { } cause && causes < MaxCauses)
        {
            json.Append(",\"cause\":");
            Error(cause, depth + 1, causes + 1);
        }
        Close('}');
    }

    private void Float(IFormattable number)
    {
        var value = Convert.ToDouble(number is Half half ? (double)half : number, CultureInfo.InvariantCulture);
        json.Append(double.IsNaN(value) ? "\"NaN\""
            : double.IsPositiveInfinity(value) ? "\"Infinity\""
            : double.IsNegativeInfinity(value) ? "\"-Infinity\""
            : number.ToString("R", CultureInfo.InvariantCulture));
    }

    private void Big(IFormattable number)
    {
        var text = number.ToString(null, CultureInfo.InvariantCulture);
        if (long.TryParse(text, CultureInfo.InvariantCulture, out _) || ulong.TryParse(text, CultureInfo.InvariantCulture, out _))
        {
            json.Append(text);
        }
        else
        {
            String(text);
        }
    }

    private void Bytes(int count) => json.Append(CultureInfo.InvariantCulture, $"\"[{count} bytes]\"");

    /// <summary>Appends a JSON string, cut to the size limit.</summary>
    private void String(string text)
    {
        var note = "";
        if (text.Length > MaxString / 3 && Encoding.UTF8.GetByteCount(text) is var size && size > MaxString)
        {
            int bytes = 0, end = 0;
            foreach (var rune in text.EnumerateRunes())
            {
                bytes += rune.Utf8SequenceLength;
                if (bytes > CutString)
                {
                    break;
                }
                end += rune.Utf16SequenceLength;
            }
            text = text[..end];
            note = $"... [cut, {size} bytes]";
        }
        json.Append('"');
        var from = 0;
        for (var i = 0; i < text.Length; i++)
        {
            var c = text[i];
            if (c >= ' ' && c != '"' && c != '\\')
            {
                continue;
            }
            json.Append(text, from, i - from);
            from = i + 1;
            _ = c switch
            {
                '"' => json.Append("\\\""),
                '\\' => json.Append("\\\\"),
                '\n' => json.Append("\\n"),
                '\r' => json.Append("\\r"),
                '\t' => json.Append("\\t"),
                _ => json.Append(CultureInfo.InvariantCulture, $"\\u{(int)c:x4}"),
            };
        }
        json.Append(text, from, text.Length - from).Append(note).Append('"');
    }
}
