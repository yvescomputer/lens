[assembly: CollectionBehavior(DisableTestParallelization = true)] // stderr and the environment are shared

namespace YvesComputer.Lens.Tests;

/// <summary>Captures stderr until disposed.</summary>
internal sealed class Stderr : IDisposable
{
    private readonly TextWriter original = Console.Error;
    private readonly StringWriter captured = new();

    public Stderr() => Console.SetError(TextWriter.Synchronized(captured));

    public string Text => captured.ToString();

    public int Warnings => Text.Split('\n').Count(line => line.StartsWith("lens:", StringComparison.Ordinal));

    public void Dispose() => Console.SetError(original);
}
