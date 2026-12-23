defmodule LensLogs.FakeServer do
  @moduledoc false
  # An ingest server on 127.0.0.1 that keeps what it gets. With `tls: options` it speaks HTTPS.

  use Agent

  def start(answers \\ [], options \\ []) do
    {:ok, agent} = Agent.start_link(fn -> %{answers: answers, requests: [], connections: 0} end)
    base = [:binary, active: false, packet: :http_bin, ip: {127, 0, 0, 1}, reuseaddr: true, backlog: 64]

    {scheme, listener} =
      case options[:tls] do
        nil ->
          {:ok, socket} = :gen_tcp.listen(0, base)
          {"http", {:gen_tcp, socket}}

        tls ->
          {:ok, socket} = :ssl.listen(0, base ++ [log_level: :none] ++ tls)
          {"https", {:ssl, socket}}
      end

    spawn_link(fn -> accept(listener, agent) end)
    %{agent: agent, url: "#{scheme}://localhost:#{port(listener)}"}
  end

  defp port({:gen_tcp, socket}), do: elem(:inet.port(socket), 1)
  defp port({:ssl, socket}), do: socket |> :ssl.sockname() |> elem(1) |> elem(1)

  defp accept({:gen_tcp, listener} = l, agent) do
    {:ok, socket} = :gen_tcp.accept(listener)
    pid = spawn(fn -> serve({:gen_tcp, socket}, agent) end)
    :ok = :gen_tcp.controlling_process(socket, pid)
    accept(l, agent)
  end

  defp accept({:ssl, listener} = l, agent) do
    {:ok, socket} = :ssl.transport_accept(listener)

    with {:ok, socket} <- :ssl.handshake(socket, 5_000) do
      pid = spawn(fn -> serve({:ssl, socket}, agent) end)
      :ok = :ssl.controlling_process(socket, pid)
    end

    accept(l, agent)
  end

  defp serve(connection, agent) do
    Agent.update(agent, &%{&1 | connections: &1.connections + 1})
    requests(connection, agent)
  end

  defp requests({module, socket} = connection, agent) do
    with {:ok, {:http_request, method, {:abs_path, path}, _}} <- module.recv(socket, 0) do
      headers = headers(connection, %{})
      setopts(connection, packet: :raw)
      {:ok, body} = module.recv(socket, String.to_integer(headers["content-length"]))
      setopts(connection, packet: :http_bin)
      lines = body |> :zlib.gunzip() |> String.split("\n")
      # The last line ends with a newline too.
      {"", lines} = List.pop_at(lines, -1)
      events = Enum.map(lines, &Jason.decode!/1)
      own = lines |> Enum.zip(events) |> Enum.reject(fn {_, e} -> e["message"] == "lens.dropped" end)

      request = %{
        at: System.monotonic_time(:microsecond) / 1000,
        method: to_string(method),
        path: path,
        headers: headers,
        events: events,
        bytes: own |> Enum.map(fn {line, _} -> byte_size(line) + 1 end) |> Enum.sum()
      }

      answer =
        Agent.get_and_update(agent, fn state ->
          answer = Enum.at(state.answers, length(state.requests)) || List.last(state.answers) || %{}
          status = answer["status"] || 200
          delivered = status == 200 and not is_map_key(answer, "reset") and not is_map_key(answer, "hang")
          {answer, %{state | requests: state.requests ++ [Map.put(request, :delivered, delivered)]}}
        end)

      cond do
        answer["reset"] ->
          module.close(socket)

        answer["hang"] ->
          Process.sleep(:infinity)

        true ->
          extra = for {name, value} <- answer["headers"] || %{}, do: "#{name}: #{value}\r\n"
          reply = Jason.encode!(%{ingested: length(events), failed: 0, failures: []})
          head = "HTTP/1.1 #{answer["status"] || 200} Answer\r\nContent-Length: #{byte_size(reply)}\r\n"
          :ok = module.send(socket, [head, extra, "\r\n", reply])
          requests(connection, agent)
      end
    end
  end

  defp headers({module, socket} = connection, headers) do
    case module.recv(socket, 0) do
      {:ok, {:http_header, _, name, _, value}} ->
        headers(connection, Map.put(headers, String.downcase(to_string(name)), value))

      {:ok, :http_eoh} ->
        headers
    end
  end

  defp setopts({:gen_tcp, socket}, options), do: :inet.setopts(socket, options)
  defp setopts({:ssl, socket}, options), do: :ssl.setopts(socket, options)

  def requests(server), do: Agent.get(server.agent, & &1.requests)
  def connections(server), do: Agent.get(server.agent, & &1.connections)

  @doc "Events answered with 200, without lens.dropped."
  def delivered(server), do: Enum.reject(answered(server), &(&1["message"] == "lens.dropped"))
  def dropped_reports(server), do: Enum.filter(answered(server), &(&1["message"] == "lens.dropped"))

  defp answered(server), do: for(%{delivered: true} = r <- requests(server), e <- r.events, do: e)
end
