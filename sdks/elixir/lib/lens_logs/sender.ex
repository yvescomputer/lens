defmodule LensLogs.Sender do
  @moduledoc false
  # A process that delivers one batch at a time over one HTTP/1.1 connection.
  #
  # Not :httpc, because that one answers a 503 with Retry-After by sending the request again on its own, which
  # breaks the limit on tries and can deliver a batch twice.

  @max_tries 5
  @request_timeout 10_000
  @max_backoff 30_000
  @max_retry_after 60_000
  # Servers and proxies close idle connections, often after a minute.
  @max_idle 30_000

  @type result :: :delivered | {:refused, pos_integer} | :lost

  @doc "Starts a process that answers `{:send, body}` from its parent with `{:sent, pid, result}`."
  def start_link(uri, token, retry_base) do
    parent = self()

    spawn_link(fn ->
      :logger.set_process_metadata(%{lens_logs_internal: true})
      loop(%{uri: uri, token: token, retry_base: retry_base, parent: parent, socket: nil, used_at: 0})
    end)
  end

  defp loop(state) do
    receive do
      {:send, lines} ->
        {result, state} = deliver(:zlib.gzip(lines), 0, state)
        send(state.parent, {:sent, self(), result})
        loop(state)
    end
  end

  defp deliver(body, attempt, state) do
    {status, retry_after, state} = post(body, state)

    cond do
      status in 200..299 ->
        {:delivered, state}

      status != nil and status < 500 and status not in [408, 429] ->
        {{:refused, status}, state}

      attempt == @max_tries - 1 ->
        {:lost, state}

      true ->
        backoff = min(@max_backoff, state.retry_base * 2 ** attempt)
        Process.sleep(retry_after || round(backoff * (0.5 + :rand.uniform() / 2)))
        deliver(body, attempt + 1, state)
    end
  end

  # The status is nil when no answer came.
  defp post(body, state) do
    deadline = now() + @request_timeout

    with {:ok, socket} <- connection(state, deadline),
         :ok <- send_data(socket, [head(state, byte_size(body)), body]),
         {:ok, status, headers} <- answer(socket, deadline) do
      socket = if reusable?(socket, headers, deadline), do: socket, else: close(socket)
      {status, retry_after(headers["retry-after"]), %{state | socket: socket, used_at: now()}}
    else
      _error ->
        close(state.socket)
        {nil, nil, %{state | socket: nil}}
    end
  end

  defp head(%{uri: uri, token: token}, size) do
    [
      ["POST ", uri.path, " HTTP/1.1\r\n"],
      ["Host: ", uri.authority, "\r\n"],
      ["Authorization: Bearer ", token, "\r\n"],
      ["User-Agent: lens-elixir/", LensLogs.version(), "\r\n"],
      "Content-Type: application/x-ndjson\r\nContent-Encoding: gzip\r\n",
      ["Content-Length: ", Integer.to_string(size), "\r\n\r\n"]
    ]
  end

  defp connection(%{socket: nil, uri: uri}, deadline), do: connect(uri, deadline)

  defp connection(%{socket: socket} = state, deadline) do
    # Nothing can arrive between two requests, except the end of the connection.
    if now() - state.used_at < @max_idle and recv(socket, now()) == {:error, :timeout} do
      {:ok, socket}
    else
      close(socket)
      connect(state.uri, deadline)
    end
  end

  defp connect(uri, deadline) do
    options = [:binary, active: false, packet: :http_bin, nodelay: true, send_timeout: @request_timeout]
    host = String.to_charlist(String.trim(uri.host, "[") |> String.trim("]"))

    # Names that only have an IPv6 address fail on the first try.
    with {:error, _} <- connect(uri.scheme, host, uri.port, [:inet | options], left(deadline)) do
      connect(uri.scheme, host, uri.port, [:inet6 | options], left(deadline))
    end
  end

  defp connect("http", host, port, options, timeout) do
    with {:ok, socket} <- :gen_tcp.connect(host, port, options, timeout), do: {:ok, {:gen_tcp, socket}}
  end

  defp connect("https", host, port, options, timeout) do
    tls = [
      verify: :verify_peer,
      cacerts: :public_key.cacerts_get(),
      depth: 4,
      server_name_indication: host,
      customize_hostname_check: [match_fun: :public_key.pkix_verify_hostname_match_fun(:https)],
      # Else a failed handshake logs, which makes a new event, which makes a new handshake.
      log_level: :none
    ]

    with {:ok, socket} <- :ssl.connect(host, port, options ++ tls, timeout), do: {:ok, {:ssl, socket}}
  end

  defp answer(socket, deadline) do
    case recv(socket, deadline) do
      # 100 Continue and other interim answers.
      {:ok, {:http_response, _, status, _}} when status < 200 ->
        with {:ok, _} <- headers(socket, deadline, %{}), do: answer(socket, deadline)

      {:ok, {:http_response, _, status, _}} ->
        with {:ok, headers} <- headers(socket, deadline, %{}), do: {:ok, status, headers}

      _ ->
        :error
    end
  end

  defp headers(socket, deadline, headers) do
    case recv(socket, deadline) do
      {:ok, {:http_header, _, name, _, value}} ->
        headers(socket, deadline, Map.put(headers, String.downcase(to_string(name)), value))

      {:ok, :http_eoh} ->
        {:ok, headers}

      _ ->
        :error
    end
  end

  # Only after a body whose length is known and that was read to the end.
  defp reusable?(socket, headers, deadline) do
    with false <- String.downcase(headers["connection"] || "") == "close",
         {size, ""} when size <= 65_536 <- Integer.parse(headers["content-length"] || ""),
         :ok <- setopts(socket, packet: :raw),
         {:ok, _} <- if(size == 0, do: {:ok, ""}, else: recv(socket, deadline, size)),
         :ok <- setopts(socket, packet: :http_bin) do
      true
    else
      _ -> false
    end
  end

  defp send_data({module, socket}, data), do: module.send(socket, data)

  defp recv({module, socket}, deadline, size \\ 0), do: module.recv(socket, size, left(deadline))

  defp setopts({:gen_tcp, socket}, options), do: :inet.setopts(socket, options)
  defp setopts({:ssl, socket}, options), do: :ssl.setopts(socket, options)

  defp close(nil), do: nil

  defp close({module, socket}) do
    module.close(socket)
    nil
  end

  defp left(deadline), do: max(0, deadline - now())
  defp now, do: System.monotonic_time(:millisecond)

  @doc "Milliseconds, or nil when the header is missing or not valid."
  @spec retry_after(String.t() | nil) :: non_neg_integer | nil
  def retry_after(nil), do: nil

  def retry_after(value) do
    case Integer.parse(value) do
      {seconds, ""} when seconds >= 0 -> min(seconds * 1000, @max_retry_after)
      _ -> retry_date(value)
    end
  end

  @months ~w(Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec)

  defp retry_date(value) do
    with [_, day, month, year, time] <-
           Regex.run(~r/^\w{3}, (\d\d) (\w{3}) (\d{4}) (\d\d:\d\d:\d\d) GMT$/, value),
         index when index != nil <- Enum.find_index(@months, &(&1 == month)),
         month = String.pad_leading(Integer.to_string(index + 1), 2, "0"),
         {:ok, at, 0} <- DateTime.from_iso8601("#{year}-#{month}-#{day}T#{time}Z") do
      at |> DateTime.diff(DateTime.utc_now(), :millisecond) |> max(0) |> min(@max_retry_after)
    else
      _ -> nil
    end
  end
end
