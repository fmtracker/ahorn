defmodule Ahorn.Ops do
  @moduledoc """
  What this process knows about itself, for /bot-stats and /dev: usage, maintenance, and a snapshot
  of everything it depends on. With several processes, each has its own.
  """
  alias Ahorn.{Cache, Config, Discord, Femme, Index, Reads, State, Store}

  # Anyone may run /bot-stats, and each snapshot scans tables and asks femme and Discord.
  @shared_ttl :timer.seconds(20)
  # Slow services only leave their part empty.
  @timeout :timer.seconds(4)

  # Built again after a commit.
  @external_resource ".git/logs/HEAD"
  # The commit this was built from; Docker builds have no repository to ask.
  @revision (case System.find_executable("git") &&
                    System.cmd("git", ["describe", "--always", "--dirty= (modified)", "--exclude=*"],
                      stderr_to_stdout: true
                    ) do
               {revision, 0} -> String.trim(revision)
               _ -> "unknown build"
             end)

  def revision, do: @revision
  def runtime, do: "Elixir #{System.version()} · OTP #{System.otp_release()}"

  # Usage.

  def count(%{type: :command, name: name}), do: State.count({:command, name})
  def count(%{type: type}), do: State.count(type)

  # Maintenance, in this process only; a restart turns it off.

  @doc "The message everyone but developers sees instead of an answer, `%{text:, since:}`; nil when off."
  def maintenance, do: State.get(:maintenance)

  def maintain(nil), do: State.delete(:maintenance)

  def maintain(text) do
    # An edited message keeps "on since".
    since = if on = maintenance(), do: on.since, else: System.os_time(:second)
    State.put(:maintenance, %{text: text, since: since})
  end

  # Snapshots.

  @doc "A recent snapshot, shared by everyone asking at about the same time."
  def shared_snapshot do
    {:ok, snapshot} = Reads.cached(:snapshot, @shared_ttl, fn -> {:ok, snapshot()} end)
    snapshot
  end

  def snapshot do
    [db, links, guilds, femme, app] =
      [
        &Store.info/0,
        &link_stats/0,
        fn -> Store.guild_stats() end,
        &femme/0,
        &application/0
      ]
      |> Enum.map(&attempt/1)
      |> Task.yield_many(timeout: @timeout, on_timeout: :kill_task)
      |> Enum.map(fn
        {_, {:ok, result}} -> result
        _ -> {:error, "no answer in #{div(@timeout, 1000)} s"}
      end)

    commands =
      for({{:command, name}, uses} <- State.all({:command, :_}), do: {"/" <> name, uses})
      |> Enum.sort_by(fn {name, uses} -> {-uses, name} end)

    %{
      at: System.os_time(:second),
      uptime: uptime(),
      maintenance: maintenance(),
      shards: Discord.Shards.status(),
      db: db,
      links: links,
      guilds: guilds,
      femme: femme,
      app: app,
      covers: Cache.stats(Ahorn.Art.cache()),
      reads: Cache.stats(Reads.cache()),
      index: index(),
      commands: commands,
      clicks: State.get(:component, 0),
      searches: State.get(:autocomplete, 0),
      failures: State.get(:failures, 0),
      host: host()
    }
  end

  # A crash of one part must not take the others down.
  defp attempt(fun) do
    Task.async(fn ->
      try do
        {:ok, fun.()}
      rescue
        error -> {:error, Exception.message(error)}
      catch
        :exit, reason -> {:error, Exception.format_exit(reason)}
      end
    end)
  end

  def uptime, do: System.monotonic_time(:millisecond) - Config.get(:started)

  def link_stats do
    now = System.os_time(:second)

    Store.link_stats(
      now: now,
      full_before: now - div(Index.full_every(), 1000),
      update_before: now - div(Index.update_every(), 1000)
    )
  end

  @doc "How long femme took to say it is healthy, in microseconds; raises when it does not."
  def femme do
    started = System.monotonic_time(:microsecond)
    Reads.get!(Femme.health(%Femme{}))
    System.monotonic_time(:microsecond) - started
  end

  @doc "Discord's view of the app. Its approximate counts change slowly, so it is asked once a minute."
  def application, do: Reads.get!(Reads.cached(:application, :timer.minutes(1), &Discord.application/0))

  def index do
    %{
      enabled: Config.get(:indexer),
      paused: State.get(:index_paused, false),
      running: length(Index.running()),
      pass: State.get(:index_pass),
      jobs: State.get(:index_jobs, 0),
      failed: State.get(:index_failed, 0)
    }
  end

  @doc "The machine and this process in it; what /proc does not tell is nil."
  def host do
    {:ok, name} = :inet.gethostname()
    memory = proc_kb("/proc/meminfo")

    load =
      with {:ok, text} <- File.read("/proc/loadavg"),
           [a, b, c | _] <- String.split(text),
           do: "#{a} / #{b} / #{c}",
           else: (_ -> nil)

    %{
      name: to_string(name),
      system: to_string(:erlang.system_info(:system_architecture)),
      cpus: System.schedulers_online(),
      pid: System.pid(),
      load: load,
      memory: memory["MemTotal"],
      available: memory["MemAvailable"],
      rss: rss()
    }
  end

  @doc "This process's memory as the system counts it, in bytes."
  def rss, do: proc_kb("/proc/self/status")["VmRSS"]

  # The "Key:   123 kB" lines of a /proc file, in bytes.
  defp proc_kb(path) do
    case File.read(path) do
      {:ok, text} ->
        for [_, key, kb] <- Regex.scan(~r/^(\w+):\s+(\d+) kB$/m, text),
            into: %{},
            do: {key, String.to_integer(kb) * 1024}

      _ ->
        %{}
    end
  end
end
