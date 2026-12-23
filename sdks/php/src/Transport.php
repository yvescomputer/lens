<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

/**
 * Owns the queue. PHP has no background threads, so requests run through curl's non-blocking interface: every
 * log call gives the current request a moment to move on, and the end of the script waits for the rest.
 * One request at a time, in order.
 *
 * @internal
 */
final class Transport
{
    private const MAX_BATCH_BYTES = 1 << 20;
    /** So that huge events cannot exhaust the memory limit. */
    private const MAX_QUEUE_BYTES = 32 << 20;
    private const MAX_TRIES = 5;
    private const REQUEST_SECONDS = 10.0;
    private const MAX_BACKOFF = 30.0;
    private const MAX_RETRY_AFTER = 60.0;
    /** Log calls look at the network at most this often. */
    private const POLL_SECONDS = 0.001;

    private readonly string $endpoint;

    /** @var \SplQueue<array{int, float, string}> number, time, JSON */
    private \SplQueue $queue;
    private int $bytes = 0;
    /** Last number given out. */
    private int $seq = 0;
    /** Send without waiting up to this number. */
    private int $flushTo = 0;
    private int $dropped = 0;
    private bool $closed = false;
    private bool $ticking = false;

    /** @var array{first: int, events: int, dropped: int, body: string, tries: int}|null the batch being sent */
    private ?array $batch = null;
    private ?\CurlMultiHandle $multi = null;
    private ?\CurlHandle $request = null;
    private float $retryAt = 0.0;
    private float $retryAfter = -1.0;
    /** Seconds the current request had to make progress. */
    private float $spent = 0.0;
    private float $polledAt = 0.0;

    private int $pid;
    private bool $warnedRefused = false;
    private bool $warnedLost = false;
    /**
     * Connections of the parent process, kept so that a forked child does not close them.
     *
     * @var list<mixed>
     * @phpstan-ignore property.onlyWritten
     */
    private array $inherited = [];

    /** @param \Closure(int): string $droppedEvent */
    public function __construct(
        string $url,
        string $dataset,
        private readonly string $token,
        private readonly \Closure $droppedEvent,
        private readonly float $interval,
        private readonly int $maxEvents,
        private readonly int $maxQueue,
        private readonly float $retryBase,
        private readonly float $closeTimeout,
    ) {
        $this->endpoint = rtrim($url, '/') . '/v1/ingest/' . rawurlencode($dataset);
        $this->queue = new \SplQueue();
        $this->pid = (int) getmypid();
        // Registered twice, to run after the shutdown functions of the application, which may still log or print.
        register_shutdown_function(fn() => register_shutdown_function($this->shutdown(...)));
    }

    public function enqueue(string $json): void
    {
        $this->afterFork();
        if ($this->closed) {
            return;
        }
        $this->queue->enqueue([++$this->seq, self::now(), $json]);
        $this->bytes += strlen($json);
        while (count($this->queue) > $this->maxQueue || ($this->bytes > self::MAX_QUEUE_BYTES && count($this->queue) > 1)) {
            $this->bytes -= strlen($this->queue->dequeue()[2]);
            $this->dropped++;
        }
        if (self::now() - $this->polledAt >= self::POLL_SECONDS || $this->batch === null) {
            $this->tick();
        }
    }

    /** Moves the current request on and starts the next one when it is due. Never waits. */
    public function tick(): void
    {
        if ($this->ticking) { // a signal handler that logs can interrupt us anywhere
            return;
        }
        $this->ticking = true;
        try {
            $this->advance();
        } finally {
            $this->ticking = false;
        }
    }

    private function advance(): void
    {
        $this->afterFork();
        $now = self::now();
        if ($this->batch === null) {
            if (!$this->due($now)) {
                return;
            }
            $this->batch = $this->take();
            $this->start();
        } elseif ($this->request === null) {
            if ($now < $this->retryAt) {
                return;
            }
            $this->start();
        }
        $this->poll();
    }

