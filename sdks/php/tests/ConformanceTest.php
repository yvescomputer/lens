<?php

declare(strict_types=1);

namespace YvesComputer\Lens\Tests;

use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;
use YvesComputer\Lens\Console;
use YvesComputer\Lens\Logger;

/** Plays sdks/conformance/cases.json. */
final class ConformanceTest extends TestCase
{
    /** @var resource */
    private $stderr;

    protected function setUp(): void
    {
        $this->stderr = fopen('php://memory', 'w+');
        Console::$stream = $this->stderr;
    }

    protected function tearDown(): void
    {
        Console::$stream = null;
    }

    /** Objects stay objects, so that {} and [] differ. */
    private static function cases(): \stdClass
    {
        return json_decode((string) file_get_contents(__DIR__ . '/../../conformance/cases.json'), flags: JSON_THROW_ON_ERROR);
    }

    private static function logger(FakeServer $server, ?\stdClass $overrides): Logger
    {
        $names = [
            'token' => 'token', 'dataset' => 'dataset', 'service' => 'service', 'env' => 'env', 'level' => 'level',
            'flush_interval_ms' => 'flushInterval', 'max_batch_events' => 'maxBatchEvents', 'max_queue' => 'maxQueue',
            'retry_base_ms' => 'retryBase', 'close_timeout_ms' => 'closeTimeout',
        ];
        $options = ['url' => $server->url];
        foreach ([...(array) self::cases()->defaults, ...(array) $overrides] as $key => $value) {
            if ($key === 'redact') {
                $options[is_array($value) ? 'redactKeys' : 'redact'] = $value;
            } else {
                $options[$names[$key]] = str_ends_with($key, '_ms') ? $value / 1000 : $value;
            }
        }
        return new Logger(...$options);
    }

    /** Turns case data into PHP values, for fields and for expectations. */
    private static function build(mixed $v): mixed
    {
        if (is_array($v)) {
            return array_map(self::build(...), $v);
        }
        if (!$v instanceof \stdClass) {
            return $v;
        }
        switch ($v->{'$type'} ?? null) {
            case null:
                return array_map(self::build(...), get_object_vars($v));
            case 'error':
                return new DemoError($v->message, previous: isset($v->cause) ? self::build($v->cause) : null);
            case 'circular':
                $loop = (object) ['id' => $v->id];
                $loop->self = $loop;
                return $loop;
            case 'shared':
                $shared = (object) self::build($v->value);
                return [$shared, $shared];
            case 'nan':
                return NAN;
            case 'inf':
                return INF;
            case '-inf':
                return -INF;
            case 'date':
                return (new \DateTimeImmutable($v->value))->setTimezone(new \DateTimeZone('Europe/Zurich'));
            case 'bytes':
                return str_repeat("\x00\xff\x89", intdiv($v->size, 3));
            case 'throws':
                return new class implements \JsonSerializable {
                    public function jsonSerialize(): never
                    {
                        throw new \LogicException('no');
                    }
                    public function __toString(): string
                    {
                        throw new \LogicException('no');
                    }
                };
            case 'repeat':
                return str_repeat($v->value, $v->count) . ($v->suffix ?? '');
            case 'list':
                return array_fill(0, $v->count, self::build($v->value));
            case 'nest':
                $leaf = $v->leaf ?? 1;
                for ($i = 0; $i < $v->depth; $i++) {
                    $leaf = ['n' => $leaf];
                }
                return $leaf;
        }
        self::fail('unknown $type ' . json_encode($v));
    }

    private static function compare(string $path, mixed $want, mixed $got): void
    {
        if (is_array($want) && isset($want['$match'])) {
            self::match($path, $want, $got);
        } elseif (is_array($want)) {
            self::assertIsArray($got, $path);
            foreach ($want as $key => $item) {
                if (!array_key_exists($key, $got) && is_array($item) && ($item['$match'] ?? '') === 'stack') {
                    continue;
                }
                self::assertArrayHasKey($key, $got, $path);
                self::compare("$path.$key", $item, $got[$key]);
            }
            self::assertSame([], array_diff_key($got, $want), "$path has more keys");
        } elseif (is_int($want) || is_float($want)) {
            self::assertTrue((is_int($got) || is_float($got)) && $got == $want, "$path: want $want, got " . json_encode($got));
        } else {
            self::assertSame($want, $got, $path);
        }
    }

    /** @param array<string, mixed> $m */
    private static function match(string $path, array $m, mixed $got): void
    {
        $ok = match ($m['$match']) {
            'type_name' => preg_match('~(^|[.:\\\\/$])' . $m['value'] . '$~D', $got) === 1,
            'stack' => is_string($got) && $got !== '',
            'time' => str_ends_with($got, 'Z')
                && (new \DateTimeImmutable($got))->format('Uv') === (new \DateTimeImmutable($m['value']))->format('Uv'),
            'number' => is_int($got) && $got >= $m['min'] && $got <= $m['max'],
        };
        self::assertTrue($ok, "$path: " . json_encode($got) . ' does not match ' . json_encode($m));
    }

    /**
     * Checks _id and _time and removes them.
     *
     * @param array<string, mixed> $event
     * @return array<string, mixed>
     */
    private static function bare(array $event): array
    {
        self::assertMatchesRegularExpression('/^[0-9A-Za-z_-]{16,64}$/D', $event['_id']);
        self::assertMatchesRegularExpression('/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,}Z$/D', $event['_time']);
        self::assertEqualsWithDelta(time(), strtotime($event['_time']), 60);
        unset($event['_id'], $event['_time']);
        return $event;
    }

    /** @return iterable<string, array{\stdClass}> */
    public static function eventCases(): iterable
    {
        foreach (self::cases()->events as $case) {
            yield $case->name => [$case];
        }
    }

