defmodule Ahorn.Commands.BotProfile do
  @moduledoc """
  /bot-profile lets a server's managers change ahorn's profile there: nickname, avatar, banner and
  bio. Discord offers it to members with Manage Server only (admins can change that in the server's
  settings), and ahorn checks again; the server's audit log names who made each change. The bot's
  presence is the developers', in /dev.
  """
  import Ahorn.UI
  import Bitwise
  require Logger
  alias Ahorn.{Discord, Interaction, Members}
  alias Ahorn.Commands.Server

  @manage_server 0x20
  @administrator 0x8
  # Discord's limit for avatars and banners.
  @max_bytes 10 * 1024 * 1024
  # Attachments come from Discord's own servers, so nothing else is ever fetched.
  @hosts ["cdn.discordapp.com", "media.discordapp.net"]
  @cdn "https://cdn.discordapp.com"

  def run(i) do
    guild_id = Server.in_server!(i)
    permissions = String.to_integer(i.member["permissions"] || "0")

    if (permissions &&& (@manage_server ||| @administrator)) == 0 do
      Interaction.halt(
        :muted,
        "Manage Server needed",
        "Only members who can manage this server change ahorn's profile here."
      )
    end

    Interaction.respond(i, :private, fn ->
      # Nothing given: show the profile.
      flash = if Interaction.options(i) != [], do: change(i, guild_id)
      view(guild_id, flash)
    end)
  end

  defp change(i, guild_id) do
    with {:ok, changes} <- changes(i),
         reason = "/bot-profile by #{i.user["username"]} (#{i.user["id"]})",
         {:ok, _} <- Discord.update_own_member(guild_id, changes, reason) do
      reset = Interaction.option(i, "reset") == true
      Logger.info("bot profile changed guild=#{guild_id} by=#{i.user["id"]} reset=#{reset}")

      {:ok,
       if(reset,
         do: "ahorn uses its global profile here again.",
         else: "Changed. It can take a moment to show everywhere."
       )}
    else
      {:error, %Discord.Error{} = error} ->
        hint =
          if Interaction.option(i, "nick"),
            do: " A nickname needs ahorn to have the Change Nickname permission here.",
            else: ""

        {:error, "Discord refused it: #{md(Exception.message(error), 300)}.#{hint}"}

      {:error, why} ->
        {:error, why}
    end
  end

  # What was given, or everything cleared with reset.
  defp changes(i) do
    given = for name <- ~w(nick bio avatar banner), value = Interaction.option(i, name), do: {name, value}

    case {Interaction.option(i, "reset") == true, given} do
      {true, []} ->
        {:ok, %{nick: "", bio: "", avatar: nil, banner: nil}}

      {true, _} ->
        {:error, "Reset clears everything: give nothing else with it."}

      {false, []} ->
        {:error, "Give a nick, avatar, banner or bio, or reset."}

      {false, given} ->
        Enum.reduce_while(given, {:ok, %{}}, fn
          {name, _}, {:ok, changes} when name in ["avatar", "banner"] ->
            case fetch_image(Interaction.attachment(i, name)) do
              {:ok, image} -> {:cont, {:ok, Map.put(changes, name, image)}}
              {:error, why} -> {:halt, {:error, md(why, 200)}}
            end

          {name, text}, {:ok, changes} ->
            {:cont, {:ok, Map.put(changes, name, String.trim(text))}}
        end)
    end
  end

  # An attached image as the data URI Discord takes.
  defp fetch_image(%{"size" => size}) when size > @max_bytes, do: {:error, "the image is larger than 10 MB"}

  defp fetch_image(%{"url" => url}) do
    uri = URI.parse(url)

    if uri.scheme == "https" and uri.host in @hosts do
      case :get |> Finch.build(url) |> Finch.request(Ahorn.Finch, receive_timeout: 20_000, request_timeout: 20_000) do
        {:ok, %{status: 200, body: data}} when byte_size(data) > @max_bytes ->
          {:error, "the image is larger than 10 MB"}

        {:ok, %{status: 200, body: data}} ->
          if type = image_type(data),
            do: {:ok, "data:#{type};base64,#{Base.encode64(data)}"},
            else: {:error, "the file is not a PNG, JPEG, GIF, WebP or AVIF image"}

        {:ok, %{status: status}} ->
          {:error, "the image could not be downloaded: HTTP #{status}"}

        {:error, reason} ->
          {:error, "the image could not be downloaded: #{Exception.message(reason)}"}
      end
    else
      {:error, "the image is not a Discord attachment"}
    end
  end

  @doc "The kind of image data is, from its first bytes; nil for one Discord does not take."
  def image_type(<<0x89, "PNG\r\n", 0x1A, "\n", _::binary>>), do: "image/png"
  def image_type(<<0xFF, 0xD8, 0xFF, _::binary>>), do: "image/jpeg"
  def image_type(<<"GIF8", v, "a", _::binary>>) when v in ~c"79", do: "image/gif"
  def image_type(<<"RIFF", _::32, "WEBPVP", _::binary>>), do: "image/webp"
  def image_type(<<_::32, "ftypavi", v, _::binary>>) when v in ~c"fs", do: "image/avif"
  def image_type(_), do: nil

  # The profile as it is.

  defp view(guild_id, flash) do
    member =
      case Discord.member(guild_id, Ahorn.State.get(:app_id)) do
        {:ok, member} -> member
        {:error, _} -> nil
      end

    render(member, Members.guild_name(guild_id), guild_id, flash)
  end

  def render(nil, _, _, flash) do
    card(:muted, [
      text(
        if(flash, do: flash(flash) <> "\n", else: "") <>
          "### ahorn is not a member here\nIt was only installed by users in this server, so it has no profile to change. Add it to the server to give it one."
      )
    ])
  end

  def render(%{"user" => user} = member, scope, guild_id, flash) do
    nick = member["nick"]
    own = "#{@cdn}/guilds/#{guild_id}/users/#{user["id"]}"

    avatar =
      image("#{own}/avatars", member["avatar"], 256) || image("#{@cdn}/avatars/#{user["id"]}", user["avatar"], 256) ||
        default_avatar(user)

    banner =
      image("#{own}/banners", member["banner"], 1024) || image("#{@cdn}/banners/#{user["id"]}", user["banner"], 1024)

    head = [
      "-# 🪪 ahorn in " <> md(scope, 60),
      "## " <> md(nick || user["username"], 32),
      "-# nickname #{if nick, do: "**#{md(nick, 32)}**", else: "none"} · avatar #{whose(member["avatar"])} · banner #{whose(member["banner"])}"
    ]

    card(if(match?({:error, _}, flash), do: :warn, else: :brand), [
      thumbnail_section(head, avatar, "ahorn's avatar in this server"),
      if(flash, do: text(flash(flash))),
      if(banner, do: gallery([{banner, "ahorn's banner in this server"}])),
      separator(),
      text(
        "-# Change it with `/bot-profile` and a `nick`, `avatar`, `banner` or `bio`, or `reset` for the global profile. The server's audit log names who changed it."
      )
    ])
  end

  defp whose(nil), do: "the global one"
  defp whose(_), do: "its own"

  defp image(_, nil, _), do: nil
  defp image(base, "a_" <> _ = hash, size), do: "#{base}/#{hash}.gif?size=#{size}"
  defp image(base, hash, size), do: "#{base}/#{hash}.png?size=#{size}"

  defp default_avatar(user), do: "#{@cdn}/embed/avatars/#{rem(String.to_integer(user["id"]) >>> 22, 6)}.png"
end
