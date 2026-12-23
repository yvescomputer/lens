# frozen_string_literal: true

module LensLogs
  # Rack middleware that logs one event of kind "span" per request, and adds request_id, trace_id and span_id to every
  # event logged during it. It continues the trace of an incoming traceparent header or starts one.
  # Query strings are not logged, because they often hold secrets.
  #
  #   use LensLogs::Middleware, log                                   # config.ru
  #   config.middleware.insert_before 0, LensLogs::Middleware, log    # Rails
  class Middleware
    REQUEST_ID = /\A[\w:.-]{1,128}\z/
    private_constant :REQUEST_ID

    def initialize(app, log)
      @app = app
      @log = log
    end

    def call(env)
      at = Time.now
      started = Process.clock_gettime(Process::CLOCK_MONOTONIC)
      parent = LensLogs.parse_traceparent(env["HTTP_TRACEPARENT"])
      trace = Trace.new(
        trace_id: parent&.trace_id || SecureRandom.hex(16), span_id: SecureRandom.hex(8), sampled: parent.nil? || parent.sampled
      )
      given = env["HTTP_X_REQUEST_ID"].to_s
      # Read now, routers change these while the request runs.
      span = { kind: "span", method: env["REQUEST_METHOD"], path: "#{env["SCRIPT_NAME"]}#{env["PATH_INFO"]}" }
      span[:parent_span_id] = parent.span_id if parent
      finish = lambda { |status, error|
        record(at, span, env, http_status: status, duration_ms: ((Process.clock_gettime(Process::CLOCK_MONOTONIC) - started) * 1000).round(3), error:)
      }

      LensLogs.with_trace(trace, request_id: REQUEST_ID.match?(given) ? given : trace.span_id) do
        response = @app.call(env)
        status = response[0].to_i
        # Rails turns exceptions into responses and keeps them here.
        finish.call(status, status >= 500 ? env["action_dispatch.exception"] : nil)
        response
      rescue Exception => e # rubocop:disable Lint/RescueException -- it is raised again
        finish.call(500, e)
        raise
      end
    end

    private

    def record(at, span, env, **outcome)
      failed = outcome[:http_status] >= 500
      route = route(env)
      name = "#{span[:method]} #{route || span[:path]}"
      @log.record(at, failed ? :error : :info, name, { **span, route:, name:, status: failed ? "error" : "ok", **outcome }.compact)
    end

    # Rails 8.1, Rails 7.1 and Sinatra say which route answered: "/users/:id(.:format)", "GET /users/:id".
    def route(env)
      pattern = env["action_dispatch.route"]&.path&.spec || env["action_dispatch.route_uri_pattern"] || env["sinatra.route"]
      pattern&.to_s&.sub(/\A[A-Z]+ /, "")&.delete_suffix("(.:format)")
    rescue StandardError
      nil
    end
  end
end
