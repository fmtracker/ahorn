defmodule Ahorn.BotCase do
  @moduledoc """
  Tests against PostgreSQL and `Ahorn.Fake`. femme knows alice (100, token "a…"), bob (200, "b…") and
  cara (300, "c…", private); each has a link, and `run/2` is an interaction as Discord sends it.
  """
  use ExUnit.CaseTemplate
  alias Ahorn.{Cache, Fake, State, Store}

  @guild "900"
  @users %{"100" => "alice", "200" => "bob", "300" => "cara"}

  using do
    quote do
      import Ahorn.BotCase
      alias Ahorn.{Fake, Store}
      @moduletag :database
    end
  end

  setup do
    Store.query("TRUNCATE links, items, plays, guild_users, bot_settings CASCADE")
    State.delete_all(:_)
    State.put(:app_id, "999")
    Cache.clear(Ahorn.Reads.cache())
    Cache.clear(Ahorn.Art.cache())
    Fake.answer(femme(%{}))
    :ok
  end

  def token(name), do: String.duplicate(String.first(name), 32)
  def guild, do: @guild

  @doc "Links a user, their index up to date unless told otherwise."
  def link(id, attrs \\ []) do
    name = @users[id]

    Store.upsert_link(
      discord_user_id: id,
      fm_username: name,
      access_token: token(name),
      scope: "read:private",
      created_at: 1
    )

    now = System.os_time(:second)

    attrs = Keyword.merge([indexed_at: now, updated_at: now, is_private: name == "cara", play_total: 0], attrs)
    for {key, value} <- attrs, do: Store.query("UPDATE links SET #{key} = $1 WHERE discord_user_id = $2", [value, id])
    Ahorn.Reads.link(id)
  end

  @doc "Counts plays: `plays(\"100\", [{0, 7, \"Architects\", \"\", 50}])`."
  def plays(id, rows) do
    Store.name_items(for {kind, item, name, artist, _} <- rows, do: {kind, item, name, artist})

    for {kind, item, _, _, n} <- rows,
        do: Store.query("INSERT INTO plays VALUES ($1, $2, $3, $4)", [id, kind, item, n])
  end

  def member(id),
    do:
      Store.see_guild_user(
        guild_id: @guild,
        discord_user_id: id,
        display_name: "nick#{id}",
        seen_at: System.os_time(:second)
      )

  @doc """
  Answers for everything. `overrides` maps "METHOD /path" to an answer or a function of the call;
  profiles, totals and Discord have defaults.
  """
  def femme(overrides) do
    fn method, path, call ->
      case overrides["#{method} #{path}"] do
        nil -> default(method, path, call)
        fun when is_function(fun) -> fun.(call)
        answer -> answer
      end
    end
  end

  defp default("GET", "/v1/me", call) do
    with "Bearer " <> token <- call.headers["authorization"],
         {_, name} <- Enum.find(@users, fn {_, name} -> token(name) == token end) do
      {200, %{username: name, is_private: name == "cara"}}
    else
      _ -> Fake.error(401, "unauthorized")
    end
  end

  defp default("GET", "/v1/users/" <> rest, call) do
    [name | path] = String.split(rest, "/", parts: 2)
    owner = call.headers["authorization"] == "Bearer " <> token(name)

    case path do
      _ when name == "cara" and not owner -> Fake.error(404, "not_found")
      [] -> {200, %{username: name, created_at: 1, plays: 100, listening_ms: 5_400_000, now_playing: nil}}
      ["scrobbles"] -> {200, %{scrobbles: []}}
      ["stats/summary"] -> {200, %{plays: 100, listening_ms: 0, artists: 3, albums: 2, tracks: 1}}
      ["top/" <> _] -> {200, %{items: []}}
      ["similarity"] -> {200, %{shared_taste: 72.4}}
      _ -> Fake.error(404, "not_found")
    end
  end

  defp default("GET", "/v1/artists/" <> id, _),
    do: {200, %{id: String.to_integer(id), name: "Artist #{id}", genres: [], plays: 900, listeners: 9}}

  defp default("GET", "/v1/art/" <> _, _), do: {200, "image/svg+xml", "<svg/>"}
  defp default("GET", "/discord/guilds/900", _), do: {200, %{name: "Server"}}
  defp default("POST", "/discord/interactions/" <> _, _), do: 204
  defp default("DELETE", "/discord/webhooks/" <> _, _), do: 204
  defp default(_, "/discord/webhooks/" <> _, _), do: {200, %{id: "1"}}
  defp default("POST", "/oauth/revoke", _), do: 200
  defp default(_, _, _), do: Fake.error(404, "not_found")

  @doc "Runs an interaction and gives what Discord was told, as `[{\"METHOD path\", body, files}]`."
  def run(id, data, opts \\ []) do
    user = %{"id" => id, "username" => "user#{id}"}
    type = if data["custom_id"], do: if(data["components"], do: 5, else: 3), else: opts[:type] || 2

    raw = %{"id" => "1", "token" => "tok", "application_id" => "999", "type" => type, "data" => data}

    raw =
      if opts[:dm],
        do: Map.put(raw, "user", user),
        else:
          Map.merge(raw, %{
            "guild_id" => @guild,
            "member" => %{"user" => user, "permissions" => opts[:permissions] || "0"}
          })

    before = length(Fake.calls(~r/discord/))
    # As the gateway does, in a process of its own.
    Task.await(Task.async(fn -> Ahorn.Router.run(raw) end), 10_000)

    for call <- Enum.drop(Fake.calls(~r/discord/), before), call.method != "GET" do
      {"#{call.method} #{String.replace_prefix(call.path, "/discord", "")}", call.body, call.files}
    end
  end

  @doc "A command's data: `command(\"plays\", \"artist\", name: \"id:7\", user: \"200\")`."
  def command(name, sub \\ nil, options) do
    options =
      for {key, value} <- options,
          do: %{"name" => "#{key}", "type" => if(key == :user, do: 6, else: 3), "value" => value}

    users = for %{"type" => 6, "value" => id} <- options, into: %{}, do: {id, %{"id" => id, "username" => "user#{id}"}}
    options = if sub, do: [%{"type" => 1, "name" => sub, "options" => options}], else: options
    %{"name" => name, "options" => options, "resolved" => %{"users" => users}}
  end

  def press(id), do: %{"custom_id" => id, "component_type" => 2}
  def pick(id, value), do: %{"custom_id" => id, "component_type" => 3, "values" => [value]}

  @doc "All the text a message shows."
  def text(%{"content" => content}), do: content
  def text(%{} = map), do: map |> Map.values() |> Enum.map_join("\n", &text/1)
  def text(list) when is_list(list), do: Enum.map_join(list, "\n", &text/1)
  def text(_), do: ""

  @doc "The text of the last thing Discord was told."
  def shown(calls), do: calls |> List.last() |> elem(1) |> text()
end
