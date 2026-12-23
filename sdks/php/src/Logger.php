<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

use Psr\Log\AbstractLogger;

/**
 * Writes structured logs to Lens. It is a PSR-3 logger.
 *
 *     $log = new Logger(service: 'web'); // token from LENS_TOKEN
 *     $log->info('user signed in', ['user_id' => 42]);
 *
 * Events are sent when the script ends, after the visitor has the answer. Logging never waits for the network
 * and never throws. Without a token, events are printed to stderr. Create one logger per process.
 */
final class Logger extends AbstractLogger
{
    /** The SDK version sent in the User-Agent header. */
    public const VERSION = '0.1.0';

    private const LEVELS = ['trace' => 0, 'debug' => 1, 'info' => 2, 'warn' => 3, 'error' => 4, 'fatal' => 5];
    private const PSR_LEVELS = ['notice' => 'info', 'warning' => 'warn', 'critical' => 'fatal', 'alert' => 'fatal', 'emergency' => 'fatal'];

    /** @var array<mixed> fields of scope() outside of fibers */
    private static array $scope = [];
    /** @var \WeakMap<\Fiber<mixed, mixed, mixed, mixed>, array<mixed>>|null fields of scope() inside fibers */
    private static ?\WeakMap $fiberScopes = null;

    /** @var array<string, string> service and env */
    private readonly array $base;
    private readonly int $minimum;
    private readonly Encoder $encoder;
    private readonly ?Transport $transport;
    /** @var array<mixed> */
    private array $bound = [];

    /**
     * @param string|null $token default LENS_TOKEN; without one, events are printed to stderr and nothing is sent
     * @param string|null $dataset default LENS_DATASET, then "default"
     * @param string|null $url default LENS_URL, then https://lens.yves.computer
     * @param string|null $service default LENS_SERVICE
     * @param string|null $env default LENS_ENV
     * @param string $level the lowest level that is sent: trace, debug, info, warn, error, fatal or a PSR-3 name
     * @param list<string> $redactKeys more keys to redact; they match the whole key, in any case
     * @param bool $redact false sends every value as it is
     * @param float $flushInterval seconds an event waits for others
     * @param int $maxQueue when the queue is full, the oldest event is dropped and counted
     * @param float $retryBase seconds before the first retry, doubles each time
     * @param float $closeTimeout seconds close() and the end of the script wait for the last events
     */
    public function __construct(
        #[\SensitiveParameter]
        ?string $token = null,
        ?string $dataset = null,
        ?string $url = null,
        ?string $service = null,
        ?string $env = null,
        string $level = 'trace',
        array $redactKeys = [],
        bool $redact = true,
        float $flushInterval = 1.0,
        int $maxBatchEvents = 500,
        int $maxQueue = 10_000,
        float $retryBase = 0.5,
        float $closeTimeout = 5.0,
    ) {
        $this->base = array_filter(
            ['service' => self::or($service, 'LENS_SERVICE'), 'env' => self::or($env, 'LENS_ENV')],
            static fn(string $value): bool => $value !== '',
        );
        $this->minimum = self::LEVELS[self::level($level)];
        $this->encoder = $encoder = new Encoder(new Redactor($redact, $redactKeys));

        $token = self::or($token, 'LENS_TOKEN');
        $url = self::or($url, 'LENS_URL', 'https://lens.yves.computer');
        if ($token === '') {
            $this->transport = null;
            return;
        }
        if (!preg_match('~^https?://[^\s/]+~i', $url) || preg_match('/[^\x21-\x7e]/', $token)) {
            Console::warn('the URL or token is not valid, events are only printed here');
            $this->transport = null;
            return;
        }
        $base = $this->base;
        $this->transport = new Transport(
            $url,
            self::or($dataset, 'LENS_DATASET', 'default'),
            $token,
            static fn(int $n): string => $encoder->encode(new \DateTimeImmutable(), 'warn', 'lens.dropped', $base + ['dropped' => $n]),
            $flushInterval,
            max(1, $maxBatchEvents),
            max(1, $maxQueue),
            $retryBase,
            $closeTimeout,
        );
    }

    /** @param array<mixed> $context */
    public function trace(string|\Stringable $message, array $context = []): void
    {
        $this->log('trace', $message, $context);
    }

    /**
     * The same as warning().
     *
     * @param array<mixed> $context
     */
    public function warn(string|\Stringable $message, array $context = []): void
    {
        $this->log('warn', $message, $context);
    }

    /**
     * Logs at level fatal, like critical(). It does not end the script.
     *
     * @param array<mixed> $context
     */
    public function fatal(string|\Stringable $message, array $context = []): void
    {
        $this->log('fatal', $message, $context);
    }

    /**
     * @param mixed $level a Lens or PSR-3 level; unknown ones count as info
     * @param array<mixed> $context
     */
    public function log($level, string|\Stringable $message, array $context = []): void
    {
        $level = self::level($level);
        if (self::LEVELS[$level] >= $this->minimum) {
            $this->logAt(new \DateTimeImmutable(), $level, $message, $context);
        }
    }

