---
title: PHP
description: A PSR-3 logger and a Monolog handler. For Laravel, Symfony and plain PHP.
order: 180
section: Send logs
---
PHP 8.2 or newer with the extensions curl, json and zlib. The package is not on Packagist yet, so tell Composer where it is in your `composer.json`:

```json
{
  "repositories": [
    {
      "type": "package",
      "package": {
        "name": "yvescomputer/lens",
        "version": "0.1.0",
        "dist": { "type": "zip", "url": "https://github.com/yvescomputer/lens/archive/refs/heads/main.zip" },
        "require": { "php": ">=8.2", "ext-curl": "*", "ext-json": "*", "ext-zlib": "*", "psr/log": "^2.0 || ^3.0" },
        "autoload": { "psr-4": { "YvesComputer\\Lens\\": "sdks/php/src/" } }
      }
    }
  ]
}
```

```sh
composer require yvescomputer/lens:0.1.0
export LENS_TOKEN=lens_...
```

To stay on one version, put a commit in the URL: `https://github.com/yvescomputer/lens/archive/<commit>.zip`.

```php
<?php
require 'vendor/autoload.php';

use YvesComputer\Lens\Logger;

$log = new Logger(service: 'web');

$log->info('user signed in', ['user_id' => 42]);

try {
    throw new RuntimeException('card declined');
} catch (RuntimeException $e) {
    $log->error('payment failed', ['exception' => $e, 'order' => 7]);
}
```

Events are sent when the script ends. With PHP-FPM and LiteSpeed the visitor has the answer by then and waits for nothing. Without a token, events are printed to stderr and nothing is sent.

It is a PSR-3 logger, so any library that takes one accepts it. `notice` becomes `info`, `critical`, `alert` and `emergency` become `fatal`. An exception under `exception` or `error` becomes `error.type`, `error.message` and `error.stack`.

## Monolog

Add a handler next to the ones you have:

```php
$monolog->pushHandler(new YvesComputer\Lens\MonologHandler());
```

Context and extra become fields, the channel becomes `logger`. Without a token the handler does nothing. It needs Monolog 3.

## Laravel

In `config/logging.php`, add a channel and put `lens` into `LOG_STACK` or the `stack` channel:

```php
'lens' => [
    'driver' => 'monolog',
    'handler' => YvesComputer\Lens\MonologHandler::class,
],
```

Then `Log::info('order placed', ['order_id' => 7])` reaches Lens. The `LENS_` variables may stand in `.env`. If you run `config:cache`, set them in the real environment, because Laravel then no longer reads `.env`.

## Symfony

```yaml
# config/services.yaml
services:
  YvesComputer\Lens\MonologHandler: ~

# config/packages/monolog.yaml
monolog:
  handlers:
    lens:
      type: service
      id: YvesComputer\Lens\MonologHandler
```

## Workers and other long processes

PHP has no background threads. While a process runs, log calls move the sending along. Call `$log->flush()` after each job, so that events do not wait for the next one:

```php
while ($job = $queue->next()) {
    $job->run();
    $log->flush(2.0); // at most 2 seconds
}
```

## Bound and scoped fields

```php
$db = $log->with(['component' => 'db']);                      // every event of this logger

Logger::scope(['request_id' => $id], fn() => handle($request)); // every event while it runs
```

## Settings

The constructor takes `token`, `dataset`, `url`, `service`, `env`, `level`, `redactKeys`, `redact`, `flushInterval`, `maxBatchEvents`, `maxQueue`, `retryBase` and `closeTimeout`, in seconds or events. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).
