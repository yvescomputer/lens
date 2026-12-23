using YvesComputer.Lens;

// Run by LensClientTests: a program that ends without disposing its client, normally or by a crash.
var log = new LensClient(new LensOptions { FlushInterval = TimeSpan.FromMinutes(1) });
log.Info("last words");
if (args is ["crash"])
{
    throw new InvalidOperationException("crash");
}
