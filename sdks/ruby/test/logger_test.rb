# frozen_string_literal: true

require "bigdecimal"
require_relative "helper"

class LoggerTest < LensTest
  Point = Struct.new(:x, :token)
  Money = Data.define(:amount)

  # Behaves like ActionController::Parameters.
  class Params
    def to_unsafe_h = { "password" => "x", "q" => 1 }
    def to_hash = raise("unpermitted")
  end

  def test_it_works_like_the_standard_logger
    events = record(progname: "app", level: :info) do |log|
      assert_kind_of ::Logger, log
      refute_predicate log, :debug?
      log.debug { flunk "the block must not run" }
      log.info { "from a block" }
      log.info("worker") { "with a program" }
      log.add(::Logger::WARN, "added")
      log.add(::Logger::ERROR, nil, "only progname")
      log.log(::Logger::FATAL) { "block" }
      log.unknown("what")
      log << "raw\n"
      log.level = "debug"
      log.debug(:symbol)
      log.info(nil)
      log.level = :trace
      assert_predicate log, :trace?
      log.silence { log.with(a: 1).info("silent") }
    end
    want = [
      ["info", "from a block", "app"], ["info", "with a program", "worker"], ["warn", "added", "app"], ["error", "only progname", "app"],
      ["fatal", "block", "app"], ["info", "what", "app"], ["info", "raw", "app"], ["debug", "symbol", "app"], ["info", "", "app"]
    ]
    assert_equal(want, events.map { |e| e.values_at("level", "message", "progname") })
  end

  def test_forms_of_fields
    error = RuntimeError.new("boom")
    events = record do |log|
      log.info("both", { "a" => 1, "b" => 1 }, b: 2, "http.status" => 200)
      log.info({ "event" => "hash" })
      log.info(event: "keywords")
      log.error(error)
      log.error("failed", error, order: 7)
      log.info("odd", [1])
      log.with("a" => 1).info("symbol wins over string", a: 2)
    end
    demo = { "type" => "RuntimeError", "message" => "boom" }
    want = [
      { "message" => "both", "a" => 1, "b" => 2, "http.status" => 200 }, { "message" => "", "event" => "hash" },
      { "message" => "", "event" => "keywords" }, { "message" => "boom", "error" => demo },
      { "message" => "failed", "error" => demo, "order" => 7 }, { "message" => "odd", "value" => [1] },
      { "message" => "symbol wins over string", "a" => 2 }
    ]
    assert_equal(want, events.map { |e| e.except("level") })
  end

  def test_ruby_values
    anonymous = Class.new(BasicObject).new
    got = record do |log|
      log.info(
        "caf\xE9".dup.force_encoding("ISO-8859-1"),
        struct: Point.new(1, "x"), data: Money.new(5), set: Set[1, 2], symbol: :yes, big: 2**70,
        u64: (2**64) - 1, decimal: BigDecimal("12.50"), rational: 1/3r,
        date: Date.new(2026, 1, 2), datetime: DateTime.new(2026, 1, 2, 3, 4, 5, "+01:00"), broken: "a\xFF",
        binary_text: "Grüezi".b, uri: URI("https://ann:hunter2@example.com/x"), basic: anonymous, range: (1..3),
        params: Params.new, 7 => "integer key"
      )
    end[0]
    want = {
      "level" => "info", "message" => "café",
      "struct" => { "x" => 1, "token" => "[redacted]" }, "data" => { "amount" => 5 }, "set" => [1, 2], "symbol" => "yes",
      "big" => (2**70).to_s, "u64" => (2**64) - 1, "decimal" => "12.5", "rational" => "1/3", "date" => "2026-01-02",
      "datetime" => "2026-01-02T02:04:05.000000Z", "broken" => "a\uFFFD", "binary_text" => "Grüezi",
      "uri" => "https://ann:xxxxx@example.com/x", "basic" => "[unserializable]", "range" => "1..3",
      "params" => { "password" => "[redacted]", "q" => 1 }, "7" => "integer key"
    }
    assert_equal want, got
  end

  def test_huge_object_graphs
    graph = 8.times.reduce(1) { |inner, _| [inner] * 100 } # 10^16 values
    started = Process.clock_gettime(Process::CLOCK_MONOTONIC)
    event = record { |log| log.info("x", graph:, hash: { a: 1, b: 2 }, trace_id: "t") }[0]
    assert_operator Process.clock_gettime(Process::CLOCK_MONOTONIC) - started, :<, 2
    assert_includes JSON.generate(event["graph"]), "[too big]"
    assert_equal [{ "a" => "[too big]" }, "t"], event.values_at("hash", "trace_id")
  end

  def test_the_cause_chain_ends
    error = 8.times.reduce(nil) do |cause, i|
      raise i.to_s, cause: cause
    rescue RuntimeError => e
      e
    end
    event = record { |log| log.error(error) }[0]
    count = 0
    e = event
    count += 1 while (e = e[count.zero? ? "error" : "cause"])
    assert_equal 6, count
  end

  def test_context_reaches_threads_and_fibers
    events = record do |log|
      LensLogs.with_context(request_id: "r1") do
        Thread.new { log.info("thread") }.join
        Fiber.new { log.info("fiber") }.resume
        assert_raises(RuntimeError) { LensLogs.with_context(x: 1) { raise "out" } }
        log.info("after")
        Thread.new { LensLogs.with_context(request_id: "other") { nil } }.join
      end
    end
    assert_equal(["r1"] * 3, events.map { |e| e["request_id"] })
    refute events[2].key?("x")
  end

  def test_console_without_a_token
    threads = Thread.list
    log = LensLogs::Logger.new(service: "web")
    log.warn("careful", password: "x", n: 1)
    log.info("plain")
    assert log.flush
    log.close
    assert_match(/\A\d\d:\d\d:\d\d\.\d{3} WARN  careful \{"service":"web","password":"\[redacted\]","n":1\}\n/, $stderr.string)
    assert_equal threads, Thread.list
  end

  def test_a_wrong_configuration_does_not_raise
    ["not a url", "ftp://example.com", "https://"].each { |url| LensLogs::Logger.new(token: "secret-value", url:, level: "loud").info("x") }
    assert_equal 3, $stderr.string.scan("lens: the URL is not valid").size
    assert_equal 3, $stderr.string.scan('lens: unknown level "loud"').size
    refute_includes $stderr.string, "secret-value"
    $stderr.close
    LensLogs::Logger.new.info("stderr is closed")
  end

  def test_a_block_that_raises_reaches_the_app
    assert_raises(KeyError) { LensLogs::Logger.new.info { {}.fetch(:missing) } }
  end

  def test_redirects_are_not_followed
    target = server
    fake = server([{ "status" => 307, "headers" => { "Location" => target.url } }])
    log = LensLogs::Logger.new(url: fake.url, token: "x")
    log.info("x")
    log.close
    assert_equal [1, 0], [fake.requests.size, target.requests.size]
    assert_includes $stderr.string, "status 307"
  end

  def test_many_threads
    events = record do |log|
      Array.new(8) do |t|
        Thread.new do
          child = log.with(t:)
          500.times do |i|
            child.info("x", i:)
            log.flush if (i % 100).zero?
          end
        end
      end.each(&:join)
    end
    assert_equal 4000, events.map { |e| e.values_at("t", "i") }.uniq.size
  end

  def test_flush_honours_its_timeout
    log = LensLogs::Logger.new(url: server([{ "hang" => true }]).url, token: "x", close_timeout: 0.05)
    log.info("x")
    refute log.flush(0.05)
    log.close
    assert_includes $stderr.string, "closed before every event was delivered"
  end

  def test_the_sender_comes_back_when_the_app_kills_it
    fake = server
    log = LensLogs::Logger.new(url: fake.url, token: "x")
    log.info("one")
    log.flush
    Thread.list.select { |t| t.name == "lens-logs" }.each { |t| t.kill.join }
    log.info("two")
    assert log.flush
    assert_equal(%w[one two], fake.events.map { |e| e["message"] })
    log.close
  end

  def test_signal_handlers_can_log
    fake = server
    log = LensLogs::Logger.new(url: fake.url, token: "x")
    before = trap("USR2") { log.info("signal") }
    Process.kill("USR2", Process.pid)
    200.times { fake.events.empty? ? sleep(0.01) : break }
    assert_equal(["signal"], fake.events.map { |e| e["message"] })
    log.close
  ensure
    trap("USR2", before)
  end

  def test_the_http_client_cannot_cause_a_loop
    fake = server
    log = LensLogs::Logger.new(url: fake.url, token: "x")
    tracer = Module.new { define_method(:request) { |*args, &block| log.info("instrumented") && super(*args, &block) } }
    http = Net::HTTP.method(:new)
    Net::HTTP.singleton_class.define_method(:new) { |*args| http.call(*args).extend(tracer) }
    log.info("x")
    log.close
    assert_equal(["x"], fake.events.map { |e| e["message"] })
  ensure
    Net::HTTP.singleton_class.remove_method(:new)
  end

  def test_forks_send_their_own_events_only
    fake = server
    log = LensLogs::Logger.new(url: fake.url, token: "x", flush_interval: 0.3)
    log.info("before")
    log.flush # so that the parent has a connection and a thread
    log.info("queued in the parent")
    pids = Array.new(3) do |i|
      fork do
        # Minitest must not run again in the child.
        Minitest.singleton_class.define_method(:run) { |*| exit!(1) }
        log.info("child #{i}")
        log.flush
        log.close
        exit!(0)
      end
    end
    pids.each { |pid| assert_predicate Process.wait2(pid)[1], :success? }
    log.info("after")
    log.close
    assert_equal ["after", "before", "child 0", "child 1", "child 2", "queued in the parent"], fake.events.map { |e| e["message"] }.sort
    assert_equal 6, fake.events.map { |e| e["_id"] }.uniq.size
  end

  def test_the_end_of_a_program_sends_what_is_queued
    fake = server
    env = { "LENS_TOKEN" => "lens_env", "LENS_DATASET" => "from env",
            "LENS_URL" => "#{fake.url}/", "LENS_SERVICE" => "svc", "LENS_ENV" => "prod" }
    script = <<~RUBY
      log = LensLogs::Logger.new
      log.info("parent")
      Process.wait(fork { log.info("child") })
      raise "crash"
    RUBY
    lib = File.expand_path("../lib", __dir__)
    refute system(env, RbConfig.ruby, "-I#{lib}", "-rlens-logs", "-e", script, err: File::NULL)
    assert_equal(%w[child parent], fake.events.map { |e| e["message"] }.sort)
    assert_equal %w[svc prod], fake.events[0].values_at("service", "env")
    request = fake.requests[0]
    assert_equal ["POST /v1/ingest/from%20env HTTP/1.1", "Bearer lens_env"], [request.line, request.headers["authorization"]]
  end
end
