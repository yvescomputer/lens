# frozen_string_literal: true

module LensLogs
  # Rack middleware that logs one event per request, and adds trace_id and span_id to every event logged during it.
  # It continues the trace of an incoming traceparent header or starts one.
  # Query strings are not logged, because they often hold secrets.
  #
  #   use LensLogs::Middleware, log                                   # config.ru
  #   config.middleware.insert_before 0, LensLogs::Middleware, log    # Rails
  class Middleware
    def initialize(app, log)
      @app = app
      @log = log
    end

    def call(env)
      started = Process.clock_gettime(Process::CLOCK_MONOTONIC)
      parent = LensLogs.parse_traceparent(env["HTTP_TRACEPARENT"])
      trace = Trace.new(
        trace_id: parent&.trace_id || SecureRandom.hex(16), span_id: SecureRandom.hex(8), sampled: parent.nil? || parent.sampled
      )
      # Read now, routers change these while the request runs.
      http = { method: env["REQUEST_METHOD"], path: "#{env["SCRIPT_NAME"]}#{env["PATH_INFO"]}" }

      LensLogs.with_trace(trace) do
        response = @app.call(env)
        http[:status] = response[0].to_i
        # Rails turns exceptions into responses and keeps them here.
        record(http, started, parent, http[:status] >= 500 ? env["action_dispatch.exception"] : nil)
        response
      rescue Exception => e # rubocop:disable Lint/RescueException -- it is raised again
        record(http.merge(status: 500), started, parent, e)
        raise
      end
    end

    private

    def record(http, started, parent, error)
      fields = { http:, duration_ms: ((Process.clock_gettime(Process::CLOCK_MONOTONIC) - started) * 1000).round(3) }
      fields[:parent_span_id] = parent.span_id if parent
      fields[:error] = error if error
      @log.public_send(http[:status] >= 500 ? :error : :info, "#{http[:method]} #{http[:path]} #{http[:status]}", fields)
    end
  end
end
