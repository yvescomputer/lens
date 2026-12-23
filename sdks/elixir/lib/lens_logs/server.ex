defmodule LensLogs.Server do
  @moduledoc false
  # Owns the queue. A linked LensLogs.Sender does the slow work, so this process always answers at once.
  use GenServer

  alias LensLogs.Sender

  @max_batch_bytes 1_048_576
  # So that huge events cannot exhaust the host's memory.
  @max_queue_bytes 64 * 1_048_576

  def start_link(name, config), do: GenServer.start_link(__MODULE__, config, name: name)

  @impl true
  def init(config) do
    # terminate/2 must run when the supervisor stops us.
    Process.flag(:trap_exit, true)
    :logger.set_process_metadata(%{lens_logs_internal: true})

    {:ok,
     Map.merge(config, %{
       # {number, time, JSON}
       queue: :queue.new(),
       count: 0,
       bytes: 0,
       last: 0,
       flush_to: 0,
       dropped: 0,
       # The batch being sent: %{first, events, dropped}
       batch: nil,
       sender: start_sender(config),
       # {from, number}
       waiters: [],
       timer: nil,
       warned: MapSet.new()
     })}
  end

  defp start_sender(config), do: Sender.start_link(config.uri, config.token, config.retry_base)

  @impl true
  def handle_cast({:event, json}, state), do: {:noreply, state |> enqueue(json) |> advance()}

  @impl true
  def handle_call(:flush, from, state) do
    {:noreply, advance(%{state | flush_to: state.last, waiters: [{from, state.last} | state.waiters]})}
  end

  @impl true
  def handle_info(:tick, state), do: {:noreply, advance(%{state | timer: nil})}

  def handle_info(message, state), do: {:noreply, state |> settle(message) |> advance()}

  @impl true
  def terminate(_reason, state) do
    deadline = now() + state.close_timeout
    state = state |> absorb() |> drain(deadline)
    unless idle?(state), do: LensLogs.Console.warn("closed before every event was delivered")
    Process.exit(state.sender, :kill)
  end

  # Events that are still in the mailbox.
  defp absorb(state) do
    receive do
      {:"$gen_cast", {:event, json}} -> state |> enqueue(json) |> absorb()
    after
      0 -> state
    end
  end

  defp drain(state, deadline) do
    state = advance(%{state | flush_to: state.last})

    if idle?(state) do
      state
    else
      receive do
        {:sent, _, _} = message -> state |> settle(message) |> drain(deadline)
        {:EXIT, pid, _} = message when pid == state.sender -> state |> settle(message) |> drain(deadline)
      after
        max(0, deadline - now()) -> state
      end
    end
  end

  defp idle?(state), do: state.batch == nil and state.count == 0

  defp enqueue(state, json) do
    drop_oldest(%{
      state
      | queue: :queue.in({state.last + 1, now(), json}, state.queue),
        count: state.count + 1,
        bytes: state.bytes + byte_size(json),
        last: state.last + 1
    })
  end

  defp drop_oldest(%{count: count, bytes: bytes} = state)
       when count > state.max_queue or (bytes > @max_queue_bytes and count > 1) do
    {_, state} = pop(state)
    drop_oldest(%{state | dropped: state.dropped + 1})
  end

  defp drop_oldest(state), do: state

  defp pop(state) do
    {{:value, {_, _, json}}, queue} = :queue.out(state.queue)
    {json, %{state | queue: queue, count: state.count - 1, bytes: state.bytes - byte_size(json)}}
  end

  defp settle(%{batch: batch, sender: sender} = state, {:sent, sender, result}) when batch != nil do
    {dropped, state} =
      case result do
        :delivered ->
          {0, state}

        {:refused, status} ->
          text = "the server refused a batch with status #{status}, its events are dropped."
          {batch.dropped, warn_once(state, :refused, text <> " Check the token, dataset and URL.")}

        :lost ->
          text = "a batch could not be delivered after 5 tries, its events are dropped"
          {batch.dropped + batch.events, warn_once(state, :lost, text)}
      end

    %{state | batch: nil, dropped: state.dropped + dropped}
  end

  defp settle(%{sender: sender} = state, {:EXIT, sender, _reason}) do
    lost = if state.batch, do: state.batch.dropped + state.batch.events, else: 0
    %{state | sender: start_sender(state), batch: nil, dropped: state.dropped + lost}
  end

  defp settle(state, _other), do: state

  defp warn_once(state, kind, text) do
    unless kind in state.warned, do: LensLogs.Console.warn(text)
    %{state | warned: MapSet.put(state.warned, kind)}
  end

  # Ends finished flushes and sends the next batch when it is due.
  defp advance(state), do: state |> release() |> send_batch()

  defp release(%{waiters: []} = state), do: state

  defp release(state) do
    oldest =
      cond do
        state.batch -> state.batch.first
        state.count > 0 -> state.queue |> :queue.get() |> elem(0)
        true -> state.last + 1
      end

    {done, waiting} = Enum.split_with(state.waiters, fn {_, up_to} -> up_to < oldest end)
    for {from, _} <- done, do: GenServer.reply(from, true)
    %{state | waiters: waiting}
  end

  defp send_batch(%{batch: batch, count: count} = state) when batch != nil or count == 0, do: state

  defp send_batch(state) do
    {first, at, _} = :queue.get(state.queue)
    wait = at + state.flush_interval - now()

    cond do
      state.count >= state.max_batch_events or state.bytes >= @max_batch_bytes or first <= state.flush_to or
          wait <= 0 ->
        {lines, events, state} = take(state, [], 0, 0)
        report = if state.dropped > 0, do: [state.dropped_event.(state.dropped), ?\n], else: []
        send(state.sender, {:send, [report | lines]})
        %{state | batch: %{first: first, events: events, dropped: state.dropped}, dropped: 0}

      state.timer == nil ->
        %{state | timer: Process.send_after(self(), :tick, wait)}

      true ->
        state
    end
  end

  defp take(state, lines, events, size) do
    with true <- state.count > 0 and events < state.max_batch_events,
         {_, _, json} = :queue.get(state.queue),
         size = size + byte_size(json) + 1,
         true <- events == 0 or size <= @max_batch_bytes do
      {json, state} = pop(state)
      take(state, [[json, ?\n] | lines], events + 1, size)
    else
      false -> {Enum.reverse(lines), events, state}
    end
  end

  defp now, do: System.monotonic_time(:millisecond)
end
