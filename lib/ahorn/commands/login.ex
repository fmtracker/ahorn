defmodule Ahorn.Commands.Login do
  @moduledoc "/login links an account through femme's OAuth device flow; /logout revokes and unlinks it."
  import Ahorn.UI
  require Logger
  alias Ahorn.{Femme, Interaction, Logins, Reads, Store}

  # Shows a user's own private profile. ahorn never scrobbles.
  @scope "read:private"

  def run(i) do
    user_id = i.user["id"]

    Interaction.respond(i, :private, fn ->
      link = Reads.link(user_id)

      case Femme.start_device(@scope) do
        {:ok, device} ->
          # Its first poll comes seconds from now, long after the prompt is shown.
          Logins.start(user_id, device, Logins.editor(i))
          prompt(device, link)

        # server_error "no website is configured" lands here when femme's FEMME_WEB_URL is unset.
        {:error, error} ->
          Logger.error("start device sign-in err=#{Exception.message(error)}")

          if Femme.rate_limited?(error),
            do: notice(:warn, "Too many sign-ins", "FmTracker is limiting new sign-ins. Try again later."),
            else: notice(:error, "Sign-in unavailable", "FmTracker could not start a sign-in. Try again in a moment.")
      end
    end)
  end

  defp prompt(device, link) do
    expires = System.os_time(:second) + device["expires_in"]
    url = Enum.find([device["verification_uri_complete"], device["verification_uri"]], &(&1 not in [nil, ""]))

    current =
      if link, do: "\n-# Currently linked to **#{md(link.fm_username, 64)}**; approving replaces it.", else: ""

    card(:brand, [
      text(
        "### Link your FmTracker account\n1. Open FmTracker with the button below and sign in.\n2. Check the code matches, then approve **ahorn**."
      ),
      text("## `#{String.replace(device["user_code"], "`", "")}`"),
      separator(),
      text("-# Expires #{timestamp(expires, "R")}. No password is shared with Discord or ahorn.#{current}"),
      if(url, do: row([link_button("Open FmTracker", url)]))
    ])
  end

  def logout(i) do
    user_id = i.user["id"]
    Logins.cancel(user_id)
    link = Reads.link(user_id) || Interaction.halt(:muted, "Not linked", "There is no FmTracker account to unlink.")

    Interaction.respond(i, :private, fn ->
      Store.delete_link(discord_user_id: user_id)

      foot =
        if Logins.revoke(user_id, link.access_token),
          do: "Access was revoked on FmTracker.",
          else: "FmTracker could not be reached to revoke access; remove ahorn from your authorized apps there."

      notice(:ok, "Unlinked", "ahorn no longer reads **#{md(link.fm_username, 64)}**.", foot)
    end)
  end
end
