defmodule LensLogs.Console do
  @moduledoc false

  def warn(message), do: write("lens: " <> message)

  def write(line) do
    IO.puts(:stderr, line)
  catch
    # stderr is closed. There is no other place to tell.
    _, _ -> :ok
  end
end
