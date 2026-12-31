defmodule Ahorn.Commands do
  @moduledoc "The slash commands as Discord registers them."
  alias Ahorn.Kind
  alias Ahorn.Commands.{Top, Year}

  @string 3
  @integer 4
  @boolean 5
  @user 6
  @attachment 11
  @everywhere [0, 1, 2]
  # Server charts mean nothing in DMs.
  @in_servers [0]
  @manage_server 0x20

  @doc "Every command; /dev only when `dev`, so it stays out of everyone's list without developers."
  def all(dev) do
    [
      command("whoknows", "Who in this server listens to an artist, album or track the most",
        options: named(&"Who in this server listens to #{&1} the most")
      ),
      command("globalwhoknows", "Who on ahorn listens to an artist, album or track the most",
        options: named(&"Who on ahorn listens to #{&1} the most")
      )
    ] ++
      for kind <- Kind.indexed() do
        command("#{kind}", "Overview of #{Kind.article(kind)}: stats, listeners and your plays", options: [name(kind)])
      end ++
      [
        command("profile", "An FmTracker profile: totals, streaks, favourites and activity",
          options: [user("Whose profile (defaults to you)")]
        ),
        command("top", "Most played artists, albums or tracks",
          options:
            for kind <- Kind.all() do
              sub(Kind.plural(kind), about_top(kind), [
                period("Time span (defaults to all time)"),
                user("Whose top list (defaults to you)")
              ])
            end
        ),
        command("fm", "Show what you or someone else is listening to",
          options: [
            user("Whose listening to show (defaults to you)"),
            option(@boolean, "canvas", "Show it as an image card")
          ]
        ),
        command("recent", "Browse recently played tracks", options: [user("Whose plays to show (defaults to you)")]),
        command("login", "Link your FmTracker account"),
        command("logout", "Unlink your FmTracker account and revoke ahorn's access"),
        command("update", "Re-read all your plays now, such as after correcting, importing or syncing history"),
        command("chart", "A grid of your most played album covers",
          options: [
            option(@integer, "size", "How many covers a side (defaults to 3×3)",
              choices: for(n <- 3..5, do: %{name: "#{n}×#{n}", value: n})
            ),
            period("Time span (defaults to the last 7 days)"),
            user("Whose chart (defaults to you)")
          ]
        ),
        command("taste", "Compare your taste with someone else's",
          options: [
            option(@user, "user", "Who to compare with", required: true),
            period("Time span of the top artists (defaults to all time)")
          ]
        ),
        command("server", "What this server's members play the most",
          contexts: @in_servers,
          options:
            for kind <- Kind.indexed() do
              sub(Kind.plural(kind), "The #{Kind.plural(kind)} this server's members play the most", [])
            end
        ),
        command("crowns", "Artists someone plays more than anyone else in this server",
          contexts: @in_servers,
          options: [user("Whose crowns (defaults to you)")]
        ),
        command("plays", "How often you or someone else played an artist, album or track",
          options: named(&"How often you or someone else played #{&1}", [user("Whose plays (defaults to you)")])
        ),
        command("pace", "When you'll reach your next play milestone at your current pace",
          options: [
            option(@integer, "goal", "A play count to reach (defaults to the next milestone)", min_value: 1),
            user("Whose pace (defaults to you)")
          ]
        ),
        command("year", "A year in review: totals, favourites, genres and the busiest month",
          options: [
            option(@integer, "year", "Which year (defaults to this one)", min_value: Year.first()),
            user("Whose year (defaults to you)")
          ]
        ),
        command("recommend", "Artists or tracks you haven't played yet, from your taste",
          options: [
            option(@string, "kind", "Artists or tracks (defaults to artists)",
              choices: [%{name: "Artists", value: "artists"}, %{name: "Tracks", value: "tracks"}]
            )
          ]
        ),
        command("neighbours", "FmTracker users whose taste is closest to yours"),
        # Only where ahorn is a member: a user install has no profile in a server.
        command("bot-profile", "ahorn's nickname, avatar, banner and bio in this server; nothing given shows them",
          contexts: @in_servers,
          integration_types: [0],
          default_member_permissions: "#{@manage_server}",
          options: [
            option(@string, "nick", "Its nickname here", max_length: 32),
            option(@attachment, "avatar", "Its avatar here: PNG, JPEG, GIF, WebP or AVIF, up to 10 MB"),
            option(@attachment, "banner", "Its profile banner here, same formats"),
            option(@string, "bio", "Its about me here", max_length: 190),
            option(@boolean, "reset", "Go back to the global profile: clears everything set here")
          ]
        ),
        command("bot-stats", "How ahorn and the services behind it are doing")
      ] ++
      if(dev,
        do: [command("dev", "ahorn's control panel, for its developers", options: [user("Open this user's page")])],
        else: []
      )
  end

  defp command(name, description, opts \\ []) do
    Map.merge(
      %{type: 1, name: name, description: description, options: [], contexts: @everywhere, integration_types: [0, 1]},
      Map.new(opts)
    )
  end

  defp option(type, name, description, opts \\ []),
    do: Map.merge(%{type: type, name: name, description: description}, Map.new(opts))

  defp sub(name, description, options), do: option(1, name, description, options: options)
  defp user(description), do: option(@user, "user", description)

  defp period(description),
    do:
      option(@string, "period", description,
        choices: for({key, label, _} <- Top.periods(), do: %{name: label, value: key})
      )

  defp name(kind), do: option(@string, "name", "The #{kind} (defaults to what you're playing)", autocomplete: true)

  # Artist, album and track subcommands, each with a name to autocomplete.
  defp named(describe, more \\ []),
    do: for(kind <- Kind.indexed(), do: sub("#{kind}", describe.(Kind.article(kind)), [name(kind) | more]))

  defp about_top(:country), do: "Countries of the artists you play the most"
  defp about_top(:year), do: "Release years you play the most"
  defp about_top(kind), do: "Most played #{Kind.plural(kind)}"
end
