# frozen_string_literal: true

require_relative "lib/lens_logs/version"

Gem::Specification.new do |spec|
  spec.name = "lens-logs"
  spec.version = LensLogs::VERSION
  spec.authors = ["Lens contributors"]
  spec.summary = "Send structured logs to Lens"
  spec.description = "A Logger that sends structured events to Lens in the background, with Rack middleware for request logs and trace ids."
  spec.homepage = "https://github.com/yvescomputer/lens"
  spec.license = "MIT"
  spec.required_ruby_version = ">= 3.2"
  spec.metadata = { "source_code_uri" => "https://github.com/yvescomputer/lens/tree/main/sdks/ruby", "rubygems_mfa_required" => "true" }
  spec.files = Dir.chdir(__dir__) { Dir["lib/**/*.rb"] + %w[LICENSE README.md] }
  # Part of Ruby's standard library, but a gem of its own since Ruby 4.0.
  spec.add_dependency "logger", "~> 1.5"
end
