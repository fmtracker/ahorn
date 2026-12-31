defmodule Ahorn.Indexer do
  @moduledoc "Keeps the index current: a pass over the links that are due every tick, or when woken."
  use GenServer
  require Logger
  alias Ahorn.{Index, State, Store}

  @tick :timer.seconds(30)
  @workers 4
  @full_per_tick 4
  @update_per_tick 100

  def tick, do: @tick
  def workers, do: @workers
  def full_per_tick, do: @full_per_tick
  def update_per_tick, do: @update_per_tick

  def start_link(_), do: GenServer.start_link(__MODULE__, nil, name: __MODULE__)

  @doc "Asks for a pass now, such as after a login. Nothing happens when another process indexes."
  def wake, do: GenServer.cast(__MODULE__, :wake)

  @impl true
  def init(_), do: {:ok, nil, {:continue, :pass}}

  @impl true
  def handle_continue(:pass, state) do
    # Every wake so far is for this pass.
    flush()
    unless State.get(:index_paused), do: pass()
    {:noreply, state, @tick}
  end

  @impl true
  def handle_cast(:wake, state), do: {:noreply, state, {:continue, :pass}}

  @impl true
  def handle_info(:timeout, state), do: {:noreply, state, {:continue, :pass}}
  def handle_info(_, state), do: {:noreply, state, @tick}

  defp flush do
    receive do
      {:"$gen_cast", :wake} -> flush()
    after
      0 -> :ok
    end
  end

  defp pass do
    started = System.monotonic_time(:microsecond)
    now = System.os_time(:second)

    full = Store.links_due_full(before: now - div(Index.full_every(), 1000), now: now, lim: @full_per_tick)
    update = Store.links_due_update(before: now - div(Index.update_every(), 1000), now: now, lim: @update_per_tick)
    State.count(:index_jobs, length(full) + length(update))

    (Enum.map(full, &{&1, :full}) ++ Enum.map(update, &{&1, :update}))
    |> Task.async_stream(&job/1,
      max_concurrency: @workers,
      ordered: false,
      timeout: :infinity
    )
    |> Stream.run()

    State.put(:index_pass, %{ended: System.os_time(:second), took: System.monotonic_time(:microsecond) - started})
  rescue
    error -> Logger.error("index pass err=#{Exception.message(error)}")
  end

  # The database going away must not take the indexer with it.
  defp job({link, work}) do
    Index.job_done(link, apply(Index, work, [link]))
  rescue
    error -> Logger.warning("record index job user=#{link.discord_user_id} err=#{Exception.message(error)}")
  end
end
