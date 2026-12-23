<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

/**
 * Turns events into JSON.
 *
 * @internal
 */
final class Encoder
{
    private const MAX_STRING = 65_536;
    private const CUT_STRING = 65_000;
    private const MAX_DEPTH = 10;
    private const MAX_CAUSES = 5;
    private const MAX_EVENT_BYTES = 1_000_000;
    /** So that a huge object graph cannot block the application. */
    private const MAX_VALUES = 50_000;
    private const TOO_BIG = '[too big]';
    private const JSON = JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_INVALID_UTF8_SUBSTITUTE | JSON_PARTIAL_OUTPUT_ON_ERROR;
    private const RESERVED = ['_id' => true, '_time' => true, 'level' => true, 'message' => true];

    /** @var array<int, true> ids of the objects being converted */
    private array $open = [];
    /** Values converted inside of containers. */
    private int $values = 0;

    public function __construct(private readonly Redactor $redactor) {}

    /** @param array<mixed> $fields */
    public function encode(\DateTimeInterface $at, string $level, string $message, array $fields): string
    {
        $head = [
            '_id' => sprintf('%012x', (int) $at->format('Uv')) . bin2hex(random_bytes(10)),
            '_time' => self::time($at),
            'level' => $level,
            'message' => $this->string($message),
        ];
        $json = self::json($head + $this->fields($fields));
        $size = strlen($json);
        if ($size <= self::MAX_EVENT_BYTES) {
            return $json;
        }
        $kept = array_filter(
            array_intersect_key($fields, ['service' => 1, 'env' => 1, 'trace_id' => 1, 'span_id' => 1]),
            is_scalar(...),
        );
        return self::json($head + $this->fields($kept) + ['lens_truncated' => true, 'lens_bytes' => $size]);
    }

    /**
     * Converts the fields to what json_encode() can write, with redaction and limits applied.
     *
     * @param array<mixed> $fields
     * @return array<mixed>
     */
    public function fields(array $fields): array
    {
        $this->open = [];
        $this->values = 0;
        $out = [];
        foreach ($fields as $key => $value) {
            $name = isset(self::RESERVED[$key]) ? "field_$key" : (string) $key;
            $out[$name] = $this->member($name, $value, 1);
        }
        return $out;
    }

    public static function json(mixed $value): string
    {
        return (string) json_encode($value, self::JSON);
    }

    public static function time(\DateTimeInterface $at): string
    {
        return \DateTimeImmutable::createFromInterface($at)->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i:s.u\Z');
    }

    /** $depth is the depth of the object that holds the member. */
    private function member(string $key, mixed $value, int $depth): mixed
    {
        return $this->redactor->apply($key, fn() => $this->value($value, $depth));
    }

    private function value(mixed $value, int $depth): mixed
    {
        $open = $this->open;
        try {
            return match (true) {
                $value === null, is_bool($value), is_int($value) => $value,
                is_string($value) => $this->string($value),
                is_float($value) => self::float($value),
                is_array($value) => $this->array($value, $depth),
                is_object($value) => $this->object($value, $depth),
                default => 'resource (' . get_debug_type($value) . ')',
            };
        } catch (\Throwable) {
            $this->open = $open;
            return '[unserializable]';
        }
    }

    private static function float(float $value): float|string
    {
        return match (true) {
            is_nan($value) => 'NaN',
            is_infinite($value) => $value > 0 ? 'Infinity' : '-Infinity',
            default => $value,
        };
    }

    /** Text that is not valid UTF-8 gets replacement characters later. With zero bytes in it, it is no text at all. */
    private function string(string $value): string
    {
        $size = strlen($value);
        if (str_contains($value, "\0") && !preg_match('//u', $value)) {
            return "[$size bytes]";
        }
        if ($size <= self::MAX_STRING) {
            return $value;
        }
        $end = self::CUT_STRING;
        while ($end > 0 && (ord($value[$end]) & 0xC0) === 0x80) {
            $end--;
        }
        return substr($value, 0, $end) . "... [cut, $size bytes]";
    }

    /**
     * @param array<mixed> $value
     * @return array<mixed>|string
     */
    private function array(array $value, int $depth): array|string
    {
        if ($depth >= self::MAX_DEPTH) { // this also ends arrays that contain themselves by reference
            return '[too deep]';
        }
        $isList = array_is_list($value);
        $out = [];
        foreach ($value as $key => $item) {
            if (++$this->values > self::MAX_VALUES) {
                $out[$key] = self::TOO_BIG;
                break;
            }
            $out[$key] = $isList ? $this->value($item, $depth + 1) : $this->member((string) $key, $item, $depth + 1);
        }
        return $out;
    }

    private function object(object $value, int $depth): mixed
    {
        if ($value instanceof \DateTimeInterface) {
            return self::time($value);
        }
        if ($value instanceof \UnitEnum) {
            return $value instanceof \BackedEnum ? $value->value : $value->name;
        }
        $id = spl_object_id($value);
        if (isset($this->open[$id])) {
            return '[circular]';
        }
        $this->open[$id] = true;
        $out = match (true) {
            $value instanceof \Throwable => $this->error($value, $depth, 0),
            $value instanceof \JsonSerializable => $this->value($value->jsonSerialize(), $depth),
            $value instanceof \Stringable => $this->string((string) $value),
            $value instanceof \ArrayObject => $this->array($value->getArrayCopy(), $depth),
            default => $this->properties($value, $depth),
        };
        unset($this->open[$id]);
        return $out;
    }

    /** @return array<mixed>|object|string */
    private function properties(object $value, int $depth): array|object|string
    {
        $public = get_object_vars($value);
        if ($public === [] && !$value instanceof \stdClass) {
            return $value::class;
        }
        if ($depth >= self::MAX_DEPTH) {
            return '[too deep]';
        }
        $out = [];
        foreach ($public as $key => $item) {
            if (++$this->values > self::MAX_VALUES) {
                $out[$key] = self::TOO_BIG;
                break;
            }
            $out[$key] = $this->member((string) $key, $item, $depth + 1);
        }
        return $out === [] || array_is_list($out) ? (object) $out : $out;
    }

    /** @return array<string, mixed>|string */
    private function error(\Throwable $error, int $depth, int $causes): array|string
    {
        if ($depth >= self::MAX_DEPTH) {
            return '[too deep]';
        }
        // Not getTraceAsString(), which can contain the arguments of calls.
        $stack = "{$error->getFile()}({$error->getLine()})";
        foreach ($error->getTrace() as $i => $frame) {
            $place = isset($frame['file']) ? "{$frame['file']}(" . ($frame['line'] ?? 0) . ')' : '[internal function]';
            $stack .= "\n#$i $place: " . ($frame['class'] ?? '') . ($frame['type'] ?? '') . $frame['function'] . '()';
        }
        $out = ['type' => $error::class, 'message' => $this->string($error->getMessage()), 'stack' => $this->string($stack)];
        if ($error->getCode() !== 0) {
            $out['code'] = $this->value($error->getCode(), $depth + 1);
        }
        if ($error->getPrevious() !== null && $causes < self::MAX_CAUSES) {
            $out['cause'] = $this->error($error->getPrevious(), $depth + 1, $causes + 1);
        }
        return $out;
    }
}