    /** Waits until everything queued so far is delivered or dropped. False when the time is over first. */
    public function flush(?float $timeout): bool
    {
        $this->afterFork();
        if ($this->ticking) {
            return false; // called by a signal handler in the middle of tick(), which cannot go on until we return
        }
        $upTo = $this->flushTo = $this->seq;
        $deadline = $timeout === null ? INF : self::now() + $timeout;
        while (true) {
            $this->tick();
            if ($this->oldest() > $upTo) {
                return true;
            }
            $left = $deadline - self::now();
            if ($left <= 0) {
                return false;
            }
            if ($this->request !== null && $this->multi !== null) {
                if (curl_multi_select($this->multi, min($left, 0.1)) === -1) {
                    usleep(1000);
                }
            } elseif ($this->batch !== null) {
                usleep((int) (1e6 * max(0.0001, min($left, $this->retryAt - self::now(), 1.0))));
            }
        }
    }

    public function close(): void
    {
        $this->afterFork();
        if ($this->closed) {
            return;
        }
        $this->closed = true;
        if (!$this->flush($this->closeTimeout)) {
            Console::warn('closed before every event was delivered');
        }
        $this->endRequest();
        $this->multi = null;
        $this->batch = null;
        $this->queue = new \SplQueue();
    }

    private function shutdown(): void
    {
        try {
            $this->afterFork();
            if ($this->batch === null && $this->queue->isEmpty()) {
                return;
            }
            // The visitor gets the answer first and does not wait for Lens.
            ignore_user_abort(true);
            if (session_status() === PHP_SESSION_ACTIVE) {
                session_write_close(); // else the visitor's next request waits for the session lock
            }
            foreach (['fastcgi_finish_request', 'litespeed_finish_request'] as $finish) {
                if (function_exists($finish)) {
                    $finish();
                    break;
                }
            }
            $this->close();
        } catch (\Throwable) {
            // Nothing is left to tell.
        }
    }

    /** A forked child must not send the events of its parent a second time or use its connections. */
    private function afterFork(): void
    {
        $pid = (int) getmypid();
        if ($pid === $this->pid) {
            return;
        }
        $this->pid = $pid;
        $this->inherited[] = [$this->multi, $this->request];
        $this->multi = $this->request = $this->batch = null;
        $this->queue = new \SplQueue();
        $this->bytes = $this->dropped = 0;
    }

    private function full(): bool
    {
        return count($this->queue) >= $this->maxEvents || $this->bytes >= self::MAX_BATCH_BYTES;
    }

    private function due(float $now): bool
    {
        if ($this->queue->isEmpty()) {
            return false;
        }
        [$first, $at] = $this->queue->bottom();
        return $this->full() || $first <= $this->flushTo || $now - $at >= $this->interval;
    }

    /** The first number that is still queued or being sent. */
    private function oldest(): int
    {
        return $this->batch['first'] ?? ($this->queue->isEmpty() ? $this->seq + 1 : $this->queue->bottom()[0]);
    }

    /** @return array{first: int, events: int, dropped: int, body: string, tries: int} */
    private function take(): array
    {
        $first = $this->queue->bottom()[0];
        $lines = '';
        $events = 0;
        while (!$this->queue->isEmpty() && $events < $this->maxEvents) {
            $json = $this->queue->bottom()[2];
            if ($events > 0 && strlen($lines) + strlen($json) + 1 > self::MAX_BATCH_BYTES) {
                break;
            }
            $lines .= "$json\n";
            $events++;
            $this->queue->dequeue();
            $this->bytes -= strlen($json);
        }
        $dropped = $this->dropped;
        $this->dropped = 0;
        if ($dropped > 0) {
            $lines = ($this->droppedEvent)($dropped) . "\n" . $lines;
        }
        // The fastest level, because this runs in the application's own time.
        return ['first' => $first, 'events' => $events, 'dropped' => $dropped, 'body' => (string) gzencode($lines, 1), 'tries' => 0];
    }

