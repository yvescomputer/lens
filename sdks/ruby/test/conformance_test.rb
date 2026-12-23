# frozen_string_literal: true

require_relative "helper"

# Runs sdks/conformance/cases.json. Ruby can express every case, so none is skipped.
class ConformanceTest < LensTest
  CASES = JSON.parse(File.read(File.expand_path("../../conformance/cases.json", __dir__)))
  FEATURES = %w[context error_argument error_cause circular shared nonfinite date bytes throws].freeze

  class DemoError < StandardError; end

  class Throws
    def to_s
      raise "no"
    end
  end

  CASES["events"].each do |test|
    define_method("test_events: #{test["name"]}") do
      assert_empty Array(test["requires"]) - FEATURES
      fake = server
      root = logger(fake, test["config"])
      test["calls"].each do |call|
        in_context(Array(call["context"])) do
          log = Array(call["with"]).reduce(root) { |l, fields| l.with(build(fields)) }
          log.public_send(call["level"], call["message"], build(call["fields"]))
        end
      end
      assert root.flush
      assert_equal test["expect"].size, fake.events.size
      assert_equal fake.events.size, fake.events.map { |e| e["_id"] }.uniq.size
      test["expect"].zip(fake.events) { |want, got| compare("event", build(want), strip(got)) }
      root.close
    end
  end

  def test_redaction_keys
    fake = server
    log = logger(fake)
    keys = CASES["redaction_keys"]
    log.info("keys", (keys["redacted"] + keys["kept"]).to_h { |key| [key, 1] })
    log.close
    got = strip(fake.events[0])
    keys["redacted"].each { |key| assert_equal "[redacted]", got[key], key }
    keys["kept"].each { |key| assert_equal 1, got[key], key }
  end

  def test_traceparent
    CASES["traceparent"].each do |test|
      got = LensLogs.parse_traceparent(test["header"])
      if test["invalid"]
        assert_nil got, test["header"]
      else
        assert_equal test.values_at("trace_id", "span_id", "sampled"), got.to_h.values, test["header"]
      end
    end
  end

  CASES["transport"].each do |test|
    define_method("test_transport: #{test["name"]}") do
      fake = server(test["server"])
      log = logger(fake, test["config"])
      sent = 0
      test["steps"].each do |step|
        started = Process.clock_gettime(Process::CLOCK_MONOTONIC)
        elapsed = -> { (Process.clock_gettime(Process::CLOCK_MONOTONIC) - started) * 1000 }
        step.fetch("log", 0).times do
          log.info("m", { n: sent, pad: step["size"] && ("a" * step["size"]) }.compact)
          sent += 1
        end
        log.flush if step["flush"]
        log.close if step["close"]
        sleep 0.005 while step["wait_delivered"] && fake.events.size < step["wait_delivered"] && elapsed.call < 5000
        assert_operator elapsed.call, :<, step["within_ms"], step if step["within_ms"]
      end
      log.close
      check_transport(test["expect"], fake)
    end
  end

  private

  def check_transport(expect, fake)
    requests = fake.requests
    assert_empty fake.invalid
    refute_includes $stderr.string, "lens_test_token"
    assert_equal(expect.fetch("dropped", 0), fake.dropped.sum { |e| e["dropped"] })
    fake.dropped.each do |event|
      want = { "level" => "warn", "message" => "lens.dropped", "service" => "conformance", "env" => "test", "dropped" => event["dropped"] }
      assert_equal want, strip(event)
    end
    expect.each do |key, value|
      case key
      when "dropped" then next
      when "requests" then assert_equal value, requests.size
      when "min_requests" then assert_operator requests.size, :>=, value
      when "delivered" then assert_equal((value[0]...value[1]).to_a, fake.events.map { |e| e["n"] })
      when "max_batch_events" then assert_operator requests.map { |r| r.events.count { |e| !FakeServer.dropped?(e) } }.max, :<=, value
      when "max_batch_bytes" then assert_operator requests.map(&:bytes).max, :<=, value
      when "same_ids" then assert_equal 1, requests.map { |r| r.events.map { |e| e["_id"] } }.uniq.size
      when "min_gap_ms" then assert_operator (requests[1].at - requests[0].at) * 1000, :>=, value
      when "headers" then requests.each { |r| check_headers(r) }
      when "warnings" then assert_equal(value, $stderr.string.lines.count { |l| l.start_with?("lens:") })
      else flunk "unknown expectation #{key}"
      end
    end
  end

  def check_headers(request)
    assert_equal "POST /v1/ingest/app HTTP/1.1", request.line
    want = { "authorization" => "Bearer lens_test_token", "content-type" => "application/x-ndjson", "content-encoding" => "gzip",
             "user-agent" => "lens-ruby/#{LensLogs::VERSION}" }
    assert_equal want, request.headers.slice(*want.keys)
  end

  def logger(fake, config = nil)
    options = CASES["defaults"].merge(config || {}).to_h do |key, value|
      key.end_with?("_ms") ? [key.delete_suffix("_ms").to_sym, value / 1000.0] : [key.to_sym, value]
    end
    LensLogs::Logger.new(url: fake.url, **options)
  end

  def in_context(scopes, &)
    return yield if scopes.empty?

    LensLogs.with_context(build(scopes[0])) { in_context(scopes.drop(1), &) }
  end

  # Turns case data into Ruby values, for fields and for expectations.
  def build(value)
    return value.map { |item| build(item) } if value.is_a?(Array)
    return value unless value.is_a?(Hash)

    case value["$type"]
    when nil then value.transform_values { |v| build(v) }
    when "error" then error(value)
    when "circular" then { "id" => value["id"] }.tap { |h| h["self"] = h }
    when "shared" then [build(value["value"])] * 2
    when "nan" then Float::NAN
    when "inf" then Float::INFINITY
    when "-inf" then -Float::INFINITY
    when "date" then Time.iso8601(value["value"]).localtime("+01:00")
    when "bytes" then "\xFF".b * value["size"]
    when "throws" then Throws.new
    when "repeat" then (value["value"] * value["count"]) + value.fetch("suffix", "")
    when "list" then Array.new(value["count"]) { build(value["value"]) }
    when "nest" then value["depth"].times.reduce(value.fetch("leaf", 1)) { |inner, _| { "n" => inner } }
    else flunk "unknown $type #{value["$type"]}"
    end
  end

  # Raised, because only then an exception has a stack and a cause.
  def error(value)
    begin
      raise error(value["cause"]) if value["cause"]
    rescue DemoError
      raise DemoError, value["message"]
    end
    raise DemoError, value["message"]
  rescue DemoError => e
    e
  end

  def compare(path, want, got)
    case want
    when Hash
      return assert(match?(want, got), "#{path}: #{got.inspect[0, 200]} does not match #{want}") if want["$match"]

      assert_kind_of Hash, got, path
      assert_equal want.keys.sort, got.keys.sort, path
      want.each { |key, value| compare("#{path}.#{key}", value, got[key]) }
    when Array
      assert_kind_of Array, got, path
      assert_equal want.size, got.size, path
      want.zip(got).each_with_index { |(w, g), i| compare("#{path}[#{i}]", w, g) }
    when nil then assert_nil got, path
    else assert want == got, "#{path}: want #{want.inspect[0, 200]}, got #{got.inspect[0, 200]}"
    end
  end

  def match?(matcher, got)
    case matcher["$match"]
    when "type_name" then got == matcher["value"] || got.match?(%r{[.:\\/$]#{matcher["value"]}\z})
    when "stack" then got.is_a?(String) && !got.empty?
    when "time" then got.end_with?("Z") && Time.iso8601(got).round(3) == Time.iso8601(matcher["value"])
    when "number" then got.between?(matcher["min"], matcher["max"])
    end
  end
end
