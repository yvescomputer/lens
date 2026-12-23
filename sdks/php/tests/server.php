<?php

declare(strict_types=1);

/*
 * An ingest server on 127.0.0.1 in its own process. Usage: php server.php <answers as JSON> <file for requests>.
 * It prints its port, then appends one JSON line per request to the file.
 */

[, $answers, $file] = $argv;
$answers = json_decode($answers, true, flags: JSON_THROW_ON_ERROR);
$server = stream_socket_server('tcp://127.0.0.1:0');
$name = (string) stream_socket_get_name($server, false);
fwrite(STDOUT, substr((string) strrchr($name, ':'), 1) . "\n");

$connections = [];
$buffers = [];
$count = 0;
while (true) {
    $read = [$server, STDIN, ...$connections];
    $write = $except = null;
    stream_select($read, $write, $except, null);
    foreach ($read as $stream) {
        if ($stream === STDIN) {
            exit; // the test is gone
        }
        if ($stream === $server) {
            $connection = stream_socket_accept($server);
            $connections[(int) $connection] = $connection;
            $buffers[(int) $connection] = '';
            continue;
        }
        $id = (int) $stream;
        $data = fread($stream, 1 << 16);
        if ($data === '' || $data === false) {
            unset($connections[$id], $buffers[$id]);
            fclose($stream);
            continue;
        }
        $buffers[$id] .= $data;
        $parts = explode("\r\n\r\n", $buffers[$id], 2);
        $length = preg_match('/^content-length: (\d+)/mi', $parts[0], $m) ? (int) $m[1] : 0;
        if (count($parts) < 2 || strlen($parts[1]) < $length) {
            continue;
        }
        $buffers[$id] = '';
        $answer = $answers === [] ? [] : $answers[min($count, count($answers) - 1)];
        $count++;
        $status = $answer['status'] ?? 200;
        $body = substr($parts[1], 0, $length);
        $line = ['at' => hrtime(true) / 1e6, 'head' => $parts[0], 'body' => base64_encode($body)];
        $line['delivered'] = $status === 200 && !isset($answer['reset']) && !isset($answer['hang']);
        file_put_contents($file, json_encode($line) . "\n", FILE_APPEND);
        if (isset($answer['hang'])) {
            continue;
        }
        if (isset($answer['reset'])) {
            unset($connections[$id], $buffers[$id]);
            fclose($stream);
            continue;
        }
        $reply = json_encode(['ingested' => substr_count((string) @gzdecode($body), "\n"), 'failed' => 0, 'failures' => []]);
        $head = "HTTP/1.1 $status Answer\r\nContent-Length: " . strlen($reply) . "\r\n";
        foreach ($answer['headers'] ?? [] as $header => $value) {
            $head .= "$header: $value\r\n";
        }
        fwrite($stream, "$head\r\n$reply");
    }
}