    private function start(): void
    {
        $batch = $this->batch;
        if ($batch === null) {
            return;
        }
        $this->retryAfter = -1.0;
        $this->spent = 0.0;
        $this->polledAt = self::now();
        $this->batch['tries']++;
        $this->request = curl_init($this->endpoint) ?: null;
        if ($this->request === null) {
            $this->failed();
            return;
        }
        curl_setopt_array($this->request, [
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $batch['body'],
            CURLOPT_HTTPHEADER => [
                "Authorization: Bearer $this->token",
                'Content-Type: application/x-ndjson',
                'Content-Encoding: gzip',
                'User-Agent: lens-php/' . Logger::VERSION,
                'Expect:', // else curl waits for a "100 Continue" before big bodies
            ],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static fn(\CurlHandle $_, string $data): int => strlen($data),
            CURLOPT_HEADERFUNCTION => function (\CurlHandle $_, string $header): int {
                if (stripos($header, 'retry-after:') === 0) {
                    $this->retryAfter = self::parseRetryAfter(trim(substr($header, 12)));
                }
                return strlen($header);
            },
        ]);
        $this->multi ??= curl_multi_init();
        curl_multi_add_handle($this->multi, $this->request);
    }

    private function poll(): void
    {
        if ($this->multi === null || $this->request === null) {
            return;
        }
        // Time in which the application did not call us does not count, the request could not move on then.
        $now = self::now();
        $this->spent += min($now - $this->polledAt, 1.0);
        $this->polledAt = $now;
        curl_multi_exec($this->multi, $running);
        $info = curl_multi_info_read($this->multi);
        if ($info === false) {
            if ($this->spent >= self::REQUEST_SECONDS) {
                $this->endRequest();
                $this->failed();
            }
            return;
        }
        $status = $info['result'] === CURLE_OK ? (int) curl_getinfo($this->request, CURLINFO_RESPONSE_CODE) : 0;
        $this->endRequest();
        if ($status >= 200 && $status < 300) {
            $this->batch = null;
        } elseif ($status === 0 || $status === 408 || $status === 429 || $status >= 500) {
            $this->failed();
        } else {
            $this->dropped += $this->batch['dropped'] ?? 0;
            $this->batch = null;
            if (!$this->warnedRefused) {
                $this->warnedRefused = true;
                Console::warn("the server refused a batch with status $status, its events are dropped. Check the token, dataset and URL.");
            }
        }
    }

    private function endRequest(): void
    {
        if ($this->multi !== null && $this->request !== null) {
            curl_multi_remove_handle($this->multi, $this->request);
        }
        $this->request = null;
    }

    /** Plans the next try, or gives the batch up. */
    private function failed(): void
    {
        $this->request = null;
        if ($this->batch === null) {
            return;
        }
        $tries = $this->batch['tries'];
        if ($tries < self::MAX_TRIES) {
            $wait = min(self::MAX_BACKOFF, $this->retryBase * 2 ** ($tries - 1)) * random_int(500, 1000) / 1000;
            $this->retryAt = self::now() + ($this->retryAfter >= 0 ? $this->retryAfter : $wait);
            return;
        }
        $this->dropped += $this->batch['dropped'] + $this->batch['events'];
        $this->batch = null;
        if (!$this->warnedLost) {
            $this->warnedLost = true;
            Console::warn('a batch could not be delivered after ' . self::MAX_TRIES . ' tries, its events are dropped');
        }
    }

    /** Seconds, or -1 when the header is not valid. */
    public static function parseRetryAfter(string $value): float
    {
        if (preg_match('/^[0-9]{1,9}$/D', $value)) {
            return min((float) $value, self::MAX_RETRY_AFTER);
        }
        $at = \DateTimeImmutable::createFromFormat('D, d M Y H:i:s \G\M\T', $value, new \DateTimeZone('UTC'));
        return $at === false ? -1.0 : max(0.0, min((float) ($at->getTimestamp() - time()), self::MAX_RETRY_AFTER));
    }

    private static function now(): float
    {
        return hrtime(true) / 1e9;
    }
}
