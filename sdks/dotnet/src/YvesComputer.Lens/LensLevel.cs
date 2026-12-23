namespace YvesComputer.Lens;

/// <summary>The levels of a Lens event, lowest first.</summary>
public enum LensLevel
{
    /// <summary>The finest detail.</summary>
    Trace,

    /// <summary>For developers.</summary>
    Debug,

    /// <summary>Something normal happened.</summary>
    Info,

    /// <summary>Something is odd but works.</summary>
    Warn,

    /// <summary>Something failed.</summary>
    Error,

    /// <summary>The application cannot go on.</summary>
    Fatal,
}
