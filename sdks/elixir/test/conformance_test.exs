defmodule LensLogs.ConformanceTest do
  # Plays sdks/conformance/cases.json.
  use ExUnit.Case, async: false

  import ExUnit.CaptureIO
  alias LensLogs.FakeServer

  @file_name Path.expand("../../conformance/cases.json", __DIR__)
  @external_resource @file_name
  @cases @file_name |> File.read!() |> Jason.decode!()

  @cannot %{
    "circular" => "Elixir data is immutable, a value cannot contain itself",
    "nonfinite" => "Elixir floats are always finite"
  }

  defp start(server, overrides) do
    options =
      for {key, value} <- Map.merge(@cases["defaults"], overrides || %{}) do
        case key do
          "level" -> {:level, String.to_existing_atom(value)}
          _ -> {key |> String.replace_suffix("_ms", "") |> String.to_existing_atom(), value}
        end
      end

    name = :"client_#{System.unique_integer([:positive])}"
    LensLogs.start_link([name: name, url: server.url] ++ options)
    LensLogs.client(name)
  end

  # Turns case data into Elixir values, for fields and for expectations.
  defp build(list) when is_list(list), do: Enum.map(list, &build/1)

  defp build(%{"$type" => type} = v) do
    case type do
      "error" -> %LensLogs.DemoError{message: v["message"], cause: build(v["cause"])}
      "shared" -> List.duplicate(build(v["value"]), 2)
      "date" -> elem(DateTime.from_iso8601(v["value"]), 1)
      "bytes" -> :binary.copy(<<255>>, v["size"])
      "throws" -> %LensLogs.Throws{}
      "repeat" -> String.duplicate(v["value"], v["count"]) <> (v["suffix"] || "")
      "list" -> List.duplicate(build(v["value"]), v["count"])
      "nest" -> Enum.reduce(1..v["depth"], v["leaf"] || 1, fn _, leaf -> %{"n" => leaf} end)
    end
  end

  defp build(map) when is_map(map), do: Map.new(map, fn {k, v} -> {k, build(v)} end)
  defp build(value), do: value

  defp compare(path, %{"$match" => kind} = m, got) do
    ok =
      case kind do
        "type_name" -> got =~ ~r/(^|[.:\\\/$])#{m["value"]}\z/
        "stack" -> is_binary(got) and got != ""
        "time" -> String.ends_with?(got, "Z") and milliseconds(got) == milliseconds(m["value"])
        "number" -> is_number(got) and got >= m["min"] and got <= m["max"]
      end

    assert ok, "#{path}: #{inspect(got)} does not match #{inspect(m)}"
  end

  defp compare(path, want, got) when is_map(want) do
    assert is_map(got), "#{path} is not an object"

    for {key, value} <- want, not (value == %{"$match" => "stack"} and not is_map_key(got, key)) do
      assert is_map_key(got, key), "#{path}.#{key} is missing"
      compare("#{path}.#{key}", value, got[key])
    end

    assert Map.keys(got) -- Map.keys(want) == [], "#{path} has more keys"
  end

  defp compare(path, want, got) when is_list(want) do
    assert is_list(got) and length(got) == length(want), path
    for {{w, g}, i} <- want |> Enum.zip(got) |> Enum.with_index(), do: compare("#{path}[#{i}]", w, g)
  end

  defp compare(path, want, got) when is_number(want), do: assert(is_number(got) and got == want, path)
  defp compare(path, want, got), do: assert(got === want, "#{path}: #{inspect(got, printable_limit: 200)}")

  defp milliseconds(text) do
    {:ok, time, 0} = DateTime.from_iso8601(text)
    DateTime.to_unix(time, :millisecond)
  end

  # Checks _id and _time and removes them.
  defp bare(event) do
    assert event["_id"] =~ ~r/\A[0-9A-Za-z_-]{16,64}\z/
    assert event["_time"] =~ ~r/\A\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,}Z\z/
    assert abs(milliseconds(event["_time"]) - System.os_time(:millisecond)) < 60_000
    Map.drop(event, ["_id", "_time"])
  end

  describe "events:" do
    for c <- @cases["events"] do
      reason = Enum.find_value(c["requires"] || [], &@cannot[&1])
      if reason, do: @tag(skip: reason)
      @case_data c
      test c["name"] do
        c = @case_data
        server = FakeServer.start()
        root = start(server, c["config"])

        for call <- c["calls"] do
          log = Enum.reduce(call["with"] || [], root, &LensLogs.bind(&2, build(&1)))
          arguments = [log, call["message"]] ++ if(call["fields"], do: [build(call["fields"])], else: [])
          write = fn -> apply(LensLogs, String.to_existing_atom(call["level"]), arguments) end

          Enum.reduce(Enum.reverse(call["context"] || []), write, fn fields, inner ->
            fn -> LensLogs.with_context(build(fields), inner) end
          end).()
        end

        assert LensLogs.flush(root)
        events = FakeServer.delivered(server)
        assert length(events) == length(c["expect"])
        assert events |> Enum.uniq_by(& &1["_id"]) |> length() == length(events)
        for {want, got} <- Enum.zip(c["expect"], events), do: compare("event", build(want), bare(got))
        LensLogs.close(root)
      end
    end
  end

  test "redaction keys" do
    server = FakeServer.start()
    log = start(server, nil)
    %{"redacted" => redacted, "kept" => kept} = @cases["redaction_keys"]
    LensLogs.info(log, "keys", Map.new(redacted ++ kept, &{&1, 1}))
    LensLogs.flush(log)
    own = %{"level" => "info", "message" => "keys", "service" => "conformance", "env" => "test"}
    want = redacted |> Map.new(&{&1, "[redacted]"}) |> Map.merge(Map.new(kept, &{&1, 1})) |> Map.merge(own)
    compare("event", want, bare(hd(FakeServer.delivered(server))))
  end

  @tag skip:
         "the Elixir SDK has no trace context helpers, OpenTelemetry puts its ids into the Logger metadata"
  test "traceparent" do
  end

  describe "transport:" do
    for c <- @cases["transport"] do
      @case_data c
      test c["name"] do
        c = @case_data
        server = FakeServer.start(c["server"] || [])

        stderr =
          capture_io(:stderr, fn ->
            log = start(server, c["config"])
            Enum.reduce(c["steps"], 0, &step(&1, &2, log, server))
            LensLogs.close(log)
          end)

        check(c["expect"], server, stderr)
      end
    end
  end

  defp step(step, next, log, server) do
    start = System.monotonic_time(:millisecond)
    count = step["log"] || 0

    for n <- next..(next + count - 1)//1 do
      pad = if step["size"], do: %{pad: String.duplicate("a", step["size"])}, else: %{}
      LensLogs.info(log, "m", Map.put(pad, :n, n))
    end

    if step["flush"], do: LensLogs.flush(log)
    if step["close"], do: LensLogs.close(log)
    if step["wait_delivered"], do: wait(server, step["wait_delivered"], start + 5_000)
    took = System.monotonic_time(:millisecond) - start
    assert took <= (step["within_ms"] || :infinity), "#{inspect(step)} took #{took} ms"
    next + count
  end

  defp wait(server, count, deadline) do
    if length(FakeServer.delivered(server)) < count and System.monotonic_time(:millisecond) < deadline do
      Process.sleep(5)
      wait(server, count, deadline)
    end
  end

  defp check(expect, server, stderr) do
    requests = FakeServer.requests(server)
    reports = FakeServer.dropped_reports(server)
    own = %{"level" => "warn", "message" => "lens.dropped", "service" => "conformance", "env" => "test"}

    for report <- reports,
        do: compare("lens.dropped", Map.put(own, "dropped", report["dropped"]), bare(report))

    assert reports |> Enum.map(& &1["dropped"]) |> Enum.sum() == (expect["dropped"] || 0)
    refute stderr =~ "lens_test_token"

    for {key, want} <- expect do
      case key do
        "requests" ->
          assert length(requests) == want

        "min_requests" ->
          assert length(requests) >= want

        "delivered" ->
          [from, to] = want
          assert Enum.map(FakeServer.delivered(server), & &1["n"]) == Enum.to_list(from..(to - 1)//1)

        "dropped" ->
          :ok

        "max_batch_events" ->
          assert Enum.all?(requests, &(length(&1.events) <= want))

        "max_batch_bytes" ->
          assert Enum.all?(requests, &(&1.bytes <= want))

        "same_ids" ->
          assert requests |> Enum.uniq_by(fn r -> Enum.map(r.events, & &1["_id"]) end) |> length() == 1

        "min_gap_ms" ->
          [first, second | _] = requests
          assert second.at - first.at >= want

        "headers" ->
          for r <- requests do
            assert {r.method, r.path} == {"POST", "/v1/ingest/app"}
            assert r.headers["authorization"] == "Bearer lens_test_token"
            assert r.headers["content-type"] == "application/x-ndjson"
            assert r.headers["content-encoding"] == "gzip"
            assert r.headers["user-agent"] == "lens-elixir/" <> LensLogs.version()
          end

        "warnings" ->
          assert stderr |> String.split("\n") |> Enum.count(&String.starts_with?(&1, "lens:")) == want
      end
    end
  end
end
