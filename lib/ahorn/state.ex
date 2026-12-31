defmodule Ahorn.State do
  @moduledoc """
  What this process counts and remembers about itself, in one ETS table: usage counters, sightings,
  server names, shard and indexer status, maintenance. Everything here is per process and lost on
  restart.
  """
  @table __MODULE__

  def init, do: :ets.new(@table, [:named_table, :public, read_concurrency: true, write_concurrency: :auto])

  def get(key, default \\ nil) do
    case :ets.lookup(@table, key) do
      [{_, value}] -> value
      [] -> default
    end
  end

  def put(key, value), do: :ets.insert(@table, {key, value})
  def delete(key), do: :ets.delete(@table, key)
  def count(key, n \\ 1), do: :ets.update_counter(@table, key, n, {key, 0})

  @doc "The entries whose key matches a match-spec pattern, such as `{:shard, :_}`."
  def all(pattern), do: :ets.select(@table, [{{pattern, :_}, [], [:"$_"]}])

  def delete_all(pattern), do: :ets.match_delete(@table, {pattern, :_})

  @doc "Deletes entries whose value, a time, is before `time`."
  def delete_before(pattern, time) do
    :ets.select_delete(@table, [{{pattern, :"$1"}, [{:<, :"$1", time}], [true]}])
  end
end
