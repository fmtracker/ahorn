defmodule Ahorn.Commands.Chart do
  @moduledoc """
  /chart: a grid of a user's most played album covers. The covers are the website's, which Discord
  loads and lays out three in a row, so nothing is drawn here.
  """
  import Ahorn.UI
  import Ahorn.Reads, only: [cached!: 3, get!: 1]
  import Ahorn.Router, only: [owned!: 4, still_linked!: 1]
  alias Ahorn.{Femme, Interaction, Reads, Website}
  alias Ahorn.Commands.Top

  # Discord takes ten pictures a gallery, and shows nine as three rows of three.
  @per_gallery 9
  @fetches 8

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    size = Interaction.option(i, "size")
    size = if size in 3..5, do: size, else: 3
    # The week, unless asked otherwise.
    period = Top.period(Interaction.option(i, "period") || "7d")
    Interaction.respond(i, :public, fn -> view(i.user["id"], target["id"], link, size, period) end)
  end

  @doc "Switches a chart's period."
  def flip(i, owner, target, size) do
    size = Enum.find(3..5, &("#{&1}" == size)) || raise ArgumentError, "bad chart size #{inspect(size)}"
    period = Top.period(Interaction.picked(i))
    owned!(i, owner, "chart", "/chart")
    link = still_linked!(target)
    Interaction.respond(i, :update, fn -> view(owner, target, link, size, period) end)
  end

  defp view(owner, target, link, size, period) do
    reader = Reads.reader(owner, link)
    name = link.fm_username

    albums =
      Reads.guard(reader, name, fn ->
        version = Reads.version(reader, link, get!(Femme.profile(reader.api, name))["plays"])

        cached!({version, :chart, period, size}, Top.period_ttl(period), fn ->
          Femme.top(reader.api, name, "albums", from: Top.since(period), limit: size * size)
        end)
      end)

    covers =
      albums
      |> Task.async_stream(&Website.cover_url(&1["id"]), max_concurrency: @fetches, timeout: :infinity)
      |> Enum.zip_with(albums, fn {:ok, url}, album -> {url, album} end)

    c = %{owner: owner, target: target, username: name, size: size, period: period, covers: covers}
    fitted(&render(&1, c))
  end

  def render(site, %{period: {_, label, _}, size: size, covers: covers} = c) do
    total = covers |> Enum.map(fn {_, album} -> album["plays"] end) |> Enum.sum()

    pictures =
      for {url, album} <- covers, url != nil do
        {url, "#{album["name"]} by #{album["artist"]}, #{plural(album["plays"], "play")}"}
      end

    # Named instead, so the chart still says what was played.
    missing =
      for {nil, album} <- covers,
          do: "#{item(site, :album, album["id"], album["name"], 40)} by #{md(album["artist"] || "", 30)}"

    card(:brand, [
      text(
        "-# 🖼️ Album chart · #{String.downcase(label)}\n## #{user(site, c.username, 40)}\n" <>
          "-# #{size}×#{size} · #{plural(length(covers), "album")} · #{plural(total, "play")}"
      ),
      if(covers == [], do: text("No albums played in this period.")),
      pictures |> Enum.chunk_every(@per_gallery) |> Enum.map(&gallery/1),
      if(missing != [], do: text("-# without a cover: #{dots(missing)}")),
      Top.period_menu("/chartp/#{c.owner}/#{c.target}/#{size}", c.period)
    ])
  end
end
