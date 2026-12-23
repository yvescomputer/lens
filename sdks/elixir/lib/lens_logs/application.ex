defmodule LensLogs.Application do
  @moduledoc false
  use Application

  @impl true
  def start(_type, _args) do
    options = Application.get_all_env(:lens_logs)

    # Scripts end without stopping the applications. Releases and `mix run --no-halt` stop them, and that flushes too.
    System.at_exit(fn _status -> LensLogs.flush(options[:close_timeout] || 5_000) end)
    Supervisor.start_link([{LensLogs, options}], strategy: :one_for_one, name: LensLogs.Supervisor)
  end
end
