defmodule Ahorn.Commands.Discover do
  @moduledoc """
  /recommend, femme's suggestions of what you have not heard, and /neighbours, the FmTracker users
  whose taste is closest to yours. Both need your own token, so they are about you only.
  """
  import Ahorn.UI
  import Ahorn.Reads, only: [cached!: 3, get!: 1, together: 1, ttl: 1]
  alias Ahorn.{Femme, Interaction, Items, Kind, Reads}
  alias Ahorn.Commands.Taste

  @shown 10

  def recommend(i) do
    link = Reads.own_link(i)
    kind = Kind.parse(Interaction.option(i, "kind"))

    Interaction.respond(i, :public, fn ->
      found =
        read(link, :recommend, kind, &Femme.recommendations(&1, Kind.plural(kind), @shown))

      items = found["items"] || []
      first = with [%{"item" => item} | _] <- items, do: item, else: (_ -> nil)

      r = %{
        username: link.fm_username,
        kind: kind,
        items: if(found["status"] == "not_enough_data", do: [], else: items),
        cover: Items.list_cover(kind, first)
      }

      fitted(&render_suggestions(&1, r))
    end)
  end

  # One of the user's own answers, kept until they play something.
  defp read(link, what, kind, load) do
    reader = Reads.self_reader(link)

    Reads.guard(reader, link.fm_username, fn ->
      version = Reads.version(reader, link, get!(Femme.profile(reader.api, link.fm_username))["plays"])
      cached!({version, what, kind}, ttl(:window), fn -> load.(reader.api) end)
    end)
  end

  def render_suggestions(_, %{items: []}) do
    notice(
      :muted,
      "Not enough to go on yet",
      "FmTracker suggests music once it knows your taste. Keep listening and try again in a few days."
    )
  end

  def render_suggestions(site, r) do
    ranking =
      for {%{"item" => it} = suggestion, n} <- Enum.with_index(r.items, 1) do
        by = if it["artist"] in [nil, ""], do: "", else: " — #{md(it["artist"], 40)}"

        because =
          case suggestion["because_genres"] || [] do
            [] -> ""
            genres -> "\n-# because you play " <> Taste.genre_list(Enum.take(genres, 3))
          end

        "`#{n}` **#{item(site, r.kind, it["id"], it["name"], 60)}**#{by}#{because}"
      end

    choices =
      for %{"item" => %{"id" => id} = it} when id != 0 <- r.items do
        choice(if(it["artist"] in [nil, ""], do: it["name"], else: "#{it["name"]} — #{it["artist"]}"), "#{id}")
      end

    card(
      :brand,
      [
        section(r.cover, [
          "-# ✨ Suggested #{Kind.plural(r.kind)} · for #{md(r.username, 40)}",
          "## Music you haven't played",
          "-# from the genres you play the most"
        ]),
        separator(),
        text(lines(ranking)),
        if(choices != [], do: menu("/recov/#{r.kind}", "Open an overview…", choices))
      ],
      r.cover
    )
  end

  def neighbours(i) do
    link = Reads.own_link(i)

    Interaction.respond(i, :public, fn ->
      found = link |> read(:neighbours, nil, &Femme.neighbours/1) |> Enum.take(@shown)
      # Linked to ahorn with a public profile, so /taste works with them.
      on_ahorn = together(for n <- found, do: fn -> Taste.public_link(n["username"]) != nil end)
      fitted(&render_neighbours(&1, link.fm_username, Enum.zip(found, on_ahorn)))
    end)
  end

  def render_neighbours(site, username, neighbours) do
    ranking =
      for {{n, on_ahorn}, rank} <- Enum.with_index(neighbours, 1) do
        shared = n["shared_artists"] |> List.wrap() |> Enum.take(3) |> Enum.map_join(", ", &md(&1, 30))

        "#{rank_mark(rank)} **#{user(site, n["username"], 32)}** · #{decimals(n["shared_taste"], 0)}%" <>
          if(on_ahorn, do: " · on ahorn", else: "") <> if(shared == "", do: "", else: "\n-# both play " <> shared)
      end

    choices =
      for {n, true} <- neighbours,
          do: choice(n["username"], n["username"], description: "#{decimals(n["shared_taste"], 0)}% taste in common")

    empty = "Nobody close yet. FmTracker matches listeners once both have played enough in the last year."

    card(:brand, [
      text("-# 🧭 Neighbours · #{user(site, username, 40)}\n## Closest taste on FmTracker\n-# over the last year"),
      separator(),
      text(if ranking == [], do: empty, else: lines(ranking)),
      if(choices != [], do: menu("/nbtaste", "Compare taste with…", choices))
    ])
  end
end
