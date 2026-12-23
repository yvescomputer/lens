# frozen_string_literal: true

require "date"
require "json"
require "securerandom"
require "uri"

module LensLogs
  # Turns events into JSON.
  class Encoder
    MAX_EVENT_BYTES = 1_000_000
    RESERVED = %w[_id _time level message].freeze
    CORE = %w[service env trace_id span_id].freeze
    private_constant :MAX_EVENT_BYTES, :RESERVED, :CORE

    def initialize(redactor)
      @redactor = redactor
    end

    # One event as a line of JSON. fields has string keys.
    def json(level, message, fields)
      at = Time.now
      head = { "_id" => format("%012x", (at.to_r * 1000).to_i) + SecureRandom.hex(10), "_time" => Values.time(at),
               "level" => level, "message" => Values.text(message) }
      json = JSON.generate(head.merge(convert(fields)))
      return json if json.bytesize <= MAX_EVENT_BYTES

      core = convert(fields.slice(*CORE).select { |_, value| value.is_a?(String) })
      JSON.generate(head.merge(core, "lens_truncated" => true, "lens_bytes" => json.bytesize))
    end

    # One event for people.
    def line(level, message, fields)
      line = format("%s %-5s %s", Time.now.strftime("%H:%M:%S.%L"), level.upcase, Values.text(message))
      fields.empty? ? line : "#{line} #{JSON.generate(convert(fields))}"
    end

    private

    def convert(fields)
      fields = fields.transform_keys { |key| RESERVED.include?(key) ? "field_#{key}" : key }
      Values.new(@redactor).members(fields, 1)
    end
  end

  # Converts the values of one event to what JSON has: strings in UTF-8, finite numbers, booleans, nil, arrays and hashes.
  class Values
    MAX_STRING = 65_536
    CUT_STRING = 65_000
    MAX_DEPTH = 10
    MAX_CAUSES = 5
    MAX_VALUES = 50_000 # so that a huge object graph cannot block the app
    INTEGERS = (-(2**63)..((2**64) - 1))
    UNSERIALIZABLE = "[unserializable]"
    TOO_DEEP = "[too deep]"
    TOO_BIG = "[too big]"
    private_constant :MAX_STRING, :CUT_STRING, :MAX_DEPTH, :MAX_CAUSES, :MAX_VALUES, :INTEGERS, :UNSERIALIZABLE,
                     :TOO_DEEP, :TOO_BIG

    class << self
      def time(time)
        time.getutc.strftime("%Y-%m-%dT%H:%M:%S.%6NZ")
      end

      # The string form of any object, in valid UTF-8 and cut to the size limit.
      def text(object)
        string = utf8(object.is_a?(String) ? object : object.to_s)
        return string if string.bytesize <= MAX_STRING

        "#{string.byteslice(0, CUT_STRING).scrub("")}... [cut, #{string.bytesize} bytes]"
      rescue StandardError, ScriptError, SystemStackError
        UNSERIALIZABLE
      end

      private

      def utf8(string)
        case string.encoding
        when Encoding::UTF_8
          string.valid_encoding? ? string : string.scrub
        when Encoding::BINARY
          # Ruby marks text from sockets and Rack as binary too, so the content decides.
          text = String.new(string, encoding: Encoding::UTF_8)
          text.valid_encoding? ? text : "[#{string.bytesize} bytes]"
        when Encoding::US_ASCII
          String.new(string, encoding: Encoding::UTF_8).scrub
        else
          string.encode(Encoding::UTF_8, invalid: :replace, undef: :replace)
        end
      end
    end

    def initialize(redactor)
      @redactor = redactor
      @open = {}.compare_by_identity
      @values = 0 # converted inside of containers
    end

    # depth is the depth of the object that holds the members.
    def members(hash, depth)
      hash.each_with_object({}) do |(key, value), out|
        key = Values.text(key)
        break out.merge!(key => TOO_BIG) if depth > 1 && (@values += 1) > MAX_VALUES

        verdict = @redactor ? @redactor.check(key) : :keep
        converted = verdict == :redact ? Redactor::REDACTED : convert(value, depth)
        converted = Redactor::REDACTED if verdict == :counter && !@redactor.counter?(converted)
        out[key] = converted
      end
    end

    private

    # An exception in a method of the value costs only that value.
    def convert(value, depth)
      case value
      when nil, true, false then value
      when String, Symbol then Values.text(value)
      when Integer then INTEGERS.cover?(value) ? value : value.to_s
      when Float then value.finite? ? value : value.to_s
      when Numeric then decimal?(value) ? value.to_s("F") : value.to_s
      when Time then Values.time(value)
      when DateTime then Values.time(value.to_time)
      when Hash then container(value, depth) { members(value, depth + 1) }
      when Array, Set then container(value, depth) { list(value, depth + 1) }
      when Struct, Data then container(value, depth) { members(value.to_h, depth + 1) }
      when Exception then container(value, depth) { error(value, depth + 1) }
      when URI::Generic then Values.text(without_password(value))
      else other(value, depth)
      end
    rescue StandardError, ScriptError, SystemStackError
      UNSERIALIZABLE
    end

    def list(items, depth)
      items.each_with_object([]) do |item, out|
        break out << TOO_BIG if (@values += 1) > MAX_VALUES

        out << convert(item, depth)
      end
    end

    def other(value, depth)
      # Rails' params: their to_s would show every value, their to_hash raises.
      hash = %i[to_unsafe_h to_hash].find { |name| value.respond_to?(name) }
      hash ? container(value, depth) { members(value.public_send(hash), depth + 1) } : Values.text(value)
    end

    def container(value, depth)
      return TOO_DEEP if depth >= MAX_DEPTH
      return "[circular]" if @open.key?(value)

      begin
        @open[value] = true
        yield
      ensure
        @open.delete(value)
      end
    end

    def error(error, depth, causes = 0)
      out = { "type" => Values.text(error.class), "message" => Values.text(error.message) }
      out["stack"] = Values.text(error.backtrace.join("\n")) if error.backtrace&.any?
      out["cause"] = depth >= MAX_DEPTH ? TOO_DEEP : error(error.cause, depth + 1, causes + 1) if error.cause && causes < MAX_CAUSES
      out
    end

    # BigDecimal is a gem of its own since Ruby 3.4, so it may not be there.
    def decimal?(value)
      defined?(BigDecimal) && value.is_a?(BigDecimal)
    end

    def without_password(uri)
      return uri unless uri.password

      uri.dup.tap { |copy| copy.password = "xxxxx" }
    end
  end
end
