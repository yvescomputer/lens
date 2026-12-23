defmodule LensLogs.Encoder do
  @moduledoc false
  # Turns events into JSON.

  alias LensLogs.Redactor

  @max_string 65_536
  @cut_string 65_000
  @max_depth 10
  @max_causes 5
  @max_event_bytes 1_000_000
  # So that a huge term cannot block the application.
  @max_values 50_000
  @redacted ~s("[redacted]")

  @doc "Encodes an event. `fields` has string keys, `time` is in microseconds since the epoch."
  @spec event(Redactor.t(), integer, atom, String.t(), %{String.t() => term}) :: binary
  def event(redactor, time, level, message, fields) do
    head = [
      ~s({"_id":"),
      id(time),
      ~s(","_time":"),
      time |> DateTime.from_unix!(:microsecond) |> DateTime.to_iso8601(),
      ~s(","level":"),
      Atom.to_string(level),
      ~s(","message":),
      value(message, redactor, 1)
    ]

    json = IO.iodata_to_binary([head, members(fields, redactor), ?}])

    if byte_size(json) <= @max_event_bytes do
      json
    else
      kept =
        for key <- ~w(service env trace_id span_id),
            v = fields[key],
            is_binary(v) or is_number(v),
            do: {key, v}

      rest = kept ++ [{"lens_truncated", true}, {"lens_bytes", byte_size(json)}]
      IO.iodata_to_binary([head, members(rest, redactor), ?}])
    end
  end

  @doc "The fields as a JSON object, for the console."
  @spec object(Redactor.t(), %{String.t() => term}) :: binary
  def object(redactor, fields) do
    case IO.iodata_to_binary(members(fields, redactor)) do
      "" -> "{}"
      "," <> members -> "{" <> members <> "}"
    end
  end

  # 32 hex characters: milliseconds since the epoch, then 80 random bits.
  defp id(time) do
    Base.encode16(<<div(time, 1000)::48, :crypto.strong_rand_bytes(10)::binary>>, case: :lower)
  end

  defp members(fields, redactor) do
    written =
      for {key, value} <- fields do
        name = if key in ~w(_id _time level message), do: "field_" <> key, else: key
        [?,, member(name, value, redactor, 1)]
      end

    Process.delete(__MODULE__)
    written
  end

  # `depth` is the depth of the object that holds the member.
  defp member(name, value, redactor, depth) do
    encoded =
      case Redactor.check(redactor, name) do
        :redact ->
          @redacted

        :keep ->
          value(value, redactor, depth)

        :counter ->
          json = IO.iodata_to_binary(value(value, redactor, depth))
          if Redactor.counter_allows?(json), do: json, else: @redacted
      end

    [string(name), ?:, encoded]
  end

  # The protocols and functions of other modules can raise, throw or exit. That costs only the value.
  defp value(value, redactor, depth) do
    write(value, redactor, depth)
  catch
    _kind, _reason -> ~s("[unserializable]")
  end

  defp write(nil, _, _), do: "null"
  defp write(value, _, _) when is_boolean(value), do: Atom.to_string(value)
  defp write(value, _, _) when is_atom(value), do: string(Atom.to_string(value))
  defp write(value, _, _) when is_binary(value), do: string(value)

  defp write(value, _, _) when is_integer(value) do
    digits = Integer.to_string(value)
    if value in -0x8000000000000000..0xFFFFFFFFFFFFFFFF, do: digits, else: [?", digits, ?"]
  end

  defp write(value, _, _) when is_float(value), do: :erlang.float_to_binary(value, [:short])
  defp write([], _, _), do: "[]"

  defp write(value, redactor, depth) when is_list(value) do
    if Keyword.keyword?(value) do
      container(depth, fn -> map(value, redactor, depth + 1) end)
    else
      container(depth, fn -> list(value, redactor, depth + 1) end)
    end
  end

  # Not inspect(), because a tuple can hold a map with secrets.
  defp write(value, redactor, depth) when is_tuple(value) do
    container(depth, fn -> list(Tuple.to_list(value), redactor, depth + 1) end)
  end

  defp write(%DateTime{} = value, _, _) do
    string(
      value
      |> DateTime.to_unix(:microsecond)
      |> DateTime.from_unix!(:microsecond)
      |> DateTime.to_iso8601()
    )
  end

  defp write(%MapSet{} = value, redactor, depth), do: write(MapSet.to_list(value), redactor, depth)

  defp write(%URI{userinfo: info} = value, _, _) when is_binary(info) do
    string(URI.to_string(%{value | userinfo: "xxxxx"}))
  end

  defp write(%{__exception__: true} = value, redactor, depth), do: error(value, redactor, depth, 0)

  defp write(%module{} = value, redactor, depth) do
    if String.Chars.impl_for(value) do
      string(to_string(value))
    else
      container(depth, fn -> value |> struct_fields(module) |> map(redactor, depth + 1) end)
    end
  end

  defp write(value, redactor, depth) when is_map(value) do
    container(depth, fn -> map(value, redactor, depth + 1) end)
  end

  defp write(value, _, _), do: string(inspect(value))

  # Ecto schemas say themselves which fields are secret.
  defp struct_fields(value, module) do
    hidden = if function_exported?(module, :__schema__, 1), do: module.__schema__(:redact_fields), else: []
    value |> Map.from_struct() |> Map.drop([:__meta__ | hidden])
  end

  defp container(depth, _write) when depth >= @max_depth, do: ~s("[too deep]")
  defp container(_depth, write), do: write.()

  defp map(entries, redactor, depth) do
    [?{, each(entries, fn {k, v}, limit -> member(key(k), limit || v, redactor, depth) end), ?}]
  end

  defp list(items, redactor, depth) do
    [?[, each(items, &value(&2 || &1, redactor, depth)), ?]]
  end

  # Writes the items until the event has too many values. Then "[too big]" takes the place of one and ends the list.
  # The count is in the process dictionary, because it goes across the whole nested term.
  defp each(items, write) do
    items
    |> Enum.reduce_while([], fn item, written ->
      count = Process.get(__MODULE__, 0) + 1
      Process.put(__MODULE__, count)

      if count > @max_values,
        do: {:halt, [write.(item, "[too big]") | written]},
        else: {:cont, [write.(item, nil) | written]}
    end)
    |> Enum.reverse()
    |> Enum.intersperse(?,)
  end

  @doc "Any term as a field name."
  @spec key(term) :: String.t()
  def key(key) when is_binary(key), do: key
  def key(key) when is_atom(key), do: Atom.to_string(key)
  def key(key), do: inspect(key)

  defp error(exception, redactor, depth, causes) do
    container(depth, fn ->
      # Elixir has no standard place for a cause. These are the usual ones.
      cause = Enum.find_value([:cause, :reason, :original], &exception_in(exception, &1))

      [
        ~s({"type":),
        string(inspect(exception.__struct__)),
        ~s(,"message":),
        string(Exception.message(exception)),
        if(cause && causes < @max_causes,
          do: [~s(,"cause":), error(cause, redactor, depth + 1, causes + 1)],
          else: []
        ),
        ?}
      ]
    end)
  end

  defp exception_in(exception, key) do
    case exception do
      %{^key => %{__exception__: true} = cause} -> cause
      _ -> nil
    end
  end

  defp string(text) do
    cond do
      not String.valid?(text) ->
        [?", "[", Integer.to_string(byte_size(text)), " bytes]", ?"]

      byte_size(text) > @max_string ->
        [?", escape(cut(text, @cut_string)), "... [cut, ", Integer.to_string(byte_size(text)), " bytes]", ?"]

      true ->
        [?", escape(text), ?"]
    end
  end

  # The longest prefix of whole characters.
  defp cut(text, size) do
    case text do
      <<_::binary-size(size), 0b10::2, _::bitstring>> -> cut(text, size - 1)
      <<prefix::binary-size(size), _::binary>> -> prefix
    end
  end

  defp escape(text), do: escape(text, text, 0, 0)

  # Copies runs of plain bytes as sub-binaries.
  defp escape(<<c, rest::binary>>, all, from, length) when c >= 32 and c != ?" and c != ?\\ do
    escape(rest, all, from, length + 1)
  end

  defp escape(<<c, rest::binary>>, all, from, length) do
    [binary_part(all, from, length), escaped(c) | escape(rest, all, from + length + 1, 0)]
  end

  defp escape(<<>>, all, from, length), do: [binary_part(all, from, length)]

  defp escaped(?"), do: ~S(\")
  defp escaped(?\\), do: ~S(\\)
  defp escaped(?\n), do: ~S(\n)
  defp escaped(?\r), do: ~S(\r)
  defp escaped(?\t), do: ~S(\t)
  defp escaped(c), do: ["\\u00", Base.encode16(<<c>>, case: :lower)]
end
