defmodule Ahorn.Application do
  @moduledoc false
  use Application
  require Logger

  @impl true
  def start(_, _) do
    # Tests start what they need themselves.
    if Application.get_env(:ahorn, :start, true) do
      logging()
      Ahorn.Config.load()
      Ahorn.State.init()
      Logger.info("starting api=#{Ahorn.Config.get(:femme_url) |> URI.parse() |> Map.put(:userinfo, nil)}")

      Supervisor.start_link(children(),
        strategy: :one_for_one,
        max_restarts: 10,
        max_seconds: 60,
        name: Ahorn.Supervisor
      )
    else
      Supervisor.start_link([], strategy: :one_for_one)
    end
  rescue
    # A setting is missing or wrong.
    error in ArgumentError ->
      Logger.error("ahorn exited err=#{Exception.message(error)}")
      {:error, Exception.message(error)}
  end

  @impl true
  def prep_stop(state) do
    Logger.info("shutting down")
    state
  end

  # In order of start, so each finds what it needs; they stop in reverse.
  defp children do
    services() ++
      web(Ahorn.Config.get(:web_listen)) ++
      [%{id: :commands, start: {__MODULE__, :sync_commands, []}}] ++
      if(Ahorn.Config.get(:indexer), do: [Ahorn.Indexer], else: []) ++
      [Ahorn.Members, %{id: Ahorn.Discord.Shards, start: {Ahorn.Discord.Shards, :start_link, [nil]}}]
  end

  @doc "What commands run on, without Discord's gateway."
  def services do
    [
      # Kept-alive connections per host, opened as needed and closed after a quiet minute. A TLS
      # connection holds the last pictures it carried until it hibernates.
      {Finch,
       name: Ahorn.Finch,
       pools: %{
         default: [
           size: 64,
           conn_max_idle_time: 50_000,
           pool_max_idle_time: 60_000,
           conn_opts: [transport_opts: [hibernate_after: 500]]
         ]
       }},
      {Ahorn.Store, Ahorn.Config.get(:database_url)},
      {Ahorn.Cache, name: Ahorn.Reads.cache(), max: Ahorn.Reads.size()},
      {Ahorn.Cache, name: Ahorn.Art.cache(), max: Ahorn.Art.size()},
      {Registry, keys: :unique, name: Ahorn.Indexing},
      {Task.Supervisor, name: Ahorn.Tasks},
      Supervisor.child_spec({Task.Supervisor, name: Ahorn.LoginTasks}, id: Ahorn.LoginTasks),
      Ahorn.Logins
    ]
  end

  # The sign-in pages femme's FEMME_WEB_URL points at.
  defp web(nil), do: []

  defp web({ip, port}) do
    [
      {Bandit,
       plug: Ahorn.Web,
       ip: ip,
       port: port,
       thousand_island_options: [num_acceptors: 2, read_timeout: 10_000, shutdown_timeout: 10_000]}
    ]
  end

  @doc false
  def sync_commands do
    commands = Ahorn.Commands.all(MapSet.size(Ahorn.Config.get(:dev_ids)) > 0)

    case Ahorn.Discord.put_commands(commands, Ahorn.Config.get(:guild_ids)) do
      {:ok, _} -> :ignore
      {:error, error} -> {:error, "sync commands: " <> Exception.message(error)}
    end
  end

  # AHORN_LOG_LEVEL and AHORN_LOG_FORMAT; the level can be changed while running, from /dev.
  defp logging do
    level = %{"debug" => :debug, "warn" => :warning, "warning" => :warning, "error" => :error}
    Logger.configure(level: Map.get(level, String.downcase(System.get_env("AHORN_LOG_LEVEL", "")), :info))

    if System.get_env("AHORN_LOG_FORMAT") == "json",
      do: :logger.update_handler_config(:default, :formatter, {Ahorn.LogJSON, %{}})
  end
end
