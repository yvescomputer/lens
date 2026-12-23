# Lens for PHP

Structured logs for [Lens](https://github.com/yvescomputer/lens). A PSR-3 logger and a Monolog handler. PHP 8.2 or later with the curl and zlib extensions.

## Start in 60 seconds

The package is not on Packagist yet, so tell Composer where it is in your `composer.json`:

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

```php
use YvesComputer\Lens\Logger;

$log = new Logger(service: 'web');

$log->info('user signed in', ['user_id' => 42]);
$log->error('payment failed', ['error' => $exception, 'order' => 7]);
```

Create one logger per process. Without a token, events are printed to stderr and nothing is sent.

Events are sent when the script ends. With PHP-FPM that is after `fastcgi_finish_request()`, so the visitor does not wait.

`Logger` implements `Psr\Log\LoggerInterface`, so any library that takes a PSR-3 logger can use it. `trace`, `warn` and `fatal` exist too.
PSR-3 levels map to `debug`, `info` (notice), `warn`, `error` and `fatal` (critical, alert, emergency). `{placeholders}` in messages are filled from the context.

## Monolog

```php
$monolog->pushHandler(new YvesComputer\Lens\MonologHandler($log));
```

Monolog 3. Context and extra become fields. The handler does nothing without a token.

## Laravel

`config/services.php`:

```php
'lens' => ['token' => env('LENS_TOKEN')],
```

`AppServiceProvider::register()`:

```php
$this->app->singleton(\YvesComputer\Lens\Logger::class, fn () => new \YvesComputer\Lens\Logger(
    token: config('services.lens.token'),
    service: config('app.name'),
    env: config('app.env'),
));
```

`config/logging.php`, in `channels`:

```php
'lens' => [
    'driver' => 'monolog',
    'handler' => \YvesComputer\Lens\MonologHandler::class,
    'level' => env('LOG_LEVEL', 'debug'),
],
```

Then add `lens` to the channels of your stack: `LOG_STACK=single,lens`. The token goes through `config()` because `env()` is empty once the configuration is cached.

Queue workers and Octane keep running, so send after each job or request:

```php
Event::listen([JobProcessed::class, JobFailed::class], fn () => app(\YvesComputer\Lens\Logger::class)->flush(5));
```

## Long-running processes

PHP has no background threads. Log calls move a running request on without waiting. A process that can be quiet for longer calls `tick()` in its loop,
or `flush()` after each unit of work.

```php
while ($job = $queue->next(timeout: 1)) {
    $job->run();
    $log->flush(5); // wait at most 5 seconds
}
```

After `pcntl_fork()`, the child starts with an empty queue. The events of the parent stay with the parent.

## Fields and context

```php
$billing = $log->with(['component' => 'billing']);          // on every event of this logger

Logger::scope(['request_id' => $id], function () {          // on every event of any logger inside
    // ...
});
```

Arrays, public properties, `JsonSerializable`, dates, enums and exceptions keep their structure. Stack traces never contain arguments.

## Settings

| Argument | Variable | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none: print to stderr |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | | `trace` |
| `redactKeys`, `redact: false` | | keys such as `password`, `token`, `cookie`, `api_key` are always redacted |
| `flushInterval` | | 1.0 s |
| `maxBatchEvents` | | 500 |
| `maxQueue` | | 10,000 |
| `retryBase` | | 0.5 s |
| `closeTimeout` | | 5.0 s |

## What to expect

- Logging never waits for the network and never throws. The end of the script waits at most `closeTimeout`.
- Network errors, 429 and 5xx are tried up to 5 times. When the queue is full, the oldest events go, and an event `lens.dropped` says how many.
- Redaction looks at field names, not at the text of messages.

## Development

```sh
composer install
composer check   # format, static analysis, tests with the shared cases in ../conformance
```

MIT license.
