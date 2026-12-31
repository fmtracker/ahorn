defmodule Ahorn.Commands.Dev do
  @moduledoc """
  The /dev panel, for the Discord users in AHORN_DEV_IDS. It is one private message: the menu at its
  bottom switches pages, buttons act, and risky actions ask first. Every interaction is checked
  again, and every action is logged with who took it.

  Custom IDs: /dev/p/{page}/{arg} shows a page, /dev/ask/{action}/{arg} asks before
  /dev/do/{action}/{arg} acts. arg is "-" when there is none.
  """
  import Ahorn.UI
  import Ahorn.Commands.BotStats, only: [code: 1, compact: 1, dot: 1, hit_rate: 1, index_line: 1, reach: 2, size: 1]
  require Logger

  alias Ahorn.{
    Art,
    Cache,
    Commands,
    Config,
    Discord,
    Femme,
    Index,
    Indexer,
    Interaction,
    Logins,
    Members,
    Ops,
    Presence,
    Reads,
    State,
    Store
  }

  alias Ahorn.Commands.BotStats

  # Key, label, emoji and what it is about.
  @pages [
    {"home", "Overview", "🏠", "Everything at a glance"},
    {"users", "Users", "👤", "Linked accounts: find, inspect, fix"},
    {"indexer", "Indexer", "🗂️", "The Who Knows index: run, pause, queue"},
    {"cache", "Caches", "⚡", "Cached answers and covers"},
    {"db", "Database", "🐘", "PostgreSQL, pool, tables, cleanup"},
    {"discord", "Discord", "🎮", "Shards, installs, servers, commands"},
    {"femme", "FmTracker", "🎧", "The femme API"},
    {"presence", "Presence", "🟢", "The bot's status and activity"},
    {"runtime", "Runtime", "⚙️", "Memory, log level, shutdown"},
    {"logins", "Sign-ins", "🔑", "Pending /login sign-ins"},
    {"maint", "Maintenance", "🚧", "Turn everyone else away for a while"}
  ]

  @users_per_page 10
  # A big library's rebuild included.
  @timeout :timer.minutes(2)
  @log_levels ~w(debug info warning error)a
  @status_labels %{"online" => "Online", "idle" => "Idle", "dnd" => "Do not disturb", "invisible" => "Invisible"}
  @activity_labels %{
    "playing" => "Playing …",
    "listening" => "Listening to …",
    "watching" => "Watching …",
    "competing" => "Competing in …",
    "custom" => "Custom status"
  }
  # Discord cuts activity texts here.
  @max_activity 128

  def run(i) do
    only_devs!(i)

    {page, arg} =
      if user = Interaction.option(i, "user"), do: {"user", user}, else: {"home", "-"}

    Interaction.respond(i, :private, fn -> page(page, arg, nil) end)
  end

  def component(type, path, i) do
    only_devs!(i)
    handle(path, i, type)
  end

  defp only_devs!(i) do
    unless Config.dev?(i.user["id"]) do
      Logger.warning("dev panel refused user=#{i.user["id"]}")
      Interaction.halt(:muted, "Not available", "This is for ahorn's developers.")
    end
  end

  defp handle(["p", page, arg], i, :component), do: show(i, page, arg)
  defp handle(["nav"], i, _), do: show(i, Interaction.picked(i), "-")
  defp handle(["user"], i, _), do: show(i, "user", Interaction.picked(i))
  defp handle(["pick"], i, _), do: show(i, "user", Interaction.picked(i))
  defp handle(["ask", action, arg], i, _), do: Interaction.respond(i, :update, fn -> ask(action, arg) end)

  defp handle(["guild"], i, _),
    do: Interaction.respond(i, :update, fn -> ask("forgetguild", Interaction.picked(i)) end)

  defp handle(["do", action, arg], i, _) do
    audit(i, action, arg)

    try do
      Interaction.respond(i, :update, fn ->
        {page, page_arg, flash} = act(action, arg)
        page(page, page_arg, flash)
      end)
    after
      # Confirmed, so it happens even when the message could not say so.
      if action == "shutdown", do: System.stop()
    end
  end

  defp handle(["loglevel"], i, _) do
    level = Enum.find(@log_levels, &("#{&1}" == Interaction.picked(i))) || raise ArgumentError, "bad log level"
    audit(i, "log-level", level)
    Logger.configure(level: level)
    show(i, "runtime", "-", {:ok, "Logging at **#{level}** and above."})
  end

  defp handle(["status"], i, _) do
    status = Interaction.picked(i)
    status in Presence.statuses() || raise ArgumentError, "bad status #{inspect(status)}"
    audit(i, "status", status)
    Interaction.respond(i, :update, fn -> page("presence", "-", change_presence(%{"status" => status})) end)
  end

  # Forms, and what they were filled in with.

  defp handle(["find"], i, _) do
    input = %{type: 4, style: 1, custom_id: "username", required: true, max_length: 64, placeholder: "elis"}
    form(i, "/dev/m/find", "Find a linked account", [{"FmTracker username", input}])
  end

  defp handle(["m", "find"], i, :modal) do
    name = i |> Interaction.input("username") |> String.trim()

    Interaction.respond(i, :update, fn ->
      case Store.find_links_by_username(username: name) do
        [] ->
          page("users", "1", {:error, "Nobody linked **#{md(name, 64)}**."})

        [link] ->
          page("user", link.discord_user_id, nil)

        [link | _] = links ->
          mentions = Enum.map_join(links, ", ", &"<@#{&1.discord_user_id}>")
          flash = "#{length(links)} Discord accounts linked **#{md(name, 64)}**: #{mentions}. Showing the newest."
          page("user", link.discord_user_id, {:ok, flash})
      end
    end)
  end

  defp handle(["maint"], i, _) do
    input = %{
      type: 4,
      style: 2,
      custom_id: "message",
      required: true,
      max_length: 500,
      placeholder: "Moving to a new server, back in a few minutes."
    }

    input = if on = Ops.maintenance(), do: Map.put(input, :value, on.text), else: input
    form(i, "/dev/m/maint", "Maintenance mode", [{"What everyone else sees", input}])
  end

  defp handle(["m", "maint"], i, :modal) do
    case i |> Interaction.input("message") |> String.trim() do
      "" ->
        show(i, "maint", "-", {:error, "A message is needed to turn maintenance on."})

      message ->
        Ops.maintain(message)
        audit(i, "maintenance-on", message)
        show(i, "maint", "-", {:ok, "Maintenance is on. Everyone but developers is turned away."})
    end
  end

  defp handle(["activity"], i, _) do
    presence = Presence.stored() || %{"activity" => "", "text" => ""}
    current = if presence["activity"] == "", do: "listening", else: presence["activity"]
    kinds = for a <- Presence.activities(), do: choice(@activity_labels[a], a, default: a == current)

    text = %{
      type: 4,
      style: 1,
      custom_id: "text",
      required: true,
      max_length: @max_activity,
      placeholder: "your scrobbles"
    }

    text = if presence["text"] == "", do: text, else: Map.put(text, :value, presence["text"])

    form(i, "/dev/m/activity", "Bot activity", [
      {"What it does", select("activity", "Activity", kinds)},
      {"Text", text}
    ])
  end

  defp handle(["m", "activity"], i, :modal) do
    kind = Interaction.input(i, "activity")
    text = i |> Interaction.input("text") |> String.trim()

    Interaction.respond(i, :update, fn ->
      flash =
        cond do
          kind not in Presence.activities() ->
            {:error, "Pick an activity."}

          text == "" ->
            {:error, "An activity needs a text."}

          true ->
            audit(i, "activity", "#{kind} #{text}")
            change_presence(%{"activity" => kind, "text" => text})
        end

      page("presence", "-", flash)
    end)
  end

  defp handle(path, _, _), do: Logger.warning("unknown component path=/dev/#{Enum.join(path, "/")}")

  defp form(i, id, title, inputs) do
    labels = for {label, input} <- inputs, do: %{type: 18, label: label, component: input}
    Interaction.modal(i, %{custom_id: id, title: title, components: labels})
  end

  defp show(i, page, arg, flash \\ nil), do: Interaction.respond(i, :update, fn -> page(page, arg, flash) end)

  defp audit(i, action, arg), do: Logger.warning("dev action dev=#{i.user["id"]} action=#{action} arg=#{arg}")

  # Confirmations: a title, what the action does, and the page Cancel goes to.

  defp question("wipe", id),
    do:
      {"Wipe this index?",
       "Deletes every count of <@#{id}> and indexes them again from nothing. Until that first index ends, their commands wait for it.",
       "user"}

  defp question("unlink", id),
    do:
      {"Unlink this account?",
       "Removes <@#{id}>'s link and index and revokes ahorn's token on FmTracker. They can `/login` again any time.",
       "user"}

  defp question("forget", id),
    do:
      {"Forget their servers?",
       "Drops every server <@#{id}> was seen in. They show in Who Knows there again once they use ahorn there.", "user"}

  defp question("queueall", _),
    do:
      {"Rebuild every index?",
       "Every indexed link becomes due for a full rebuild; they stay usable meanwhile. The indexer rebuilds #{Indexer.full_per_tick()} per pass, a pass every #{div(Indexer.tick(), 1000)}s.",
       "indexer"}

  defp question("prune-items", _),
    do:
      {"Prune unused names?",
       "Deletes the artists, albums and tracks no index counts anymore. Autocomplete stops offering them; anything played again is named again.",
       "db"}

  defp question("prune-guilds", _),
    do:
      {"Prune unlinked sightings?",
       "Deletes the server memberships of people with no link. They are recorded again when they next use ahorn in a server.",
       "db"}

  defp question("forgetguild", id),
    do:
      {"Forget this server?",
       "Drops every member ahorn has seen in server `#{id}`. Who Knows there starts empty and fills again as members use ahorn.",
       "discord"}

  defp question("cancel-logins", _),
    do:
      {"Cancel every sign-in?",
       "Every pending `/login` in this process ends, and its message says a newer sign-in took over.", "logins"}

  defp question("shutdown", _),
    do:
      {"Shut ahorn down?",
       "This process stops gracefully: sign-ins in progress are told. Under compose (`restart: unless-stopped`) or systemd it starts again on its own; otherwise it stays down.",
       "runtime"}

  defp question(_, _), do: nil

  defp ask(action, arg) do
    question = question(action, arg)

    if question == nil or not valid_arg?(action, arg) do
      page("home", "-", {:error, "Unknown action."})
    else
      {title, body, back} = question
      {_, label, emoji, _} = page_info(back)

      card(:warn, [
        text("-# 🧰 ahorn dev panel · #{emoji} #{label}\n## #{title}\n#{body}"),
        separator(),
        row([
          button("Yes, do it", "/dev/do/#{action}/#{arg}", emoji: "⚠️", style: :danger),
          button("Cancel", "/dev/p/#{back}/#{if back == "user", do: arg, else: "-"}")
        ])
      ])
    end
  end

  @with_id ~w(rebuild update queue wipe unlink forget cancel-login forgetguild)
  defp valid_arg?(action, arg) when action in @with_id, do: Config.snowflake?(arg)
  defp valid_arg?(_, arg), do: arg == "-"

  # Actions: each gives the page to show next and how it went.

  defp act(action, arg) do
    if valid_arg?(action, arg), do: action(action, arg), else: {"home", "-", {:error, "Unknown action."}}
  rescue
    error ->
      {if(action in (@with_id -- ["forgetguild"]), do: "user", else: "home"), arg,
       {:error, "#{action} failed: #{md(Exception.message(error), 300)}"}}
  end

  defp action(work, id) when work in ["rebuild", "update"] do
    started = System.monotonic_time(:microsecond)

    result =
      case Reads.link(id) do
        nil -> :no_link
        link when work == "rebuild" -> Index.full(link, @timeout)
        link -> Index.update(link, @timeout)
      end

    flash =
      case result do
        :no_link ->
          {:error, "No link to index."}

        :ok ->
          {:ok,
           "#{if work == "rebuild", do: "Rebuilt", else: "Updated"} in #{latency(System.monotonic_time(:microsecond) - started)}."}

        {:error, :busy} ->
          {:error, "Already being indexed in this process. Refresh in a moment."}

        {:error, reason} ->
          {:error, "Indexing failed: #{md(Index.describe(reason), 300)}"}
      end

    {"user", id, flash}
  end

  defp action("queue", id) do
    if Store.queue_rebuild(discord_user_id: id) > 0 do
      Indexer.wake()
      {"user", id, {:ok, "Queued for a full rebuild; the indexer picks it up within a pass."}}
    else
      {"user", id, {:error, "Nothing to queue: not linked, or never indexed yet (that comes first anyway)."}}
    end
  end

  defp action("wipe", id) do
    {:ok, _} =
      Store.tx(fn ->
        # The link row before plays, the order every index writer locks them in.
        Store.reset_link_index(discord_user_id: id)
        Store.delete_plays(discord_user_id: id)
      end)

    Indexer.wake()
    {"user", id, {:ok, "Index wiped. A first index starts right away."}}
  end

  defp action("unlink", id) do
    link = Reads.link(id)
    Logins.cancel(id)

    flash =
      cond do
        link == nil ->
          {:error, "Not linked."}

        Store.delete_link_with_token(discord_user_id: id, access_token: link.access_token) == 0 ->
          {:error, "They unlinked or linked again meanwhile: nothing changed. Look again before unlinking."}

        Logins.revoke(id, link.access_token) ->
          {:ok, "Unlinked **#{md(link.fm_username, 64)}** and revoked its token."}

        true ->
          {:ok, "Unlinked **#{md(link.fm_username, 64)}**, but FmTracker could not revoke the token."}
      end

    {"user", id, flash}
  end

  defp action("forget", id) do
    n = Store.forget_user_guilds(discord_user_id: id)
    Members.forget(:_, id)
    {"user", id, {:ok, "Forgot #{plural(n, "server")}."}}
  end

  defp action("cancel-login", id) do
    {"user", id, if(Logins.cancel(id), do: {:ok, "Sign-in cancelled."}, else: {:error, "No sign-in was in progress."})}
  end

  defp action("kick", _) do
    flash =
      case Ops.index() do
        %{enabled: false} ->
          {:error, "The indexer is off in this process (AHORN_INDEXER=0); another process runs it."}

        %{paused: true} ->
          {:error, "The indexer is paused: resume it first."}

        _ ->
          Indexer.wake()
          {:ok, "Indexer woken: a pass starts now."}
      end

    {"indexer", "-", flash}
  end

  defp action("pause", _) do
    State.put(:index_paused, true)

    {"indexer", "-",
     {:ok, "Indexer paused in this process. Commands still bring their viewer's own counts up to date."}}
  end

  defp action("resume", _) do
    State.put(:index_paused, false)
    Indexer.wake()
    {"indexer", "-", {:ok, "Indexer resumed."}}
  end

  defp action("queueall", _) do
    n = Store.queue_rebuild_all()
    Indexer.wake()
    {"indexer", "-", {:ok, "Queued #{plural(n, "link")} for a full rebuild."}}
  end

  defp action("clear-reads", _), do: {"cache", "-", {:ok, "Dropped #{cleared(Reads, "answer")}."}}
  defp action("clear-art", _), do: {"cache", "-", {:ok, "Dropped #{cleared(Art, "cover")}."}}

  defp action("clear-all", _),
    do: {"cache", "-", {:ok, "Dropped #{cleared(Reads, "answer")} and #{cleared(Art, "cover")}."}}

  defp action("analyze", _) do
    started = System.monotonic_time(:microsecond)
    Store.analyze()
    {"db", "-", {:ok, "Statistics refreshed in #{latency(System.monotonic_time(:microsecond) - started)}."}}
  end

  defp action("prune-items", _), do: {"db", "-", {:ok, "Deleted #{plural(Store.prune_unused_items(), "unused name")}."}}

  defp action("prune-guilds", _) do
    n = Store.prune_guild_users()
    # Whoever was pruned is recorded again at their next interaction, not minutes later.
    Members.forget(:_, :_)
    {"db", "-", {:ok, "Deleted #{plural(n, "sighting")}."}}
  end

  defp action("sync", _) do
    flash =
      case Discord.put_commands(commands(), Config.get(:guild_ids)) do
        {:ok, _} -> {:ok, "Commands synced #{command_scope()}."}
        {:error, error} -> {:error, "Sync failed: #{md(Exception.message(error), 300)}"}
      end

    {"discord", "-", flash}
  end

  defp action("forgetguild", id) do
    n = Store.forget_guild(guild_id: id)
    Members.forget(id, :_)
    {"discord", "-", {:ok, "Forgot #{plural(n, "member")} of server `#{id}`."}}
  end

  defp action("gc", _) do
    before = Ops.rss()
    Enum.each(Process.list(), &:erlang.garbage_collect/1)
    {"runtime", "-", {:ok, "Collected garbage: RSS #{size(before)} → #{size(Ops.rss())}."}}
  end

  defp action("shutdown", _), do: {"runtime", "-", {:ok, "Shutting down…"}}

  defp action("cancel-logins", _),
    do: {"logins", "-", {:ok, "Cancelled #{plural(Logins.cancel_all(), "sign-in")}."}}

  defp action("clear-activity", _), do: {"presence", "-", change_presence(%{"activity" => "", "text" => ""})}

  defp action("maint-off", _) do
    Ops.maintain(nil)
    {"maint", "-", {:ok, "Maintenance is off."}}
  end

  defp action(_, _), do: {"home", "-", {:error, "Unknown action."}}

  defp cleared(module, what), do: plural(Cache.clear(module.cache()), "cached " <> what)

  defp change_presence(changes) do
    presence = Map.merge(Presence.stored() || %{"status" => "online", "activity" => "", "text" => ""}, changes)
    Presence.set(presence)
    {:ok, "Presence is now #{md(Presence.describe(presence), 160)}."}
  end

  defp commands, do: Commands.all(MapSet.size(Config.get(:dev_ids)) > 0)

  defp command_scope do
    case Config.get(:guild_ids) do
      [] -> "globally"
      ids -> "to server " <> Enum.map_join(ids, ", ", &"`#{&1}`")
    end
  end

  # Pages.

  defp page_info("user"), do: page_info("users")
  defp page_info(key), do: List.keyfind(@pages, key, 0, hd(@pages))

  # A page that fails, such as with the database down, says so and keeps the menu.
  defp page(key, arg, flash) do
    build(key, arg, flash)
  rescue
    error -> frame(key, "Unavailable", {:error, md(Exception.message(error), 300)}, :error, [], [refresh_row(key, arg)])
  end

  # A page: heading, the outcome of the last action, the body, its controls, the menu.
  defp frame(key, title, flash, color, body, controls) do
    {key, label, emoji, _} = page_info(key)

    card(color, [
      text("-# 🧰 ahorn dev panel · #{emoji} #{label}\n## #{title}"),
      if(flash, do: text(flash(flash))),
      for(content <- body, String.trim(content) != "", do: [separator(), text(content)]),
      separator(),
      controls,
      nav(key)
    ])
  end

  defp nav(current) do
    menu(
      "/dev/nav",
      "Go to…",
      for(
        {key, label, emoji, about} <- @pages,
        do: choice(label, key, description: about, emoji: emoji, default: key == current)
      )
    )
  end

  defp refresh(page, arg), do: button("Refresh", "/dev/p/#{page}/#{arg}", emoji: "🔄")
  defp refresh_row(page, arg), do: row([refresh(page, arg)])

  defp build("users", arg, flash) do
    stats = Ops.link_stats()
    pages = max(1, div(stats.links + @users_per_page - 1, @users_per_page))

    page =
      case Integer.parse(arg) do
        {n, ""} -> n |> max(1) |> min(pages)
        _ -> 1
      end

    links = Store.list_links(lim: @users_per_page, off: (page - 1) * @users_per_page)
    site = Config.get(:site)

    summary =
      "**#{num(stats.links)}** linked · #{num(stats.private)} private · #{num(stats.never_indexed)} never indexed · #{plural(stats.plays, "play")} counted\n-# newest first · page #{page} of #{pages}"

    list =
      for {l, n} <- Enum.with_index(links, (page - 1) * @users_per_page + 1) do
        "`#{n}` **#{user(site, l.fm_username, 40)}** · <@#{l.discord_user_id}> · #{plural(l.play_total, "play")} · #{index_state(l)}#{if l.is_private, do: " · 🔒"}"
      end

    choices =
      for l <- links,
          do: choice(l.fm_username, l.discord_user_id, description: "#{l.discord_user_id} · #{num(l.play_total)} plays")

    frame(
      "users",
      "Users",
      flash,
      :brand,
      [summary, if(list == [], do: "Nobody has linked ahorn yet.", else: lines(list))],
      [
        row([%{type: 5, custom_id: "/dev/user", placeholder: "Open any Discord user…"}]),
        if(choices != [], do: menu("/dev/pick", "Open someone on this page…", choices)),
        row([
          button("Find by FmTracker name", "/dev/find", emoji: "🔎"),
          button("Previous", "/dev/p/users/#{page - 1}", emoji: "◀️", disabled: page == 1),
          button("Next", "/dev/p/users/#{page + 1}", emoji: "▶️", disabled: page >= pages),
          refresh("users", "#{page}")
        ])
      ]
    )
  end

  defp build("user", id, flash) do
    if Config.snowflake?(id),
      do: user_page(id, Reads.link(id), flash),
      else: page("users", "1", {:error, "That is not a Discord user ID."})
  end

  defp build("indexer", _, flash) do
    now = System.os_time(:second)
    stats = Ops.link_stats()
    index = Ops.index()
    running = Index.running() |> Enum.sort() |> Enum.take(10) |> Enum.map_join(" ", &"<@#{&1}>")
    due = Store.links_due_full(before: now - div(Index.full_every(), 1000), now: now, lim: 5)
    oldest = if stats.oldest_index > 0, do: timestamp(stats.oldest_index, "R"), else: "none yet"

    state = index_line(index) <> if(running == "", do: "", else: "\n-# indexing now: " <> running)

    queue =
      "📋 **Queue** · #{num(stats.never_indexed)} waiting for a first index · #{num(stats.due_full)} due for a rebuild · #{num(stats.due_update)} due for an update\n" <>
        "-# oldest rebuild #{oldest} · #{num(stats.links)} linked · #{num(stats.backing_off)} backing off after failures" <>
        if(due == [],
          do: "",
          else: "\n-# next rebuilds: " <> dots(for l <- due, do: "**#{md(l.fm_username, 30)}** (#{index_state(l)})")
        )

    config =
      "-# a pass every #{div(Indexer.tick(), 1000)}s, woken by sign-ins · #{Indexer.workers()} workers · up to #{Indexer.full_per_tick()} rebuilds and #{Indexer.update_per_tick()} updates per pass · rebuild every #{span(Index.full_every())}, update every #{span(Index.update_every())} · top lists read #{Index.page_fetch()} pages at a time"

    pause =
      if index.paused,
        do: button("Resume", "/dev/do/resume/-", emoji: "▶️"),
        else: button("Pause", "/dev/do/pause/-", emoji: "⏸️")

    color = if index.paused or not index.enabled, do: :warn, else: :ok

    frame("indexer", "Indexer", flash, color, [state, queue, config], [
      row([
        button("Run a pass now", "/dev/do/kick/-", emoji: "🗂️", style: :primary),
        pause,
        button("Rebuild everyone", "/dev/ask/queueall/-", style: :danger),
        refresh("indexer", "-")
      ])
    ])
  end

  defp build("cache", _, flash) do
    line = fn name, module, about ->
      stats = Cache.stats(module.cache())

      "**#{name}** · #{num(stats.entries)} of #{num(module.size())} · #{hit_rate(stats)} · #{num(stats.hits)} hits, #{num(stats.misses)} misses\n-# #{about}"
    end

    frame(
      "cache",
      "Caches",
      flash,
      :brand,
      [
        line.(
          "Answers",
          Reads,
          "femme's answers, keyed by the play count: catalog totals #{span(Reads.ttl(:catalog))}, all-time figures #{span(Reads.ttl(:all_time))}, windows #{span(Reads.ttl(:window))}"
        ),
        line.("Covers", Art, "album and artist art: #{span(Art.ttl())}, missing art #{span(Art.missing_ttl())}"),
        "-# Per process. Clearing only costs a few slower answers while they fill again."
      ],
      [
        row([
          button("Clear answers", "/dev/do/clear-reads/-", emoji: "🧹"),
          button("Clear covers", "/dev/do/clear-art/-", emoji: "🖼️"),
          button("Clear both", "/dev/do/clear-all/-", style: :danger),
          refresh("cache", "-")
        ])
      ]
    )
  end

  defp build("db", _, flash) do
    info = Store.info()
    pool = info.pool

    server =
      "🐘 **PostgreSQL #{md(info.version, 40)}** · #{latency(info.ping)} round trip · schema #{info.migration} · #{bytesize(info.size)}\n-# `#{code(Store.describe())}`"

    tables = for t <- info.tables, do: "`#{t.name}` ≈#{compact(t.rows)} rows · #{bytesize(t.bytes)}"

    frame(
      "db",
      "Database",
      flash,
      :ok,
      [
        server,
        "🔌 **Pool** · #{pool.in_use} in use · #{pool.idle} idle · #{pool.max} max · #{num(pool.waiting)} waiting",
        lines(["📦 **Tables**"] ++ tables ++ ["-# rows are PostgreSQL's estimates; Analyze refreshes them"])
      ],
      [
        row([
          button("Analyze", "/dev/do/analyze/-", emoji: "📊"),
          button("Prune unused names", "/dev/ask/prune-items/-", style: :danger),
          button("Prune unlinked sightings", "/dev/ask/prune-guilds/-", style: :danger),
          refresh("db", "-")
        ])
      ]
    )
  end

  defp build("discord", _, flash) do
    s = Ops.snapshot()
    total = length(s.shards)

    shards =
      for(
        sh <- Enum.take(s.shards, 16),
        do: "`#{sh.id}` #{dot(sh.ready)} #{if sh.ready, do: "ready", else: "connecting"} · #{latency(sh.latency)}"
      ) ++ if(total > 16, do: ["-# and #{total - 16} more"], else: [])

    gateway =
      if total == 0,
        do: "🛰️ **Gateway** · no shards in this process",
        else: lines(["🛰️ **Gateway** · #{Enum.count(s.shards, & &1.ready)}/#{total} connected" | shards])

    app =
      case s.app do
        {:ok, app} ->
          reach =
            reach(
              s.app,
              ~w(approximate_guild_count approximate_user_install_count approximate_user_authorization_count)
            )

          "🤖 **#{md(app["name"], 40)}** · `#{app["id"]}`" <> if(reach == "", do: "", else: "\n-# " <> reach)

        {:error, _} ->
          "🤖 **Application** · Discord did not answer"
      end

    guilds = with {:ok, guilds} <- s.guilds, do: guilds, else: (_ -> %{guilds: 0, memberships: 0})
    top = for g <- Store.top_guilds(lim: 10), do: Map.put(g, :name, Members.guild_name(g.guild_id))

    servers =
      lines([
        "🏘️ **Servers seen** · #{plural(guilds.guilds, "server")} · #{plural(guilds.memberships, "membership")}"
        | for(
            g <- top,
            do: "-# **#{md(g.name, 40)}** · #{plural(g.members, "member")} · last #{timestamp(g.last_seen, "R")}"
          )
      ])

    choices = for g <- top, do: choice(g.name, g.guild_id, description: "#{g.guild_id} · #{num(g.members)} members")
    count = "⌨️ **Commands** · #{plural(length(commands()), "command")}, registered #{command_scope()} at start"

    frame(
      "discord",
      "Discord",
      flash,
      if(BotStats.shards_ready?(s), do: :ok, else: :warn),
      [gateway, app, count, servers],
      [
        if(choices != [], do: menu("/dev/guild", "Forget a server's members…", choices)),
        row([button("Re-sync commands", "/dev/do/sync/-", emoji: "⌨️", style: :primary), refresh("discord", "-")])
      ]
    )
  end

  defp build("femme", _, flash) do
    {health, color} =
      try do
        {"🟢 **Healthy** · #{latency(Ops.femme())}", :ok}
      rescue
        error in Femme.Error -> {"🔴 **Unreachable**: #{md(Exception.message(error), 300)}", :error}
      end

    version =
      with {:ok, spec} <- Femme.spec(%Femme{}),
           [_, version] <- Regex.run(~r/^info:\n(?: .*\n)*? +version: *["']?([^"'\n]+)/m, spec),
           do: "\n-# API version #{md(version, 40)}",
           else: (_ -> "")

    where =
      "🎧 `#{code(BotStats.femme_address())}`\n-# app client ID #{masked(Config.get(:client_id))} · requests time out after 15 s"

    frame("femme", "FmTracker", flash, color, [where, health <> version], [
      row([button("Check again", "/dev/p/femme/-", emoji: "🔄")])
    ])
  end

  defp build("presence", _, flash) do
    presence = Presence.stored()

    now =
      if presence,
        do: "**Now** · " <> md(Presence.describe(presence), 200),
        else: "🟢 **Never set** · Discord's default: online, no activity"

    choices =
      for s <- Presence.statuses() do
        choice(@status_labels[s], s, emoji: Presence.dot(s), default: s == Presence.status(presence))
      end

    frame(
      "presence",
      "Presence",
      flash,
      :brand,
      [
        now,
        "-# Sent to every shard of this process at once, to each shard again whenever it connects; other processes follow within a minute."
      ],
      [
        menu("/dev/status", "Status…", choices),
        row([
          button("Set activity…", "/dev/activity", emoji: "🎧", style: :primary),
          button("Clear activity", "/dev/do/clear-activity/-", emoji: "🧹", disabled: presence["activity"] in [nil, ""]),
          refresh("presence", "-")
        ])
      ]
    )
  end

  defp build("runtime", _, flash) do
    host = Ops.host()
    memory = Map.new(:erlang.memory())
    level = Logger.level()

    build =
      "🏗️ **Build** · #{md(Ops.revision(), 80)} · #{Ops.runtime()}\n-# pid #{host.pid} on `#{code(host.name)}` · #{host.system} · #{plural(host.cpus, "CPU")} · up #{uptime(Ops.uptime())}"

    usage =
      "🧠 **Memory** · #{bytesize(memory.total)} in use · RSS #{size(host.rss)}\n-# processes #{bytesize(memory.processes)} · binaries #{bytesize(memory.binary)} · ETS #{bytesize(memory.ets)} · code #{bytesize(memory.code)} · #{num(:erlang.system_info(:process_count))} Erlang processes"

    choices = for l <- @log_levels, do: choice("Log #{l} and above", "#{l}", default: l == level)

    frame("runtime", "Runtime", flash, :brand, [build, usage, "📝 **Logging** · #{level} and above"], [
      menu("/dev/loglevel", "Log level…", choices),
      row([
        button("Collect garbage", "/dev/do/gc/-", emoji: "♻️"),
        button("Shut down", "/dev/ask/shutdown/-", style: :danger),
        refresh("runtime", "-")
      ])
    ])
  end

  defp build("logins", _, flash) do
    pending = Logins.pending()
    count = length(pending)

    list =
      for login <- Enum.take(pending, 15) do
        "-# <@#{login.user_id}> · started #{timestamp(login.started, "R")} · expires #{timestamp(login.expires, "R")}"
      end

    more = if count > 15, do: ["-# and #{count - 15} more"], else: []

    frame(
      "logins",
      "Sign-ins",
      flash,
      :brand,
      [lines(["🔑 **#{plural(count, "sign-in")}** in this process"] ++ list ++ more)],
      [
        row([
          button("Cancel all", "/dev/ask/cancel-logins/-", style: :danger, disabled: count == 0),
          refresh("logins", "-")
        ])
      ]
    )
  end

  defp build("maint", _, flash) do
    about =
      "-# Everyone but developers gets the message instead of an answer; autocomplete goes quiet. Only this process: with several, turn it on in each. A restart turns it off."

    case Ops.maintenance() do
      nil ->
        frame("maint", "Maintenance", flash, :ok, ["🟢 **Off** · everyone can use ahorn", about], [
          row([button("Turn on…", "/dev/maint", emoji: "🚧", style: :primary), refresh("maint", "-")])
        ])

      on ->
        state = "🚧 **On** since #{timestamp(on.since, "R")}\n>>> #{multiline(on.text, 500)}"

        frame("maint", "Maintenance", flash, :warn, [state, about], [
          row([
            button("Turn off", "/dev/do/maint-off/-", emoji: "✅", style: :success),
            button("Edit message…", "/dev/maint", emoji: "✏️"),
            refresh("maint", "-")
          ])
        ])
    end
  end

  defp build(_, _, flash) do
    s = Ops.snapshot()

    maintenance =
      if s.maintenance,
        do: button("End maintenance", "/dev/do/maint-off/-", emoji: "🚧"),
        else: button("Maintenance", "/dev/maint", emoji: "🚧")

    card(BotStats.color_of(s), [
      text(
        "-# 🧰 ahorn dev panel · 🏠 Overview\n## Control panel\n-# up #{uptime(s.uptime)} · build #{Ops.revision()} · #{Ops.runtime()} · #{plural(MapSet.size(Config.get(:dev_ids)), "developer")} in AHORN_DEV_IDS" <>
          if(s.maintenance, do: "\n🚧 **Maintenance is on:** #{multiline(s.maintenance.text, 200)}", else: "")
      ),
      if(flash, do: text(flash(flash))),
      separator(),
      BotStats.parts(s, true),
      separator(),
      row([
        refresh("home", "-"),
        button("Run indexer", "/dev/do/kick/-", emoji: "🗂️"),
        button("Clear caches", "/dev/do/clear-all/-", emoji: "⚡"),
        maintenance
      ]),
      nav("home")
    ])
  end

  # A user's page.

  defp user_page(id, link, flash) do
    seen = Store.count_user_guilds(discord_user_id: id).count

    servers =
      lines([
        "🏘️ **Servers** · seen in #{plural(seen, "server")}"
        | for(
            g <- Store.user_guilds(discord_user_id: id, lim: 5),
            do:
              "-# #{md(Members.guild_name(g.guild_id), 40)} as **#{md(g.display_name, 32)}** · #{timestamp(g.seen_at, "R")}"
          )
      ])

    back = button("All users", "/dev/p/users/1", emoji: "👤")
    forget = button("Forget servers", "/dev/ask/forget/#{id}", style: :danger, disabled: seen == 0)

    if link do
      login = Logins.pending(id)

      frame(
        "user",
        user(Config.get(:site), link.fm_username, 64),
        flash,
        :brand,
        [link_lines(link, login), femme_lines(link), index_lines(link), servers],
        [
          row([
            button("Rebuild now", "/dev/do/rebuild/#{id}", emoji: "🔁", style: :primary),
            button("Update now", "/dev/do/update/#{id}", emoji: "⏩"),
            button("Queue rebuild", "/dev/do/queue/#{id}", emoji: "🗓️", disabled: link.indexed_at == 0),
            button("Cancel sign-in", "/dev/do/cancel-login/#{id}", emoji: "🔑", disabled: login == nil),
            refresh("user", id)
          ]),
          row([
            button("Wipe index", "/dev/ask/wipe/#{id}", style: :danger),
            forget,
            button("Unlink", "/dev/ask/unlink/#{id}", style: :danger),
            back
          ])
        ]
      )
    else
      frame("user", "Not linked", flash, :muted, ["<@#{id}> · `#{id}` has no FmTracker link.", servers], [
        row([back, forget, refresh("user", id)])
      ])
    end
  end

  defp link_lines(link, login) do
    id = link.discord_user_id
    scope = if link.scope == "", do: "none", else: link.scope

    "🔗 **Link** · <@#{id}> · `#{id}` · linked #{timestamp(link.created_at, "R")} · scope `#{md(scope, 40)}` · token #{masked(link.access_token)}" <>
      if(login, do: "\n-# 🔑 a `/login` is in progress, expiring #{timestamp(login.expires, "R")}", else: "")
  end

  # What femme says, next to what the index counted.
  defp femme_lines(link) do
    {me, profile} = Reads.self_reader(link).api |> then(&{Femme.me(&1), Femme.profile(&1, link.fm_username)})

    case me do
      {:error, %{code: "unauthorized"}} ->
        "🔴 **FmTracker** · token revoked or unknown: the link goes at its next index"

      {:error, %{code: code} = error} when code != "forbidden" ->
        "🟡 **FmTracker** · could not check: #{md(Exception.message(error), 160)}"

      _ ->
        {name, private} =
          case me do
            {:ok, me} -> {me["username"], me["is_private"]}
            _ -> {link.fm_username, link.is_private}
          end

        "🟢 **FmTracker** · token works · **#{md(name, 40)}** · #{if private, do: "private", else: "public"}" <>
          case profile do
            {:ok, %{"plays" => plays}} ->
              "\n-# #{plural(plays, "play")} on femme · #{num(link.play_total)} counted · #{sync(link, plays - link.play_total)}"

            _ ->
              ""
          end
    end
  end

  defp sync(%{indexed_at: 0}, _), do: "not indexed yet"
  defp sync(_, diff) when diff > 0, do: num(diff) <> " not counted yet"
  defp sync(_, diff) when diff < 0, do: num(-diff) <> " deleted on femme since"
  defp sync(_, _), do: "in sync"

  defp index_lines(link) do
    counts = Map.new(Store.count_indexed(discord_user_id: link.discord_user_id), &{&1.kind, &1.items})
    updated = if link.updated_at == 0, do: "never", else: timestamp(link.updated_at, "R")
    busy = if Index.running?(link.discord_user_id), do: " · ⏳ indexing now", else: ""

    cursor =
      if link.cursor_at > 0,
        do: "newest counted play #{timestamp(link.cursor_at, "f")} (##{link.cursor_id})",
        else: "no plays counted yet"

    failures =
      if link.index_failures > 0,
        do:
          "\n-# ⚠️ #{plural(link.index_failures, "failure")} in a row; the indexer tries again #{timestamp(link.retry_at, "R")}",
        else: ""

    "🗂️ **Index** · #{index_state(link)} · updated #{updated}#{busy}\n-# #{plural(counts[0] || 0, "artist")} · #{plural(counts[1] || 0, "album")} · #{plural(counts[2] || 0, "track")} · #{cursor}#{failures}"
  end

  # 1 is a queued rebuild, not a time.
  defp index_state(%{indexed_at: 0}), do: "never indexed"
  defp index_state(%{indexed_at: 1}), do: "rebuild queued"
  defp index_state(%{indexed_at: at}), do: "rebuilt " <> timestamp(at, "R")

  # The start of a secret: enough to tell two apart, not to use one.
  defp masked(secret) when byte_size(secret) <= 8, do: "`••••`"
  defp masked(secret), do: "`#{binary_part(secret, 0, 4)}…` (#{byte_size(secret)} chars)"
end
