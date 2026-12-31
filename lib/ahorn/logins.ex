defmodule Ahorn.Logins do
  @moduledoc """
  Pending /login sign-ins. Each polls femme's device flow in a process of its own and edits the
  /login message with the outcome. A newer /login or /logout of the same user ends it.
  """
  use GenServer
  import Ahorn.UI
  require Logger
  alias Ahorn.{Discord, Femme, Index, Indexer, Reads, Store}

  # RFC 8628: the pause between polls when femme names none, and what slow_down adds to it.
  @poll_step 5

  def start_link(_), do: GenServer.start_link(__MODULE__, nil, name: __MODULE__)

  @doc "Waits for the sign-in `device` describes. `edit` shows a view in the /login message."
  def start(user_id, device, edit), do: GenServer.call(__MODULE__, {:start, user_id, device, edit})

  @doc "Ends a user's pending sign-in; false when there is none."
  def cancel(user_id), do: GenServer.call(__MODULE__, {:cancel, user_id})

  def cancel_all, do: Enum.count(pending(), &cancel(&1.user_id))

  @doc "The pending sign-ins, oldest first: `%{user_id:, started:, expires:}`."
  def pending, do: GenServer.call(__MODULE__, :pending)
  def pending(user_id), do: Enum.find(pending(), &(&1.user_id == user_id))

  @impl true
  def init(_), do: {:ok, %{}}

  @impl true
  def handle_call({:start, user_id, device, edit}, _from, logins) do
    logins = drop(logins, user_id)
    now = System.os_time(:second)

    {:ok, pid} =
      Task.Supervisor.start_child(Ahorn.LoginTasks, fn -> wait(user_id, device, edit) end, shutdown: 15_000)

    Process.monitor(pid)
    login = %{user_id: user_id, started: now, expires: now + device["expires_in"], pid: pid}
    {:reply, :ok, Map.put(logins, user_id, login)}
  end

  def handle_call({:cancel, user_id}, _from, logins),
    do: {:reply, is_map_key(logins, user_id), drop(logins, user_id)}

  def handle_call(:pending, _from, logins), do: {:reply, logins |> Map.values() |> Enum.sort_by(& &1.started), logins}

  @impl true
  def handle_info({:DOWN, _, :process, pid, _}, logins),
    do: {:noreply, Map.reject(logins, fn {_, login} -> login.pid == pid end)}

  defp drop(logins, user_id) do
    with %{pid: pid} <- logins[user_id], do: send(pid, :replaced)
    Map.delete(logins, user_id)
  end

  # The process of one sign-in.

  defp wait(user_id, device, edit) do
    # So a shutdown still tells the user.
    Process.flag(:trap_exit, true)
    deadline = System.monotonic_time(:millisecond) + device["expires_in"] * 1000
    interval = if (device["interval"] || 0) > 0, do: device["interval"], else: @poll_step
    view = poll(user_id, device, interval, deadline)

    with {:error, error} <- edit.(view),
         do: Logger.warning("edit login message user=#{user_id} err=#{Exception.message(error)}")
  end

  defp poll(user_id, device, interval, deadline) do
    left = deadline - System.monotonic_time(:millisecond)

    receive do
      :replaced -> notice(:muted, "Sign-in replaced", "A newer `/login` or `/logout` took over.")
      {:EXIT, _, :shutdown} -> notice(:muted, "Sign-in interrupted", "ahorn restarted. Run `/login` again.")
    after
      max(0, min(interval * 1000, left)) ->
        if left <= interval * 1000 do
          expired()
        else
          case Femme.device_token(device["device_code"]) do
            {:ok, token} -> finish(user_id, token)
            {:error, error} -> refused(error, user_id, device, interval, deadline)
          end
        end
    end
  end

  defp refused(error, user_id, device, interval, deadline) do
    case error.code do
      "authorization_pending" ->
        poll(user_id, device, interval, deadline)

      "slow_down" ->
        poll(user_id, device, interval + @poll_step, deadline)

      "access_denied" ->
        notice(:error, "Sign-in declined", "Nothing was linked. Run `/login` if that was a mistake.")

      "expired_token" ->
        expired()

      _ ->
        # Lost connection, femme down or busy: worth waiting on until the code expires. Any other
        # answer will not change.
        if error.status in 1..499 and not Femme.rate_limited?(error) do
          Logger.warning("device sign-in failed user=#{user_id} err=#{Exception.message(error)}")
          notice(:error, "Sign-in failed", "FmTracker rejected the sign-in. Run `/login` to try again.")
        else
          Logger.debug("poll device user=#{user_id} err=#{Exception.message(error)}")
          poll(user_id, device, interval, deadline)
        end
    end
  end

  defp expired, do: notice(:muted, "Code expired", "Run `/login` to get a new one.")

  @doc false
  def finish(user_id, %{"access_token" => token} = granted) do
    case Femme.me(%Femme{token: token}) do
      {:ok, me} ->
        save(user_id, me["username"], token, granted["scope"] || "")

      {:error, error} ->
        Logger.error("read account after sign-in user=#{user_id} err=#{Exception.message(error)}")
        revoke(user_id, token)

        notice(
          :error,
          "Sign-in failed",
          "FmTracker approved the sign-in but the account could not be read. Run `/login` again."
        )
    end
  end

  defp save(user_id, username, token, scope) do
    previous = Reads.link(user_id)

    # The old index goes with the old link: the account may be another one now.
    {:ok, _} =
      Store.tx(fn ->
        Store.upsert_link(
          discord_user_id: user_id,
          fm_username: username,
          access_token: token,
          scope: scope,
          created_at: System.os_time(:second)
        )

        Store.delete_plays(discord_user_id: user_id)
      end)

    # One live token per Discord user.
    if previous && previous.access_token != token, do: revoke(user_id, previous.access_token)
    Logger.info("linked account user=#{user_id} fm_user=#{username}")
    Indexer.wake()

    card(:ok, [
      text("""
      ### Linked to #{user(Ahorn.Config.get(:site), username, 64)}
      Try `/fm` to show what you're playing, or `/recent` for your history.
      -# ahorn can read your plays, including a private profile. It cannot scrobble or change your account. `/logout` revokes access.\
      """)
    ])
  rescue
    error ->
      Logger.error("save link user=#{user_id} err=#{Index.describe(error)}")
      revoke(user_id, token)
      notice(:error, "Sign-in failed", "The account could not be saved. Try again in a moment.")
  end

  @doc "Revokes a token on femme; false when it could not be."
  def revoke(user_id, token) do
    case Femme.revoke(token) do
      {:ok, _} ->
        true

      {:error, error} ->
        Logger.warning("revoke token user=#{user_id} err=#{Exception.message(error)}")
        false
    end
  end

  @doc "Edits the message of an interaction, after its command has returned."
  def editor(i), do: fn view -> Discord.edit_response(i.app_id, i.token, message(view), view.files) end
end
