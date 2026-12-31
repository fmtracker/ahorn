defmodule Ahorn.CommandsTest do
  use Ahorn.BotCase
  alias Ahorn.{Reads, State}
  alias Ahorn.Commands.{BotProfile, Crowns, Pace, Plays, Recent, Taste}

  @original "PATCH /webhooks/999/tok/messages/@original"
  @answered "POST /interactions/1/tok/callback"

  defp who_knows do
    for {id, n} <- [{"100", 50}, {"200", 80}, {"300", 999}] do
      link(id)
      member(id)
      plays(id, [{0, 7, "Architects", "", n}])
    end
  end

  test "private profiles show to their owner only" do
    who_knows()

    for {name, option} <- [{"whoknows", "artist"}, {"globalwhoknows", "artist"}] do
      others = "100" |> run(command(name, option, name: "id:7")) |> shown()
      assert others =~ "2 listeners · 130 plays"
      refute others =~ "cara"
      assert "300" |> run(command(name, option, name: "id:7")) |> shown() =~ "999 plays"
    end

    refute "100" |> run(command("server", "artists", [])) |> shown() =~ "999"
    refute "100" |> run(command("crowns", nil, [])) |> shown() =~ "cara"

    assert [{@answered, %{"type" => 4, "data" => %{"flags" => 0x8040}} = body, _}] =
             run("100", command("plays", "artist", name: "id:7", user: "300"))

    assert text(body) =~ "is private"
  end

  test "a failed command leaves no trace in the channel" do
    link("100")
    link("300")
    # cara's profile is not visible to alice.
    assert [{@answered, %{"type" => 5}, _}, {"DELETE" <> _, _, _}, {"POST /webhooks/999/tok", note, _}] =
             run("100", command("recent", nil, user: "300"))

    assert text(note) =~ "Profile not visible"
    assert note["flags"] == 0x8040
  end

  test "what is not worth deferring for is told privately at once" do
    assert [{@answered, %{"type" => 4, "data" => %{"flags" => 0x8040}} = body, _}] = run("100", command("fm", nil, []))
    assert text(body) =~ "Link FmTracker first"
    link("100")
    assert "100" |> run(press("/recent/200/100/2/-")) |> shown() =~ "Not your list"
    assert "100" |> run(command("server", "artists", []), dm: true) |> shown() =~ "Only in servers"
    assert "100" |> run(press("/dev/p/home/-")) |> shown() =~ "Not available"
    assert "100" |> run(command("bot-profile", nil, [])) |> shown() =~ "Manage Server needed"
  end

  test "a crash is told to the user, whether or not it was answered already" do
    link("100")
    assert "100" |> run(press("/recent/100/100/x/-")) |> shown() =~ "Something went wrong"

    Fake.answer(
      femme(%{
        "GET /v1/users/alice" => {200, %{username: "alice"}},
        # Answered already, as the deferral got there first.
        "POST /discord/interactions/1/tok/callback" => fn call ->
          if call.body["type"] == 5, do: 204, else: {400, %{message: "acknowledged", code: 40060}}
        end
      })
    )

    assert {@original, body, _} = "100" |> run(command("pace", nil, [])) |> List.last()
    assert text(body) =~ "Something went wrong"
  end

  test "the card and profile pictures are the website's" do
    link("100")
    play = %{artist: %{id: 7, name: "Architects"}, track: %{id: 8, title: "Seeing Red"}, album: nil, started_at: 5}

    playing = %{
      "GET /v1/users/alice" =>
        {200, %{username: "alice", plays: 100, listening_ms: 0, created_at: 1, now_playing: play}}
    }

    picture = {200, "image/png", "png"}

    Fake.answer(
      femme(
        Map.merge(playing, %{"GET /site/user/alice/card.png" => picture, "GET /site/user/alice/preview.png" => picture})
      )
    )

    assert {_, card, ["fm.png"]} = "100" |> run(command("fm", nil, canvas: true)) |> List.last()
    refute text(card) =~ "Seeing Red"
    assert {_, _, []} = "100" |> run(command("fm", nil, [])) |> List.last()
    assert {_, _, ["profile.png"]} = "100" |> run(command("profile", nil, [])) |> List.last()

    # The website's font has no letters for this one, and its card would leave them out.
    foreign = {200, %{username: "alice", plays: 100, now_playing: put_in(play.track.title, "戦場のメリークリスマス")}}
    Fake.answer(femme(%{"GET /v1/users/alice" => foreign, "GET /site/user/alice/card.png" => picture}))
    assert {_, card, []} = "100" |> run(command("fm", nil, canvas: true)) |> List.last()
    assert text(card) =~ "戦場"

    # Without the website's picture the text says it all.
    Reads.cache() |> Ahorn.Cache.clear()
    Fake.answer(femme(playing))
    assert {_, card, []} = "100" |> run(command("fm", nil, canvas: true)) |> List.last()
    assert text(card) =~ "Seeing Red"
    assert {_, _, []} = "100" |> run(command("profile", nil, [])) |> List.last()
  end

  test "a chart shows the website's covers, nine a gallery, and names what has none" do
    link("100")
    albums = for n <- 1..16, do: %{id: n, name: "Album #{n}", artist: "X", plays: 1}
    covers = for n <- 1..15, into: %{}, do: {"HEAD /site/art/albums/#{n}", {200, "image/jpeg", ""}}
    Fake.answer(femme(Map.merge(covers, %{"GET /v1/users/alice/top/albums" => {200, %{items: albums}}})))

    assert {@original, %{"components" => [%{"components" => parts}]}, []} =
             "100" |> run(pick("/chartp/100/100/4", "30d")) |> List.last()

    assert [9, 6] = for(%{"type" => 12, "items" => items} <- parts, do: length(items))
    assert text(parts) =~ "4×4 · 16 albums · 16 plays"
    assert text(parts) =~ "without a cover: [Album 16]"
    assert [%{"limit" => "16", "from" => _}] = for(call <- Fake.calls(~r/top.albums/), do: call.query)
  end

  test "buttons on image cards from before still work" do
    who_knows()
    assert "100" |> run(press("/srvc/100/artist/1")) |> shown() =~ "Architects"
    assert "100" |> run(press("/crownsc/100/200/1")) |> shown() =~ "1 crown"
  end

  test "answers about a user are kept until they play something" do
    link("100")
    total = fn n -> %{"GET /v1/users/alice" => {200, %{username: "alice", plays: n}}} end

    for n <- [5, 5, 6] do
      calls = Fake.calls(~r/top.artists/)
      Fake.answer(femme(total.(n)))
      run("100", command("top", "artists", []))
      send(self(), {n, calls, length(Fake.calls(~r/top.artists/))})
    end

    assert_received {5, _, 1}
    assert_received {5, _, 0}
    assert_received {6, _, 1}
  end

  test "a long page is shown without links rather than past Discord's limit" do
    link("100")
    long = String.duplicate("x", 60)
    items = for n <- 1..11, do: %{id: 1_000_000 + n, name: long, artist: long, plays: 1}
    Fake.answer(femme(%{"GET /v1/users/alice/top/tracks" => {200, %{items: items}}}))
    text = "100" |> run(command("top", "tracks", [])) |> shown()
    assert String.length(text) < 4000

    history =
      for n <- 1..10,
          do: %{
            id: n,
            listened_at: 1,
            artist: %{id: n, name: long},
            album: %{id: n, title: String.duplicate("*", 60)},
            track: %{id: n, title: String.duplicate("*", 60)}
          }

    Fake.answer(femme(%{"GET /v1/users/alice/scrobbles" => {200, %{scrobbles: history}}}))
    text = "100" |> run(command("recent", nil, [])) |> shown()
    refute text =~ "](<"
    assert String.length(text) < 4000
  end

  test "maintenance turns away everyone but developers" do
    link("100")
    Ahorn.Ops.maintain("Moving *now*")
    assert "100" |> run(command("fm", nil, [])) |> shown() =~ "Moving \\*now\\*"

    assert [{_, %{"type" => 8, "data" => %{"choices" => []}}, _}] =
             run("100", command("artist", nil, name: ""), type: 4)

    assert "777" |> run(command("fm", nil, [])) |> shown() =~ "Link FmTracker first"
    assert State.get(:component, 0) == 0
  end

  test "every page of the dev panel opens" do
    link("100")
    member("100")

    for page <- ~w(home users indexer cache db discord femme presence runtime logins maint) do
      assert "777" |> run(press("/dev/p/#{page}/-")) |> shown() =~ "ahorn dev panel", page
    end

    refute "777" |> run(press("/dev/p/user/100")) |> shown() =~ token("alice")
    assert "777" |> run(press("/dev/ask/unlink/100")) |> shown() =~ "Unlink this account?"
    assert "777" |> run(press("/dev/ask/unlink/-")) |> shown() =~ "Unknown action"
    assert "777" |> run(press("/dev/do/unlink/100")) |> shown() =~ "revoked its token"
    refute Reads.link("100")
  end

  test "a login is polled for, saved, and shown in its message" do
    link("100")
    plays("100", [{0, 7, "Architects", "", 5}])
    {:ok, polls} = Agent.start_link(fn -> 0 end)

    Fake.answer(
      femme(%{
        "POST /oauth/device_authorization" =>
          {200, %{device_code: "d", user_code: "AB-CD", verification_uri: "http://w", expires_in: 60, interval: 1}},
        "POST /oauth/token" => fn _ ->
          if Agent.get_and_update(polls, &{&1, &1 + 1}) == 0,
            do: {400, %{error: "authorization_pending"}},
            else: {200, %{access_token: token("bob"), scope: "read:private"}}
        end
      })
    )

    assert "100" |> run(command("login", nil, [])) |> shown() =~ "AB-CD"
    assert [%{user_id: "100"}] = Ahorn.Logins.pending()
    Process.sleep(2500)
    assert %{fm_username: "bob", indexed_at: 0} = Reads.link("100")
    assert %{num_rows: 0} = Store.query("SELECT * FROM plays")
    # The token of the link before is revoked.
    assert [%{body: %{"token" => old}}] = Fake.calls(~r/oauth.revoke/)
    assert old == token("alice")
    assert text(List.last(Fake.calls(~r/@original/)).body) =~ "Linked to"
    assert Ahorn.Logins.pending() == []
  end

  test "a newer login replaces a pending one" do
    device = {200, %{device_code: "d", user_code: "AB-CD", expires_in: 60, interval: 5}}
    Fake.answer(femme(%{"POST /oauth/device_authorization" => device}))
    run("100", command("login", nil, []))
    run("100", command("login", nil, []))
    Process.sleep(100)
    assert Enum.any?(Fake.calls(~r/@original/), &(text(&1.body) =~ "Sign-in replaced"))
    assert [_] = Ahorn.Logins.pending()
    run("100", command("logout", nil, []))
    assert Ahorn.Logins.pending() == []
  end

  test "crowns go to the most played, first by ID on a tie, with who comes next" do
    row = fn item, name, user, plays, place ->
      %{
        item_id: item,
        name: name,
        discord_user_id: user,
        display_name: "n" <> user,
        fm_username: user,
        plays: plays,
        place: place
      }
    end

    {crowns, holders} =
      Crowns.board([
        row.(1, "A", "9", 50, 1),
        row.(2, "B", "9", 70, 1),
        row.(2, "B", "8", 60, 2),
        row.(3, "C", "8", 40, 1)
      ])

    assert [{%{name: "B"}, %{fm_username: "8"}}, {%{name: "A"}, nil}] = crowns["9"]
    assert [%{user_id: "9", crowns: 2}, %{user_id: "8", crowns: 1}] = holders
  end

  test "shared artists are ranked by what both play, and unidentified ones never match" do
    a = fn id, plays -> %{"id" => id, "name" => "#{id}", "plays" => plays} end
    shared = Taste.shared_artists([a.(0, 9), a.(7, 300), a.(8, 40), a.(5, 1)], [a.(0, 9), a.(8, 200), a.(7, 90)])
    assert [%{"id" => 7, mine: 300, theirs: 90}, %{"id" => 8, mine: 40, theirs: 200}] = shared
    assert Taste.shared_artists([%{"name" => "x", "plays" => 1}], [%{"name" => "x", "plays" => 1}]) == []

    assert Taste.compare_genres(["metalcore", "djent"], ["pop", "Metalcore"]) ==
             %{shared: ["metalcore"], mine: ["djent"], theirs: ["pop"]}
  end

  test "milestones, shares, rates, cursors and image types" do
    for {plays, goal} <- [
          {0, 1000},
          {1000, 5000},
          {47_377, 50_000},
          {100_000, 200_000},
          {950_000, 1_000_000},
          {1_000_000, 1_250_000}
        ],
        do: assert(Pace.next_milestone(plays) == goal)

    assert {Plays.percent(1, 2000), Plays.percent(26, 1000), Plays.percent(50, 100)} == {"<0.1%", "2.6%", "50%"}
    assert {Pace.rate(121.4), Pace.rate(12.5), Pace.rate(3.0)} == {"121", "12.5", "3"}

    for {cursor, valid} <- [
          {"-", true},
          {"1700000000000000_9", true},
          {"", false},
          {"1_", false},
          {"a_1", false},
          {"1/2_3", false}
        ],
        do: assert(Recent.cursor?(cursor) == valid)

    assert BotProfile.image_type(Fake.png([1, 2, 3])) == "image/png"
    assert BotProfile.image_type(<<0::32, "ftypavif">>) == "image/avif"
    assert BotProfile.image_type("<svg/>") == nil
  end
end
