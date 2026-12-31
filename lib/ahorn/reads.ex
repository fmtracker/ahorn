defmodule Ahorn.Reads do
  @moduledoc """
  Reading femme: whose token reads whom, what failures look like, and the cache of its answers.

  Answers about a user's plays are keyed by the play count femme reported in the same command, so a
  new, synced or deleted play changes the key and is never answered from an older entry. Lifetimes
  bound what the count cannot see: windows moving on, totals over everyone changing.
  """
  require Logger
  import Ahorn.UI
  alias Ahorn.{Cache, Femme, Interaction, Store}

  @cache :ahorn_reads
  @size 20_000
  # Totals over all users.
  @catalog :timer.minutes(5)
  # A user's all-time figures.
  @all_time :timer.minutes(10)
  # Figures over the last days, which change as days pass.
  @window :timer.minutes(5)

  def cache, do: @cache
  def size, do: @size
  def ttl(:catalog), do: @catalog
  def ttl(:all_time), do: @all_time
  def ttl(:window), do: @window

  @doc "The kept answer for `key`, or that of `load`, which returns `{:ok, answer}` or `{:error, reason}`."
  def cached(key, ttl, load) do
    Cache.fetch(@cache, key, fn ->
      with {:ok, answer} <- load.(), do: {:ok, answer, ttl}
    end)
  end

  @doc """
  Runs functions at once and gives their results in order. What one of them raises or throws is
  raised or thrown here.
  """
  def together(functions) do
    functions
    |> Enum.map(fn function ->
      Task.async(fn ->
        try do
          {:ok, function.()}
        catch
          kind, reason -> {kind, reason, __STACKTRACE__}
        end
      end)
    end)
    |> Task.await_many(:infinity)
    |> Enum.map(fn
      {:ok, result} -> result
      {kind, reason, stack} -> :erlang.raise(kind, reason, stack)
    end)
  end

  # Links.

  def link(user_id), do: Store.get_link(discord_user_id: user_id)

  @doc "The link of the user a command is about; halts when there is none."
  def target_link(i, target) do
    if target["bot"], do: Interaction.halt(:muted, "Bots don't scrobble", "Pick a person instead.")
    link(target["id"]) || Interaction.halt(not_linked(target["id"] == i.user["id"], Interaction.display_name(target)))
  end

  @doc "The caller's own link; halts when there is none."
  def own_link(i), do: link(i.user["id"]) || Interaction.halt(not_linked(true, ""))

  defp not_linked(true, _),
    do: notice(:brand, "Link FmTracker first", "Run `/login` to connect your FmTracker account.")

  defp not_linked(false, name), do: notice(:muted, "Not linked", "**#{md(name, 64)}** has not linked FmTracker yet.")

  # Readers.

  @doc """
  Who reads: the viewer's own token when they have one, which sees their private profile and counts
  against their own limits, or else the bot's API key.
  """
  def reader(viewer, target) do
    own = if target.discord_user_id == viewer, do: target, else: link(viewer)
    self_reader(own)
  end

  def self_reader(nil), do: %{api: %Femme{}, link: nil}
  def self_reader(link), do: %{api: %Femme{token: link.access_token}, link: link}

  @doc """
  Runs a command's reads about a femme user; a failure in them halts the command with a card. The
  functions `get!/1` and `cached!/3` raise such failures.
  """
  def guard(reader, username, fun) do
    fun.()
  rescue
    error in Femme.Error -> Interaction.halt(failure(reader, username, error))
  end

  def get!({:ok, answer}), do: answer
  def get!({:error, error}), do: raise(error)
  def cached!(key, ttl, load), do: key |> cached(ttl, load) |> get!()

  @doc "The answer, or nil: for details left out when they fail."
  def maybe({:ok, answer}), do: answer
  def maybe({:error, _}), do: nil

  @doc "A femme failure as a card."
  def failure(reader, username, error) do
    cond do
      Femme.not_found?(error) ->
        if revoked?(reader) do
          revoked_card()
        else
          notice(:error, "Profile not visible", "**#{md(username, 64)}** is private or no longer exists on FmTracker.")
        end

      Femme.unauthorized?(error) and revoked?(reader) ->
        revoked_card()

      Femme.rate_limited?(error) ->
        at = System.os_time(:second) + max(error.retry_after, 5)
        notice(:warn, "FmTracker is busy", "Try again #{timestamp(at, "R")}.")

      true ->
        Logger.warning("femme request failed err=#{Exception.message(error)}")
        notice(:error, "FmTracker is unreachable", "Try again in a moment.")
    end
  end

  def revoked_card, do: notice(:warn, "FmTracker access was revoked", "Run `/login` to link your account again.")

  # femme reads a token it no longer knows as none, so a revoked one shows as the owner's own
  # private profile going missing, which is when this is asked. The dead link then goes.
  defp revoked?(%{link: nil}), do: false

  defp revoked?(%{api: api, link: link}) do
    with {:error, error} <- Femme.me(api), true <- Femme.unauthorized?(error) do
      Store.delete_link_with_token(discord_user_id: link.discord_user_id, access_token: link.access_token)
      true
    else
      _ -> false
    end
  end

  @doc """
  Names a user's plays as one reader sees them, to start cache keys with. Only the owner's token
  sees a private profile, so the owner's answers and everyone else's are kept apart.
  """
  def version(reader, target, plays) do
    owner = reader.link != nil and reader.link.access_token == target.access_token
    {String.downcase(target.fm_username), owner, plays}
  end
end
