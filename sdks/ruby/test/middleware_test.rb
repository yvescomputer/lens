# frozen_string_literal: true

require_relative "helper"

class MiddlewareTest < LensTest
  TRACE_ID = "4bf92f3577b34da6a3ce929d0e0e4736"

  def test_requests
    outgoing = nil
    events = record do |log|
      app = LensLogs::Middleware.new(lambda { |env|
        outgoing = LensLogs.traceparent
        log.info("inside")
        env["PATH_INFO"] = "/changed"
        [201, {}, ["hello"]]
      }, log)
      env = { "REQUEST_METHOD" => "GET", "SCRIPT_NAME" => "/api", "PATH_INFO" => "/ok", "QUERY_STRING" => "token=x",
              "HTTP_TRACEPARENT" => "00-#{TRACE_ID}-00f067aa0ba902b7-01" }
      assert_equal [201, {}, ["hello"]], app.call(env)
      assert_nil LensLogs.traceparent
      app.call({ "REQUEST_METHOD" => "GET", "PATH_INFO" => "/fresh" })
    end
    inside, request, _, fresh = events
    assert_equal [TRACE_ID, request["span_id"]], inside.values_at("trace_id", "span_id")
    assert_kind_of Float, request["duration_ms"]
    want = { "level" => "info", "message" => "GET /api/ok 201", "http" => { "method" => "GET", "path" => "/api/ok", "status" => 201 },
             "trace_id" => TRACE_ID, "parent_span_id" => "00f067aa0ba902b7" }
    assert_equal want, request.except("span_id", "duration_ms")
    assert_match(/\A[0-9a-f]{32}\z/, fresh["trace_id"])
    refute fresh.key?("parent_span_id")
    assert_equal "00-#{fresh["trace_id"]}-#{fresh["span_id"]}-01", outgoing
  end

  def test_errors
    events = record do |log|
      app = LensLogs::Middleware.new(->(_) { raise ArgumentError, "boom" }, log)
      assert_raises(ArgumentError) { app.call({ "REQUEST_METHOD" => "POST", "PATH_INFO" => "/x" }) }
    end
    assert_equal ["error", "POST /x 500"], events[0].values_at("level", "message")
    assert_equal %w[ArgumentError boom], events[0]["error"].values_at("type", "message")
  end
end
