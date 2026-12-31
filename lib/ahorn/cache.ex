defmodule Ahorn.Cache do
  @moduledoc """
  A bounded cache with a lifetime per entry and single-flight loading: callers asking for the same
  missing key at once share one load. Hits read ETS directly; the server only arbitrates loads, so
  a slow load never holds up another key.
  """
  use GenServer

  @sweep_every :timer.minutes(1)

  def child_spec(opts), do: %{id: opts[:name], start: {__MODULE__, :start_link, [opts]}}

  def start_link(opts), do: GenServer.start_link(__MODULE__, opts, name: opts[:name])

  @doc """
  The value of `key`, from the cache or from `load`, which returns `{:ok, value, ttl_ms}` or
  `{:error, reason}`. Errors go to everyone waiting and are not kept. `load` runs in the caller;
  when the caller dies, whoever waits next loads instead.
  """
  def fetch(cache, key, load) do
    case lookup(cache, key) do
      {:ok, value} ->
        count(cache, 2)
        {:ok, value}

      :miss ->
        count(cache, 3)

        case GenServer.call(cache, {:claim, key}, :infinity) do
          :load -> run(cache, key, load)
          {:done, result} -> result
        end
    end
  end

  defp run(cache, key, load) do
    case load.() do
      {:ok, value, ttl} ->
        now = now()
        :ets.insert(cache, {key, value, now + ttl, now})
        GenServer.cast(cache, {:loaded, key, self(), {:ok, value}})
        {:ok, value}

      {:error, _} = error ->
        GenServer.cast(cache, {:loaded, key, self(), error})
        error
    end
  catch
    kind, reason ->
      GenServer.cast(cache, {:abandoned, key, self()})
      :erlang.raise(kind, reason, __STACKTRACE__)
  end

  defp lookup(cache, key) do
    now = now()

    case :ets.lookup(cache, key) do
      [{_, value, expires, used}] when expires > now ->
        # To the second: recency only picks what to drop, and most hits then write nothing.
        if now - used > 1000, do: :ets.update_element(cache, key, {4, now})
        {:ok, value}

      _ ->
        :miss
    end
  end

  def size(cache), do: :ets.info(cache, :size) - 1

  def stats(cache) do
    [{_, hits, misses}] = :ets.lookup(cache, :"$stats")
    %{entries: size(cache), hits: hits, misses: misses}
  end

  @doc "Drops every entry and says how many there were."
  def clear(cache), do: GenServer.call(cache, :clear)

  defp count(cache, position), do: :ets.update_counter(cache, :"$stats", {position, 1})
  defp now, do: System.monotonic_time(:millisecond)

  @impl true
  def init(opts) do
    table =
      :ets.new(opts[:name], [:named_table, :public, read_concurrency: true, write_concurrency: :auto])

    :ets.insert(table, {:"$stats", 0, 0})
    Process.send_after(self(), :sweep, @sweep_every)
    # loads: key => {loader pid, monitor, waiting callers}
    {:ok, %{table: table, max: opts[:max], loads: %{}}}
  end

  @impl true
  def handle_call({:claim, key}, {pid, _} = from, state) do
    case state.loads do
      %{^key => {loader, ref, waiting}} ->
        {:noreply, put_in(state.loads[key], {loader, ref, [from | waiting]})}

      _ ->
        # It may have been stored between the caller's miss and now.
        case lookup(state.table, key) do
          {:ok, value} -> {:reply, {:done, {:ok, value}}, state}
          :miss -> {:reply, :load, claim(state, key, pid, [])}
        end
    end
  end

  def handle_call(:clear, _from, state) do
    n = size(state.table)
    delete_entries(state.table, [])
    {:reply, n, state}
  end

  @impl true
  def handle_cast({:loaded, key, pid, result}, state) do
    case state.loads do
      %{^key => {^pid, ref, waiting}} ->
        Process.demonitor(ref, [:flush])
        if size(state.table) > state.max, do: evict(state)
        Enum.each(waiting, &GenServer.reply(&1, {:done, result}))
        {:noreply, %{state | loads: Map.delete(state.loads, key)}}

      _ ->
        {:noreply, state}
    end
  end

  def handle_cast({:abandoned, key, pid}, state) do
    case state.loads do
      %{^key => {^pid, ref, _}} ->
        Process.demonitor(ref, [:flush])
        {:noreply, hand_over(state, key)}

      _ ->
        {:noreply, state}
    end
  end

  @impl true
  def handle_info({:DOWN, ref, :process, _, _}, state) do
    case Enum.find(state.loads, fn {_, {_, r, _}} -> r == ref end) do
      {key, _} -> {:noreply, hand_over(state, key)}
      nil -> {:noreply, state}
    end
  end

  def handle_info(:sweep, state) do
    delete_entries(state.table, [{:"=<", :"$1", now()}])
    Process.send_after(self(), :sweep, @sweep_every)
    {:noreply, state}
  end

  defp claim(state, key, pid, waiting) do
    put_in(state.loads[key], {pid, Process.monitor(pid), waiting})
  end

  defp hand_over(state, key) do
    {_, _, waiting} = state.loads[key]

    case Enum.reverse(waiting) do
      [] ->
        %{state | loads: Map.delete(state.loads, key)}

      [{pid, _} = next | rest] ->
        GenServer.reply(next, :load)
        claim(state, key, pid, Enum.reverse(rest))
    end
  end

  # Drops the least recently used tenth at once, so a full cache does not scan on every store.
  defp evict(state) do
    keys = :ets.select(state.table, [{{:"$1", :_, :_, :"$2"}, [], [{{:"$2", :"$1"}}]}])
    drop = length(keys) - state.max + div(state.max, 10)
    keys |> Enum.sort() |> Enum.take(drop) |> Enum.each(fn {_, key} -> :ets.delete(state.table, key) end)
  end

  defp delete_entries(table, guards) do
    :ets.select_delete(table, [{{:_, :_, :"$1", :_}, guards, [true]}])
  end
end
