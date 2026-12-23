defmodule LensLogs.DemoError do
  @moduledoc false
  defexception [:message, :cause]
end

defmodule LensLogs.Throws do
  @moduledoc false
  defstruct []

  defimpl String.Chars do
    def to_string(_), do: throw(:no)
  end
end
