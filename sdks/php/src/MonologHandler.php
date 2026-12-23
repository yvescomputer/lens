<?php

declare(strict_types=1);

namespace YvesComputer\Lens;

use Monolog\Handler\AbstractHandler;
use Monolog\Level;
use Monolog\LogRecord;

/**
 * Sends Monolog 3 records to Lens, next to the handlers you already have. Context and extra become fields, the
 * channel becomes "logger". It does nothing without a token.
 */
final class MonologHandler extends AbstractHandler
{
    private readonly Logger $lens;

    /**
     * @param Logger|null $logger default: configured by the LENS_ variables
     * @param int|string|Level $level the lowest level that is sent
     */
    public function __construct(?Logger $logger = null, int|string|Level $level = Level::Debug, bool $bubble = true)
    {
        // @phpstan-ignore argument.type (Monolog accepts any level name and number)
        parent::__construct($level, $bubble);
        $this->lens = $logger ?? new Logger();
    }

    public function isHandling(LogRecord $record): bool
    {
        return $this->lens->isSending() && parent::isHandling($record);
    }

    public function handle(LogRecord $record): bool
    {
        if (!$this->isHandling($record)) {
            return false;
        }
        $fields = array_replace(['logger' => $record->channel], $record->extra, $record->context);
        $this->lens->logAt($record->datetime, $record->level->toPsrLogLevel(), $record->message, $fields);
        return !$this->bubble;
    }

    /** Sends what is queued. The logger can still be used afterwards. */
    public function close(): void
    {
        $this->lens->flush(5.0);
    }
}
