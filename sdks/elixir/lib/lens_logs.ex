defmodule LensLogs do
  @moduledoc """
  Writes structured logs to Lens.

      # config/runtime.exs, everything here is optional
      config :lens_logs, service: "web"

      LensLogs.info("user signed in", user_id: 42)

  The application starts a default client on its own. The token comes from `LENS_TOKEN`. Without one, events are
  printed to stderr. To send everything `Logger` writes, see `LensLogs.Handler`.

  Logging never waits for the network and never raises.

  ## Fields

  Fields are a keyword list, a map, or an exception, which becomes the field `error`. An event also gets, from low to
  high precedence: `service` and `env`, the process's `Logger` metadata, `with_context/2`, `bind/2`.

  ## Options

  For `config :lens_logs` and for `start_link/1`:

    * `:token` - default `LENS_TOKEN`
    * `:dataset` - default `LENS_DATASET`, then `"default"`
    * `:url` - default `LENS_URL`, then `"https://lens.yves.computer"`
    * `:service` - default `LENS_SERVICE`
    * `:env` - default `LENS_ENV`
    * `:level` - the lowest level that is sent, default `:trace`
    * `:redact` - `false` sends every value as it is, a list adds keys to the built-in ones
    * `:flush_interval` - milliseconds an event waits for others, default 1000
    * `:max_batch_events` - default 500
    * `:max_queue` - default 10,000; when the queue is full, the oldest event is dropped and counted
    * `:retry_base` - milliseconds before the first retry, doubles each time, default 500
    * `:close_timeout` - milliseconds to send the last events when the client stops, default 5000
    * `:name` - default `LensLogs`; give more clients their own name
  """

  alias LensLogs.{Console, Encoder, Redactor, Server}

  @version Mix.Project.config()[:version]
  @levels [trace: 0, debug: 1, info: 2, warn: 3, error: 4, fatal: 5]

  defstruct client: __MODULE__, fields: %{}

  @typedoc "A client with bound fields."
  @type t :: %__MODULE__{client: atom, fields: map}
  @type level :: :trace | :debug | :info | :warn | :error | :fatal
  @type fields :: keyword | map | Exception.t()

  @doc "The SDK version sent in the User-Agent header."
  @spec version() :: String.t()
  def version, do: @version

  # Starting and stopping

  @doc false
  def child_spec(options) do
    %{
      id: options[:name] || __MODULE__,
      start: {__MODULE__, :start_link, [options]},
      # close/1 ends the client for good.
      restart: :transient,
      shutdown: (options[:close_timeout] || 5_000) + 1_000
    }
  end

  @doc "Starts a client. Without a token there is nothing to run and it returns `:ignore`."
  @spec start_link(keyword) :: GenServer.on_start() | :ignore
  def start_link(options) do
    name = options[:name] || __MODULE__
    redactor = Redactor.new(Keyword.get(options, :redact, true))

    base =
      for {key, variable} <- [service: "LENS_SERVICE", env: "LENS_ENV"],
          value = setting(options, key, variable, nil),
          into: %{},
          do: {Atom.to_string(key), value}

    transport = transport(options)

    # Read by every log call, and written only here.
    :persistent_term.put({__MODULE__, name}, %{
      base: base,
      redactor: redactor,
      level: @levels[normal(options[:level] || :trace)] || 0,
      sending: transport != nil
    })

    if transport do
      report =
        &Encoder.event(
          redactor,
          System.os_time(:microsecond),
          :warn,
          "lens.dropped",
          Map.put(base, "dropped", &1)
        )

      Server.start_link(name, Map.put(transport, :dropped_event, report))
    else
      :ignore
    end
  end

  defp transport(options) do
    token = setting(options, :token, "LENS_TOKEN", nil)
    url = setting(options, :url, "LENS_URL", "https://lens.yves.computer")
    dataset = setting(options, :dataset, "LENS_DATASET", "default")

    with true <- is_binary(token),
         true <- token =~ ~r/\A[\x21-\x7e]+\z/,
         {:ok, %URI{scheme: scheme, host: <<_, _::binary>>} = uri} when scheme in ["http", "https"] <-
           URI.new(url) do
      path =
        String.trim_trailing(uri.path || "", "/") <>
          "/v1/ingest/" <> URI.encode(dataset, &URI.char_unreserved?/1)

      %{
        uri: %{uri | path: path, authority: authority(uri)},
        token: token,
        flush_interval: options[:flush_interval] || 1_000,
        max_batch_events: options[:max_batch_events] || 500,
        max_queue: options[:max_queue] || 10_000,
        retry_base: options[:retry_base] || 500,
        close_timeout: options[:close_timeout] || 5_000
      }
    else
      _ ->
        if token, do: Console.warn("the URL or token is not valid, events are only printed here")
        nil
    end
  end

  defp authority(uri) do
    host = if String.contains?(uri.host, ":"), do: "[#{uri.host}]", else: uri.host
    if uri.port == URI.default_port(uri.scheme), do: host, else: "#{host}:#{uri.port}"
  end

  defp setting(options, key, variable, default) do
    Enum.find_value([options[key], System.get_env(variable), default], fn
      nil -> nil
      value -> with "" <- value |> to_string() |> String.trim(), do: nil
    end)
  end

  @doc "The client with this name, without bound fields."
  @spec client(atom) :: t
  def client(name \\ __MODULE__), do: %__MODULE__{client: name}

  # Fields

  @doc """
  A client that adds the fields to every event. The given one is unchanged.

      log = LensLogs.bind(component: "billing")
      LensLogs.info(log, "paid", amount: 12)
  """
  @spec bind(t, fields) :: t
  def bind(log \\ %__MODULE__{}, fields), do: %{log | fields: Map.merge(log.fields, fields(fields))}

  @doc """
  Adds fields to every event this process writes while `fun` runs, and returns its result.
  """
  @spec with_context(fields, (-> result)) :: result when result: term
  def with_context(fields, fun) do
    outer = context()
    Process.put(__MODULE__, Map.merge(outer, fields(fields)))

    try do
      fun.()
    after
      Process.put(__MODULE__, outer)
    end
  end

  @doc """
  Fields for a rescued exception, with its stack trace.

      rescue
        e -> LensLogs.error("import failed", LensLogs.exception(e, __STACKTRACE__))
  """
  @spec exception(Exception.t(), Exception.stacktrace()) :: map
  def exception(exception, stacktrace) do
    error = %{type: inspect(exception.__struct__), message: Exception.message(exception)}
    %{"error" => if(stacktrace == [], do: error, else: Map.put(error, :stack, format_stacktrace(stacktrace)))}
  end

  @doc false
  # Without the arguments of calls, which can hold secrets.
  def format_stacktrace(stacktrace) do
    stacktrace
    |> Enum.map(fn
      {module, function, arguments, location} when is_list(arguments) ->
        {module, function, length(arguments), location}

      {function, arguments, location} when is_list(arguments) ->
        {function, length(arguments), location}

      entry ->
        entry
    end)
    |> Exception.format_stacktrace()
  end

  # Logging

  for {level, _} <- @levels do
    @doc "Logs at level #{level}. The first argument can be a client from `bind/2` or `client/1`."
    @spec unquote(level)(t, String.t()) :: :ok
    @spec unquote(level)(String.t(), fields) :: :ok
    def unquote(level)(log_or_message, message_or_fields \\ [])
    def unquote(level)(%__MODULE__{} = log, message), do: log(log, unquote(level), message, [])
    def unquote(level)(message, fields), do: log(%__MODULE__{}, unquote(level), message, fields)

    @doc "Logs at level #{level} with a client from `bind/2` or `client/1`."
    @spec unquote(level)(t, String.t(), fields) :: :ok
    def unquote(level)(%__MODULE__{} = log, message, fields), do: log(log, unquote(level), message, fields)
  end

  @doc "Logs at a level that is only known at run time. `Logger`'s level names work too."
  @spec log(t, level | Logger.level(), String.t(), fields) :: :ok
  def log(log \\ %__MODULE__{}, level, message, fields) do
    level = normal(level)

    if enabled?(log, level) do
      fields = logger_metadata() |> Map.merge(context()) |> Map.merge(log.fields) |> Map.merge(fields(fields))
      write(log, level, text(message), fields, System.os_time(:microsecond))
    end

    :ok
  catch
    _, _ -> Console.warn("an event could not be logged")
  end

  @doc false
  # The fields of with_context/2.
  def context, do: Process.get(__MODULE__, %{})

  @doc false
  # Writes exactly these fields, besides service and env.
  def write(%__MODULE__{client: name}, level, message, fields, time) do
    config = config(name)
    fields = Map.merge(config.base, trace_ids(fields))

    if config.sending do
      GenServer.cast(name, {:event, Encoder.event(config.redactor, time, level, message, fields)})
    else
      clock =
        time |> DateTime.from_unix!(:microsecond) |> Calendar.strftime("%H:%M:%S.%f") |> binary_part(0, 12)

      name = level |> Atom.to_string() |> String.upcase() |> String.pad_trailing(5)
      fields = if fields == %{}, do: "", else: " " <> Encoder.object(config.redactor, fields)
      Console.write("#{clock} #{name} #{message}#{fields}")
    end
  end

  @doc "Whether events go to a server. False without a token, then they are printed to stderr."
  @spec sending?(t) :: boolean
  def sending?(%__MODULE__{client: name} \\ %__MODULE__{}), do: config(name).sending

  @doc "Whether events of this level are kept."
  @spec enabled?(t, level) :: boolean
  def enabled?(%__MODULE__{client: name} \\ %__MODULE__{}, level), do: @levels[level] >= config(name).level

  @doc """
  Waits until every event this process logged is delivered or dropped. False when the time (milliseconds) is over first.
  """
  @spec flush(t, timeout) :: boolean
  def flush(log_or_timeout \\ :infinity)
  def flush(%__MODULE__{} = log), do: flush(log, :infinity)
  def flush(timeout), do: flush(%__MODULE__{}, timeout)

  def flush(%__MODULE__{client: name}, timeout) do
    GenServer.call(name, :flush, timeout)
  catch
    :exit, {:timeout, _} -> false
    # Closed, or never started because there is no token.
    :exit, _ -> true
  end

  @doc """
  Sends what is queued, waiting at most `:close_timeout`, and ends the client. Later calls do nothing. Stopping the
  application does the same.
  """
  @spec close(t) :: :ok
  def close(%__MODULE__{client: name} \\ %__MODULE__{}) do
    GenServer.stop(name)
  catch
    :exit, _ -> :ok
  end

  defp config(name) do
    :persistent_term.get({__MODULE__, name}, %{
      base: %{},
      redactor: Redactor.new(true),
      level: 0,
      sending: false
    })
  end

  defp normal(level) when level in [:emergency, :alert, :critical], do: :fatal
  defp normal(:warning), do: :warn
  defp normal(:notice), do: :info
  defp normal(level), do: if(@levels[level], do: level, else: :info)

  defp text(message) when is_binary(message), do: message
  defp text(message) when is_list(message), do: IO.chardata_to_string(message)
  defp text(nil), do: ""
  defp text(message), do: if(String.Chars.impl_for(message), do: to_string(message), else: inspect(message))

  defp logger_metadata do
    case :logger.get_process_metadata() do
      :undefined -> %{}
      metadata -> fields(metadata)
    end
  end

  # OpenTelemetry puts its ids into the Logger metadata under these names.
  defp trace_ids(%{"otel_trace_id" => trace_id, "otel_span_id" => span_id} = fields) do
    fields
    |> Map.drop(["otel_trace_id", "otel_span_id", "otel_trace_flags"])
    |> Map.merge(%{"trace_id" => to_string(trace_id), "span_id" => to_string(span_id)})
  end

  defp trace_ids(fields), do: fields

  defp fields(%{__exception__: true} = error), do: %{"error" => error}
  defp fields(%_{} = struct), do: struct |> Map.from_struct() |> fields()

  defp fields(fields) when is_map(fields) or is_list(fields) do
    Map.new(fields, fn {key, value} -> {Encoder.key(key), value} end)
  rescue
    _ -> %{"value" => fields}
  end

  defp fields(value), do: %{"value" => value}
end
