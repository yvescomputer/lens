# frozen_string_literal: true

require "securerandom"

module LensLogs
  # A W3C trace context.
  Trace = Data.define(:trace_id, :span_id, :sampled) do
    # The value of the traceparent header.
    def to_s
      "00-#{trace_id}-#{span_id}-#{sampled ? "01" : "00"}"
    end
  end

  TRACEPARENT = /\A(?!ff)([0-9a-f]{2})-(?!0{32})([0-9a-f]{32})-(?!0{16})([0-9a-f]{16})-([0-9a-f]{2})(-.*)?\z/
  private_constant :TRACEPARENT

  class << self
    # Reads a traceparent header. Returns nil when it is missing or not valid.
    def parse_traceparent(header)
      match = TRACEPARENT.match(header.to_s.b)
      return if match.nil? || (match[1] == "00" && match[5])

      Trace.new(trace_id: match[2].encode("UTF-8"), span_id: match[3].encode("UTF-8"), sampled: match[4].hex.odd?)
    end

    # The traceparent header for calls to other services, or nil outside of a request.
    def traceparent
      Fiber[:lens_logs_trace]&.to_s
    end

    # @api private
    def with_trace(trace, **more, &)
      before = Fiber[:lens_logs_trace]
      Fiber[:lens_logs_trace] = trace
      with_context(trace_id: trace.trace_id, span_id: trace.span_id, **more, &)
    ensure
      Fiber[:lens_logs_trace] = before
    end
  end
end
