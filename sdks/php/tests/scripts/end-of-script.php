<?php

declare(strict_types=1);

// Run by LoggerTest: events that are logged at any point of the script's end must arrive.

require __DIR__ . '/../../vendor/autoload.php';

$log = new YvesComputer\Lens\Logger(flushInterval: 60);
register_shutdown_function(static fn() => $log->info('from a shutdown function'));
$log->info('from the script');
if (($argv[1] ?? '') === 'fatal') {
    $log->nothing(); // @phpstan-ignore method.notFound
}
