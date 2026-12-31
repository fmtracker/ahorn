defmodule Ahorn.ConfigTest do
  use ExUnit.Case, async: true
  alias Ahorn.{Commands, Store}

  # load/1 stores what it reads, so only refusals are tried here.
  @env %{"DISCORD_TOKEN" => "t", "FEMME_CLIENT_ID" => "c", "AHORN_DATABASE_URL" => "postgres://a@h/d"}

  test "refuses settings that cannot work, naming them" do
    for {key, value} <- [
          {"DISCORD_TOKEN", ""},
          {"FEMME_CLIENT_ID", ""},
          {"AHORN_DATABASE_URL", ""},
          {"FEMME_API_URL", "ftp://x"},
          {"FMTRACKER_WEB_URL", "https://x/?q=1"},
          {"AHORN_DEV_IDS", "12,abc"},
          {"AHORN_WEB_LISTEN", "nowhere"},
          {"DISCORD_SHARD_COUNT", "0"}
        ] do
      assert_raise ArgumentError, ~r/#{key}/, fn -> Ahorn.Config.load(Map.put(@env, key, value)) end
    end

    assert_raise ArgumentError, ~r/DISCORD_SHARD_COUNT/, fn ->
      Ahorn.Config.load(Map.put(@env, "DISCORD_SHARD_IDS", "0"))
    end

    env = Map.merge(@env, %{"DISCORD_SHARD_IDS" => "0,2", "DISCORD_SHARD_COUNT" => "2"})
    assert_raise ArgumentError, ~r/DISCORD_SHARD_IDS/, fn -> Ahorn.Config.load(env) end
  end

  test "reads the database URLs pgx took" do
    opts = Store.connection("postgres://ahorn:p%40ss@db.example/ahorn?sslmode=disable&pool_max_conns=7&search_path=x")

    assert Keyword.take(opts, [:hostname, :port, :username, :password, :database, :pool_size, :sslmode, :parameters]) ==
             [
               hostname: "db.example",
               port: 5432,
               username: "ahorn",
               password: "p@ss",
               database: "ahorn",
               pool_size: 7,
               sslmode: "disable",
               parameters: [search_path: "x"]
             ]

    assert Store.connection("postgres://a@h/d")[:pool_size] == 20
    assert Store.connection("postgres:///d?host=/run/pg")[:socket_dir] == "/run/pg"
  end

  test "every command is one Discord takes" do
    check = fn check, option ->
      assert option.name =~ ~r/\A[a-z-]{1,32}\z/
      assert String.length(option.description) in 1..100
      options = option[:options] || []
      assert length(options) <= 25
      Enum.each(options, &check.(check, &1))
    end

    commands = Commands.all(true)
    Enum.each(commands, &check.(check, &1))
    assert length(Enum.uniq_by(commands, & &1.name)) == 24
    refute Enum.any?(Commands.all(false), &(&1.name == "dev"))
  end
end
