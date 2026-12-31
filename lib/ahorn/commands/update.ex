defmodule Ahorn.Commands.Update do
  @moduledoc "/update: rebuilds the caller's index now, such as after syncing plays with past dates."
  import Ahorn.UI
  require Logger
  alias Ahorn.{Femme, Index, Interaction, Reads, Store}

  # Seconds between rebuilds.
  @cooldown 120
  @timeout :timer.minutes(2)

  def run(i) do
    link = Reads.own_link(i)
    again = link.indexed_at + @cooldown

    if System.os_time(:second) < again do
      Interaction.halt(
        :muted,
        "Already up to date",
        "Your plays were indexed #{timestamp(link.indexed_at, "R")}. Try again #{timestamp(again, "R")}."
      )
    end

    Interaction.respond(i, :private, fn ->
      started = System.monotonic_time(:millisecond)

      case Index.full(link, @timeout) do
        :ok ->
          counts = Map.new(Store.count_indexed(discord_user_id: link.discord_user_id), &{&1.kind, &1.items})
          render(counts, System.monotonic_time(:millisecond) - started)

        {:error, :busy} ->
          notice(:muted, "Already updating", "Your plays are being indexed right now. Try again in a minute.")

        {:error, :revoked} ->
          Reads.revoked_card()

        {:error, :link_changed} ->
          notice(
            :muted,
            "Your link changed",
            "Your account was unlinked or linked again while updating. Run `/update` again if you need to."
          )

        {:error, %Femme.Error{} = error} ->
          Reads.failure(Reads.self_reader(link), link.fm_username, error)

        {:error, reason} ->
          Logger.warning("update index user=#{link.discord_user_id} err=#{Index.describe(reason)}")
          notice(:error, "FmTracker is unreachable", "Try again in a moment.")
      end
    end)
  end

  defp render(counts, took) do
    [artists, albums, tracks] = Enum.map(0..2, &num(counts[&1] || 0))

    notice(
      :ok,
      "Plays updated",
      "Indexed **#{artists}** artists, **#{albums}** albums and **#{tracks}** tracks. Who Knows and overviews use them now.",
      "Took #{decimals(took / 1000, 1)}s. ahorn notices synced, imported and deleted plays by itself within 15 minutes; corrections at the next daily rebuild."
    )
  end
end
