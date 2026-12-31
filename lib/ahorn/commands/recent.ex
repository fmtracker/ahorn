defmodule Ahorn.Commands.Recent do
  @moduledoc "/recent: plays in pages of ten, always live."
  import Ahorn.UI
  import Ahorn.Router, only: [owned!: 4, page!: 1, still_linked!: 1]
  alias Ahorn.{Art, Femme, Interaction, Reads}

  @page 10

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    Interaction.respond(i, :public, fn -> view(i.user["id"], target["id"], link, 1, "-") end)
  end

  @doc "The \"Recent plays\" button under /fm: a private list for whoever pressed it."
  def open(i, target) do
    link = still_linked!(target)
    Interaction.respond(i, :private, fn -> view(i.user["id"], target, link, 1, "-") end)
  end

  @doc "Flips pages, for the user who opened the list only."
  def flip(i, owner, target, page, cursor) do
    page = page!(page)
    cursor?(cursor) || raise ArgumentError, "bad cursor #{inspect(cursor)}"
    owned!(i, owner, "list", "/recent")
    link = still_linked!(target)
    Interaction.respond(i, :update, fn -> view(owner, target, link, page, cursor) end)
  end

  @doc "Whether it is one of femme's \"<micros>_<id>\" history cursors, or \"-\" for the newest page."
  def cursor?(cursor), do: cursor == "-" or cursor =~ ~r/\A\d{1,20}_\d{1,20}\z/

  defp view(owner, target, link, page, cursor) do
    reader = Reads.reader(owner, link)
    before = if cursor != "-", do: cursor

    history =
      Reads.guard(reader, link.fm_username, fn ->
        Reads.get!(Femme.history(reader.api, link.fm_username, limit: @page, before: before))
      end)

    plays = history["scrobbles"]
    cover = with [play | _] <- plays, do: Art.album(play["album"], play["artist"]), else: (_ -> nil)

    r = %{
      owner: owner,
      target: target,
      username: link.fm_username,
      page: page,
      plays: plays,
      next: history["next"] || "",
      cover: cover
    }

    fitted(&render(&1, r))
  end

  def render(site, r) do
    user = user(site, r.username, 64)
    base = "/recent/#{r.owner}/#{r.target}"

    newest =
      if r.page == 1,
        do: button("Refresh", "#{base}/1/-", emoji: "🔄"),
        else: button("Newest", "#{base}/1/-", emoji: "⏮️")

    if r.plays == [] do
      {title, body} =
        if r.page > 1,
          do: {"That's everything", "There are no older plays."},
          else: {"No plays yet", "Plays show up here once a player scrobbles to FmTracker."}

      card(:muted, [text("-# #{user}\n### #{title}\n#{body}"), row([newest])])
    else
      older =
        if r.next != "" and cursor?(r.next),
          do: button("Older", "#{base}/#{r.page + 1}/#{r.next}", emoji: "▶️"),
          else: button("Older", "#{base}/#{r.page + 1}/end", emoji: "▶️", disabled: true)

      card(
        :brand,
        [
          section(r.cover, ["-# #{user}", "### Recent plays", "-# page #{r.page}"]),
          separator(),
          text(r.plays |> Enum.map(&line(site, &1)) |> lines()),
          separator(),
          row([newest, older])
        ],
        r.cover
      )
    end
  end

  defp line(site, %{"track" => track, "artist" => artist, "album" => album} = play) do
    on = if album, do: "*#{item(site, :album, album["id"], album["title"], 50)}* · ", else: ""

    "**#{item(site, :track, track["id"], track["title"], 60)}** — #{item(site, :artist, artist["id"], artist["name"], 40)}\n" <>
      "-# #{on}#{timestamp(play["listened_at"], "R")}"
  end
end
