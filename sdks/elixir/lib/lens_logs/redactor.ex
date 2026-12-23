defmodule LensLogs.Redactor do
  @moduledoc false
  # Decides by key whether a value is a secret.

  @typedoc "Extra keys in lower case, or `false` when redaction is off."
  @type t :: MapSet.t(String.t()) | false

  @spec new(boolean | [atom | String.t()]) :: t
  def new(false), do: false
  def new(keys) when is_list(keys), do: MapSet.new(keys, &String.downcase(to_string(&1)))
  def new(_true), do: MapSet.new()

  @doc "`:counter` means: looks like a secret but counts something, such as max_tokens."
  @spec check(t, String.t()) :: :keep | :redact | :counter
  def check(false, _key), do: :keep

  def check(extra, key) do
    key = String.downcase(key)

    cond do
      MapSet.member?(extra, key) -> :redact
      not secret?(key) -> :keep
      secret?(String.replace(key, ~r/tokens|token[-_]?(count|usage|limit|budget)/, "")) -> :redact
      true -> :counter
    end
  end

  defp secret?(key) do
    key =~
      ~r/password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card/
  end

  @doc "Whether the encoded value of a counter key is safe to send."
  @spec counter_allows?(binary) :: boolean
  def counter_allows?("[" <> _), do: false
  def counter_allows?("\"" <> _ = text), do: text =~ ~r/\A"[0-9]+(\.[0-9]+)?"\z/
  def counter_allows?(_), do: true
end
