# frozen_string_literal: true

require_relative "lens_logs/version"
require_relative "lens_logs/redactor"
require_relative "lens_logs/encoder"
require_relative "lens_logs/transport"
require_relative "lens_logs/logger"
require_relative "lens_logs/trace"
require_relative "lens_logs/middleware"

# Sends structured logs to Lens.
#
#   log = LensLogs::Logger.new(service: "web") # token from LENS_TOKEN
#   log.info("user signed in", user_id: 42)
#
# Logging never blocks on the network and never raises. Without a token, events are printed to stderr.
module LensLogs
  class << self
    # Adds fields to every event logged inside the block, by any logger, also from threads and fibers started in it.
    def with_context(fields = nil, **more)
      before = Fiber[:lens_logs_context]
      Fiber[:lens_logs_context] = context.merge(LensLogs.fields(fields), LensLogs.fields(more)).freeze
      yield
    ensure
      Fiber[:lens_logs_context] = before
    end

    # The fields set by with_context.
    def context
      Fiber[:lens_logs_context] || {}
    end

    # @api private
    # What callers pass as fields, as a hash with string keys.
    def fields(value)
      case value
      when nil then {}
      when Hash then value.transform_keys(&:to_s)
      when Exception then { "error" => value }
      else { "value" => value }
      end
    end

    # @api private
    def warning(message)
      $stderr.write("lens: #{message}\n")
    rescue StandardError
      nil # stderr is closed
    end
  end
end
