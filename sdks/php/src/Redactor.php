<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

/**
 * Decides by key whether a value is a secret.
 *
 * @internal
 */
final class Redactor
{
    public const REDACTED = '[redacted]';

    private const SECRET = '/password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card/';
    private const COUNTER = '/tokens|token[-_]?(count|usage|limit|budget)/';

    /** @var array<string, true> */
    private array $extra = [];

    /** @param list<string> $keys */
    public function __construct(private readonly bool $on, array $keys)
    {
        foreach ($keys as $key) {
            $this->extra[self::lower($key)] = true;
        }
    }

    /**
     * Returns the value, or the mark in its place. $convert turns the value into its plain form and is only
     * called when the value may be sent.
     */
    public function apply(string $key, callable $convert): mixed
    {
        if (!$this->on) {
            return $convert();
        }
        $key = self::lower($key);
        if (isset($this->extra[$key])) {
            return self::REDACTED;
        }
        if (!preg_match(self::SECRET, $key)) {
            return $convert();
        }
        if (preg_match(self::SECRET, (string) preg_replace(self::COUNTER, '', $key))) {
            return self::REDACTED;
        }
        // Looks like a secret but counts something, such as max_tokens.
        $value = $convert();
        $safe = match (true) {
            is_string($value) => preg_match('/^[0-9]+(\.[0-9]+)?$/D', $value) === 1,
            is_array($value) => !array_is_list($value),
            default => true,
        };
        return $safe ? $value : self::REDACTED;
    }

    private static function lower(string $key): string
    {
        return function_exists('mb_strtolower') ? mb_strtolower($key, 'UTF-8') : strtolower($key);
    }
}
