defmodule Ahorn.Commands.Year do
  @moduledoc "/year: a year in review, in UTC: totals, favourites, genres and the busiest month."
  import Ahorn.UI
  import Ahorn.Reads, only: [cached: 3, cached!: 3, get!: 1, maybe: 1, together: 1, ttl: 1]
  alias Ahorn.{Art, Femme, Interaction, Kind, Reads}

  # Last.fm's first; older imported plays are rare.
  @first 2002
  @listed 5
  @months ~w(January February March April May June July August September October November December)

  def first, do: @first

  def run(i) do
    link = Reads.target_link(i, Interaction.target(i))
    this_year = Date.utc_today().year
    year = Interaction.option(i, "year") || this_year

    if year not in @first..this_year,
      do: Interaction.halt(:muted, "Pick another year", "Years from #{@first} to #{this_year}.")

    Interaction.respond(i, :public, fn -> view(i.user["id"], link, year, this_year) end)
  end

  defp view(viewer, link, year, this_year) do
    reader = Reads.reader(viewer, link)
    api = reader.api
    name = link.fm_username
    # A past year only changes with imports, which change the play count too.
    ttl = if year == this_year, do: ttl(:window), else: ttl(:all_time)

    y =
      Reads.guard(reader, name, fn ->
        version = Reads.version(reader, link, get!(Femme.profile(api, name))["plays"])

        top = fn kind ->
          fn ->
            load = fn -> Femme.top(api, name, Kind.plural(kind), [limit: @listed] ++ range(year)) end
            maybe(cached({version, :year, year, kind}, ttl, load)) || []
          end
        end

        summary = fn year -> fn -> Femme.summary(api, name, range(year)) end end

        [summary, before, months, artists, albums, tracks, genres] =
          together([
            fn -> cached!({version, :year, year, :summary}, ttl, summary.(year)) end,
            fn -> maybe(cached({version, :year, year - 1, :summary}, ttl(:all_time), summary.(year - 1))) end,
            fn ->
              maybe(
                cached({version, :year, year, :months}, ttl, fn -> Femme.activity(api, name, "month", range(year)) end)
              )
            end,
            top.(:artist),
            top.(:album),
            top.(:track),
            top.(:genre)
          ])

        %{
          summary: summary,
          before: before,
          months: months || [],
          artist: artists,
          album: albums,
          track: tracks,
          genres: genres
        }
      end)

    y =
      Map.merge(y, %{
        username: name,
        year: year,
        running: year == this_year,
        busiest: Enum.max_by(y.months, & &1["plays"], fn -> nil end),
        cover: y.artist |> List.first() |> Art.artist()
      })

    fitted(&render(&1, y))
  end

  defp range(year), do: [from: new_year(year), to: new_year(year + 1), tz: "UTC"]
  defp new_year(year), do: year |> Date.new!(1, 1) |> DateTime.new!(~T[00:00:00]) |> DateTime.to_unix()

  def render(_, %{summary: %{"plays" => 0}} = y) do
    notice(:muted, "No plays in #{y.year}", "**#{md(y.username, 40)}** has no plays from #{y.year} on FmTracker.")
  end

  def render(site, %{summary: s} = y) do
    head =
      "**#{plural(s["plays"], "play")}** · **#{span(s["listening_ms"] || 0)}** listened#{change(s, y.before, y.year)}"

    counts = dots([plural(s["artists"], "artist"), plural(s["albums"], "album"), plural(s["tracks"], "track")])

    facts =
      [
        if((s["longest_streak_days"] || 0) > 0, do: "🔥 best streak #{plural(s["longest_streak_days"], "day")}"),
        if(y.busiest, do: "📈 busiest month #{month(y.busiest["bucket"])}, #{plural(y.busiest["plays"], "play")}"),
        if(s["first_at"], do: "first play #{timestamp(s["first_at"], "D")}")
      ]
      |> Enum.reject(&is_nil/1)

    lists = for kind <- Kind.indexed(), y[kind] != [], do: list(site, kind, y[kind])
    genres = for g <- y.genres, do: item(site, :genre, g["id"], g["name"], 30)

    card(
      :brand,
      [
        section(y.cover, [
          "-# 📅 Year in review · #{user(site, y.username, 40)}",
          "## #{y.year}#{if y.running, do: " so far"}",
          "#{head}\n#{counts}"
        ]),
        if(facts != [], do: text("-# " <> dots(facts))),
        separator(),
        if(lists != [], do: text(Enum.join(lists, "\n\n"))),
        if(genres != [], do: [separator(), text("🏷️ " <> dots(genres))])
      ],
      y.cover
    )
  end

  defp change(%{"plays" => plays}, %{"plays" => before}, year) when before > 0 do
    change = 100 * (plays - before) / before
    " · #{if change < 0, do: "▼", else: "▲"} #{decimals(abs(change), 0)}% on #{year - 1}"
  end

  defp change(_, _, _), do: ""

  # Of a bucket's key, "2026-03".
  defp month(<<_::binary-size(5), month::binary-size(2)>>), do: Enum.at(@months, String.to_integer(month) - 1)

  defp list(site, kind, items) do
    ranking =
      for {it, n} <- Enum.with_index(items, 1) do
        by = if it["artist"] in [nil, ""], do: "", else: " — #{md(it["artist"], 30)}"
        "#{rank_mark(n)} #{item(site, kind, it["id"], it["name"], 50)}#{by} · #{num(it["plays"])}"
      end

    lines(["**Top #{Kind.plural(kind)}**" | ranking])
  end
end
