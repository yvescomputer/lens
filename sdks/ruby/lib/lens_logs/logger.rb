# frozen_string_literal: true

require "logger"

module LensLogs
  # Writes events. It is a ::Logger, so it works where Ruby code expects one, and takes fields too:
  #
  #   log.info("user signed in", user_id: 42)
  #   log.error("payment failed", exception)
  #   log.debug { "only built when debug is on" }
  #
  # It sends what is queued when the program ends, and works after a fork.
  class Logger < ::Logger
    TRACE = -1
    # Severity UNKNOWN says nothing about how bad an event is, so it becomes info.
    NAMES = { TRACE => "trace", DEBUG => "debug", INFO => "info", WARN => "warn", ERROR => "error", FATAL => "fatal" }.freeze
    NUMBERS = NAMES.invert.merge("unknown" => UNKNOWN).freeze
    private_constant :NAMES, :NUMBERS

    # Every option is optional.
    #
    # @param token API token with the ingest scope, default LENS_TOKEN. Without one, events are printed to stderr.
    # @param dataset default LENS_DATASET, then "default"
    # @param url default LENS_URL, then https://lens.yves.computer
    # @param service default LENS_SERVICE
    # @param env default LENS_ENV
    # @param level lowest level that is sent, such as :info. Default :trace.
    # @param redact false turns redaction off, a list adds keys to it. They match the whole key, in any case.
    # @param flush_interval seconds an event waits for others
    # @param max_queue when more events wait, the oldest is dropped and counted
    # @param retry_base seconds before the first retry, doubles each time
    # @param close_timeout seconds that close, and the end of the program, wait for delivery
    def initialize(token: nil, dataset: nil, url: nil, service: nil, env: nil, level: TRACE, progname: nil, redact: true,
                   flush_interval: 1, max_batch_events: 500, max_queue: 10_000, retry_base: 0.5, close_timeout: 5)
      @level_key = :"lens_logs_level_#{object_id}"
      super(nil, progname:)
      self.level = level
      @base = { "service" => setting(service, "LENS_SERVICE"), "env" => setting(env, "LENS_ENV") }.compact
      @bound = {}
      extra_keys = redact.is_a?(Array) ? redact : []
      @encoder = Encoder.new(redact ? Redactor.new(extra_keys) : nil)
      return unless (token = setting(token, "LENS_TOKEN"))

      url = setting(url, "LENS_URL") || "https://lens.yves.computer"
      @transport = Transport.new(
        url:, token:, dataset: setting(dataset, "LENS_DATASET") || "default",
        flush_interval:, max_batch_events:, max_queue:, retry_base:, close_timeout:
      ) { |count| @encoder.json("warn", "lens.dropped", @base.merge("dropped" => count)) }
    rescue URI::InvalidURIError
      LensLogs.warning("the URL is not valid, events are printed instead of sent")
    end

    { trace: TRACE, debug: DEBUG, info: INFO, warn: WARN, error: ERROR, fatal: FATAL, unknown: UNKNOWN }.each do |name, severity|
      # Like ::Logger, a block gives the message and the argument is then the program name.
      define_method(name) do |message = nil, fields = nil, **more, &block|
        next true if severity < level

        block ? write(severity, block.call, message, fields, more) : write(severity, message, nil, fields, more)
      end
    end

    def trace?
      level <= TRACE
    end

    def add(severity, message = nil, progname = nil)
      severity ||= UNKNOWN
      return true if severity < level

      if message.nil?
        message, progname = block_given? ? [yield, progname] : [progname, nil]
      end
      write(severity, message, progname)
    end
    alias log add

    def <<(message)
      write(INFO, message.to_s.chomp, nil)
      self
    end

    def level=(severity)
      @level = severity.is_a?(Integer) ? severity : NUMBERS.fetch(severity.to_s.downcase)
    rescue KeyError
      LensLogs.warning("unknown level #{severity.inspect}")
      @level ||= TRACE
    end

    # Returns a logger that adds fields to every event. The original is unchanged.
    def with(fields = nil, **more)
      clone.tap { |copy| copy.bound = @bound.merge(LensLogs.fields(fields), LensLogs.fields(more)) }
    end

    def level
      local_level || super
    end

    # A level for the current fiber only, nil to end it. Rails.logger.silence uses it.
    def local_level
      Thread.current[@level_key]
    end

    def local_level=(severity)
      Thread.current[@level_key] = severity.is_a?(Integer) ? severity : NUMBERS[severity.to_s.downcase]
    end

    # Only logs events from severity up inside the block, as in Rails.
    def silence(severity = ERROR)
      before = local_level
      self.local_level = severity
      yield self
    ensure
      self.local_level = before
    end

    # Waits until every event logged before the call is delivered or dropped.
    # Returns false when timeout, in seconds, ends first.
    def flush(timeout = nil)
      return true unless @transport
      # Rails flushes its loggers after each request, which must not wait for the network.
      return false if caller_locations(1, 8).any? { |l| l.path&.end_with?("active_support/log_subscriber.rb") }

      @transport.flush(timeout)
    end

    # Sends what is queued, waiting at most close_timeout, and stops the background thread.
    # Later calls on this logger and those made with with do nothing.
    def close
      @transport&.close
      nil
    end

    # @api private
    # An event that began at an earlier time.
    def record(at, level, message, fields)
      severity = NUMBERS.fetch(level.to_s)
      write(severity, message, nil, fields, at:) if severity >= self.level
    end

    protected

    attr_writer :bound

    private

    def setting(value, name)
      value = (value || ENV.fetch(name, "")).to_s.strip
      value unless value.empty?
    end

    def write(severity, message, program, *fields, at: Time.now)
      # Log lines of an HTTP client that the app instrumented must not cause new requests.
      return true if Thread.current[:lens_logs_sender]

      all = @base.merge(LensLogs.context, @bound)
      program ||= progname
      all["progname"] = program if program
      # Set by ActiveSupport::TaggedLogging.
      tags = formatter.current_tags if formatter.respond_to?(:current_tags)
      all["tags"] = tags if tags&.any?
      case message
      when Exception then all["error"] = message
                          message = message.message
      when Hash then fields.unshift(message)
                     message = nil
      end
      fields.each { |f| all.merge!(LensLogs.fields(f)) }

      level = NAMES.fetch(severity, "info")
      if @transport
        @transport.enqueue(@encoder.json(level, message, all, at))
      else
        $stderr.write(@encoder.line(level, message, all) << "\n")
      end
      true
    rescue StandardError, ScriptError, SystemStackError
      true # logging must not break the app
    end
  end
end
