defmodule LensLogs.Handler do
  @moduledoc """
  A `:logger` handler that sends everything `Logger` writes to Lens, next to the console.

      # in the start/2 of your application
      :logger.add_handler(:lens, LensLogs.Handler, %{level: :info})

  Logger metadata and the keys of structured reports become fields. A crash gets an `error` with its stack trace.
  The handler uses the default client; pass `config: %{client: MyClient}` for another one. It does nothing without
  a token.
  """

  # What only matters to other handlers, or is written in another form.
  @dropped [
    :ansi_color,
    :conn,
    :crash_reason,
    :domain,
    :erl_level,
    :error_logger,
    :gl,
    :initial_call,
    :logger_formatter,
    :mfa,
    :module,
    :function,
    :pid,
    :report_cb,
    :time
  ]

  @doc false
  def log(%{meta: %{lens_logs_internal: true}}, _handler), do: :ok

  def log(%{level: level, msg: message, meta: meta}, handler) do
    client = LensLogs.client(handler[:config][:client] || LensLogs)
    level = level(level)

    if LensLogs.sending?(client) and LensLogs.enabled?(client, level) do
      {text, own} = message(message, meta)
      fields = meta |> metadata() |> Map.merge(LensLogs.context()) |> Map.merge(own)
      time = Map.get_lazy(meta, :time, fn -> System.os_time(:microsecond) end)
      LensLogs.write(client, level, text, fields, time)
    end

    :ok
  catch
    # :logger removes a handler that fails.
    _, _ -> :ok
  end

  defp level(level) when level in [:emergency, :alert, :critical], do: :fatal
  defp level(:warning), do: :warn
  defp level(:notice), do: :info
  defp level(level), do: level

  defp message({:string, text}, _meta), do: {IO.chardata_to_string(text), %{}}

  defp message({:report, report}, %{report_cb: callback}) when is_function(callback, 1) do
    {format, arguments} = callback.(report)
    {format(format, arguments), %{}}
  end

  defp message({:report, report}, %{report_cb: callback}) when is_function(callback, 2) do
    {IO.chardata_to_string(callback.(report, %{depth: 50, chars_limit: 8096, single_line: false})), %{}}
  end

  defp message({:report, report}, _meta) do
    fields = Map.new(report, fn {key, value} -> {LensLogs.Encoder.key(key), value} end)

    case Enum.find(~w(message msg), &is_binary(fields[&1])) do
      nil -> {if(is_binary(fields["event"]), do: fields["event"], else: "report"), fields}
      key -> Map.pop(fields, key)
    end
  end

  defp message({format, arguments}, _meta), do: {format(format, arguments), %{}}

  defp format(format, arguments), do: format |> :io_lib.format(arguments) |> IO.chardata_to_string()

  defp metadata(meta) do
    fields = for {key, value} <- meta, key not in @dropped, into: %{}, do: {LensLogs.Encoder.key(key), value}

    fields
    |> put("file", if(is_list(meta[:file]), do: List.to_string(meta.file)))
    |> put("pid", if(meta[:pid], do: inspect(meta.pid)))
    |> origin(meta)
    |> put("error", crash(meta[:crash_reason]))
  end

  defp put(fields, _key, nil), do: fields
  defp put(fields, key, value), do: Map.put(fields, key, value)

  defp origin(fields, %{mfa: {module, function, arity}}) do
    fields |> Map.put("logger", inspect(module)) |> Map.put("function", "#{function}/#{arity}")
  end

  defp origin(fields, _meta), do: fields

  defp crash({reason, stack}) when is_list(stack) do
    case reason do
      %{__exception__: true} -> LensLogs.exception(reason, stack)["error"]
      {:nocatch, value} -> error("throw", inspect(value), stack)
      _ -> error("exit", Exception.format_exit(reason), stack)
    end
  end

  defp crash(_), do: nil

  defp error(type, message, []), do: %{type: type, message: message}

  defp error(type, message, stack) do
    %{type: type, message: message, stack: LensLogs.format_stacktrace(stack)}
  end
end
