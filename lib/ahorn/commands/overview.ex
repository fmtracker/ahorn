defmodule Ahorn.Commands.Overview do
  @moduledoc "/artist, /album and /track: an item's facts, listeners and the viewer's plays."
  import Ahorn.UI
  import Ahorn.Reads, only: [together: 1]
  alias Ahorn.{Femme, Index, Interaction, Items, Kind, Members, Reads, Store}

  def run(i, kind), do: Interaction.respond(i, :public, fn -> view(i, kind, Interaction.option(i, "name")) end)

  @doc "Opens an overview privately."
  def open(i, kind, id), do: Interaction.respond(i, :private, fn -> view(i, Kind.parse(kind), "id:" <> id) end)

  defp view(i, kind, query, moved \\ false) do
    viewer = i.user["id"]
    item = Items.resolve(viewer, kind, query)
    details = Items.fetch_details(item)
    link = Reads.link(viewer)
    if link, do: Index.freshen(link)
    guild_id = i.guild_id
    plays = if link, do: Items.user_plays(viewer, item), else: 0

    [ahorn_stats, scope, stats, rank, top, tracks, albums] =
      together([
        fn -> Items.listener_stats(item, viewer, nil) end,
        fn -> guild_id && Members.guild_name(guild_id) end,
        fn -> guild_id && Items.listener_stats(item, viewer, guild_id) end,
        fn -> if guild_id && plays > 0, do: Items.rank(item, plays, guild_id) end,
        fn -> if guild_id, do: Members.top_listeners(guild_id, viewer, item, 3), else: [] end,
        fn -> top_of(item, :track, 5, viewer, plays > 0) end,
        fn -> top_of(item, :album, 3, viewer, plays > 0) end
      ])

    o = %{
      linked: link != nil,
      plays: plays,
      rank: rank,
      scope: scope,
      stats: stats,
      ahorn: ahorn_stats,
      top: top,
      tracks: tracks,
      albums: albums
    }

    case Items.details(item, details) do
      {:moved, info, _} when not moved ->
        view(i, kind, "id:#{info.id}", true)

      {:error, error} ->
        Interaction.halt(
          if Femme.not_found?(error),
            do: notice(:muted, "Nothing found", "FmTracker does not know that #{kind}."),
            else: Items.unreachable()
        )

      {_, info, cover} ->
        o = Map.merge(o, %{item: Items.with_artist(item, info), info: info, cover: cover})
        fitted(&render(&1, o))
    end
  end

  # An artist's most played tracks or albums: the viewer's when they listen to it, otherwise
  # everyone's on ahorn.
  defp top_of(%{kind: :artist} = item, kind, n, viewer, mine) do
    query = [kind: Kind.number(kind), artist_key: Store.key(item.name), lim: n]
    if mine, do: Store.user_top_by_artist([discord_user_id: viewer] ++ query), else: Store.top_by_artist(query)
  end

  defp top_of(_, _, _, _, _), do: []

  def render(site, %{item: item, info: info} = o) do
    [title | by] = Items.heading(site, item)

    facts =
      [
        flag(info.country),
        if((info.duration || 0) > 0, do: clock(info.duration), else: ""),
        if((info.year || 0) > 0, do: "#{info.year}", else: ""),
        genres(info.genres, 3)
      ]
      |> Enum.reject(&(&1 == ""))

    card(
      :brand,
      [
        section(o.cover, [
          "-# #{Kind.icon(item.kind)} #{String.capitalize("#{item.kind}")}",
          title,
          lines(by ++ if(facts == [], do: [], else: ["-# " <> dots(facts)]))
        ]),
        separator(),
        text(lines(stats(site, o))),
        favourites(site, o),
        buttons(site, o)
      ],
      o.cover
    )
  end

  defp stats(site, %{info: info} = o) do
    you =
      cond do
        not o.linked -> "`/login` to see your plays"
        o.plays == 0 -> "not played yet"
        o.rank -> "#{plural(o.plays, "play")} · #{ordinal(o.rank)} in the server"
        true -> plural(o.plays, "play")
      end

    server =
      if o.scope,
        do: ["👥 **#{md(o.scope, 40)}** · #{plural(o.stats.listeners, "listener")} · #{plural(o.stats.plays, "play")}"],
        else: []

    top =
      for {row, n} <- Enum.with_index(o.top, 1) do
        "#{rank_mark(n)} <@#{row.discord_user_id}> #{user(site, row.fm_username, 24)} #{num(row.plays)}"
      end

    ["🎧 **You** · " <> you] ++
      server ++
      ["🌍 **FmTracker** · #{plural(info.listeners, "listener")} · #{plural(info.plays, "play")}"] ++
      if(top == [], do: [], else: ["-# " <> Enum.join(top, "  ·  ")])
  end

  defp favourites(_, %{tracks: [], albums: []}), do: nil

  defp favourites(site, o) do
    blocks =
      for {kind, rows} <- [track: o.tracks, album: o.albums], rows != [] do
        title = if o.plays > 0, do: "**Your top #{Kind.plural(kind)}**", else: "**Top #{Kind.plural(kind)} on ahorn**"

        ranking =
          for {row, n} <- Enum.with_index(rows, 1),
              do: "`#{n}` #{item(site, kind, row.id, row.name, 60)} · #{plural(row.plays, "play")}"

        lines([title | ranking])
      end

    [separator(), text(Enum.join(blocks, "\n\n"))]
  end

  defp buttons(site, %{item: %{kind: kind, id: id}} = o) do
    page = item_url(site, kind, id)

    row(
      if(o.scope, do: [button("Who knows", "/wk/s/#{kind}/#{id}", emoji: "👥")], else: []) ++
        [button("Global who knows", "/wk/g/#{kind}/#{id}", emoji: "🌍")] ++
        if(page, do: [link_button("FmTracker", page)], else: [])
    )
  end

  # The most voted genres.
  defp genres(genres, max) do
    genres |> Enum.sort_by(&(-&1["votes"])) |> Enum.take(max) |> Enum.map(&md(&1["name"], 30)) |> dots()
  end
end
