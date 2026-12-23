# frozen_string_literal: true

require "json"
require "minitest/autorun"
require "socket"
require "stringio"
require "time"
require "zlib"
require "lens_logs"

%w[LENS_TOKEN LENS_DATASET LENS_URL LENS_SERVICE LENS_ENV].each { |name| ENV.delete(name) }

# A fake ingest server, small enough to need no HTTP library.
class FakeServer
  Request = Struct.new(:at, :line, :headers, :bytes, :events, :delivered)

  attr_reader :url, :invalid

  # Answers in order, the last one repeats. No answers means always 200.
  def initialize(answers = nil)
    @answers = answers || [{ "status" => 200 }]
    @requests = []
    @invalid = []
    @mutex = Mutex.new
    @server = TCPServer.new("127.0.0.1", 0)
    @url = "http://127.0.0.1:#{@server.addr[1]}"
    @threads = [Thread.new { accept }]
  end

  def requests
    @mutex.synchronize { @requests.dup }
  end

  # The events that got a 200, without lens.dropped.
  def events
    requests.select(&:delivered).flat_map(&:events).reject { |e| FakeServer.dropped?(e) }
  end

  def dropped
    requests.select(&:delivered).flat_map(&:events).select { |e| FakeServer.dropped?(e) }
  end

  def self.dropped?(event)
    event["message"] == "lens.dropped"
  end

  def close
    @threads.each(&:kill)
    @server.close
  end

  private

  def accept
    loop do
      socket = @server.accept
      @threads << Thread.new do
        nil while serve(socket)
      rescue SystemCallError, IOError
        nil
      ensure
        socket.close
      end
    end
  end

  def serve(socket)
    line = socket.gets("\r\n", chomp: true) or return
    headers = {}
    while (header = socket.gets("\r\n", chomp: true)) && !header.empty?
      key, value = header.split(": ", 2)
      headers[key.downcase] = value
    end
    answer, count = store(line, headers, socket.read(headers["content-length"].to_i))
    return if answer["reset"]

    sleep if answer["hang"]
    body = JSON.generate({ ingested: count, failed: 0, failures: [] })
    extra = (answer["headers"] || {}).map { |k, v| "#{k}: #{v}\r\n" }.join
    socket.write("HTTP/1.1 #{answer["status"]} X\r\n#{extra}Content-Length: #{body.bytesize}\r\n\r\n#{body}")
  end

  def store(line, headers, raw)
    lines = Zlib.gunzip(raw).force_encoding("UTF-8").lines
    events = lines.map { |l| JSON.parse(l) }
    bytes = lines.zip(events).sum { |l, e| FakeServer.dropped?(e) ? 0 : l.bytesize }
    @mutex.synchronize do
      answer = @answers[@requests.size] || @answers.last
      @requests << Request.new(now, line, headers, bytes, events, answer["status"] == 200)
      [answer, events.size]
    end
  rescue Zlib::Error, JSON::ParserError => e
    @invalid << e.message
    raise IOError
  end

  def now
    Process.clock_gettime(Process::CLOCK_MONOTONIC)
  end
end

class LensTest < Minitest::Test
  def setup
    @stderr = $stderr
    $stderr = StringIO.new
    @servers = []
  end

  def teardown
    $stderr = @stderr
    @servers.each(&:close)
  end

  def server(answers = nil)
    FakeServer.new(answers).tap { |s| @servers << s }
  end

  # Logs in the block and returns the delivered events without _id and _time.
  def record(**)
    fake = server
    log = LensLogs::Logger.new(url: fake.url, token: "lens_test_token", **)
    yield log
    log.close
    fake.events.map { |event| strip(event) }
  end

  # Checks and removes _id and _time.
  def strip(event)
    assert_match(/\A[0-9A-Za-z_-]{16,64}\z/, event["_id"])
    assert_match(/\A\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,9}Z\z/, event["_time"])
    assert_in_delta Time.now, Time.iso8601(event["_time"]), 60
    event.except("_id", "_time")
  end
end
