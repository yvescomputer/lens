<?php

declare(strict_types=1);

namespace YvesComputer\Lens\Tests;

/** Runs server.php and reads what it got. */
final class FakeServer
{
    public readonly string $url;
    /** @var resource */
    private $process;
    /** @var array<int, resource> */
    private array $pipes = [];
    private readonly string $file;

    /** @param list<array<string, mixed>> $answers */
    public function __construct(array $answers = [])
    {
        $this->file = (string) tempnam(sys_get_temp_dir(), 'lens');
        $command = [PHP_BINARY, __DIR__ . '/server.php', json_encode($answers, JSON_THROW_ON_ERROR), $this->file];
        $process = proc_open($command, [['pipe', 'r'], ['pipe', 'w']], $this->pipes);
        assert($process !== false);
        $this->process = $process;
        $this->url = 'http://127.0.0.1:' . trim((string) fgets($this->pipes[1]));
    }

    public function __destruct()
    {
        proc_terminate($this->process, 9);
        proc_close($this->process);
        @unlink($this->file);
    }

    /** @return list<array{at: float, head: string, delivered: bool, events: list<array<string, mixed>>, bytes: int}> */
    public function requests(): array
    {
        $requests = [];
        foreach (file($this->file, FILE_IGNORE_NEW_LINES) ?: [] as $line) {
            $r = json_decode($line, true, flags: JSON_THROW_ON_ERROR);
            $body = gzdecode(base64_decode($r['body'], true));
            assert($body !== false && str_ends_with($body, "\n"));
            $r['events'] = [];
            $r['bytes'] = 0;
            foreach (explode("\n", substr($body, 0, -1)) as $json) {
                $event = json_decode($json, true, flags: JSON_THROW_ON_ERROR);
                $r['events'][] = $event;
                $r['bytes'] += $event['message'] === 'lens.dropped' ? 0 : strlen($json) + 1;
            }
            $requests[] = $r;
        }
        return $requests;
    }

    /**
     * Events answered with 200. The lens.dropped reports are only returned when asked for.
     *
     * @return list<array<string, mixed>>
     */
    public function delivered(bool $reports = false): array
    {
        $events = [];
        foreach ($this->requests() as $r) {
            foreach ($r['delivered'] ? $r['events'] : [] as $event) {
                if (($event['message'] === 'lens.dropped') === $reports) {
                    $events[] = $event;
                }
            }
        }
        return $events;
    }
}