    /**
     * Logs something that happened at another time. For bridges from other logging libraries.
     *
     * @param array<mixed> $context
     */
    public function logAt(\DateTimeInterface $at, string $level, string|\Stringable $message, array $context = []): void
    {
        $level = self::level($level);
        if (self::LEVELS[$level] < $this->minimum) {
            return;
        }
        try {
            // PSR-3 puts exceptions under "exception", Lens under "error".
            if (($context['exception'] ?? null) instanceof \Throwable && !isset($context['error'])) {
                $context['error'] = $context['exception'];
                unset($context['exception']);
            }
            $fields = array_replace($this->base, self::scopeFields(), $this->bound, $context);
            $message = $this->interpolate((string) $message, $context);
            if ($this->transport !== null) {
                $this->transport->enqueue($this->encoder->encode($at, $level, $message, $fields));
                return;
            }
            $plain = $this->encoder->fields($fields);
            $time = substr(Encoder::time($at), 11, 12);
            Console::write("$time " . str_pad(strtoupper($level), 5) . " $message" . ($plain === [] ? '' : ' ' . Encoder::json($plain)));
        } catch (\Throwable $e) {
            Console::warn('an event could not be logged: ' . $e::class);
        }
    }

    /**
     * A logger that adds the fields to every event. This one is unchanged.
     *
     * @param array<mixed> $fields
     */
    public function with(array $fields): self
    {
        $child = clone $this;
        $child->bound = array_replace($this->bound, $fields);
        return $child;
    }

    /**
     * Adds fields to every event that any logger writes while $callback runs, and returns its result.
     * A fiber has its own scope and starts without fields.
     *
     * @template T
     * @param array<mixed> $fields
     * @param callable(): T $callback
     * @return T
     */
    public static function scope(array $fields, callable $callback): mixed
    {
        $outer = self::scopeFields();
        self::setScope(array_replace($outer, $fields));
        try {
            return $callback();
        } finally {
            self::setScope($outer);
        }
    }

    /**
     * Lets a request that is under way move on, without waiting. Only for long-running processes that can be quiet
     * for longer than a second: call it in their loop. Log calls do the same.
     */
    public function tick(): void
    {
        $this->transport?->tick();
    }

    /**
     * Waits until every event logged so far is delivered or dropped. Call it after each job or request of a
     * long-running process.
     *
     * @param float|null $timeout seconds
     * @return bool false when the time was over first
     */
    public function flush(?float $timeout = null): bool
    {
        return $this->transport?->flush($timeout) ?? true;
    }

    /**
     * Sends what is queued, waiting at most $closeTimeout. Later calls do nothing. The end of the script does this
     * for you.
     */
    public function close(): void
    {
        $this->transport?->close();
    }

    /** Whether events go to a server. False without a token, then they are printed to stderr. */
    public function isSending(): bool
    {
        return $this->transport !== null;
    }

    /**
     * Replaces {placeholders} with values of the context, as PSR-3 describes. Secrets stay out.
     *
     * @param array<mixed> $context
     */
    private function interpolate(string $message, array $context): string
    {
        if (!str_contains($message, '{') || $context === []) {
            return $message;
        }
        $used = array_filter($context, static fn($key): bool => str_contains($message, '{' . $key . '}'), ARRAY_FILTER_USE_KEY);
        $replace = [];
        foreach ($this->encoder->fields($used) as $key => $value) {
            if (is_scalar($value) || $value === null) {
                $replace['{' . $key . '}'] = is_bool($value) ? ($value ? 'true' : 'false') : (string) $value;
            }
        }
        return $replace === [] ? $message : strtr($message, $replace);
    }

    /** @return key-of<self::LEVELS> */
    private static function level(mixed $level): string
    {
        $level = is_string($level) || $level instanceof \Stringable ? strtolower((string) $level) : '';
        $level = self::PSR_LEVELS[$level] ?? $level;
        return isset(self::LEVELS[$level]) ? $level : 'info';
    }

    /** @return array<mixed> */
    private static function scopeFields(): array
    {
        $fiber = \Fiber::getCurrent();
        return $fiber === null ? self::$scope : (self::$fiberScopes[$fiber] ?? []);
    }

    /** @param array<mixed> $fields */
    private static function setScope(array $fields): void
    {
        $fiber = \Fiber::getCurrent();
        if ($fiber === null) {
            self::$scope = $fields;
            return;
        }
        self::$fiberScopes ??= new \WeakMap();
        self::$fiberScopes[$fiber] = $fields; // @phpstan-ignore offsetAssign.dimType (any fiber will do)
    }

    private static function or(?string $value, string $variable, string $otherwise = ''): string
    {
        // Libraries that read .env files often fill only $_ENV and $_SERVER.
        foreach ([$value, $_SERVER[$variable] ?? null, $_ENV[$variable] ?? null, getenv($variable)] as $candidate) {
            if (is_string($candidate) && trim($candidate) !== '') {
                return trim($candidate);
            }
        }
        return $otherwise;
    }
}
