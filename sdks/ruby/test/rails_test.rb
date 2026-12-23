# frozen_string_literal: true

require_relative "helper"

# Runs in a process of its own, because Rails changes core classes.
class RailsTest < LensTest
  APP = <<~'RUBY'
    require "rails"
    require "action_controller/railtie"
    require "rack/mock"
    require "lens-logs"

    LENS = LensLogs::Logger.new(service: "shop")

    class App < Rails::Application
      config.eager_load = false
      config.secret_key_base = "x" * 32
      config.hosts.clear
      config.filter_parameters = [:passw] # as in every generated app
      config.consider_all_requests_local = false
      config.logger = ActiveSupport::TaggedLogging.new(LENS)
      config.log_tags = [:request_id]
      config.middleware.insert_before 0, LensLogs::Middleware, LENS
    end

    class PagesController < ActionController::Base
      def show
        Rails.logger.info("showing", params: params, at: Time.zone.at(0))
        render plain: "ok"
      end

      def broken = raise("boom")
    end

    App.initialize!
    App.routes.draw { get "/show" => "pages#show"; get "/broken" => "pages#broken" }
    client = Rack::MockRequest.new(App)
    abort "show" unless client.get("/show?password=hunter2&q=1", "HTTP_X_REQUEST_ID" => "r1").status == 200
    abort "broken" unless client.get("/broken").status == 500
    abort "missing" unless client.get("/missing").status == 404
    Rails.logger.silence { Rails.logger.info("silent") }

    # The other way, next to the logger of Rails.
    rails = StringIO.new
    Rails.logger = ActiveSupport::BroadcastLogger.new(ActiveSupport::TaggedLogging.logger(rails), LENS)
    count = 0
    Rails.logger.tagged("job") { count += 1 }
    Rails.logger.warn("both")
    abort "tagged ran the block #{count} times" unless count == 1
    abort "broadcast" unless rails.string.include?("both")
  RUBY

  def setup
    super
    skip "the rails gem is not installed" if Gem::Specification.find_all_by_name("rails").empty?
  end

  def run_app(url, script)
    env = { "LENS_TOKEN" => "x", "LENS_URL" => url, "RAILS_ENV" => "production" }
    out = IO.popen(env, [RbConfig.ruby, "-I#{File.expand_path("../lib", __dir__)}", "-e", script], err: %i[child out], &:read)
    assert_predicate Process.last_status, :success?, out
  end

  def test_requests_do_not_wait_for_the_network
    started = "Process.clock_gettime(Process::CLOCK_MONOTONIC)"
    timed = APP.sub("client = ", "started = #{started}\nclient = ") + "abort 'slow' if #{started} - started > 2\nexit!(0)"
    run_app(server([{ "hang" => true }]).url, timed)
  end

  def test_a_rails_app
    fake = server
    run_app(fake.url, APP)
    events = fake.events

    showing = events.find { |e| e["message"] == "showing" }
    assert_equal({ "password" => "[redacted]", "q" => "1", "controller" => "pages", "action" => "show" }, showing["params"])
    assert_equal ["1970-01-01T00:00:00.000000Z", ["r1"], "shop"], showing.values_at("at", "tags", "service")
    show, broken, missing = events.select { |e| e["kind"] == "span" }
    assert_equal ["GET /show", "/show", "/show", 200, "r1"], show.values_at("name", "path", "route", "http_status", "request_id")
    assert_equal show["trace_id"], showing["trace_id"]
    assert_equal ["error", "boom", 500], [broken["level"], broken.dig("error", "message"), broken["http_status"]]
    assert_equal ["GET /missing", 404, "ok"], missing.values_at("name", "http_status", "status")
    refute missing.key?("error")
    assert(events.any? { |e| e["message"] == "both" })
    refute(events.any? { |e| e["message"] == "silent" })
    refute_includes JSON.generate(events), "hunter2"
  end
end
