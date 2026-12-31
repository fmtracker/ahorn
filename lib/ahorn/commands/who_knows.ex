defmodule Ahorn.Commands.WhoKnows do
  @moduledoc "/whoknows and /globalwhoknows: who plays an item the most, in the server or on ahorn."
  import Ahorn.UI
  import Ahorn.Reads, only: [together: 1]
  alias Ahorn.{Index, Interaction, Items, Kind, Members, Reads, Store}

  @shown 15

  def run(i, global) do
    kind = Kind.parse(Interaction.subcommand(i))
    Interaction.respond(i, :public, fn -> view(i, kind, Interaction.option(i, "name"), global) end)
  end

  @doc "Opens Who Knows for an item privately; scope is \"s\" for the server, \"g\" for everyone."
  def open(i, scope, kind, id) do
    Interaction.respond(i, :private, fn -> view(i, Kind.parse(kind), "id:" <> id, scope == "g") end)
  end

  defp view(i, kind, query, global) do
    viewer = i.user["id"]
    item = Items.resolve(viewer, kind, query)
    show(i, viewer, item, global || i.guild_id == nil)
  end

  defp show(i, viewer, item, global, moved \\ false) do
    details = Items.fetch_details(item)
    link = Reads.link(viewer)
    if link, do: Index.freshen(link)
    guild_id = if global, do: nil, else: i.guild_id

    [rows, scope, stats, own] =
      together([
        fn -> listeners(guild_id, viewer, item) end,
        fn -> guild_id && Members.guild_name(guild_id) end,
        fn -> Items.listener_stats(item, viewer, guild_id) end,
        fn -> if link, do: Items.user_plays(viewer, item), else: 0 end
      ])

    listed = Enum.any?(rows, &(&1.discord_user_id == viewer))

    w = %{
      item: item,
      global: global,
      in_guild: i.guild_id != nil,
      scope: scope,
      rows: rows,
      viewer: viewer,
      viewer_name: link && link.fm_username,
      viewer_plays: own,
      viewer_rank: if(own > 0 and not listed, do: Items.rank(item, own, guild_id)),
      stats: stats,
      info: nil,
      cover: nil
    }

    case Items.details(item, details) do
      # Asked again under the ID it has now. Only once, so IDs that point at each other end.
      {:moved, %{id: id}, _} when not moved ->
        show(i, viewer, Items.resolve(viewer, item.kind, "id:#{id}"), global, true)

      {:error, _} ->
        fitted(&render(&1, w))

      {_, info, cover} ->
        fitted(&render(&1, %{w | item: Items.with_artist(item, info), info: info, cover: cover}))
    end
  end

  defp listeners(nil, viewer, item),
    do: Store.who_knows_global(kind: Kind.number(item.kind), item_id: item.id, viewer: viewer, lim: @shown)

  defp listeners(guild_id, viewer, item), do: Members.top_listeners(guild_id, viewer, item, @shown)

  def render(site, w) do
    where = if w.global, do: "on ahorn", else: "in " <> md(w.scope, 60)
    [title | by] = Items.heading(site, w.item)

    ranking =
      for {row, n} <- Enum.with_index(w.rows, 1) do
        "#{rank_mark(n)} #{listener(site, w, row.discord_user_id, row.fm_username)} · #{plural(row.plays, "play")}"
      end

    ranking =
      if ranking == [],
        do: ["Nobody #{if w.global, do: "on ahorn", else: "here"} has played this yet."],
        else: ranking

    below =
      if w.viewer_rank do
        ["-# ⋯", "`#{w.viewer_rank}` #{listener(site, w, w.viewer, w.viewer_name)} · #{plural(w.viewer_plays, "play")}"]
      else
        []
      end

    card(
      :brand,
      [
        section(w.cover, [
          "-# #{Kind.icon(w.item.kind)} Who knows #{where}",
          lines([title | by]),
          "-# #{plural(w.stats.listeners, "listener")} · #{plural(w.stats.plays, "play")}"
        ]),
        separator(),
        text(lines(ranking ++ below)),
        if w.info do
          [
            separator(),
            text(
              "-# All of FmTracker, on ahorn or not: #{plural(w.info.listeners, "listener")} · #{plural(w.info.plays, "play")}"
            )
          ]
        end,
        buttons(w)
      ],
      w.cover
    )
  end

  # In a server the member's mention, then their FmTracker name; elsewhere the name alone. The
  # viewer's name is in bold.
  defp listener(site, w, user_id, fm_name) do
    name = user(site, fm_name, 32)
    name = if user_id == w.viewer, do: "**#{name}**", else: name
    if w.global, do: name, else: "<@#{user_id}> #{name}"
  end

  # Switch between the server and everyone, and open the overview.
  defp buttons(%{item: %{kind: kind, id: id}} = w) do
    switch =
      cond do
        not w.global -> [button("Globally", "/wk/g/#{kind}/#{id}", emoji: "🌍")]
        w.in_guild -> [button("In this server", "/wk/s/#{kind}/#{id}", emoji: "👥")]
        true -> []
      end

    row(switch ++ [button("Overview", "/ov/#{kind}/#{id}", emoji: Kind.icon(kind))])
  end
end
