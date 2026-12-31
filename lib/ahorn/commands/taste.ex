defmodule Ahorn.Commands.Taste do
  @moduledoc "/taste: femme's score for two users, the artists both play and the genres they share."
  import Ahorn.UI
  import Ahorn.Reads, only: [cached: 3, cached!: 3, get!: 1, maybe: 1, together: 1]
  alias Ahorn.{Art, Femme, Interaction, Reads, Store}
  alias Ahorn.Commands.{Profile, Top}

  # Of each top list, compared.
  @artists 100
  @genres 10
  @shown 12

  def run(i) do
    other = Interaction.target(i)
    if other["id"] == i.user["id"], do: thats_you()
    mine = Reads.own_link(i)
    theirs = Reads.target_link(i, other)
    period = Top.period(Interaction.option(i, "period"))
    Interaction.respond(i, :public, fn -> view(mine, theirs, period) end)
  end

  @doc "Compares taste with a neighbour on ahorn, picked by their femme name, privately."
  def neighbour(i) do
    mine = Reads.link(i.user["id"])
    theirs = public_link(Interaction.picked(i))

    if mine == nil or theirs == nil,
      do: Interaction.halt(:muted, "Not on ahorn anymore", "One of you is no longer linked to ahorn, or went private.")

    if mine.discord_user_id == theirs.discord_user_id, do: thats_you()
    Interaction.respond(i, :private, fn -> view(mine, theirs, Top.period("all")) end)
  end

  defp thats_you, do: Interaction.halt(:muted, "That's you", "Pick someone else to compare your taste with.")

  @doc """
  A link to a femme user with a public profile, or nil. Who it belongs to on Discord is not shown
  anywhere: the femme name alone is what global lists show too.
  """
  def public_link(name) do
    Enum.find(Store.find_links_by_username(username: name), &(not &1.is_private and &1.indexed_at > 0))
  end

  defp view(mine, theirs, period) do
    [me, them] = together([fn -> side(mine, mine, period) end, fn -> side(mine, theirs, period) end])
    shared = shared_artists(me.artists, them.artists)
    genres = compare_genres(me.genres, them.genres)

    [score, cover] =
      together([
        # femme scores over the last year whatever the period.
        fn -> Profile.shared_taste(Reads.self_reader(mine), mine.discord_user_id, them.version, theirs.fm_username) end,
        fn -> shared |> List.first() |> Art.artist() end
      ])

    t = %{
      me: mine.fm_username,
      them: theirs.fm_username,
      period: period,
      score: score,
      compared: min(length(me.artists), length(them.artists)),
      shared: shared,
      genres: genres,
      genres_compared: min(length(me.genres), length(them.genres)),
      cover: cover
    }

    fitted(&render(&1, t))
  end

  # What a user plays, as the one who asks may see it.
  defp side(viewer, link, period) do
    reader = Reads.self_reader(viewer)
    name = link.fm_username

    Reads.guard(reader, name, fn ->
      version = Reads.version(reader, link, get!(Femme.profile(reader.api, name))["plays"])
      from = Top.since(period)
      ttl = Top.period_ttl(period)
      top = fn kind, limit -> fn -> Femme.top(reader.api, name, kind, from: from, limit: limit) end end

      [artists, genres] =
        together([
          fn -> cached!({version, :taste, "artists", period}, ttl, top.("artists", @artists)) end,
          # A detail: left out when it fails.
          fn -> maybe(cached({version, :taste, "genres", period}, ttl, top.("genres", @genres))) || [] end
        ])

      %{version: version, artists: artists, genres: Enum.map(genres, & &1["name"])}
    end)
  end

  @doc "The artists in both lists, the ones both play a lot first."
  def shared_artists(mine, theirs) do
    their = Map.new(theirs, &{&1["id"], &1["plays"]})

    for(
      %{"id" => id} = a <- mine,
      id != 0,
      n = their[id],
      do: %{"id" => id, "name" => a["name"], mine: a["plays"], theirs: n}
    )
    |> Enum.sort_by(&{-min(&1.mine, &1.theirs), -(&1.mine + &1.theirs)})
  end

  @doc "Two lists of genres as the shared ones and each side's own, in rank order."
  def compare_genres(mine, theirs) do
    my_keys = MapSet.new(mine, &String.downcase/1)
    their_keys = MapSet.new(theirs, &String.downcase/1)
    {shared, only_mine} = Enum.split_with(mine, &(String.downcase(&1) in their_keys))
    %{shared: shared, mine: only_mine, theirs: Enum.reject(theirs, &(String.downcase(&1) in my_keys))}
  end

  def render(site, %{period: {_, label, _}} = t) do
    score =
      if t.score,
        do: "### #{decimals(t.score, 0)}% taste in common",
        else: "### Not enough recent plays for a taste score"

    genres =
      if t.genres_compared > 0,
        do: " · #{length(t.genres.shared)} of your top #{t.genres_compared} genres",
        else: ""

    artists =
      for {a, n} <- t.shared |> Enum.take(@shown) |> Enum.with_index(1) do
        "`#{n}` #{item(site, :artist, a["id"], a["name"], 40)} · #{versus(a.mine, a.theirs)}"
      end

    more = length(t.shared) - @shown

    foot =
      cond do
        t.shared == [] -> ["None of your top artists are the same."]
        more > 0 -> ["-# and #{more} more"]
        true -> []
      end

    card(
      :brand,
      [
        section(t.cover, [
          "-# 🤝 Taste · #{String.downcase(label)}",
          "## #{user(site, t.me, 32)} & #{user(site, t.them, 32)}",
          "#{score}\n-# #{num(length(t.shared))} of your top #{t.compared} artists are shared#{genres}"
        ]),
        separator(),
        text(lines(["**Artists you share** · #{md(t.me, 24)} vs #{md(t.them, 24)}"] ++ artists ++ foot)),
        if(t.genres_compared > 0, do: [separator(), text(lines(genre_lines(t)))])
      ],
      t.cover
    )
  end

  defp versus(mine, theirs) when mine > theirs, do: "**#{num(mine)}** vs #{num(theirs)}"
  defp versus(mine, theirs) when mine < theirs, do: "#{num(mine)} vs **#{num(theirs)}**"
  defp versus(mine, theirs), do: "#{num(mine)} vs #{num(theirs)}"

  defp genre_lines(t) do
    for {label, names} <- [
          {"**Genres you share** · ", t.genres.shared},
          {"-# only #{md(t.me, 24)}: ", t.genres.mine},
          {"-# only #{md(t.them, 24)}: ", t.genres.theirs}
        ],
        names != [],
        do: label <> genre_list(names)
  end

  def genre_list(names), do: names |> Enum.take(6) |> Enum.map(&md(&1, 30)) |> dots()
end
