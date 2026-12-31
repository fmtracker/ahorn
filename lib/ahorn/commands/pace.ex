defmodule Ahorn.Commands.Pace do
  @moduledoc "/pace: when someone reaches their next milestone, or a goal, at their recent pace."
  import Ahorn.UI
  import Ahorn.Reads, only: [cached!: 3, get!: 1, together: 1, ttl: 1]
  alias Ahorn.{Femme, Interaction, Reads}

  # Days the recent pace is measured over.
  @window 30
  @day 86400

  def run(i) do
    link = Reads.target_link(i, Interaction.target(i))
    goal = Interaction.option(i, "goal")
    Interaction.respond(i, :public, fn -> view(i.user["id"], link, goal) end)
  end

  defp view(viewer, link, goal) do
    reader = Reads.reader(viewer, link)
    api = reader.api
    name = link.fm_username
    now = System.os_time(:second)

    Reads.guard(reader, name, fn ->
      plays = get!(Femme.profile(api, name))["plays"]
      version = Reads.version(reader, link, plays)

      [recent, all] =
        together([
          fn ->
            cached!({version, :summary, @window}, ttl(:window), fn ->
              Femme.summary(api, name, from: now - @window * @day)
            end)
          end,
          fn -> cached!({version, :summary, :all}, ttl(:all_time), fn -> Femme.summary(api, name) end) end
        ])

      since = all["first_at"]

      render(Ahorn.Config.get(:site), %{
        username: name,
        plays: plays,
        goal: goal || next_milestone(plays),
        recent: recent["plays"] / @window,
        overall: if(since, do: all["plays"] / max(1, (now - since) / @day), else: 0),
        since: since,
        now: now
      })
    end)
  end

  @doc """
  The next round number of plays: 1,000, 5,000, 10,000, 25,000, 50,000, 75,000, 100,000, then every
  100,000 up to a million and every 250,000 after.
  """
  def next_milestone(plays) do
    step = if plays >= 1_000_000, do: 250_000, else: 100_000

    Enum.find([1_000, 5_000, 10_000, 25_000, 50_000, 75_000, 100_000], &(plays < &1)) ||
      (div(plays, step) + 1) * step
  end

  def render(site, p) do
    left = p.goal - p.plays

    prediction =
      cond do
        left <= 0 ->
          ["Already there: **#{num(p.plays)}** now, #{num(-left)} past it."]

        p.recent == 0 and p.overall == 0 ->
          ["No plays to measure a pace by yet."]

        true ->
          {rate, basis} =
            if p.recent > 0, do: {p.recent, "over the last #{@window} days"}, else: {p.overall, "since the first play"}

          at = trunc(p.now + left / rate * @day)

          overall =
            if p.recent > 0 and p.overall > 0 do
              then = trunc(p.now + left / p.overall * @day)

              [
                "-# At the #{rate(p.overall)} a day since #{timestamp(p.since, "D")}, it would be #{timestamp(then, "D")}."
              ]
            else
              []
            end

          [
            "At **#{rate(rate)} plays a day** #{basis}, that's **#{timestamp(at, "D")}** (#{timestamp(at, "R")})."
            | overall
          ]
      end

    card(:brand, [
      text("-# 🏁 Pace · #{user(site, p.username, 40)}\n## #{plural(p.goal, "play")}"),
      separator(),
      text(lines(prediction ++ ["-# #{num(p.plays)} now · #{num(max(0, left))} to go"]))
    ])
  end

  @doc "A rate: 121, 12.5, 0.3."
  def rate(x) when x >= 100, do: num(round(x))
  def rate(x), do: x |> decimals(1) |> String.trim_trailing(".0")
end
