defmodule LensLogsTest do
  use ExUnit.Case, async: false

  import ExUnit.CaptureIO
  require Logger
  alias LensLogs.{FakeServer, Sender}

  defmodule User do
    defstruct [:id, :password, :note]
  end

  # What Ecto.Schema defines for a field with `redact: true`.
  defmodule Account do
    defstruct [:id, :ssn, :__meta__]
    def __schema__(:redact_fields), do: [:ssn]
  end

  defp start(server, options \\ []) do
    name = :"client_#{System.unique_integer([:positive])}"
    LensLogs.start_link([name: name, url: server.url, token: "lens_test_token"] ++ options)
    LensLogs.client(name)
  end

  defp record(options \\ [], fun) do
    server = FakeServer.start()
    log = start(server, options)
    fun.(log)
    assert LensLogs.flush(log)
    LensLogs.close(log)
    FakeServer.delivered(server)
  end

  test "Elixir values" do
    [e] =
      record(fn log ->
        LensLogs.info(log, ["io", ?\s, "data"],
          user: %User{id: 7, password: "hunter2"},
          account: %Account{id: 1, ssn: "123"},
          atom: :ok,
          tuple: {:ok, %{token: "x"}},
          keyword: [a: 1, api_key: "x"],
          set: MapSet.new([1]),
          pid: self(),
          fun: fn -> 1 end,
          big: Integer.pow(2, 70),
          u64: Integer.pow(2, 64) - 1,
          small: 1.0e-9,
          one: 1.0,
          day: ~D[2026-01-02],
          naive: ~N[2026-01-02 03:04:05],
          uri: URI.parse("https://ann:hunter2@example.com/x"),
          improper: [1 | 2],
          empty: %{},
          max_tokens: [1],
          nested: %{1 => "integer key", {1, 2} => "tuple key"}
        )
      end)

    assert e["message"] == "io data"
    assert e["user"] == %{"id" => 7, "password" => "[redacted]", "note" => nil}
    assert e["account"] == %{"id" => 1}
    assert e["atom"] == "ok"
    assert e["tuple"] == ["ok", %{"token" => "[redacted]"}]
    assert e["keyword"] == %{"a" => 1, "api_key" => "[redacted]"}
    assert e["set"] == [1]
    assert e["pid"] =~ "#PID<"
    assert e["fun"] =~ "#Function"
    assert e["big"] == "1180591620717411303424"
    assert e["u64"] == 18_446_744_073_709_551_615
    assert {e["small"], e["one"]} == {1.0e-9, 1.0}
    assert {e["day"], e["naive"]} == {"2026-01-02", "2026-01-02 03:04:05"}
    assert e["uri"] == "https://xxxxx@example.com/x"
    assert e["improper"] == "[unserializable]"
    assert e["empty"] == %{}
    assert e["max_tokens"] == "[redacted]"
    assert e["nested"] == %{"1" => "integer key", "{1, 2}" => "tuple key"}
  end

  test "huge terms are cut" do
    # Every list holds the one before three times.
    graph = Enum.reduce(1..7, List.duplicate(1, 1000), fn _, graph -> [graph, graph, %{again: graph}] end)
    events = record(fn log -> for _ <- 1..2, do: LensLogs.info(log, "huge", graph: graph) end)
    assert [json, json2] = Enum.map(events, &Jason.encode!(&1["graph"]))
    assert json == json2
    assert json =~ "[too big]"
    assert byte_size(json) < 200_000
  end

  test "exceptions carry their stack trace, without arguments" do
    [e] =
      record(fn log ->
        try do
          String.to_integer(Enum.join(["hunter", "2"]))
        rescue
          error -> LensLogs.error(log, "failed", LensLogs.exception(error, __STACKTRACE__))
        end
      end)

    assert %{"type" => "ArgumentError", "stack" => stack} = e["error"]
    assert stack =~ "lens_logs_test.exs"
    refute stack =~ "hunter2"
  end

  test "causes are limited" do
    chain = Enum.reduce(1..8, nil, &%LensLogs.DemoError{message: "e#{&1}", cause: &2})
    [e] = record(&LensLogs.error(&1, "x", chain))
    assert Enum.count(Stream.iterate(e["error"], & &1["cause"]) |> Stream.take_while(& &1)) == 6
  end

  test "odd arguments never raise" do
    events =
      record(fn log ->
        LensLogs.info(log, nil)
        LensLogs.info(log, %{not: "text"}, 42)
        LensLogs.info(log, <<255, 0>>, [1, 2])
        LensLogs.log(log, :critical, "x", [])
      end)

    assert ["", _, "[2 bytes]", "x"] = Enum.map(events, & &1["message"])
    assert [nil, 42, [1, 2], nil] == Enum.map(events, & &1["value"])
    assert List.last(events)["level"] == "fatal"
  end

  test "Logger metadata and OpenTelemetry ids are context" do
    [e] =
      record(fn log ->
        Logger.metadata(
          request_id: "r1",
          otel_trace_id: ~c"4bf92f3577b34da6a3ce929d0e0e4736",
          otel_span_id: "00f067aa0ba902b7"
        )

        LensLogs.info(log, "x")
        Logger.reset_metadata()
      end)

    assert %{
             "request_id" => "r1",
             "trace_id" => "4bf92f3577b34da6a3ce929d0e0e4736",
             "span_id" => "00f067aa0ba902b7"
           } = e

    refute e["otel_trace_id"]
  end

  test "context ends when the function raises" do
    [e] =
      record(fn log ->
        catch_error(LensLogs.with_context([a: 1], fn -> raise "x" end))
        LensLogs.info(log, "after")
      end)

    refute e["a"]
  end

  @tag :capture_log
  test "Logger messages, reports and crashes" do
    [text, report, crash, down] =
      record(fn log ->
        :ok =
          :logger.add_handler(:lens_test, LensLogs.Handler, %{level: :info, config: %{client: log.client}})

        capture_io(:stderr, fn ->
          Logger.debug("hidden")
          Logger.warning("order #{7} is late", order: 7, password: "x")
          Logger.info(%{message: "structured", user: %{id: 1}})
          {pid, ref} = spawn_monitor(fn -> raise "boom" end)
          assert_receive {:DOWN, ^ref, :process, ^pid, _}
          Process.sleep(50)
          {:ok, server} = Agent.start(fn -> :secret_state end)
          catch_exit(Agent.get(server, fn _ -> exit(:bad) end))
          Process.sleep(50)
        end)

        :logger.remove_handler(:lens_test)
      end)

    assert %{"level" => "warn", "message" => "order 7 is late", "order" => 7, "password" => "[redacted]"} =
             text

    assert %{"logger" => "LensLogsTest", "function" => "test " <> _, "file" => _, "line" => _, "pid" => _} =
             text

    assert %{"level" => "info", "message" => "structured", "user" => %{"id" => 1}} = report
    refute report["field_message"]

    assert %{
             "level" => "error",
             "error" => %{"type" => "RuntimeError", "message" => "boom", "stack" => stack}
           } = crash

    assert stack =~ "lens_logs_test.exs"
    assert %{"error" => %{"type" => "exit"}} = down
  end

  test "the handler does nothing without a token" do
    :logger.add_handler(:lens_test, LensLogs.Handler, %{})
    event = %{level: :error, msg: {:string, "x"}, meta: %{}}
    assert capture_io(:stderr, fn -> LensLogs.Handler.log(event, %{config: %{}}) end) == ""
    :logger.remove_handler(:lens_test)
  end

  test "the console is used without a token" do
    LensLogs.start_link(name: :console, service: "web")
    log = LensLogs.client(:console)
    refute LensLogs.sending?(log)
    printed = capture_io(:stderr, fn -> LensLogs.warn(log, "careful", password: "hunter2") end)
    assert printed =~ ~r/\A[0-9:.]{12} WARN  careful {"password":"\[redacted\]","service":"web"}\n\z/
    assert LensLogs.flush(log)
    assert LensLogs.close(log) == :ok
  end

  test "bad settings fall back to the console" do
    for options <- [
          [url: "not a url", token: "t"],
          [url: "ftp://example.com", token: "t"],
          [token: "secret\nvalue"]
        ] do
      printed = capture_io(:stderr, fn -> assert LensLogs.start_link([name: :bad] ++ options) == :ignore end)
      assert printed =~ ~r/\Alens: .*\n\z/
      refute printed =~ "secret"
    end
  end

  test "flush has a deadline" do
    server = FakeServer.start([%{"hang" => true}])
    log = start(server, close_timeout: 50)
    LensLogs.info(log, "x")
    refute LensLogs.flush(log, 50)
    assert capture_io(:stderr, fn -> LensLogs.close(log) end) =~ "lens: closed before"
  end

  test "Retry-After" do
    assert Sender.retry_after("3") == 3000
    assert Sender.retry_after("3600") == 60_000
    assert Sender.retry_after("soon") == nil
    assert Sender.retry_after("Tue, 01 Jan 2019 00:00:00 GMT") == 0
    date = DateTime.utc_now() |> DateTime.add(20) |> Calendar.strftime("%a, %d %b %Y %H:%M:%S GMT")
    assert Sender.retry_after(date) in 18_000..20_000
  end

  test "a supervisor stops the client only after its events are sent" do
    server = FakeServer.start()
    options = [name: :supervised, url: server.url, token: "t", flush_interval: 60_000]
    {:ok, supervisor} = Supervisor.start_link([{LensLogs, options}], strategy: :one_for_one)
    LensLogs.info(LensLogs.client(:supervised), "last words")
    Supervisor.stop(supervisor)
    assert [%{"message" => "last words"}] = FakeServer.delivered(server)
  end

  test "a crashed sender loses only its batch and says so" do
    server = FakeServer.start([%{"hang" => true}, %{"status" => 200}])
    log = start(server)
    LensLogs.info(log, "lost")
    LensLogs.flush(log, 100)
    Process.exit(:sys.get_state(log.client).sender, :kill)
    LensLogs.info(log, "kept")
    assert LensLogs.flush(log)
    assert [%{"message" => "kept"}] = FakeServer.delivered(server)
    assert [%{"dropped" => 1}] = FakeServer.dropped_reports(server)
    LensLogs.close(log)
  end

  test "HTTPS is verified and connections are used again" do
    # The defaults of pkix_test_data() are too old for TLS 1.3.
    strong = [digest: :sha256, key: {:namedCurve, :secp256r1}]
    server_chain = %{root: strong, intermediates: [], peer: [{:extensions, [san()]} | strong]}
    client_chain = %{root: strong, intermediates: [], peer: strong}
    tls = :public_key.pkix_test_data(%{server_chain: server_chain, client_chain: client_chain})
    server = FakeServer.start([], tls: Keyword.take(tls.server_config, [:cert, :key, :cacerts]))

    capture_io(:stderr, fn ->
      log = start(server, retry_base: 1)
      LensLogs.info(log, "untrusted")
      LensLogs.flush(log)
      LensLogs.close(log)
    end)

    assert FakeServer.requests(server) == []

    file = Path.join(System.tmp_dir!(), "lens-ca-#{System.unique_integer([:positive])}.pem")

    File.write!(
      file,
      :public_key.pem_encode(for der <- tls.client_config[:cacerts], do: {:Certificate, der, :not_encrypted})
    )

    :ok = :public_key.cacerts_load(file)
    log = start(server)

    for n <- 1..3 do
      LensLogs.info(log, "trusted", n: n)
      assert LensLogs.flush(log)
    end

    LensLogs.close(log)
    :public_key.cacerts_clear()
    File.rm!(file)
    assert Enum.map(FakeServer.delivered(server), & &1["n"]) == [1, 2, 3]
    assert FakeServer.connections(server) == 1
  end

  # {Extension, id-ce-subjectAltName, critical, names}
  defp san, do: {:Extension, {2, 5, 29, 17}, false, [dNSName: ~c"localhost"]}

  test "the end of a script sends the last events" do
    server = FakeServer.start()

    paths =
      Mix.Project.build_path() |> Path.join("lib/*/ebin") |> Path.wildcard() |> Enum.flat_map(&["-pa", &1])

    {_, 0} =
      System.cmd(
        "elixir",
        paths ++
          ["-e", "{:ok, _} = Application.ensure_all_started(:lens_logs); LensLogs.info(\"last words\")"],
        env: %{"LENS_TOKEN" => "from_env", "LENS_URL" => server.url, "LENS_DATASET" => "my data"}
      )

    assert [%{"message" => "last words"}] = FakeServer.delivered(server)

    assert [%{path: "/v1/ingest/my%20data", headers: %{"authorization" => "Bearer from_env"}}] =
             FakeServer.requests(server)
  end

  @tag timeout: 120_000
  test "load: eight processes, 100,000 events, none lost, none doubled, each in order" do
    server = FakeServer.start()
    log = start(server, max_queue: 100_000)
    start = System.monotonic_time(:millisecond)

    1..8
    |> Enum.map(fn t ->
      Task.async(fn ->
        bound = LensLogs.bind(log, task: t)

        for n <- 1..12_500 do
          LensLogs.info(bound, "request handled", n: n, path: "/api/orders", status: 200, duration_ms: 12.5)
        end
      end)
    end)
    |> Task.await_many(60_000)

    logged = System.monotonic_time(:millisecond) - start
    assert LensLogs.flush(log)

    IO.puts(
      "load: 100000 events logged in #{logged} ms, delivered after #{System.monotonic_time(:millisecond) - start} ms"
    )

    events = FakeServer.delivered(server)
    assert events |> MapSet.new(& &1["_id"]) |> MapSet.size() == 100_000

    for {_, of_task} <- Enum.group_by(events, & &1["task"], & &1["n"]) do
      assert of_task == Enum.to_list(1..12_500)
    end

    LensLogs.close(log)
  end
end
