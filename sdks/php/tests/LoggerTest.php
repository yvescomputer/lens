<?php

declare(strict_types=1);

namespace YvesComputer\Lens\Tests;

use Monolog\Handler\TestHandler;
use Monolog\Logger as Monolog;
use PHPUnit\Framework\TestCase;
use Psr\Log\LoggerInterface;
use YvesComputer\Lens\Console;
use YvesComputer\Lens\Logger;
use YvesComputer\Lens\MonologHandler;
use YvesComputer\Lens\Transport;

enum Suit: string
{
    case Hearts = 'h';
}

enum Plain
{
    case One;
}

final class LoggerTest extends TestCase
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

    private function printed(): string
    {
        rewind($this->stderr);
        return (string) stream_get_contents($this->stderr);
    }

    /**
     * @param callable(Logger): mixed $write
     * @return list<array<string, mixed>>
     */
    private static function record(callable $write): array
    {
        $server = new FakeServer();
        $log = new Logger(token: 'lens_test_token', url: $server->url);
        $write($log);
        $log->flush();
        $log->close();
        return $server->delivered();
    }

    public function testPhpValues(): void
    {
        $loop = ['id' => 1];
        $loop['self'] = &$loop;
        $private = new class {
            public int $id = 7;
            public string $password = 'hunter2';
            protected string $hidden = 'x'; // @phpstan-ignore property.onlyWritten
        };
        $json = new class implements \JsonSerializable {
            /** @return array<string, string> */
            public function jsonSerialize(): array
            {
                return ['token' => 'x', 'ok' => 'y'];
            }
        };
        $self = new class implements \JsonSerializable {
            public function jsonSerialize(): static
            {
                return $this;
            }
        };
        $e = self::record(static fn(Logger $log) => $log->info('php', [
            'loop' => $loop, 'object' => $private, 'json' => $json, 'self' => $self, 'suit' => Suit::Hearts, 'plain' => Plain::One,
            'closure' => static fn() => 1, 'file' => fopen('php://memory', 'r'), 'latin1' => "Gr\xfcezi", 'float' => 1.0, 'small' => 1e-9,
            'empty' => [], 'emptyObject' => new \stdClass(), 'sparse' => [3 => 'a'], 'collection' => new \ArrayObject(['a' => 1]),
            'url' => 'https://example.com/a', 'listed', 'input_tokens' => NAN, 'max_tokens' => [],
        ]))[0];
        self::assertSame('[too deep]', $e['loop']['self']['self']['self']['self']['self']['self']['self']['self']['self']);
        self::assertSame(['id' => 7, 'password' => '[redacted]'], $e['object']);
        self::assertSame(['token' => '[redacted]', 'ok' => 'y'], $e['json']);
        self::assertSame('[circular]', $e['self']);
        self::assertSame(['h', 'One', 'Closure', 'resource (resource (stream))'], [$e['suit'], $e['plain'], $e['closure'], $e['file']]);
        self::assertSame("Gr\u{fffd}ezi", $e['latin1']);
        self::assertEquals([1.0, 1e-9], [$e['float'], $e['small']]);
        self::assertSame([3 => 'a'], $e['sparse']);
        self::assertSame(['a' => 1], $e['collection']);
        self::assertSame('listed', $e[0]);
        self::assertSame(['[redacted]', '[redacted]'], [$e['input_tokens'], $e['max_tokens']]);
    }

    public function testEmptyObjectsAndListsKeepTheirForm(): void
    {
        $log = new Logger();
        $log->info('x', ['object' => new \stdClass(), 'list' => []]);
        self::assertStringEndsWith("INFO  x {\"object\":{},\"list\":[]}\n", $this->printed());
    }

    /** Every list holds the one before three times. */
    public function testHugeObjectGraphsAreCut(): void
    {
        $graph = array_fill(0, 1000, 1);
        for ($i = 0; $i < 7; $i++) {
            $graph = [$graph, $graph, (object) ['again' => $graph]];
        }
        $json = (string) json_encode(self::record(static fn(Logger $log) => $log->info('huge', ['graph' => $graph])));
        self::assertStringContainsString('[too big]', $json);
        self::assertLessThan(200_000, strlen($json));
    }

    public function testErrors(): void
    {
        $error = new \LogicException('root', 42);
        for ($i = 0; $i < 8; $i++) {
            $error = new \RuntimeException("e$i", 0, $error);
        }
        $fail = static fn(string $secret) => throw new \RuntimeException('thrown');
        [$chain, $psr] = self::record(static function (Logger $log) use ($error, $fail): void {
            $log->error('x', ['error' => $error]);
            try {
                $fail('hunter2');
            } catch (\Throwable $e) {
                $log->error('psr', ['exception' => $e]);
            }
        });
        $count = 0;
        for ($e = $chain['error']; $e !== null; $e = $e['cause'] ?? null) {
            $count++;
        }
        self::assertSame(6, $count);
        self::assertSame('thrown', $psr['error']['message']);
        self::assertArrayNotHasKey('exception', $psr);
        self::assertStringContainsString('LoggerTest.php(', $psr['error']['stack']);
        self::assertStringNotContainsString('hunter2', $psr['error']['stack']);
    }

    public function testPsr3(): void
    {
        $events = self::record(static function (LoggerInterface $log): void {
            foreach (['emergency', 'alert', 'critical', 'error', 'warning', 'notice', 'info', 'debug'] as $level) {
                $log->log($level, 'user {user} with {password} did {what} {missing}', ['user' => 'ann', 'password' => 'x', 'what' => ['a']]);
            }
            $log->log('loud', 'x');
        });
        self::assertSame(['fatal', 'fatal', 'fatal', 'error', 'warn', 'info', 'info', 'debug', 'info'], array_column($events, 'level'));
        self::assertSame('user ann with [redacted] did {what} {missing}', $events[0]['message']);
    }

    public function testScopeEndsWithExceptionsAndIsPerFiber(): void
    {
        $events = self::record(static function (Logger $log): void {
            $work = static fn(string $id) => new \Fiber(static fn() => Logger::scope(['id' => $id], static function () use ($log): void {
                $log->info('one');
                \Fiber::suspend();
                $log->info('two');
            }));
            [$a, $b] = [$work('a'), $work('b')];
            $a->start();
            $b->start();
            $log->info('main');
            $a->resume();
            $b->resume();
            try {
                Logger::scope(['id' => 'c'], static fn() => throw new \LogicException());
            } catch (\LogicException) {
                $log->info('after');
            }
        });
        self::assertSame(['a', 'b', null, 'a', 'b', null], array_map(static fn($e) => $e['id'] ?? null, $events));
    }

    public function testConsoleWithoutToken(): void
    {
        $log = new Logger(service: 'web', level: 'warning');
        self::assertFalse($log->isSending());
        $log->info('hidden');
        $log->warning('careful', ['password' => 'hunter2']);
        $log->flush();
        $log->close();
        self::assertMatchesRegularExpression(
            '/^[0-9:.]{12} WARN  careful {"service":"web","password":"\[redacted\]"}\n$/D',
            $this->printed(),
        );
    }

    public function testBadConfigFallsBackToTheConsole(): void
    {
        self::assertFalse((new Logger(token: 't', url: 'not a url'))->isSending());
        self::assertFalse((new Logger(token: "secret\nvalue", url: 'https://example.com'))->isSending());
        self::assertSame(2, preg_match_all('/^lens:/m', $this->printed()));
        self::assertStringNotContainsString('secret', $this->printed());
    }

    public function testRetryAfter(): void
    {
        self::assertSame(3.0, Transport::parseRetryAfter('3'));
        self::assertSame(60.0, Transport::parseRetryAfter('3600'));
        self::assertSame(-1.0, Transport::parseRetryAfter('soon'));
        self::assertEqualsWithDelta(20, Transport::parseRetryAfter(gmdate('D, d M Y H:i:s \G\M\T', time() + 20)), 1);
        self::assertSame(0.0, Transport::parseRetryAfter('Tue, 01 Jan 2019 00:00:00 GMT'));
    }

    public function testMonolog(): void
    {
        $server = new FakeServer();
        $other = new TestHandler();
        $lens = new Logger(token: 't', url: $server->url, service: 'web');
        $monolog = new Monolog('shop', [new MonologHandler($lens, 'info'), $other]);
        $monolog->pushProcessor(static function (\Monolog\LogRecord $record): \Monolog\LogRecord {
            $record->extra['request_id'] = 'r1';
            return $record;
        });
        $monolog->debug('hidden');
        $monolog->warning('order {order} is late', ['order' => 7, 'exception' => new \RuntimeException('boom'), 'token' => 'x']);
        $monolog->close();

        $events = $server->delivered();
        self::assertCount(1, $events);
        $e = $events[0];
        self::assertSame(
            ['warn', 'order 7 is late', 'web', 'shop', 'r1', 7, '[redacted]', 'boom'],
            [$e['level'], $e['message'], $e['service'], $e['logger'], $e['request_id'], $e['order'], $e['token'], $e['error']['message']],
        );
        self::assertCount(1, array_filter($other->getRecords(), static fn($r) => $r->message === 'order {order} is late'), 'later handlers still run');
    }

    public function testMonologHandlerIsSilentWithoutToken(): void
    {
        (new Monolog('shop', [new MonologHandler()]))->error('x');
        self::assertSame('', $this->printed());
    }

    /** @return list<string> the delivered messages, sorted */
    private static function script(string $name, string ...$arguments): array
    {
        $server = new FakeServer();
        $process = proc_open(
            [PHP_BINARY, '-d', 'display_errors=0', '-d', 'log_errors=0', __DIR__ . "/scripts/$name.php", ...$arguments],
            [],
            $pipes,
            env_vars: ['LENS_TOKEN' => 'from_env', 'LENS_URL' => $server->url, 'LENS_DATASET' => 'my data'],
        );
        self::assertNotFalse($process);
        proc_close($process);
        self::assertStringStartsWith('POST /v1/ingest/my%20data ', $server->requests()[0]['head']);
        $messages = array_column($server->delivered(), 'message');
        sort($messages);
        return $messages;
    }

    public function testTheEndOfTheScriptSendsTheLastEvents(): void
    {
        self::assertSame(['from a shutdown function', 'from the script'], self::script('end-of-script'));
        self::assertSame(['from a shutdown function', 'from the script'], self::script('end-of-script', 'fatal'));
    }

    public function testForkedChildrenSendOnlyTheirOwnEvents(): void
    {
        if (!function_exists('pcntl_fork')) {
            self::markTestSkipped('needs ext-pcntl');
        }
        self::assertSame(['after', 'before', 'child 0', 'child 1', 'child 2', 'queued'], self::script('fork'));
    }

    public function testAQuietProcessDoesNotTimeOutItsRequest(): void
    {
        $server = new FakeServer();
        $log = new Logger(token: 't', url: $server->url, maxBatchEvents: 1);
        $log->info('starts a request');
        sleep(11); // longer than the request timeout, without any call into the SDK
        self::assertTrue($log->flush());
        self::assertCount(1, $server->requests());
        $log->close();
    }

    public function testLoggingNeverWaitsForASlowServer(): void
    {
        $server = new FakeServer([['hang' => true]]);
        $log = new Logger(token: 't', url: $server->url, maxBatchEvents: 10, closeTimeout: 0.1);
        $start = hrtime(true);
        for ($i = 0; $i < 1000; $i++) {
            $log->info('x');
        }
        self::assertLessThan(500, (hrtime(true) - $start) / 1e6);
        self::assertFalse($log->flush(0.05));
        $log->close();
    }

    public function testLoad(): void
    {
        $server = new FakeServer();
        $log = new Logger(token: 't', url: $server->url, maxQueue: 100_000);
        $start = hrtime(true);
        for ($i = 0; $i < 100_000; $i++) {
            $log->info('request handled', ['n' => $i, 'path' => '/api/orders', 'status' => 200, 'duration_ms' => 12.5]);
        }
        $logged = hrtime(true);
        $log->flush();
        fprintf(STDOUT, "\nload: 100000 events logged in %d ms, delivered after %d ms\n", ($logged - $start) / 1e6, (hrtime(true) - $start) / 1e6);
        $n = [];
        foreach ($server->requests() as $r) {
            array_push($n, ...array_column($r['events'], 'n'));
        }
        self::assertSame(range(0, 99_999), $n);
        $log->close();
    }
}
