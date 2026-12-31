defmodule Ahorn.IndexTest do
  use Ahorn.BotCase
  alias Ahorn.{Index, Items, Reads}

  defp counts(id),
    do: Store.query("SELECT kind, item_id, plays FROM plays WHERE discord_user_id = $1 ORDER BY 1, 2", [id]).rows

  defp play(id, at, artist \\ 7),
    do: %{
      id: id,
      listened_at: at,
      artist: %{id: artist, name: "Artist #{artist}"},
      track: %{id: 80, title: "T"},
      album: nil
    }

  defp profile(plays), do: {200, %{username: "alice", plays: plays}}

  test "migrations run once, also when started again" do
    assert Store.migrate() == :ignore
    assert Store.info().migration == 5
  end

  test "a rebuild reads every page once and replaces the counts" do
    link = link("100", indexed_at: 0)
    plays("100", [{0, 1, "Old", "", 5}])
    artists = for n <- 1..450, do: %{id: n, name: "A#{n}", plays: 1000 - n}

    page = fn call ->
      {offset, limit} = {String.to_integer(call.query["offset"] || "0"), String.to_integer(call.query["limit"])}
      # Ranks shifted between pages: an entry comes twice.
      {200, %{items: Enum.slice(artists, max(0, offset - 1), limit)}}
    end

    Fake.answer(
      femme(%{
        "GET /v1/users/alice" => profile(4000),
        "GET /v1/users/alice/stats/summary" => {200, %{artists: 451, albums: 0, tracks: 1}},
        "GET /v1/users/alice/top/artists" => page,
        "GET /v1/users/alice/top/tracks" =>
          {200, %{items: [%{id: 9, name: "İT", artist: "A1", plays: 3}, %{name: "unknown", plays: 1}]}},
        "GET /v1/users/alice/scrobbles" => {200, %{scrobbles: [play(55, 1000)]}}
      })
    )

    assert Index.full(link) == :ok
    rows = counts("100")
    assert length(rows) == 451
    assert [0, 1, 999] in rows
    assert [2, 9, 3] in rows
    assert %{cursor_at: 1000, cursor_id: 55, play_total: 4000, is_private: false} = Reads.link("100")
    assert Store.get_item(kind: 2, id: 9).name_key == "it"
    assert length(Fake.calls(~r/top.artists/)) == 3
  end

  test "an update counts the plays since the cursor" do
    link = link("100", cursor_at: 100, cursor_id: 1, play_total: 10)
    plays("100", [{0, 7, "Old name", "", 5}])
    history = [play(3, 120), play(2, 110), play(1, 100)]

    Fake.answer(
      femme(%{
        "GET /v1/users/alice" => profile(12),
        "GET /v1/users/alice/scrobbles" => {200, %{scrobbles: history, next: "x"}}
      })
    )

    assert Index.update(link) == :ok
    assert counts("100") == [[0, 7, 7], [2, 80, 2]]
    assert %{cursor_id: 3, play_total: 12} = Reads.link("100")
    assert Store.get_item(kind: 0, id: 7).name == "Artist 7"

    # The same update by another process, which read the link before: counted once.
    assert Index.update(link) == :ok
    assert counts("100") == [[0, 7, 7], [2, 80, 2]]
  end

  test "an update rebuilds when history cannot explain femme's total" do
    link = %{play_total: 10}
    assert Index.stale(link, 12, [1, 2]) == nil
    assert Index.stale(link, 10, [1]) == nil
    assert Index.stale(link, 15, [1, 2]) =~ "3 plays the index cannot see"
    assert Index.stale(link, 8, []) =~ "2 plays were deleted"
    assert Index.stale(link, 10, :too_far) =~ "too far"
  end

  test "a revoked token drops the link, but not one made again meanwhile" do
    link = link("100")
    Fake.answer(femme(%{"GET /v1/me" => Fake.error(401, "unauthorized")}))
    Store.query("UPDATE links SET access_token = 'new'")
    assert Index.update(link) == {:error, :revoked}
    assert Reads.link("100")
    assert Index.update(Reads.link("100")) == {:error, :revoked}
    refute Reads.link("100")
  end

  test "a rebuild for a link replaced meanwhile changes nothing" do
    link = link("100")
    plays("100", [{0, 7, "Architects", "", 5}])
    Store.query("UPDATE links SET access_token = 'new'")
    assert Index.full(link) == {:error, :link_changed}
    assert counts("100") == [[0, 7, 5]]
  end

  test "a user is indexed once at a time, and work past its time is stopped" do
    link = link("100")
    test = self()

    slow = fn _ ->
      send(test, :asked)
      Process.sleep(300)
      {200, %{username: "alice"}}
    end

    Fake.answer(femme(%{"GET /v1/me" => slow}))
    first = Task.async(fn -> Index.update(link) end)
    assert_receive :asked
    assert Index.running() == ["100"]
    assert Index.update(link) == {:error, :busy}
    assert Task.await(first) == :ok
    assert Index.update(link, 50) == {:error, :timeout}
    # The registry notices a stopped process a moment later.
    Process.sleep(20)
    refute Index.running?("100")
  end

  test "failures back off, a minute doubling up to six hours" do
    assert Enum.map([0, 1, 5, 9, 40], &Index.retry_delay/1) == [60, 120, 1920, 21600, 21600]
    link = link("100")
    Index.job_done(link, {:error, :timeout})
    assert %{index_failures: 1, retry_at: at} = Reads.link("100")
    assert at > System.os_time(:second)
    Index.job_done(link, {:error, :busy})
    assert Reads.link("100").index_failures == 1
  end

  test "an artist femme joined into another keeps their listeners under the new one" do
    for id <- ["100", "200"], do: link(id)
    plays("100", [{0, 7, "Ke$ha", "", 50}, {0, 70, "Kesha", "", 5}])
    plays("200", [{0, 7, "Ke$ha", "", 80}])

    Fake.answer(femme(%{"GET /v1/artists/7" => {200, %{id: 70, name: "Kesha", plays: 1, listeners: 1, genres: []}}}))
    text = "100" |> run(command("globalwhoknows", "artist", name: "id:7")) |> shown()
    assert text =~ "2 listeners · 135 plays"
    assert text =~ "/artist/70"
    assert Store.get_item(kind: 0, id: 7) == nil
    assert counts("100") == [[0, 70, 55]]
    assert %{indexed_at: 1} = Reads.link("200")
  end

  test "names are found by title, by artist and title, and preferring one's own" do
    link("100")
    plays("100", [{2, 2, "Song", "Second", 1}])
    Store.name_items([{2, 1, "Song", "First"}])
    assert Items.resolve("100", :track, "song").id == 2
    assert Items.resolve("100", :track, "first - SONG").id == 1
    assert {:halt, view} = catch_throw(Items.resolve("100", :track, "nope"))
    assert text(JSON.decode!(JSON.encode!(view.components))) =~ "Nothing found"
  end
end
