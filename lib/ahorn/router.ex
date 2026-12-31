defmodule Ahorn.Router do
  @moduledoc """
  Takes every interaction to its handler: commands by name, buttons, menus and forms by their custom
  ID, whose parts are separated by slashes.
  """
  require Logger
  import Ahorn.UI
  alias Ahorn.{Config, Interaction, Items, Kind, Members, Ops}

  alias Ahorn.Commands.{
    BotProfile,
    BotStats,
    Chart,
    Crowns,
    Dev,
    Discover,
    Login,
    Overview,
    Pace,
    Playing,
    Plays,
    Profile,
    Recent,
    Server,
    Taste,
    Top,
    Update,
    WhoKnows,
    Year
  }

  # An interaction's token lasts 15 minutes, after which nothing it does can be shown.
  @deadline :timer.minutes(14)

  @doc "Handles an interaction as Discord sent it, in the calling process."
  def run(raw) do
    :timer.kill_after(@deadline)
    i = Interaction.new(raw)
    Ops.count(i)

    try do
      unless turned_away?(i) do
        if i.guild_id && i.member && i.type != :autocomplete, do: Members.see(i.guild_id, i.member)
        route(i)
      end
    catch
      # Before anything was answered: the user gets it privately.
      :throw, {:halt, view} -> attempt(i, fn -> Interaction.whisper(i, view) end)
      kind, reason -> failed(i, Exception.format(kind, reason, without_arguments(__STACKTRACE__)))
    end
  end

  # They could hold users' tokens, which do not belong in logs.
  defp without_arguments(stack) do
    for {module, function, args, location} <- stack do
      {module, function, if(is_list(args), do: length(args), else: args), Keyword.take(location, [:file, :line])}
    end
  end

  # In maintenance everyone but developers is turned away, before anything touches the database.
  defp turned_away?(i) do
    message = Ops.maintenance()

    cond do
      message == nil or Config.dev?(i.user["id"]) ->
        false

      i.type == :autocomplete ->
        attempt(i, fn -> Interaction.choices(i, []) end)
        true

      true ->
        Interaction.halt(
          notice(:warn, "ahorn is under maintenance", multiline(message.text, 500), "Try again in a little while.")
        )
    end
  end

  defp attempt(i, answer) do
    answer.()
  rescue
    error -> failed(i, Exception.message(error))
  end

  # Logs a failed interaction and tells the user, so a deferred "thinking…" never hangs. Unanswered,
  # the answer is private; answered, a command's response is replaced, and a button or form gets a
  # private note rather than losing the message it is on.
  defp failed(i, why) do
    Ahorn.State.count(:failures)
    Logger.error("interaction failed type=#{i.type} name=#{i.name} user=#{i.user["id"]} err=#{why}")

    if i.type != :autocomplete do
      view = notice(:error, "Something went wrong", "Try again in a moment.")

      with {:error, _} <- Ahorn.Discord.respond(i, 4, message(view, true)) do
        if i.type == :command, do: Interaction.edit(i, view), else: Interaction.follow_up(i, view)
      end
    end
  end

  defp route(%{type: :autocomplete} = i), do: Items.autocomplete(i)
  defp route(%{type: :command, name: name} = i), do: command(name, i)
  defp route(%{type: type, name: "/" <> path} = i), do: component(type, String.split(path, "/"), i)
  defp route(i), do: Logger.warning("unknown interaction type=#{i.type} name=#{i.name}")

  defp command("fm", i), do: Playing.run(i)
  defp command("recent", i), do: Recent.run(i)
  defp command("login", i), do: Login.run(i)
  defp command("logout", i), do: Login.logout(i)
  defp command("whoknows", i), do: WhoKnows.run(i, false)
  defp command("globalwhoknows", i), do: WhoKnows.run(i, true)
  defp command(kind, i) when kind in ["artist", "album", "track"], do: Overview.run(i, Kind.parse(kind))
  defp command("profile", i), do: Profile.run(i)
  defp command("top", i), do: Top.run(i)
  defp command("update", i), do: Update.run(i)
  defp command("chart", i), do: Chart.run(i)
  defp command("taste", i), do: Taste.run(i)
  defp command("server", i), do: Server.run(i)
  defp command("crowns", i), do: Crowns.run(i)
  defp command("plays", i), do: Plays.run(i)
  defp command("pace", i), do: Pace.run(i)
  defp command("year", i), do: Year.run(i)
  defp command("recommend", i), do: Discover.recommend(i)
  defp command("neighbours", i), do: Discover.neighbours(i)
  defp command("bot-profile", i), do: BotProfile.run(i)
  defp command("bot-stats", i), do: BotStats.run(i)
  defp command("dev", i), do: Dev.run(i)
  defp command(name, _), do: Logger.warning("unknown command name=#{name}")

  defp component(type, ["dev" | path], i), do: Dev.component(type, path, i)
  defp component(_, ["recent", owner, target, page, cursor], i), do: Recent.flip(i, owner, target, page, cursor)
  defp component(_, ["fmrecent", target], i), do: Recent.open(i, target)
  defp component(_, ["wk", scope, kind, id], i), do: WhoKnows.open(i, scope, kind, id)
  defp component(_, ["ov", kind, id], i), do: Overview.open(i, kind, id)
  defp component(_, ["recov", kind], i), do: Overview.open(i, kind, Interaction.picked(i))
  defp component(_, ["top", owner, target, kind, period, page], i), do: Top.flip(i, owner, target, kind, period, page)
  defp component(_, ["topp", owner, target, kind], i), do: Top.flip(i, owner, target, kind, Interaction.picked(i), "1")
  defp component(_, ["chartp", owner, target, size], i), do: Chart.flip(i, owner, target, size)
  defp component(_, ["nbtaste"], i), do: Taste.neighbour(i)
  # srvc and crownsc are on image cards of ahorn's own from before the website drew its pictures.
  defp component(_, [list, owner, kind, page], i) when list in ["srv", "srvc"], do: Server.flip(i, owner, kind, page)
  defp component(_, ["srvwk", kind], i), do: WhoKnows.open(i, "s", kind, Interaction.picked(i))

  defp component(_, [list, owner, target, page], i) when list in ["crowns", "crownsc"],
    do: Crowns.flip(i, owner, target, page)

  defp component(_, ["botstats"], i), do: BotStats.refresh(i)
  defp component(_, path, _), do: Logger.warning("unknown component path=#{inspect(path)}")

  # What list buttons check before they act.

  @doc "A page number of a custom ID; raises for a crafted one."
  def page!(page) do
    case Integer.parse(page) do
      {n, ""} when n in 1..1_000_000 -> n
      _ -> raise ArgumentError, "bad page #{inspect(page)}"
    end
  end

  def snowflake!(id), do: if(Config.snowflake?(id), do: id, else: raise(ArgumentError, "bad ID #{inspect(id)}"))

  @doc "Turns away anyone but the user a list belongs to."
  def owned!(i, owner, what, command) do
    if snowflake!(owner) != i.user["id"],
      do:
        Interaction.halt(
          :muted,
          "Not your #{what}",
          "Run `#{command}` to #{if what == "chart", do: "make your own", else: "browse on your own"}."
        )
  end

  @doc "The link behind a list; halts when it is gone."
  def still_linked!(target) do
    Ahorn.Reads.link(snowflake!(target)) ||
      Interaction.halt(:muted, "Not linked anymore", "That account was unlinked from ahorn.")
  end
end
