defmodule Ahorn.Items do
  @moduledoc """
  The artist, album or track a command is about: `%{kind:, id:, name:, artist:, artist_ref:, album:}`.
  `artist` is the name for albums and tracks; `artist_ref` and `album` are femme's objects when known.

  Names are found in the index: autocomplete offers what the viewer and everyone else has played,
  and its choices carry the femme ID as "id:123".
  """
  import Ahorn.UI
  import Ahorn.Reads, only: [get!: 1, cached: 3]
  import Ahorn.Interaction, only: [halt: 3, halt: 1]
  require Logger
  alias Ahorn.{Art, Femme, Index, Interaction, Kind, Reads, Store}

  # Finding.

  @doc """
  The item for a query: an autocomplete choice, a typed name ("Title" or "Artist - Title"), or, when
  empty, what the viewer is playing or played last. Halts with what to tell them when there is none.
  """
  def resolve(viewer, kind, query) do
    query = String.trim(query || "")

    case query do
      "" ->
        current(viewer, kind)

      "id:" <> id ->
        case Integer.parse(id) do
          {id, ""} -> by_id(kind, id)
          _ -> by_name(viewer, kind, query)
        end

      _ ->
        by_name(viewer, kind, query)
    end
  rescue
    error in Femme.Error ->
      Logger.warning("resolve item err=#{Exception.message(error)}")
      halt(unreachable())
  end

  def unreachable, do: notice(:error, "FmTracker is unreachable", "Try again in a moment.")

  defp by_name(viewer, kind, query) do
    find = fn name, artist ->
      Store.find_item_by_name(
        discord_user_id: viewer,
        kind: Kind.number(kind),
        name_key: Store.key(name),
        artist_key: Store.key(artist)
      )
    end

    found =
      find.(query, "") ||
        with true <- kind != :artist, [artist, title] <- String.split(query, " - ", parts: 2) do
          find.(String.trim(title), String.trim(artist))
        else
          _ -> nil
        end

    if found do
      from_index(kind, found)
    else
      halt(
        :muted,
        "Nothing found",
        "No #{kind} called **#{md(query, 80)}** has been played by anyone ahorn knows. Pick one of the suggestions as you type."
      )
    end
  end

  defp from_index(kind, row), do: new(kind, row.id, row.name, row.artist)

  defp new(kind, id, name, artist, ref \\ nil, album \\ nil),
    do: %{kind: kind, id: id, name: name, artist: artist, artist_ref: ref, album: album}

  # From the index, or from femme's catalog when nobody ahorn knows played it.
  defp by_id(kind, id) do
    case Store.get_item(kind: Kind.number(kind), id: id) do
      nil ->
        case catalog(kind, id) do
          # Under the ID femme answered with: an old ID of a joined artist finds the artist it is now.
          {:ok, info} ->
            new(kind, info.id, info.name, if(kind == :artist, do: "", else: info.artist["name"]), info.artist)

          {:error, error} ->
            if Femme.not_found?(error), do: halt(unknown(kind)), else: raise(error)
        end

      row ->
        from_index(kind, row)
    end
  end

  defp unknown(kind), do: notice(:muted, "Nothing found", "FmTracker does not know that #{kind}.")

  defp current(viewer, kind) do
    link =
      Reads.link(viewer) ||
        halt(:muted, "Name something", "Type #{Kind.article(kind)}, or `/login` so ahorn can use what you're playing.")

    api = %Femme{token: link.access_token}

    play =
      get!(Femme.profile(api, link.fm_username))["now_playing"] ||
        List.first(get!(Femme.history(api, link.fm_username, limit: 1))["scrobbles"]) ||
        halt(:muted, "Name something", "You haven't played anything yet, so type #{Kind.article(kind)}.")

    %{"artist" => artist, "track" => track} = play
    album = play["album"]

    {id, name, by} =
      case kind do
        :artist -> {artist["id"], artist["name"], ""}
        :track -> {track["id"], track["title"], artist["name"]}
        :album when album == nil -> halt(:muted, "No album", "**#{md(track["title"], 80)}** has no album, so type one.")
        :album -> {album["id"], album["title"], artist["name"]}
      end

    if id in [nil, 0] do
      halt(:muted, "Not identified yet", "FmTracker hasn't matched this #{kind} to its catalog yet, so type one.")
    end

    # So the name is known even before the next index update.
    Store.name_items([{Kind.number(kind), id, name, by}])
    new(kind, id, name, by, artist, album)
  end

  # Autocomplete.

  @doc "Suggests the viewer's own matches first, then anyone's."
  def autocomplete(i) do
    kind = Kind.parse(Interaction.subcommand(i) || i.name)
    typed = Enum.find_value(Interaction.options(i), "", &(&1["focused"] && &1["value"]))
    needle = typed |> String.trim() |> Store.key()
    pattern = "%" <> String.replace(needle, ["\\", "%", "_"], &("\\" <> &1)) <> "%"
    own = Store.search_user_items(discord_user_id: i.user["id"], kind: Kind.number(kind), pattern: pattern, lim: 25)

    # Under three characters there are no trigrams to search everyone's names with.
    others =
      if length(own) < 25 and match?([_, _, _ | _], String.to_charlist(needle)),
        do: Store.search_items(kind: Kind.number(kind), pattern: pattern, lim: 25),
        else: []

    choices =
      for row <- Enum.take(Enum.uniq_by(own ++ others, & &1.id), 25) do
        plays = if row[:plays], do: " · #{num(row.plays)} plays", else: ""
        by = if row.artist == "", do: "", else: " — " <> row.artist
        %{name: clip(row.name <> by <> plays, 100), value: "id:#{row.id}"}
      end

    Interaction.choices(i, choices)
  end

  # femme's catalog.

  @doc "femme's view of an item over all its users. An artist joined into another has a new ID there."
  def catalog(kind, id) do
    cached({:catalog, kind, id}, Reads.ttl(:catalog), fn ->
      case Femme.item(%Femme{}, Kind.plural(kind), id) do
        {:ok, item} ->
          info = info(kind, id, item)
          if kind == :artist and info.id != id, do: Index.retire(:artist, id, {info.id, info.name})
          {:ok, info}

        {:error, error} ->
          # An album or track merged away by a join.
          if Femme.not_found?(error), do: Index.retire(kind, id, nil)
          {:error, error}
      end
    end)
  end

  defp info(kind, id, item) do
    %{
      id: if(item["id"] in [nil, 0], do: id, else: item["id"]),
      name: item["name"] || item["title"],
      plays: item["plays"],
      listeners: item["listeners"],
      genres: item["genres"] || [],
      country: item["country"],
      year: item["release_year"],
      duration: item["duration_ms"],
      artist: if(kind == :artist, do: Map.take(item, ["id", "name"]), else: item["artist"])
    }
  end

  @doc "Starts reading an item's catalog entry and cover, while the index is read. For `details/2`."
  def fetch_details(item) do
    Task.async(fn ->
      try do
        with {:ok, info} <- catalog(item.kind, item.id), do: {:ok, info, cover(item, info)}
      catch
        kind, reason -> {:raised, kind, reason, __STACKTRACE__}
      end
    end)
  end

  @doc """
  What `fetch_details/1` found: `{:ok, info, cover}`, `{:error, error}`, or `{:moved, info, cover}` when
  femme joined the artist into another. The index was then just put right, so the view should be made
  again for `info.id`.
  """
  def details(item, task) do
    case Task.await(task, :infinity) do
      {:ok, %{id: id} = info, cover} when item.kind == :artist and id != item.id -> {:moved, info, cover}
      {:raised, kind, reason, stack} -> :erlang.raise(kind, reason, stack)
      found -> found
    end
  end

  # The album cover for albums and tracks on one, else the artist's image.
  defp cover(%{kind: :artist} = item, _), do: Art.artist(%{"id" => item.id, "name" => item.name})

  defp cover(item, info) do
    artist = if (info.artist["id"] || 0) == 0, do: item.artist_ref, else: info.artist
    Art.album(if(item.kind == :album, do: %{"id" => item.id, "title" => item.name}, else: item.album), artist || %{})
  end

  @doc "The art of a list's first entry; genres, countries and years have none."
  def list_cover(_, nil), do: nil
  def list_cover(:artist, item), do: Art.artist(item)

  def list_cover(:album, item),
    do: Art.album(%{"id" => item["id"], "title" => item["name"]}, %{"name" => item["artist"]})

  def list_cover(:track, %{"id" => id}) when is_integer(id) and id > 0 do
    with {:ok, info} <- catalog(:track, id), do: Art.artist(info.artist), else: (_ -> nil)
  end

  def list_cover(_, _), do: nil

  # Showing.

  @doc "The title lines of an item: its name, then its artist for albums and tracks."
  def heading(site, item) do
    title = "## " <> item(site, item.kind, item.id, item.name, 90)

    if item.kind == :artist,
      do: [title],
      else: [title, "by **#{item(site, :artist, item.artist_ref["id"], item.artist, 80)}**"]
  end

  @doc "The item with its artist's ID, once the catalog told it."
  def with_artist(%{artist_ref: %{"id" => id}} = item, _) when id not in [nil, 0], do: item
  def with_artist(item, info), do: %{item | artist_ref: info.artist}

  # The index's counts.

  @doc "A user's plays of an item, 0 when they have none."
  def user_plays(user_id, item) do
    case Store.user_plays(discord_user_id: user_id, kind: Kind.number(item.kind), item_id: item.id) do
      %{plays: plays} -> plays
      nil -> 0
    end
  end

  @doc "1 + how many listeners, in a server or everywhere, have more plays."
  def rank(item, plays, guild_id) do
    Store.count_above(kind: Kind.number(item.kind), item_id: item.id, plays: plays, guild_id: guild_id || "").count + 1
  end

  @doc "Listeners and plays of an item, in a server or everywhere, as the viewer may see them."
  def listener_stats(item, viewer, guild_id),
    do: Store.listener_stats(kind: Kind.number(item.kind), item_id: item.id, viewer: viewer, guild_id: guild_id || "")
end
