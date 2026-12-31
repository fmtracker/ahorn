defmodule Ahorn.Commands.Plays do
  @moduledoc "/plays: how often someone played one artist, album or track, and their ranks with it."
  import Ahorn.UI
  import Ahorn.Reads, only: [together: 1]
  alias Ahorn.{Index, Interaction, Items, Kind, Members, Reads}

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    self = target["id"] == i.user["id"]

    if link.is_private and not self,
      do: Interaction.halt(:error, "Profile not visible", "**#{md(link.fm_username, 64)}** is private on FmTracker.")

    kind = Kind.parse(Interaction.subcommand(i))
    Interaction.respond(i, :public, fn -> view(i, link, self, kind, Interaction.option(i, "name")) end)
  end

  defp view(i, link, self, kind, query, moved \\ false) do
    item = Items.resolve(i.user["id"], kind, query)
    details = Items.fetch_details(item)
    if self, do: Index.freshen(link)
    link = if self, do: Reads.link(link.discord_user_id) || link, else: link
    plays = Items.user_plays(link.discord_user_id, item)
    ranked = plays > 0 and not link.is_private

    [global_rank, server_rank, scope] =
      together([
        fn -> if ranked, do: Items.rank(item, plays, nil) end,
        fn -> if ranked && i.guild_id, do: Items.rank(item, plays, i.guild_id) end,
        fn -> if ranked && i.guild_id, do: Members.guild_name(i.guild_id) end
      ])

    p = %{
      item: item,
      username: link.fm_username,
      self: self,
      plays: plays,
      total: link.play_total,
      server_rank: server_rank,
      global_rank: global_rank,
      scope: scope,
      counted_till: link.updated_at,
      info: nil,
      cover: nil
    }

    case Items.details(item, details) do
      {:moved, info, _} when not moved ->
        view(i, link, self, kind, "id:#{info.id}", true)

      {:error, _} ->
        fitted(&render(&1, p))

      {_, info, cover} ->
        fitted(&render(&1, %{p | item: Items.with_artist(item, info), info: info, cover: cover}))
    end
  end

  def render(site, %{item: %{kind: kind, id: id}} = p) do
    name = user(site, p.username, 40)
    [title | by] = Items.heading(site, p.item)

    counted =
      cond do
        p.plays == 0 and p.self ->
          ["You haven't played this #{kind} yet."]

        p.plays == 0 ->
          ["#{name} hasn't played this #{kind} yet."]

        true ->
          of =
            if p.total > 0,
              do: " · #{percent(p.plays, p.total)} of all #{if p.self, do: "your", else: "their"} plays",
              else: ""

          ranks =
            if(p.server_rank, do: ["#{ordinal(p.server_rank)} in #{md(p.scope, 40)}"], else: []) ++
              if(p.global_rank, do: ["#{ordinal(p.global_rank)} on ahorn"], else: [])

          ["#{if p.self, do: "You have", else: name <> " has"} **#{plural(p.plays, "play")}** of it#{of}"] ++
            if(ranks == [], do: [], else: ["🏅 " <> dots(ranks)])
      end

    foot =
      if(p.info,
        do: ["-# 🌍 #{plural(p.info.plays, "play")} by #{plural(p.info.listeners, "listener")} on FmTracker"],
        else: []
      ) ++ if(p.counted_till > 0, do: ["-# counted up to #{timestamp(p.counted_till, "R")}"], else: [])

    card(
      :brand,
      [
        section(p.cover, ["-# #{Kind.icon(kind)} Plays · #{name}", title, lines(by)]),
        separator(),
        text(lines(counted ++ foot)),
        row([
          button("Overview", "/ov/#{kind}/#{id}", emoji: Kind.icon(kind)),
          button("Who knows", "/wk/s/#{kind}/#{id}", emoji: "👥")
        ])
      ],
      p.cover
    )
  end

  @doc "A part of a whole: 2.6%, or <0.1% for a sliver."
  def percent(part, whole) do
    case 100 * part / whole do
      share when share < 0.1 -> "<0.1%"
      share when share < 10 -> decimals(share, 1) <> "%"
      share -> decimals(share, 0) <> "%"
    end
  end
end
