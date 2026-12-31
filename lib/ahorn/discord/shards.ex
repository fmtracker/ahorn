defmodule Ahorn.Discord.Shards do
  @moduledoc """
  Runs this process's gateway shards: those of DISCORD_SHARD_IDS, or as many as Discord recommends,
  started again with a new count when Discord asks for more. It also spaces out identifies, of which
  Discord takes `max_concurrency` every five seconds.
  """
  use GenServer
  require Logger
  alias Ahorn.{Discord, State}
  alias Ahorn.Discord.Gateway

  @identify_every 5_100

  def start_link(_), do: GenServer.start_link(__MODULE__, nil, name: __MODULE__)

  @doc "How many milliseconds a shard has to wait before it identifies."
  def identify_wait(shard), do: GenServer.call(__MODULE__, {:identify_wait, shard})

  @doc "Every shard of this process, with whether it is ready and its heartbeat's round trip."
  def status,
    do: for({{:shard, id}, info} <- State.all({:shard, :_}), do: Map.put(info, :id, id)) |> Enum.sort_by(& &1.id)

  @doc "Sends a presence to every connected shard; a shard gets it when it is ready otherwise."
  def send_presence(data) do
    for %{ready: true, pid: pid} <- status(), do: Gateway.send_presence(pid, data)
    :ok
  end

  @impl true
  def init(_) do
    Process.flag(:trap_exit, true)
    {:ok, %{url: nil, buckets: %{}, concurrency: 1, supervisor: nil}, {:continue, :start}}
  end

  @impl true
  def handle_continue(:start, state) do
    case Discord.gateway() do
      {:ok, %{"url" => url, "shards" => recommended, "session_start_limit" => limit}} ->
        {ids, total} = Ahorn.Config.get(:shards) || {Enum.to_list(0..(recommended - 1)), recommended}
        State.delete_all({:shard, :_})

        shards =
          for id <- ids do
            Supervisor.child_spec({Gateway, %{id: id, total: total, url: url}}, id: id)
          end

        {:ok, supervisor} = Supervisor.start_link(shards, strategy: :one_for_one, max_restarts: 10, max_seconds: 60)
        {:noreply, %{state | url: url, concurrency: limit["max_concurrency"], supervisor: supervisor}}

      {:error, error} ->
        {:stop, error, state}
    end
  end

  @impl true
  def handle_call({:identify_wait, shard}, _from, state) do
    bucket = rem(shard, state.concurrency)
    now = System.monotonic_time(:millisecond)
    at = max(now, Map.get(state.buckets, bucket, now))
    {:reply, at - now, put_in(state.buckets[bucket], at + @identify_every)}
  end

  @impl true
  def handle_cast(:reshard, %{supervisor: supervisor} = state) when supervisor != nil do
    if Ahorn.Config.get(:shards) do
      Logger.error("Discord asks for more shards than DISCORD_SHARD_COUNT")
      System.stop(1)
      {:noreply, state}
    else
      Logger.warning("Discord asks for more shards: starting them all again")
      # Not from a shard's own call: stopping it here cannot wait on itself.
      Supervisor.stop(supervisor)
      {:noreply, %{state | supervisor: nil}, {:continue, :start}}
    end
  end

  # Another shard asked already.
  def handle_cast(:reshard, state), do: {:noreply, state}

  @impl true
  def handle_info({:EXIT, pid, reason}, %{supervisor: pid} = state), do: {:stop, reason, state}
  def handle_info(_, state), do: {:noreply, state}
end
