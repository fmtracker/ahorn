alias Ahorn.{Config, Fake, State}

base = Fake.start()
State.init()

for {key, value} <- [
      discord_token: "bot",
      discord_api: base <> "/discord",
      client_id: "app-client",
      femme_url: base,
      site: base <> "/site",
      trust_proxy: false,
      guild_ids: [],
      indexer: false,
      dev_ids: MapSet.new(["777"]),
      shards: nil,
      started: System.monotonic_time(:millisecond)
    ],
    do: Config.put(key, value)

if url = System.get_env("AHORN_TEST_DATABASE_URL") do
  # A schema of its own, so the database may hold anything else.
  schema = "ahorn_test_#{System.os_time(:millisecond)}"

  {:ok, conn} =
    url
    |> Ahorn.Store.connection()
    |> Keyword.take([:hostname, :port, :username, :password, :database])
    |> Postgrex.start_link()

  Postgrex.query!(conn, "CREATE EXTENSION IF NOT EXISTS pg_trgm SCHEMA public", [])
  Postgrex.query!(conn, "CREATE SCHEMA #{schema}", [])
  ExUnit.after_suite(fn _ -> Postgrex.query!(conn, "DROP SCHEMA #{schema} CASCADE", []) end)

  Config.put(:database_url, url <> if(url =~ "?", do: "&", else: "?") <> "search_path=#{schema},public")
  {:ok, _} = Supervisor.start_link(Ahorn.Application.services(), strategy: :one_for_one)
  ExUnit.start(assert_receive_timeout: 1000)
else
  {:ok, _} = Finch.start_link(name: Ahorn.Finch)
  IO.puts("AHORN_TEST_DATABASE_URL is not set: leaving out the tests that need PostgreSQL")
  ExUnit.start(exclude: :database, assert_receive_timeout: 1000)
end
