defmodule Ahorn.Index do
  @moduledoc """
  The play index behind Who Knows. femme has no "plays of user X for artist Y", so ahorn keeps every
  linked user's counts locally. A full rebuild reads their exact all-time top lists; in between, new
  plays are counted from their history. The daily rebuild corrects what history cannot see, such as
  corrections.

  Work on a user runs in a process of its own, registered in Ahorn.Indexing, so one process never
  indexes a user twice at once and others can wait for it. Two ahorn processes still may: rebuilds
  are idempotent, and updates compare and swap the cursor.
  """
  require Logger
  import Ahorn.Reads, only: [get!: 1, together: 1]
  alias Ahorn.{Femme, Kind, State, Store}

  @full_every :timer.hours(24)
  @update_every :timer.minutes(15)
  # A viewer's own counts are brought up to date when older, in seconds.
  @fresh_for 60
  # How long a command waits for a first index, large libraries included, and for an update.
  @fresh_first :timer.seconds(45)
  @fresh_update :timer.seconds(5)
  @page 200
  # Concurrent top-list pages per rebuild.
  @page_fetch 4
  # Per kind; only guards against paging without end.
  @max_items 200_000
  # Further behind than this, a full rebuild is cheaper.
  @history_pages 10
  @retry_max 6 * 3600

  def full_every, do: @full_every
  def update_every, do: @update_every
  def page_fetch, do: @page_fetch

  @doc """
  Rebuilds a user's counts from their all-time top lists. Returns `:ok` or `{:error, reason}`, where
  reason is `:busy`, `:revoked`, `:link_changed`, `:timeout` or an exception.
  """
  def full(link, timeout \\ :infinity), do: work(link, &full_index/1, timeout)

  @doc "Counts the plays since the last one counted. Returns what `full/2` does."
  def update(link, timeout \\ :infinity), do: work(link, &update_index/1, timeout)

  defp work(link, fun, timeout) do
    task =
      Task.Supervisor.async_nolink(Ahorn.Tasks, fn ->
        case Registry.register(Ahorn.Indexing, link.discord_user_id, nil) do
          {:ok, _} ->
            try do
              fun.(link)
            rescue
              error -> {:error, error}
            catch
              reason -> {:error, reason}
            end

          {:error, _} ->
            {:error, :busy}
        end
      end)

    case Task.yield(task, timeout) || Task.shutdown(task, :brutal_kill) do
      {:ok, result} -> result
      {:exit, reason} -> {:error, reason}
      nil -> {:error, :timeout}
    end
  end

  @doc "The users being indexed in this process."
  def running, do: Registry.select(Ahorn.Indexing, [{{:"$1", :_, :_}, [], [:"$1"]}])
  def running?(user_id), do: Registry.lookup(Ahorn.Indexing, user_id) != []

  @doc "Brings a viewer's own counts up to date before they are shown, best effort."
  def freshen(link) do
    cond do
      link.indexed_at == 0 -> freshen(link, &full/2, @fresh_first)
      System.os_time(:second) - link.updated_at > @fresh_for -> freshen(link, &update/2, @fresh_update)
      true -> :ok
    end
  end

  defp freshen(link, work, timeout) do
    case work.(link, timeout) do
      # The indexer is on it already, such as right after /login: wait for it rather than answer
      # without the viewer's plays.
      {:error, :busy} -> wait(link.discord_user_id, timeout)
      result -> log(link, result)
    end

    :ok
  end

  defp wait(user_id, timeout) do
    with [{pid, _}] <- Registry.lookup(Ahorn.Indexing, user_id) do
      ref = Process.monitor(pid)

      receive do
        {:DOWN, ^ref, _, _, _} -> :ok
      after
        timeout -> Process.demonitor(ref, [:flush])
      end
    end
  end

  # Not failures: work already done elsewhere, a link that is gone or changed.
  @doc "Whether a result is a real failure, worth logging and backing off from."
  def failure?(result), do: result not in [:ok, {:error, :busy}, {:error, :revoked}, {:error, :link_changed}]

  def describe(error) when is_exception(error), do: Exception.message(error)
  def describe(reason), do: inspect(reason)

  @doc "Counts and logs a failed result."
  def log(link, result) do
    if failure?(result) do
      {:error, reason} = result
      State.count(:index_failed)
      Logger.warning("index user user=#{link.discord_user_id} err=#{describe(reason)}")
    end
  end

  @doc """
  Logs an indexer job's failure and backs the link off, a minute doubling per failure in a row, so
  links that keep failing do not take the queue's first places on every pass.
  """
  def job_done(link, result) do
    log(link, result)

    if failure?(result) do
      Store.index_failed(
        retry_at: System.os_time(:second) + retry_delay(link.index_failures),
        discord_user_id: link.discord_user_id,
        access_token: link.access_token
      )
    end
  end

  def retry_delay(failures), do: min(60 * 2 ** min(failures, 9), @retry_max)

  # Full rebuilds.

  defp full_index(link) do
    api = %Femme{token: link.access_token}
    me = account(api, link)
    # The total and the newest play before reading the lists; later plays are counted by updates.
    profile = get!(Femme.profile(api, me.username))
    newest = List.first(get!(Femme.history(api, me.username, limit: 1))["scrobbles"])
    items = all_top(api, me.username)

    changed =
      Store.tx(fn ->
        # Every index writer locks in the same order: the link row, then items, then plays. The
        # link row also serializes rebuilds of one user across processes.
        indexed =
          Store.set_indexed(
            indexed_at: System.os_time(:second),
            cursor_at: (newest && newest["listened_at"]) || 0,
            cursor_id: (newest && newest["id"]) || 0,
            is_private: me.is_private,
            play_total: profile["plays"],
            discord_user_id: link.discord_user_id,
            access_token: link.access_token
          )

        # Unlinked or linked again meanwhile; the new link gets its own rebuild.
        if indexed == 0, do: Store.rollback(:link_changed)

        Store.name_items(for {kind, id, name, artist, _} <- items, do: {kind, id, name, artist})
        Store.delete_plays(discord_user_id: link.discord_user_id)

        Store.insert_plays(
          discord_user_id: link.discord_user_id,
          kinds: Enum.map(items, &elem(&1, 0)),
          item_ids: Enum.map(items, &elem(&1, 1)),
          counts: Enum.map(items, &elem(&1, 4))
        )
      end)

    with {:ok, _} <- changed, do: :ok
  end

  # Whose a link's token is, as femme says now. A token femme no longer knows drops the link, and its
  # index by cascade. A token that may read but not tell whose it is keeps what the link knows.
  defp account(api, link), do: account_of(Femme.me(api), link)

  defp account_of({:ok, me}, _), do: %{username: me["username"], is_private: me["is_private"] || false}

  defp account_of({:error, error}, link) do
    cond do
      Femme.unauthorized?(error) ->
        Store.delete_link_with_token(discord_user_id: link.discord_user_id, access_token: link.access_token)
        Logger.info("dropped revoked link user=#{link.discord_user_id}")
        throw(:revoked)

      Femme.forbidden?(error) ->
        %{username: link.fm_username, is_private: link.is_private}

      true ->
        raise error
    end
  end

  # Every artist, album and track a user has played, as `{kind number, id, name, artist, plays}`.
  # femme's summary says how many there are, so the pages are fetched a few at a time; femme orders
  # them with a unique tiebreak, so offsets neither skip nor repeat entries. Without the summary it
  # pages until a short page.
  defp all_top(api, user) do
    lists =
      case Femme.summary(api, user) do
        {:ok, summary} ->
          for kind <- Kind.indexed(), offset <- offsets(summary[Kind.plural(kind)] || 0), do: {kind, offset}

        {:error, _} ->
          Enum.map(Kind.indexed(), &{&1, :all})
      end

    lists
    |> Task.async_stream(
      fn
        {kind, :all} -> {kind, pages(api, user, kind, 0)}
        {kind, offset} -> {kind, top_page(api, user, kind, offset)}
      end,
      max_concurrency: @page_fetch,
      timeout: :infinity
    )
    |> Enum.flat_map(fn {:ok, {kind, result}} ->
      for item <- get!(result), id = item["id"], id not in [nil, 0] do
        {Kind.number(kind), id, item["name"], item["artist"] || "", item["plays"]}
      end
    end)
    # An entry can repeat when ranks shift between pages.
    |> Enum.uniq_by(fn {kind, id, _, _, _} -> {kind, id} end)
  end

  defp offsets(0), do: []
  defp offsets(count), do: Enum.to_list(0..(min(count, @max_items) - 1)//@page)

  defp top_page(api, user, kind, offset),
    do: Femme.top(api, user, Kind.plural(kind), limit: @page, offset: offset)

  defp pages(_, _, _, offset) when offset >= @max_items, do: {:ok, []}

  defp pages(api, user, kind, offset) do
    with {:ok, items} when length(items) == @page <- top_page(api, user, kind, offset),
         {:ok, rest} <- pages(api, user, kind, offset + @page),
         do: {:ok, items ++ rest}
  end

  # Updates.

  defp update_index(link) do
    api = %Femme{token: link.access_token}
    # The privacy setting on every update, not only daily: a profile made private leaves other
    # people's lists within minutes. femme's total before the history: plays arriving after it can
    # only make the new ones more, not fewer.
    [me, profile] = together([fn -> Femme.me(api) end, fn -> Femme.profile(api, link.fm_username) end])
    me = account_of(me, link)
    who = [discord_user_id: link.discord_user_id, access_token: link.access_token]
    if me.is_private != link.is_private, do: Store.set_private([is_private: me.is_private] ++ who)
    profile = get!(profile)
    fresh = new_plays(api, link)

    case {stale(link, profile["plays"], fresh), fresh} do
      {nil, []} ->
        Store.touch_updated(discord_user_id: link.discord_user_id, updated_at: System.os_time(:second))

      {nil, [newest | _]} ->
        {names, counts} = tally(fresh)

        {:ok, _} =
          Store.tx(fn ->
            moved =
              Store.advance_cursor(
                [
                  new_at: newest["listened_at"],
                  new_id: newest["id"],
                  updated_at: System.os_time(:second),
                  added: length(fresh),
                  old_at: link.cursor_at,
                  old_id: link.cursor_id
                ] ++ who
              )

            # Otherwise someone else counted them, or the link changed.
            if moved > 0 do
              Store.name_items(names)
              Store.add_plays([discord_user_id: link.discord_user_id] ++ counts)
            end
          end)

        :ok

      {why, _} ->
        Logger.info("rebuilding index user=#{link.discord_user_id} why=#{why}")
        full_index(link)
    end
  end

  # The plays newer than the cursor, newest first, or :too_far when it is further back than
  # @history_pages.
  defp new_plays(api, link, before \\ nil, pages \\ @history_pages, fresh \\ [])
  defp new_plays(_, _, _, 0, _), do: :too_far

  defp new_plays(api, link, before, pages, fresh) do
    history = get!(Femme.history(api, link.fm_username, limit: @page, before: before))
    plays = history["scrobbles"]
    # The cursor play itself, or anything older if it was deleted, ends the new ones.
    new = Enum.take_while(plays, &(&1["id"] != link.cursor_id and &1["listened_at"] >= link.cursor_at))
    fresh = fresh ++ new

    if length(new) < length(plays) or history["next"] in [nil, ""],
      do: fresh,
      else: new_plays(api, link, history["next"], pages - 1, fresh)
  end

  @doc """
  Why updating from history is not enough, or nil when it is. Updates only see plays newer than the
  cursor; femme's total also counts plays synced or imported with past dates, and drops deleted ones.
  """
  def stale(_, _, :too_far), do: "too far behind"

  def stale(link, total, fresh) do
    unseen = total - link.play_total - length(fresh)

    cond do
      unseen > 0 -> "femme has #{unseen} plays the index cannot see, such as synced or imported ones"
      total < link.play_total -> "#{link.play_total - total} plays were deleted"
      true -> nil
    end
  end

  @doc "The items plays name, and the counts to add: one row per item, in key order."
  def tally(plays) do
    items =
      Enum.flat_map(plays, fn play ->
        artist = play["artist"]
        track = play["track"]
        album = play["album"]

        [
          {0, artist["id"], artist["name"], ""},
          {2, track["id"], track["title"], artist["name"]},
          album && {1, album["id"], album["title"], artist["name"]}
        ]
      end)
      # Without an ID femme has not identified it; one shared row would mix them all up.
      |> Enum.filter(fn item -> item && elem(item, 1) not in [nil, 0] end)

    # History is newest first, so the newest name of an item wins.
    names = items |> Enum.uniq_by(&{elem(&1, 0), elem(&1, 1)}) |> Enum.sort()
    counts = Enum.frequencies_by(items, &{elem(&1, 0), elem(&1, 1)})

    {names,
     kinds: Enum.map(names, &elem(&1, 0)),
     item_ids: Enum.map(names, &elem(&1, 1)),
     counts: Enum.map(names, &counts[{elem(&1, 0), elem(&1, 1)}])}
  end

  # Items femme joined into others.

  @doc """
  Puts right an index item femme no longer has. femme joins an artist that is there under several
  names into one, for everyone: the old ID answers with the new one, the old artist's albums and
  tracks move over, and those of a title both had are merged and their old IDs go. Nobody's play
  total changes, so updates cannot tell; ahorn notices when femme answers for an item it asked about.

  `into` is `{id, name}` of the artist it is now, or nil when it was merged away. Counts of a joined
  artist move to the new ID at once, so Who Knows stays right; everyone who counted it is rebuilt,
  which fixes their albums and tracks too. Best effort: the daily rebuild catches what this misses.
  """
  def retire(kind, id, into) do
    # On its own, so the asker leaving does not stop it halfway.
    task = Task.Supervisor.async_nolink(Ahorn.Tasks, fn -> retire_item(Kind.number(kind), id, into) end)

    case Task.yield(task, :infinity) do
      {:ok, {:ok, 0}} ->
        :ok

      {:ok, {:ok, queued}} ->
        Logger.info("femme joined an item kind=#{kind} id=#{id} into=#{inspect(into)} rebuilding=#{queued}")
        Ahorn.Indexer.wake()

      {_, reason} ->
        Logger.warning("retire joined item kind=#{kind} id=#{id} into=#{inspect(into)} err=#{inspect(reason)}")
    end
  end

  defp retire_item(kind, id, into) do
    Store.tx(fn ->
      # Index writers lock links, then items, then plays; so does this.
      queued = Store.queue_rebuild_for_item(kind: kind, item_id: id)
      ids = if into, do: Enum.sort([id, elem(into, 0)]), else: [id]
      Store.lock_items(kind: kind, ids: ids)

      with {into_id, name} <- into do
        Store.name_items([{kind, into_id, name, ""}])
        Store.move_plays(into_id: into_id, kind: kind, item_id: id)
      end

      Store.delete_item_plays(kind: kind, item_id: id)
      Store.delete_item(kind: kind, id: id)
      queued
    end)
  end
end
