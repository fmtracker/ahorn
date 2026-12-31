defmodule Ahorn.Commands.Profile do
  @moduledoc "/profile: totals, streaks, favourites and shared taste, with the website's picture of the profile."
  import Ahorn.UI
  import Ahorn.Reads, only: [cached: 3, get!: 1, maybe: 1, together: 1, ttl: 1]
  alias Ahorn.{Art, Femme, Interaction, Reads, Website}

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    Interaction.respond(i, :public, fn -> view(i.user["id"], target["id"], link) end)
  end

  defp view(viewer, target, link) do
    reader = Reads.reader(viewer, link)
    api = reader.api
    name = link.fm_username
    # Live every time: it has what is playing and the play count that keys everything else.
    profile = Reads.guard(reader, name, fn -> get!(Femme.profile(api, name)) end)
    version = Reads.version(reader, link, profile["plays"])
    week_ago = System.os_time(:second) - 7 * 86400

    # The rest is extra detail: each part is left out when it fails.
    first = fn kind ->
      maybe(
        cached({version, :first, kind}, ttl(:all_time), fn ->
          with {:ok, items} <- Femme.top(api, name, kind, limit: 1), do: {:ok, List.first(items)}
        end)
      )
    end

    [all, week, {artist, cover}, album, track, taste, picture] =
      together([
        fn -> maybe(cached({version, :summary, :all}, ttl(:all_time), fn -> Femme.summary(api, name) end)) end,
        fn ->
          maybe(cached({version, :summary, 7}, ttl(:window), fn -> Femme.summary(api, name, from: week_ago) end))
        end,
        fn ->
          artist = first.("artists")
          {artist, Art.artist(artist)}
        end,
        fn -> first.("albums") end,
        fn -> first.("tracks") end,
        fn -> if viewer != target, do: shared_taste(reader, viewer, version, name) end,
        fn -> unless link.is_private or profile["plays"] == 0, do: picture(version, name) end
      ])

    render(Ahorn.Config.get(:site), %{
      target: target,
      profile: profile,
      private: link.is_private,
      all: all,
      week: week,
      artist: artist,
      album: album,
      track: track,
      taste: taste,
      picture: picture,
      cover: cover
    })
  end

  @doc """
  femme's taste score of the viewer and a user, 0 to 100; nil when it has none. Keyed by the user's
  plays; the viewer's own new plays move it within the lifetime.
  """
  def shared_taste(%{link: nil}, _, _, _), do: nil

  def shared_taste(reader, viewer, version, name) do
    maybe(cached({version, :taste, viewer}, ttl(:all_time), fn -> Femme.similarity(reader.api, name) end))[
      "shared_taste"
    ]
  end

  defp picture(version, name) do
    maybe(
      cached({version, :picture}, ttl(:window), fn ->
        case Website.profile(name) do
          nil -> {:error, :no_picture}
          picture -> {:ok, picture}
        end
      end)
    )
  end

  def render(site, %{profile: profile} = p) do
    view =
      card(
        :brand,
        [
          section(p.cover, [
            "-# 👤 FmTracker profile",
            "## #{user(site, profile["username"], 40)}",
            "-# Member since #{timestamp(profile["created_at"], "D")}#{if p.private, do: " · 🔒 private"}"
          ]),
          separator(),
          text(lines(stats(site, p))),
          favourites(site, p),
          p.picture &&
            gallery([{"attachment://profile.png", "#{profile["username"]}'s plays and top artists on FmTracker"}]),
          p.taste && text("-# 🤝 #{decimals(p.taste, 0)}% taste in common with you"),
          buttons(site, p)
        ],
        p.cover
      )

    if p.picture,
      do: %{view | files: view.files ++ [%{name: "profile.png", data: p.picture, description: ""}]},
      else: view
  end

  defp stats(site, %{profile: profile} = p) do
    playing =
      with %{"track" => track, "artist" => artist} <- profile["now_playing"] do
        "▶️ **#{item(site, :track, track["id"], track["title"], 60)}** — #{item(site, :artist, artist["id"], artist["name"], 40)}"
      end

    all =
      if all = p.all do
        [
          "**#{num(all["artists"])}** artists · **#{num(all["albums"])}** albums · **#{num(all["tracks"])}** tracks",
          if((all["longest_streak_days"] || 0) > 0,
            do: "🔥 **#{all["current_streak_days"]}**-day streak · best **#{all["longest_streak_days"]}**"
          )
        ]
      end

    week =
      if week = p.week, do: "-# This week: #{plural(week["plays"], "play")} · #{plural(week["artists"], "artist")}"

    [playing, "**#{num(profile["plays"])}** plays · **#{span(profile["listening_ms"] || 0)}** listened", all, week]
    |> List.flatten()
    |> Enum.reject(&is_nil/1)
  end

  defp favourites(site, p) do
    favourites =
      for {icon, kind, item, max} <- [
            {"🎤", :artist, p.artist, 60},
            {"💿", :album, p.album, 50},
            {"🎵", :track, p.track, 50}
          ],
          item != nil do
        by = if kind == :artist, do: "", else: " — #{md(item["artist"] || "", 40)}"
        "#{icon} **#{item(site, kind, item["id"], item["name"], max)}**#{by} · #{plural(item["plays"], "play")}"
      end

    if favourites != [], do: [separator(), text(lines(["**All-time favourites**" | favourites]))]
  end

  # Owner 0: a private list for whoever presses it.
  defp buttons(site, p) do
    page = user_url(site, p.profile["username"])

    row(
      [
        button("Artists", "/top/0/#{p.target}/artist/all/1", emoji: "🎤"),
        button("Albums", "/top/0/#{p.target}/album/all/1", emoji: "💿"),
        button("Tracks", "/top/0/#{p.target}/track/all/1", emoji: "🎵"),
        button("Recent", "/fmrecent/#{p.target}", emoji: "🕘")
      ] ++ if(page, do: [link_button("FmTracker", page)], else: [])
    )
  end
end
