defmodule Ahorn.GatewayTest do
  use ExUnit.Case
  alias Ahorn.{Config, Presence, State}
  alias Ahorn.Discord.Shards

  # A gateway that hands every connection and message to the test and sends what it is told.
  defmodule Server do
    def init(test), do: test
    def call(conn, test), do: Plug.Conn.upgrade_adapter(conn, :websocket, {__MODULE__.Socket, test, []})

    defmodule Socket do
      def init(test) do
        send(test, {:connected, self()})
        {:push, {:text, ~s({"op":10,"d":{"heartbeat_interval":50}})}, test}
      end

      def handle_in({text, _}, test) do
        case JSON.decode!(text) do
          %{"op" => 1, "d" => seq} ->
            send(test, {:beat, seq})
            {:push, {:text, ~s({"op":11})}, test}

          message ->
            send(test, {:gateway, message["op"], message["d"]})
            {:ok, test}
        end
      end

      def handle_info({:push, message}, test), do: {:push, {:text, JSON.encode!(message)}, test}
      def handle_info({:close, code}, test), do: {:stop, :normal, {code, "test"}, test}
      def handle_info(_, test), do: {:ok, test}
      def terminate(_, _), do: :ok
    end
  end

  setup do
    server = start_supervised!({Bandit, plug: {Server, self()}, port: 0, ip: :loopback, startup_log: false})
    {:ok, {_, port}} = ThousandIsland.listener_info(server)
    url = "ws://127.0.0.1:#{port}"

    Ahorn.Fake.answer(fn _, "/discord/gateway/bot", _ ->
      {200, %{url: url, shards: 1, session_start_limit: %{max_concurrency: 1}}}
    end)

    unless Process.whereis(Ahorn.Tasks), do: start_supervised!({Task.Supervisor, name: Ahorn.Tasks})
    start_supervised!(%{id: Shards, start: {Shards, :start_link, [nil]}})
    %{url: url}
  end

  defp ready(url) do
    assert_receive {:connected, socket}, 2000
    assert_receive {:gateway, 2, identify}
    ready = %{session_id: "s1", resume_gateway_url: url, user: %{username: "ahorn"}}
    send(socket, {:push, %{op: 0, s: 1, t: "READY", d: ready}})
    {socket, identify}
  end

  defp wait_for(check, tries \\ 100) do
    unless check.() do
      if tries == 0, do: flunk("never happened")
      Process.sleep(20)
      wait_for(check, tries - 1)
    end
  end

  test "identifies without intents, beats, and resumes where it was", %{url: url} do
    {socket, identify} = ready(url)
    assert %{"token" => "bot", "intents" => 0, "shard" => [0, 1]} = identify
    assert_receive {:beat, 1}
    wait_for(fn -> match?([%{ready: true, latency: latency}] when latency > 0, Shards.status()) end)

    send(socket, {:push, %{op: 0, s: 7, t: "OTHER", d: %{}}})
    assert_receive {:beat, 7}
    send(socket, {:push, %{op: 7, d: nil}})
    assert_receive {:connected, socket}, 2000
    assert_receive {:gateway, 6, %{"session_id" => "s1", "seq" => 7, "token" => "bot"}}
    send(socket, {:push, %{op: 0, s: 8, t: "RESUMED", d: %{}}})
    wait_for(fn -> match?([%{ready: true}], Shards.status()) end)

    # A connection that just drops is resumed too.
    Process.exit(socket, :kill)
    assert_receive {:connected, _}, 3000
    assert_receive {:gateway, 6, %{"seq" => 8}}
  end

  test "identifies anew when its session is over, but not sooner than Discord takes it", %{url: url} do
    {socket, _} = ready(url)
    send(socket, {:push, %{op: 9, d: false}})
    refute_receive {:connected, _}, 1000
    assert_receive {:connected, _}, 6000
    assert_receive {:gateway, 2, _}
  end

  test "starts every shard again when Discord wants more", %{url: url} do
    {socket, _} = ready(url)

    Ahorn.Fake.answer(fn _, _, _ -> {200, %{url: url, shards: 2, session_start_limit: %{max_concurrency: 16}}} end)
    send(socket, {:close, 4011})
    assert_receive {:gateway, 2, %{"shard" => [_, 2]}}, 7000
    assert_receive {:gateway, 2, %{"shard" => [_, 2]}}, 7000
    assert length(Shards.status()) == 2
  end

  test "sends presences whole, so nothing of an earlier one stays", %{url: url} do
    ready(url)
    wait_for(fn -> match?([%{ready: true}], Shards.status()) end)
    presence = %{"status" => "dnd", "activity" => "listening", "text" => "music"}
    Shards.send_presence(Presence.data(presence))
    assert_receive {:gateway, 3, %{"status" => "dnd", "activities" => [%{"name" => "music", "type" => 2}]}}
    Shards.send_presence(Presence.data(%{presence | "activity" => "", "text" => ""}))
    assert_receive {:gateway, 3, %{"status" => "dnd", "activities" => []}}
    assert Presence.describe(presence) == "⛔ do not disturb · Listening to music"
  end

  test "handles each interaction on its own", %{url: url} do
    {socket, _} = ready(url)
    Config.put(:dev_ids, MapSet.new())
    on_exit(fn -> Config.put(:dev_ids, MapSet.new(["777"])) end)
    test = self()

    Ahorn.Fake.answer(fn _, "/discord/interactions/5/tok/callback", call ->
      send(test, {:answered, call.body})
      204
    end)

    interaction = %{
      id: "5",
      token: "tok",
      application_id: "9",
      type: 3,
      user: %{id: "1"},
      data: %{custom_id: "/dev/p/home/-"}
    }

    send(socket, {:push, %{op: 0, s: 2, t: "INTERACTION_CREATE", d: interaction}})
    assert_receive {:answered, %{"type" => 4}}, 1000
    assert State.get(:component) >= 1
  end
end
