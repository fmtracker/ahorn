defmodule Ahorn.Commands.Playing do
  @moduledoc "/fm: the live track, or the last play when nothing is."
  import Ahorn.UI
  import Ahorn.Reads, only: [get!: 1, together: 1]
  alias Ahorn.{Art, Femme, Interaction, Items, Reads, Website}

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    Interaction.respond(i, :public, fn -> view(i, target["id"], link) end)
  end

  defp view(i, target, link) do
    reader = Reads.reader(i.user["id"], link)
    username = link.fm_username
    shown = %{site: Ahorn.Config.get(:site), target: target, in_guild: i.guild_id != nil, picture: nil}

    {profile, play} =
      Reads.guard(reader, username, fn ->
        profile = get!(Femme.profile(reader.api, username))

        # Nothing live: the last play instead of an empty card.
        play =
          profile["now_playing"] ||
            List.first(get!(Femme.history(reader.api, username, limit: 1))["scrobbles"])

        {profile, play}
      end)

    shown = Map.merge(shown, %{username: profile["username"], live: profile["now_playing"] != nil, play: play})

    if play do
      [cover, plays, picture] =
        together([
          fn -> Art.album(play["album"], play["artist"]) end,
          fn -> track_plays(link, play["track"]["id"]) end,
          # Without the website's picture, such as of a private profile, the usual card is shown.
          fn -> if Interaction.option(i, "canvas"), do: Website.now_playing(username, play) end
        ])

      render(Map.merge(shown, %{cover: cover, plays: plays, picture: picture}))
    else
      render(shown)
    end
  end

  # From the index, so up to a few minutes behind.
  defp track_plays(_, id) when id in [nil, 0], do: 0
  defp track_plays(link, id), do: Items.user_plays(link.discord_user_id, %{kind: :track, id: id})

  def render(%{play: nil} = p) do
    card(:muted, [
      text(
        "-# #{user(p.site, p.username, 64)}\n### Nothing played yet\nPlays show up here once a player scrobbles to FmTracker."
      )
    ])
  end

  def render(%{play: play, site: site} = p) do
    artist = play["artist"]
    track = play["track"]
    album = play["album"]
    state = if p.live, do: "now playing", else: "last played"

    meta =
      [
        if(p.live, do: "started #{timestamp(play["started_at"], "R")}", else: timestamp(play["listened_at"], "R")),
        if(p.live and play["client"] not in [nil, ""], do: "via #{md(play["client"], 40)}"),
        if(p.plays > 0, do: plural(p.plays, "play"))
      ]
      |> Enum.reject(&is_nil/1)

    buttons =
      row([
        button("Recent plays", "/fmrecent/#{p.target}", emoji: "🕘")
        | if((artist["id"] || 0) != 0,
            do: [button("Who knows", "/wk/#{if p.in_guild, do: "s", else: "g"}/artist/#{artist["id"]}", emoji: "👥")],
            else: []
          )
      ])

    color = if p.live, do: if(p.cover, do: p.cover.color, else: :brand), else: :muted

    if p.picture do
      # The picture already names the track, artist and user.
      view =
        card(color, [
          gallery([{"attachment://fm.png", "#{track["title"]} by #{artist["name"]}"}]),
          text("-# #{dots([state | meta])}"),
          buttons
        ])

      %{view | files: [%{name: "fm.png", data: p.picture, description: ""}]}
    else
      by = "by **#{item(site, :artist, artist["id"], artist["name"], 100)}**"
      on = if album, do: "\non *#{item(site, :album, album["id"], album["title"], 100)}*", else: ""

      parts = [
        section(p.cover, [
          "-# #{user(site, p.username, 64)} · #{state}",
          "## #{item(site, :track, track["id"], track["title"], 120)}",
          by <> on
        ]),
        separator(),
        text("-# #{dots(meta)}"),
        buttons
      ]

      view = card(color, parts)
      if p.cover, do: %{view | files: card(color, [], p.cover).files}, else: view
    end
  end
end