    #[DataProvider('eventCases')]
    public function testEvents(\stdClass $case): void
    {
        if (in_array('error_argument', $case->requires ?? [], true)) {
            self::markTestSkipped('PSR-3 takes an array after the message, never an exception');
        }
        $server = new FakeServer();
        $root = self::logger($server, $case->config ?? null);
        foreach ($case->calls as $call) {
            $log = $root;
            foreach ($call->with ?? [] as $fields) {
                $log = $log->with(self::build($fields));
            }
            $write = static fn() => $log->{$call->level}($call->message, self::build($call->fields ?? []));
            foreach (array_reverse($call->context ?? []) as $fields) {
                $write = static fn() => Logger::scope(self::build($fields), $write);
            }
            $write();
        }
        self::assertTrue($root->flush());
        $events = $server->delivered();
        self::assertCount(count($case->expect), $events);
        self::assertCount(count($events), array_unique(array_column($events, '_id')));
        foreach ($events as $i => $event) {
            self::compare('event', self::build($case->expect[$i]), self::bare($event));
        }
        $root->close();
    }

    public function testRedactionKeys(): void
    {
        $server = new FakeServer();
        $log = self::logger($server, null);
        $keys = self::cases()->redaction_keys;
        $log->info('keys', array_fill_keys([...$keys->redacted, ...$keys->kept], 1));
        $log->flush();
        $want = array_fill_keys($keys->redacted, '[redacted]') + array_fill_keys($keys->kept, 1)
            + ['level' => 'info', 'message' => 'keys', 'service' => 'conformance', 'env' => 'test'];
        self::compare('event', $want, self::bare($server->delivered()[0]));
        $log->close();
    }

    public function testTraceparent(): void
    {
        self::markTestSkipped('the PHP SDK has no trace context helpers');
    }

    /** @return iterable<string, array{\stdClass}> */
    public static function transportCases(): iterable
    {
        foreach (self::cases()->transport as $case) {
            yield $case->name => [$case];
        }
    }

    #[DataProvider('transportCases')]
    public function testTransport(\stdClass $case): void
    {
        $answers = json_decode((string) json_encode($case->server ?? []), true);
        $server = new FakeServer($answers);
        $log = self::logger($server, $case->config ?? null);
        $next = 0;
        foreach ($case->steps as $step) {
            $start = hrtime(true);
            for ($i = 0; $i < ($step->log ?? 0); $i++) {
                $log->info('m', ['n' => $next++] + (isset($step->size) ? ['pad' => str_repeat('a', $step->size)] : []));
            }
            if (isset($step->flush)) {
                $log->flush();
            }
            if (isset($step->close)) {
                $log->close();
            }
            if (isset($step->wait_delivered)) {
                // PHP has no background work. This is the loop of a long-running process.
                while (count($server->delivered()) < $step->wait_delivered && hrtime(true) - $start < 5e9) {
                    $log->tick();
                    usleep(5000);
                }
            }
            if (isset($step->within_ms)) {
                self::assertLessThanOrEqual($step->within_ms, (hrtime(true) - $start) / 1e6);
            }
        }
        $log->close();
        $this->checkTransport($case->expect, $server);
    }

    private function checkTransport(\stdClass $expect, FakeServer $server): void
    {
        rewind($this->stderr);
        $stderr = (string) stream_get_contents($this->stderr);
        $requests = $server->requests();
        $lost = 0;
        foreach ($server->delivered(reports: true) as $report) {
            $lost += $report['dropped'];
            $want = ['level' => 'warn', 'message' => 'lens.dropped', 'service' => 'conformance', 'env' => 'test', 'dropped' => $report['dropped']];
            self::compare('lens.dropped', $want, self::bare($report));
        }
        self::assertSame($expect->dropped ?? 0, $lost);
        foreach (get_object_vars($expect) as $key => $want) {
            switch ($key) {
                case 'requests':
                    self::assertCount($want, $requests);
                    break;
                case 'min_requests':
                    self::assertGreaterThanOrEqual($want, count($requests));
                    break;
                case 'delivered':
                    [$from, $to] = $want;
                    self::assertSame($from === $to ? [] : range($from, $to - 1), array_column($server->delivered(), 'n'));
                    break;
                case 'dropped':
                    break;
                case 'max_batch_events':
                    self::assertLessThanOrEqual($want, max(array_map(static fn($r) => count($r['events']), $requests)));
                    break;
                case 'max_batch_bytes':
                    self::assertLessThanOrEqual($want, max(array_column($requests, 'bytes')));
                    break;
                case 'same_ids':
                    foreach ($requests as $r) {
                        self::assertSame(array_column($requests[0]['events'], '_id'), array_column($r['events'], '_id'));
                    }
                    break;
                case 'min_gap_ms':
                    self::assertGreaterThanOrEqual($want, $requests[1]['at'] - $requests[0]['at']);
                    break;
                case 'headers':
                    foreach ($requests as $r) {
                        $lines = explode("\r\n", $r['head']);
                        self::assertSame('POST /v1/ingest/app HTTP/1.1', $lines[0]);
                        self::assertContains('Authorization: Bearer lens_test_token', $lines);
                        self::assertContains('Content-Type: application/x-ndjson', $lines);
                        self::assertContains('Content-Encoding: gzip', $lines);
                        self::assertContains('User-Agent: lens-php/' . Logger::VERSION, $lines);
                    }
                    break;
                case 'warnings':
                    self::assertSame($want, preg_match_all('/^lens:/m', $stderr), $stderr);
                    break;
                default:
                    self::fail("unknown expectation $key");
            }
        }
        self::assertStringNotContainsString('lens_test_token', $stderr);
    }
}
