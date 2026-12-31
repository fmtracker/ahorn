defmodule Ahorn.Commands.BotStats do
  @moduledoc """
  /bot-stats: ahorn's health for anyone, privately. Developers also see where it runs: host, database
  and femme addresses, and error details.
  """
  import Ahorn.UI
  alias Ahorn.{Config, Interaction, Ops, Store}

  def run(i), do: Interaction.respond(i, :private, fn -> view(i) end)
  def refresh(i), do: Interaction.respond(i, :update, fn -> view(i) end)

  defp view(i), do: render(Ops.shared_snapshot(), Config.dev?(i.user["id"]))

  def render(s, dev) do
    card(color_of(s), [
      text(
        "-# 🩺 ahorn diagnostics\n## Bot stats\n-# up #{uptime(s.uptime)} · build #{Ops.revision()} · #{Ops.runtime()} · as of #{timestamp(s.at, "T")}"
      ),
      if(s.maintenance, do: text("🚧 **Maintenance mode:** #{multiline(s.maintenance.text, 200)}")),
      separator(),
      parts(s, dev),
      separator(),
      row(
        [button("Refresh", "/botstats", emoji: "🔄")] ++
          if(dev, do: [button("Dev panel", "/dev/p/home/-", emoji: "🧰", style: :primary)], else: [])
      )
    ])
  end

  @doc "Red when the database is down, amber when anything else is degraded, else green."
  def color_of(s) do
    cond do
      match?({:error, _}, s.db) -> :error
      match?({:error, _}, s.femme) or not shards_ready?(s) or s.maintenance != nil or s.index.paused -> :warn
      true -> :ok
    end
  end

  def shards_ready?(s), do: Enum.all?(s.shards, & &1.ready)

  @doc "The body this shares with the /dev overview."
  def parts(s, dev) do
    [
      text(lines(services(s, dev))),
      separator(),
      text(lines(data(s, dev))),
      separator(),
      text(lines(process(s, dev)))
    ]
  end

  defp services(s, dev) do
    ready = Enum.count(s.shards, & &1.ready)
    total = length(s.shards)

    discord =
      if total == 0,
        do: "⚪ **Discord** · no gateway shards in this process",
        else:
          "#{dot(ready == total)} **Discord** · #{ready}/#{total} shards connected · #{latency(average(s.shards))} heartbeat"

    femme =
      case s.femme do
        {:ok, took} -> "🟢 **FmTracker** · healthy · #{latency(took)}"
        {:error, why} -> "🔴 **FmTracker** · unreachable#{if dev, do: ": " <> md(why, 160)}"
      end

    database =
      case s.db do
        {:ok, db} ->
          version = db.version |> String.split() |> hd()

          [
            "🟢 **Database** · PostgreSQL #{md(version, 20)} · #{latency(db.ping)} · schema #{db.migration} · #{bytesize(db.size)}",
            "-# connections: #{db.pool.in_use} in use · #{db.pool.idle} idle · #{db.pool.max} max"
          ]

        {:error, why} ->
          ["🔴 **Database** · unreachable#{if dev, do: ": " <> md(why, 160)}"]
      end

    reach = reach(s.app, ["approximate_guild_count", "approximate_user_install_count"])
    [discord] ++ if(reach == "", do: [], else: ["-# " <> reach]) ++ [femme | database]
  end

  @doc "How far the app reaches, by Discord's approximate counts."
  def reach({:error, _}, _), do: ""

  def reach({:ok, app}, counts) do
    words = %{
      "approximate_guild_count" => "server",
      "approximate_user_install_count" => "user install",
      "approximate_user_authorization_count" => "authorization"
    }

    dots(for count <- counts, n = app[count], do: "≈" <> plural(n, words[count]))
  end

  defp data(s, dev) do
    guilds = with {:ok, guilds} <- s.guilds, do: guilds.guilds, else: (_ -> 0)

    links =
      with {:ok, l} <- s.links do
        [
          "👤 **#{num(l.links)}** linked (#{num(l.private)} private) · #{plural(l.plays, "play")} counted · seen in #{plural(guilds, "server")}"
        ]
      else
        _ -> []
      end

    tables =
      with {:ok, %{tables: [_ | _] = tables}} <- s.db do
        ["-# " <> dots(for t <- tables, do: "#{String.replace(t.name, "_", " ")} ≈#{compact(t.rows)}")]
      else
        _ -> []
      end

    queue =
      with {:ok, l} <- s.links do
        [
          "-# #{num(l.never_indexed)} waiting for a first index · #{num(l.due_full)} due for a rebuild · #{num(l.due_update)} due for an update · #{num(s.index.running)} indexing now"
        ]
      else
        _ -> []
      end

    uses = s.commands |> Enum.map(&elem(&1, 1)) |> Enum.sum()
    shown = s.commands |> Enum.reject(fn {name, _} -> name == "/dev" and not dev end) |> Enum.take(5)

    usage =
      [
        "📈 **Since start** · #{plural(uses, "command")} · #{plural(s.clicks, "click")} · #{num(s.searches)} #{if s.searches == 1, do: "search", else: "searches"} · #{plural(s.failures, "failure")}"
      ] ++
        if(shown == [],
          do: [],
          else: ["-# most used: " <> dots(for {name, uses} <- shown, do: "`#{name}` #{num(uses)}")]
        )

    entries = if s.reads.entries == 1, do: "1 entry", else: "#{num(s.reads.entries)} entries"

    links ++
      tables ++
      [index_line(s.index)] ++
      queue ++
      [
        "⚡ **Caches** · answers: #{entries}, #{hit_rate(s.reads)} · covers: #{num(s.covers.entries)}, #{hit_rate(s.covers)}"
      ] ++ usage
  end

  @doc "What the indexer of this process is doing."
  def index_line(index) do
    state =
      case index do
        %{enabled: false} -> "⚪ **Indexer** · off in this process (AHORN_INDEXER=0)"
        %{paused: true} -> "⏸️ **Indexer** · paused"
        %{pass: nil} -> "🟡 **Indexer** · first pass running"
        %{pass: pass} -> "🟢 **Indexer** · last pass #{timestamp(pass.ended, "R")}, took #{latency(pass.took)}"
      end

    if index.jobs > 0 or index.failed > 0,
      do: "#{state} · #{plural(index.jobs, "job")}, #{num(index.failed)} failed",
      else: state
  end

  defp process(s, dev) do
    host = s.host
    memory = if host.memory, do: " · memory #{bytesize(host.memory - host.available)} of #{bytesize(host.memory)} used"
    load = if host.load, do: " · load #{host.load}"

    [
      "⚙️ **Process** · #{bytesize(:erlang.memory(:total))} in use · RSS #{size(host.rss)} · #{num(:erlang.system_info(:process_count))} Erlang processes",
      "🖥️ **Host** · #{host.system} · #{plural(host.cpus, "CPU")}#{load}#{memory}"
    ] ++
      if dev do
        [
          "-# host `#{code(host.name)}` · pid #{host.pid} · db `#{code(Store.describe())}` · femme `#{code(femme_address())}`"
        ]
      else
        []
      end
  end

  @doc "femme's address without any user and password in it."
  def femme_address, do: Config.get(:femme_url) |> URI.parse() |> Map.put(:userinfo, nil) |> to_string()

  @doc "Text fit for between backticks."
  def code(text), do: String.replace(text, "`", "")

  def dot(true), do: "🟢"
  def dot(false), do: "🔴"
  def size(nil), do: "?"
  def size(bytes), do: bytesize(bytes)

  def hit_rate(%{hits: 0, misses: 0}), do: "no reads yet"
  def hit_rate(%{hits: hits, misses: misses}), do: "#{decimals(100 * hits / (hits + misses), 0)}% hits"

  @doc "A count at a glance: 950, 12.3k, 1.2M."
  def compact(n) when n < 10_000, do: num(n)
  def compact(n) when n < 1_000_000, do: decimals(n / 1000, 1) <> "k"
  def compact(n), do: decimals(n / 1_000_000, 1) <> "M"

  defp average(shards) do
    case for %{latency: latency} <- shards, latency > 0, do: latency do
      [] -> 0
      latencies -> div(Enum.sum(latencies), length(latencies))
    end
  end
end
