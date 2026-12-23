<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

/**
 * Writes lines to stderr.
 *
 * @internal
 */
final class Console
{
    /** @var resource|null replaced by tests */
    public static $stream = null;

    public static function warn(string $message): void
    {
        self::write("lens: $message");
    }

    public static function write(string $line): void
    {
        self::$stream ??= @fopen('php://stderr', 'a') ?: null;
        if (self::$stream !== null) {
            @fwrite(self::$stream, "$line\n");
        }
    }
}
