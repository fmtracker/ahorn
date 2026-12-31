defmodule Ahorn.Presence do
  @moduledoc """
  The bot's status and activity, a gateway setting of each shard that Discord forgets when a shard
  connects anew. It is kept in the database, sent to every shard of this process when it changes and
  to each shard when it is ready, and every process follows changes made by another.

  A presence is `%{"status" => _, "activity" => _, "text" => _}`, or nil when never set.
  """
  require Logger
  alias Ahorn.{State, Store}
  alias Ahorn.Discord.{Gateway, Shards}

  @key "presence"
  @dots %{"online" => "🟢", "idle" => "🌙", "dnd" => "⛔", "invisible" => "⚫"}
  @activity_types %{"playing" => 0, "listening" => 2, "watching" => 3, "custom" => 4, "competing" => 5}

  def statuses, do: ~w(online idle dnd invisible)
  def activities, do: ~w(playing listening watching competing custom)
  def dot(status), do: @dots[status]

  def stored do
    with %{value: value} <- Store.get_setting(key: @key) do
      case JSON.decode!(value) do
        %{"status" => "", "activity" => "", "text" => ""} -> nil
        presence -> presence
      end
    end
  end

  @doc "Stores a presence for every process and sends it to this one's shards."
  def set(presence) do
    Store.put_setting(key: @key, value: JSON.encode!(presence), updated_at: System.os_time(:second))
    send_out(presence)
  end

  defp send_out(presence) do
    State.put(:presence, presence)
    Shards.send_presence(data(presence))
  end

  @doc "Gives a shard that has just connected the stored presence."
  def greet(shard) do
    if presence = stored(), do: Gateway.send_presence(shard, data(presence))
  end

  @doc "Follows a presence another process stored."
  def follow do
    presence = stored()
    if presence != nil and presence != State.get(:presence), do: send_out(presence)
  rescue
    error -> Logger.warning("follow presence err=#{Exception.message(error)}")
  end

  @doc "The gateway's presence message: the whole presence, so nothing of an earlier one stays."
  def data(presence) do
    activities =
      case presence do
        %{"activity" => ""} -> []
        # Discord shows a custom status by its state; the name is needed all the same.
        %{"activity" => "custom", "text" => text} -> [%{name: "Custom Status", type: 4, state: text}]
        %{"activity" => activity, "text" => text} -> [%{name: text, type: @activity_types[activity]}]
      end

    %{since: nil, afk: false, status: status(presence), activities: activities}
  end

  def status(%{"status" => status}) when status != "", do: status
  def status(_), do: "online"

  @doc "The presence as Discord shows it: \"🟢 online · Listening to music\"."
  def describe(presence) do
    status = status(presence)
    line = "#{@dots[status]} #{if status == "dnd", do: "do not disturb", else: status}"
    text = presence["text"]

    case presence["activity"] do
      "" -> line
      "custom" -> "#{line} · #{text}"
      "listening" -> "#{line} · Listening to #{text}"
      "competing" -> "#{line} · Competing in #{text}"
      activity -> "#{line} · #{String.capitalize(activity)} #{text}"
    end
  end
end
