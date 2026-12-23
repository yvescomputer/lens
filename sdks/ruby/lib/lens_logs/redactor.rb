# frozen_string_literal: true

module LensLogs
  # Finds secrets by their key.
  class Redactor
    REDACTED = "[redacted]"
    SECRET = /password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card/
    COUNTER = /tokens|token[-_]?(?:count|usage|limit|budget)/
    DIGITS = /\A[0-9]+(?:\.[0-9]+)?\z/
    private_constant :SECRET, :COUNTER, :DIGITS

    def initialize(extra_keys = [])
      @extra = extra_keys.to_h { |key| [key.to_s.downcase, true] }
    end

    # Returns :keep, :redact or :counter, a key that looks like a secret but counts something, such as max_tokens.
    def check(key)
      key = key.downcase
      if @extra.key?(key) then :redact
      elsif !SECRET.match?(key) then :keep
      elsif SECRET.match?(key.gsub(COUNTER, "")) then :redact
      else
        :counter
      end
    end

    # Whether the converted value of a counter key is safe to send.
    def counter?(value)
      case value
      when Array then false
      when String then DIGITS.match?(value)
      else true
      end
    end
  end
end
