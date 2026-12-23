# frozen_string_literal: true

require "net/http"
require "time"
require "timeout"
require "uri"
require "zlib"

module LensLogs
  # Owns the queue. One thread, started with the first event, sends batches one at a time and in order.
  class Transport
    MAX_BATCH_BYTES = 1 << 20
    MAX_QUEUE_BYTES = 64 << 20 # so that huge events cannot exhaust the host's memory
    MAX_TRIES = 5
    REQUEST_TIMEOUT = 10
    MAX_BACKOFF = 30
    MAX_RETRY_AFTER = 60
    FORK = Mutex.new
    Item = Struct.new(:seq, :at, :json)
    private_constant(*constants)

    # The block makes the event that reports a number of dropped events.
    def initialize(url:, token:, dataset:, flush_interval:, max_batch_events:, max_queue:, retry_base:, close_timeout:, &dropped_event)
      @endpoint = URI.parse(url)
      raise URI::InvalidURIError if !@endpoint.is_a?(URI::HTTP) || @endpoint.host.to_s.empty?

      @endpoint.path = "#{@endpoint.path.chomp("/")}/v1/ingest/#{URI.encode_uri_component(dataset)}"
      @token = token
      @flush_interval = flush_interval
      @max_batch_events = max_batch_events
      @max_queue = max_queue
      @retry_base = retry_base
      @close_timeout = close_timeout
      @dropped_event = dropped_event
      @warned = {}
      @closed = @stopped = false
      reset
      at_exit { close }
    end

    def enqueue(json)
      synchronize do
        next if @closed

        @queue << Item.new(@seq += 1, now, json)
        @bytes += json.bytesize
        while @queue.size > @max_queue || (@bytes > MAX_QUEUE_BYTES && @queue.size > 1)
          shift
          @dropped += 1
          @done.broadcast
        end
        start
        # Only the first event (starts the clock) and a full batch change what the sender does.
        @work.signal if @queue.size == 1 || full?
      end
    rescue ThreadError
      Thread.new { enqueue(json) } # locks are not allowed in a signal handler, threads are
    end

    # Returns false when timeout passed first.
    def flush(timeout = nil)
      deadline = now + timeout if timeout
      synchronize do
        target = @flush_to = @seq
        until settled?(target)
          left = deadline ? deadline - now : 1
          return false if left <= 0 || @stopped || !start

          @work.signal
          @done.wait(@mutex, left.clamp(0, 1)) # wakes up each second in case the app killed the sender
        end
      end
      true
    rescue ThreadError
      false # in a signal handler
    end

    def close
      return if synchronize { @closed.tap { @closed = true } }

      LensLogs.warning("closed before every event was delivered") unless flush(@close_timeout)
      synchronize do
        @stopped = true
        @sender&.kill
        @done.broadcast
      end
    rescue ThreadError
      nil # in a signal handler, the queue is sent when the program ends
    end

    private

    def reset
      @mutex = Mutex.new
      @work = ConditionVariable.new # wakes the sender
      @done = ConditionVariable.new # wakes flush
      @queue = []
      @bytes = 0
      @seq = 0 # last number given out
      @in_flight = nil # first number of the batch being sent
      @flush_to = 0 # send without waiting up to this number
      @dropped = 0
      @sender = nil
      @http = nil
      @pid = Process.pid # last, because it is read without a lock
    end

    # After a fork the queue is a copy of what the parent sends, and the sender thread is gone.
    def synchronize(&)
      FORK.synchronize { reset if @pid != Process.pid } if @pid != Process.pid
      @mutex.synchronize(&)
    end

    def now
      Process.clock_gettime(Process::CLOCK_MONOTONIC)
    end

    def shift
      item = @queue.shift
      @bytes -= item.json.bytesize
      item
    end

    def full?
      @queue.size >= @max_batch_events || @bytes >= MAX_BATCH_BYTES
    end

    def settled?(seq)
      oldest = @in_flight || @queue.first&.seq
      oldest.nil? || oldest > seq
    end

    def start
      return true if @sender&.alive?

      @in_flight = nil
      @sender = Thread.new { run }
      @sender.name = "lens-logs"
      @sender.report_on_exception = false
      true
    rescue ThreadError
      false # no thread left on this system, the next event tries again
    end

    def run
      Thread.current[:lens_logs_sender] = true
      @http = nil
      loop do
        batch, dropped = next_batch
        outcome = deliver(body(batch, dropped))
        synchronize do
          @in_flight = nil
          @dropped += dropped unless outcome == :delivered
          @dropped += batch.size if outcome == :lost
          @done.broadcast
        end
      end
    end

    # Waits until a batch is due.
    def next_batch
      synchronize do
        until (first = @queue.first) && due?(first)
          @work.wait(@mutex, first && [@flush_interval - (now - first.at), 0.001].max)
        end
        @in_flight = first.seq
        batch = []
        size = 0
        while (item = @queue.first) && batch.size < @max_batch_events
          size += item.json.bytesize + 1
          break if size > MAX_BATCH_BYTES && batch.any?

          batch << shift.json
        end
        dropped = @dropped
        @dropped = 0
        [batch, dropped]
      end
    end

    def due?(item)
      full? || now - item.at >= @flush_interval || item.seq <= @flush_to
    end

    def body(batch, dropped)
      lines = dropped.positive? ? [@dropped_event.call(dropped), *batch] : batch
      Zlib.gzip(lines.join("\n") << "\n")
    end

    # Returns :delivered, :refused (the server said no, a retry cannot help) or :lost.
    def deliver(body)
      MAX_TRIES.times do |try|
        status, retry_after = post(body)
        case status
        when 200..299 then return :delivered
        when nil, 408, 429, 500.. then nil
        else
          warn_once(:refused, "the server refused a batch with status #{status}, its events are dropped. Check the token, dataset and URL.")
          return :refused
        end
        sleep(retry_after || ([MAX_BACKOFF, @retry_base * (2**try)].min * rand(0.5..1.0))) if try < MAX_TRIES - 1
      end
      warn_once(:lost, "a batch could not be delivered after #{MAX_TRIES} tries, its events are dropped")
      :lost
    end

    def post(body)
      Timeout.timeout(REQUEST_TIMEOUT) do
        response = (@http ||= connect).request(request(body))
        [response.code.to_i, retry_after(response["Retry-After"])]
      end
    rescue StandardError
      disconnect
      nil
    end

    def request(body)
      request = Net::HTTP::Post.new(@endpoint)
      request["Authorization"] = "Bearer #{@token}"
      request["Content-Type"] = "application/x-ndjson"
      request["Content-Encoding"] = "gzip"
      request["User-Agent"] = "lens-ruby/#{VERSION}"
      request.body = body
      request
    end

    def connect
      http = Net::HTTP.new(@endpoint.hostname, @endpoint.port)
      http.use_ssl = @endpoint.scheme == "https"
      http.open_timeout = http.read_timeout = http.write_timeout = REQUEST_TIMEOUT
      http.keep_alive_timeout = 30
      http.max_retries = 0
      http.start
    end

    def disconnect
      http = @http
      @http = nil
      http&.finish
    rescue StandardError
      nil # already closed
    end

    def retry_after(value)
      return unless value

      (Integer(value, 10, exception: false) || (Time.httpdate(value) - Time.now)).clamp(0, MAX_RETRY_AFTER)
    rescue ArgumentError
      nil
    end

    def warn_once(kind, message)
      LensLogs.warning(message) unless @warned[kind]
      @warned[kind] = true
    end
  end
end
