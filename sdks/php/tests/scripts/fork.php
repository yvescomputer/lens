<?php

declare(strict_types=1);

// Run by LoggerTest: every event must arrive once, although the children inherit the queue and the connection.

require __DIR__ . '/../../vendor/autoload.php';

$log = new YvesComputer\Lens\Logger(flushInterval: 60);
$log->info('before');
$log->flush();
$log->info('queued');
$children = [];
for ($i = 0; $i < 3; $i++) {
    $pid = pcntl_fork();
    if ($pid === 0) {
        $log->info("child $i");
        exit(0);
    }
    $children[] = $pid;
}
foreach ($children as $pid) {
    pcntl_waitpid($pid, $status);
}
$log->info('after');
