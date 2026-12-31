defmodule Ahorn.CacheTest do
  use ExUnit.Case, async: true
  alias Ahorn.Cache

  setup context do
    start_supervised!({Cache, name: context.test, max: 20})
    %{cache: context.test}
  end

  test "keeps an answer for its lifetime", %{cache: cache} do
    assert Cache.fetch(cache, :a, fn -> {:ok, 1, 40} end) == {:ok, 1}
    assert Cache.fetch(cache, :a, fn -> {:ok, 2, 40} end) == {:ok, 1}
    Process.sleep(50)
    assert Cache.fetch(cache, :a, fn -> {:ok, 3, 40} end) == {:ok, 3}
    assert %{entries: 1, hits: 1, misses: 2} = Cache.stats(cache)
    assert Cache.clear(cache) == 1
    assert Cache.size(cache) == 0
  end

  test "shares one load, and its error, among everyone asking meanwhile", %{cache: cache} do
    test = self()

    ask = fn result ->
      Task.async(fn ->
        Cache.fetch(cache, :a, fn ->
          send(test, {:loading, self()})
          receive do: (:go -> result)
        end)
      end)
    end

    for result <- [{:error, :down}, {:ok, 1, 1000}] do
      tasks = for _ <- 1..5, do: ask.(result)
      assert_receive {:loading, loader}
      refute_receive {:loading, _}, 30
      send(loader, :go)
      assert tasks |> Task.await_many() |> Enum.uniq() |> length() == 1
    end

    assert Cache.fetch(cache, :a, fn -> flunk("kept") end) == {:ok, 1}
  end

  test "hands the load over when the loader dies or crashes", %{cache: cache} do
    test = self()

    {loader, _} =
      spawn_monitor(fn ->
        Cache.fetch(cache, :a, fn ->
          send(test, :loading)
          Process.sleep(:infinity)
        end)
      end)

    assert_receive :loading
    waiting = Task.async(fn -> Cache.fetch(cache, :a, fn -> {:ok, :second, 1000} end) end)
    Process.sleep(20)
    Process.exit(loader, :kill)
    assert Task.await(waiting) == {:ok, :second}

    assert_raise RuntimeError, fn -> Cache.fetch(cache, :b, fn -> raise "no" end) end
    assert Cache.fetch(cache, :b, fn -> {:ok, 1, 1000} end) == {:ok, 1}
  end

  test "drops the least recently used beyond its size", %{cache: cache} do
    for n <- 1..20, do: Cache.fetch(cache, n, fn -> {:ok, n, 60_000} end)
    Process.sleep(1100)
    Cache.fetch(cache, 1, fn -> flunk("kept") end)
    Cache.fetch(cache, 21, fn -> {:ok, 21, 60_000} end)
    # Dropping is asynchronous; this call comes after it.
    :sys.get_state(cache)
    assert Cache.size(cache) <= 20
    assert Cache.fetch(cache, 1, fn -> flunk("used last") end) == {:ok, 1}
  end
end
