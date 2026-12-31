defmodule Ahorn.Discord.Gateway do
  @moduledoc """
  One shard's gateway connection. ahorn has no intents: a shard only receives interactions, and each
  is handled in a process of its own, so none holds up the heartbeat.

  A connection goes connect, upgrade, HELLO, then RESUME with the session it had or IDENTIFY. When
  it drops it connects again, with growing pauses while that keeps failing.
  """
  use GenServer
  require Logger
  alias Ahorn.{Presence, State}
  alias Ahorn.Discord.Shards

  # Discord ends the bot: a wrong token, shard, version or intents.
  @fatal [4004, 4010, 4012, 4013, 4014]
  @reshard 4011
  # The session cannot go on; the next connection identifies.
  @new_session [1000, 1001, 4007, 4009]
  @connect_timeout :timer.seconds(20)

  @doc false
  def start_link(shard), do: GenServer.start_link(__MODULE__, shard)

  def send_presence(pid, data), do: GenServer.cast(pid, {:presence, data})

  @impl true
  def init(shard) do
    Process.flag(:trap_exit, true)
    state = Map.merge(shard, %{session: nil, resume_url: nil, seq: nil, failures: 0, attempt: nil, latency: 0})
    {:ok, disconnected(state), {:continue, :connect}}
  end

  defp disconnected(state) do
    Map.merge(state, %{conn: nil, ref: nil, socket: nil, status: nil, headers: [], early: "", acked: true, beat_at: nil})
    |> publish(false)
  end

  defp publish(state, ready) do
    State.put({:shard, state.id}, %{ready: ready, latency: state.latency, pid: self()})
    state
  end

  @impl true
  def handle_continue(:connect, %{session: nil} = state) do
    # The turn to identify is waited for before connecting: Discord drops a silent connection.
    {:noreply, connect_in(state, Shards.identify_wait(state.id))}
  end

  def handle_continue(:connect, state), do: {:noreply, connect_in(state, 0)}

  # Timers carry the attempt they belong to, so those of an earlier connection do nothing.
  defp connect_in(state, wait) do
    attempt = make_ref()
    Process.send_after(self(), {:connect, attempt}, wait)
    %{state | attempt: attempt}
  end

  @impl true
  def handle_cast({:presence, data}, state), do: {:noreply, push(state, 3, data)}

  @impl true
  def handle_info({:connect, attempt}, %{attempt: attempt} = state) do
    uri = URI.parse(state.resume_url || state.url)
    {http, ws} = if uri.scheme == "ws", do: {:http, :ws}, else: {:https, :wss}
    path = (uri.path || "/") <> "?v=10&encoding=json"
    Process.send_after(self(), {:connect_timeout, attempt}, @connect_timeout)

    with {:ok, conn} <-
           Mint.HTTP.connect(http, uri.host, uri.port || 443, protocols: [:http1], transport_opts: [timeout: 10_000]),
         {:ok, conn, ref} <- Mint.WebSocket.upgrade(ws, conn, path, []) do
      {:noreply, %{state | conn: conn, ref: ref}}
    else
      {:error, reason} -> reconnect(state, inspect(reason))
      {:error, _conn, reason} -> reconnect(state, inspect(reason))
    end
  end

  def handle_info({:connect_timeout, attempt}, %{attempt: attempt, beat_at: nil} = state),
    do: reconnect(state, "no HELLO in time")

  def handle_info({:beat, attempt, _}, %{attempt: attempt, acked: false} = state),
    do: reconnect(state, "a heartbeat was not answered")

  def handle_info({:beat, attempt, every}, %{attempt: attempt} = state) do
    Process.send_after(self(), {:beat, attempt, every}, every)
    {:noreply, beat(%{state | acked: false})}
  end

  def handle_info({tag, _, _} = message, %{conn: conn} = state)
      when conn != nil and tag in [:tcp, :ssl, :tcp_error, :ssl_error],
      do: receive_message(state, message)

  def handle_info({tag, _} = message, %{conn: conn} = state)
      when conn != nil and tag in [:tcp_closed, :ssl_closed],
      do: receive_message(state, message)

  # Old timers and messages of closed sockets.
  def handle_info(_, state), do: {:noreply, state}

  @impl true
  def terminate(_, %{socket: socket} = state) when socket != nil do
    send_frame(state, {:close, 1000, "bye"})
  end

  def terminate(_, _), do: :ok

  defp receive_message(state, message) do
    case Mint.WebSocket.stream(state.conn, message) do
      {:ok, conn, responses} -> take(responses, %{state | conn: conn})
      {:error, conn, reason, _} -> reconnect(%{state | conn: conn}, inspect(reason))
      :unknown -> {:noreply, state}
    end
  end

  defp take([], state), do: {:noreply, state}

  defp take([response | rest], %{ref: ref} = state) do
    case response do
      {:status, ^ref, status} ->
        take(rest, %{state | status: status})

      {:headers, ^ref, headers} ->
        take(rest, %{state | headers: headers})

      # The first message can arrive with the upgrade's answer, which gives it before :done.
      {:data, ^ref, data} when state.socket == nil ->
        take(rest, %{state | early: state.early <> data})

      {:done, ^ref} ->
        case Mint.WebSocket.new(state.conn, ref, state.status, state.headers) do
          {:ok, conn, socket} ->
            take([{:data, ref, state.early} | rest], %{state | conn: conn, socket: socket, early: ""})

          {:error, conn, reason} ->
            reconnect(%{state | conn: conn}, inspect(reason))
        end

      {:data, ^ref, data} ->
        case Mint.WebSocket.decode(state.socket, data) do
          {:ok, socket, frames} ->
            case frames(frames, %{state | socket: socket}) do
              {:cont, state} -> take(rest, state)
              {:halt, answer} -> answer
            end

          {:error, socket, reason} ->
            reconnect(%{state | socket: socket}, inspect(reason))
        end

      _ ->
        take(rest, state)
    end
  end

  defp frames([], state), do: {:cont, state}

  defp frames([{:text, text} | rest], state) do
    message = JSON.decode!(text)
    state = if message["s"], do: %{state | seq: message["s"]}, else: state

    case message(message, state) do
      {:cont, state} -> frames(rest, state)
      halt -> halt
    end
  end

  defp frames([{:ping, data} | rest], state), do: frames(rest, send_frame(state, {:pong, data}))
  defp frames([{:close, code, reason} | _], state), do: {:halt, closed(state, code, reason)}
  defp frames([_ | rest], state), do: frames(rest, state)

  # Messages, by opcode.

  defp message(%{"op" => 0, "t" => "INTERACTION_CREATE", "d" => interaction}, state) do
    Task.Supervisor.start_child(Ahorn.Tasks, Ahorn.Router, :run, [interaction])
    {:cont, state}
  end

  defp message(%{"op" => 0, "t" => "READY", "d" => ready}, state) do
    Logger.info("shard ready shard=#{state.id} user=#{ready["user"]["username"]}")
    state = %{state | session: ready["session_id"], resume_url: ready["resume_gateway_url"], failures: 0}
    shard = self()
    # Discord forgets the presence with the session. Reading it must not hold up the heartbeat.
    Task.Supervisor.start_child(Ahorn.Tasks, fn -> Presence.greet(shard) end)
    {:cont, publish(state, true)}
  end

  defp message(%{"op" => 0, "t" => "RESUMED"}, state), do: {:cont, publish(%{state | failures: 0}, true)}
  defp message(%{"op" => 1}, state), do: {:cont, beat(state)}
  defp message(%{"op" => 7}, state), do: {:halt, reconnect(state, "Discord asked to")}

  defp message(%{"op" => 9, "d" => resumable}, state) do
    state = if resumable, do: state, else: new_session(state)
    {:halt, reconnect(state, "the session was invalid")}
  end

  defp message(%{"op" => 10, "d" => %{"heartbeat_interval" => every}}, state) do
    Process.send_after(self(), {:beat, state.attempt, every}, :rand.uniform(every))
    token = Ahorn.Config.get(:discord_token)
    state = %{state | beat_at: System.monotonic_time(:microsecond)}

    {:cont,
     if state.session do
       push(state, 6, %{token: token, session_id: state.session, seq: state.seq})
     else
       push(state, 2, %{
         token: token,
         intents: 0,
         shard: [state.id, state.total],
         properties: %{os: "linux", browser: "ahorn", device: "ahorn"}
       })
     end}
  end

  defp message(%{"op" => 11}, state) do
    latency = System.monotonic_time(:microsecond) - state.beat_at
    ready = State.get({:shard, state.id}).ready
    {:cont, publish(%{state | acked: true, latency: latency}, ready)}
  end

  defp message(_, state), do: {:cont, state}

  defp beat(state), do: push(%{state | beat_at: System.monotonic_time(:microsecond)}, 1, state.seq)

  defp push(state, op, data), do: send_frame(state, {:text, JSON.encode!(%{op: op, d: data})})

  defp send_frame(%{socket: nil} = state, _), do: state

  # A failed send closes the socket, which arrives as a message of its own or misses a heartbeat.
  defp send_frame(state, frame) do
    with {:ok, socket, data} <- Mint.WebSocket.encode(state.socket, frame),
         {:ok, conn} <- Mint.WebSocket.stream_request_body(state.conn, state.ref, data) do
      %{state | socket: socket, conn: conn}
    else
      {:error, %Mint.WebSocket{} = socket, _} -> %{state | socket: socket}
      {:error, conn, _} -> %{state | conn: conn}
    end
  end

  # Closing and connecting again.

  defp closed(state, code, reason) when code in @fatal do
    Logger.error("Discord closed the gateway for good shard=#{state.id} code=#{code} reason=#{reason}")
    System.stop(1)
    {:noreply, disconnected(%{state | attempt: nil})}
  end

  defp closed(state, @reshard, _) do
    GenServer.cast(Shards, :reshard)
    {:noreply, disconnected(%{state | attempt: nil})}
  end

  defp closed(state, code, reason) do
    state = if code in @new_session, do: new_session(state), else: state
    reconnect(state, "closed: #{code} #{reason}")
  end

  defp new_session(state), do: %{state | session: nil, resume_url: nil, seq: nil}

  defp reconnect(state, why) do
    Logger.info("shard reconnects shard=#{state.id} why=#{why}")
    if state.conn, do: Mint.HTTP.close(state.conn)
    # The first retry is quick, as when Discord asked for it; then up to a minute apart.
    pause = if state.failures == 0, do: 0, else: min(60_000, 1000 * 2 ** min(state.failures, 6))
    # A resume address that keeps failing is given up for a new session.
    state = if state.failures >= 3, do: new_session(state), else: state
    state = disconnected(%{state | failures: state.failures + 1})
    turn = if state.session, do: 0, else: Shards.identify_wait(state.id)
    {:noreply, connect_in(state, max(pause, turn) + :rand.uniform(500))}
  end
end
