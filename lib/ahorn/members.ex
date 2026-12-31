defmodule Ahorn.Members do
  @moduledoc """
  Who is in which server. ahorn runs without the privileged members intent, so it learns this from
  interactions, and checks members it has not seen for a while before listing them.
  """
  use GenServer
  require Logger
  alias Ahorn.{Discord, Interaction, Kind, Presence, Reads, State, Store}

  # How often one member's sighting is written, in seconds.
  @seen_every 600
  # Unseen this long, membership is checked with Discord.
  @verify_after 7 * 24 * 3600
  @guild_name_ttl 3600

  @doc "Records the member behind an interaction in a server, best effort."
  def see(guild_id, member) do
    user_id = member["user"]["id"]
    key = {:seen, guild_id, user_id}
    now = System.os_time(:second)

    if now - State.get(key, 0) > @seen_every do
      State.put(key, now)

      Store.see_guild_user(
        guild_id: guild_id,
        discord_user_id: user_id,
        display_name: Interaction.display_name(member),
        seen_at: now
      )
    end
  rescue
    error -> Logger.warning("record server member guild=#{guild_id} err=#{Exception.message(error)}")
  end

  @doc "Forgets remembered sightings, so the next interaction records them again. `:_` matches all."
  def forget(guild_id, user_id), do: State.delete_all({:seen, guild_id, user_id})

  @doc "The members of a server with the most plays of an item, checked to still be there."
  def top_listeners(guild_id, viewer, item, n) do
    Store.who_knows_guild(
      guild_id: guild_id,
      kind: Kind.number(item.kind),
      item_id: item.id,
      viewer: viewer,
      lim: n + 10
    )
    |> still_there(guild_id)
    |> Enum.take(n)
  end

  # Stale members are checked at once; most lists have none.
  defp still_there(rows, guild_id) do
    now = System.os_time(:second)
    stale = Enum.filter(rows, &(now - &1.seen_at >= @verify_after))
    checked = Reads.together(for row <- stale, do: fn -> {row.discord_user_id, still_member?(guild_id, row)} end)
    gone = for {id, false} <- checked, do: id
    Enum.reject(rows, &(&1.discord_user_id in gone))
  end

  # Unknown answers, such as when only the user installed ahorn, keep the member.
  defp still_member?(guild_id, row) do
    case Discord.member(guild_id, row.discord_user_id) do
      {:ok, member} ->
        see(guild_id, member)
        true

      # Unknown member.
      {:error, %{code: 10007}} ->
        Store.delete_guild_user(guild_id: guild_id, discord_user_id: row.discord_user_id)
        false

      {:error, _} ->
        true
    end
  end

  @doc "The server's name, or \"this server\" when Discord does not tell, such as when only the user installed ahorn."
  def guild_name(guild_id) do
    now = System.os_time(:second)

    case State.get({:guild_name, guild_id}) do
      {name, expires} when expires > now ->
        name

      _ ->
        name =
          case Discord.guild(guild_id) do
            {:ok, %{"name" => name}} -> name
            _ -> "this server"
          end

        State.put({:guild_name, guild_id}, {name, now + @guild_name_ttl})
        name
    end
  end

  # Housekeeping, in every process: memory stays bounded with the indexer off too.

  @presence_every :timer.minutes(1)

  def start_link(_), do: GenServer.start_link(__MODULE__, nil, name: __MODULE__)

  @impl true
  def init(_) do
    :timer.send_interval(@seen_every * 1000, :prune)
    :timer.send_interval(@presence_every, :follow_presence)
    {:ok, nil}
  end

  @impl true
  def handle_info(:prune, state) do
    State.delete_before({:seen, :_, :_}, System.os_time(:second) - @seen_every)
    State.delete_all({:guild_name, :_})
    {:noreply, state}
  end

  def handle_info(:follow_presence, state) do
    Presence.follow()
    {:noreply, state}
  end
end
