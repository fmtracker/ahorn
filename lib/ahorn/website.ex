defmodule Ahorn.Website do
  @moduledoc """
  Pictures of the FmTracker website, which draws them so ahorn does not have to. The website reads
  femme without a session, so it only has pictures of public profiles; without one, views show their
  text alone.
  """
  require Logger
  alias Ahorn.{Config, Reads, UI}

  # The website waits up to 10 seconds for a cover that femme has to find first.
  @timeout :timer.seconds(15)

  # What the website's font has letters for (kirsch's src/lib/server/preview/svg.ts). It leaves out a
  # title or name with any other.
  @drawable ~r/\A[\x20-\x7e\x{a0}-\x{113}\x{116}-\x{12b}\x{12e}-\x{131}\x{134}-\x{137}\x{139}-\x{13e}\x{141}-\x{148}\x{14a}-\x{14d}\x{150}-\x{17e}\x{218}-\x{21b}\x{384}-\x{38a}\x{38c}\x{38e}-\x{3a1}\x{3a3}-\x{3ce}\x{400}-\x{45f}\x{1ea0}-\x{1ef9}\x{2013}\x{2014}\x{2018}-\x{201a}\x{201c}-\x{2022}\x{2026}]+\z/u

  @doc """
  What a user is playing or played last, as a PNG; nil without one, or when the website could not
  write its title and artist. The website draws it anew each time.
  """
  def now_playing(username, play) do
    names = [play["track"]["title"], play["artist"]["name"]]
    if Enum.all?(names, &(String.normalize(&1, :nfc) =~ @drawable)), do: picture(username, "/card.png")
  end

  @doc "A user's totals and top artists, as a PNG; nil without one."
  def profile(username), do: picture(username, "/preview.png")

  defp picture(username, path) do
    with url when url != nil <- UI.user_url(Config.get(:site), username),
         {:ok, %{status: 200, body: body} = answer} <- request(:get, url <> path),
         "image/png" <> _ <- content_type(answer) do
      body
    else
      _ -> nil
    end
  end

  @doc "The address of an album's cover, for Discord to load; nil when the website only has a placeholder."
  def cover_url(album_id) do
    site = Config.get(:site)

    if site != "" and is_integer(album_id) and album_id > 0 do
      url = "#{site}/art/albums/#{album_id}?size=large"

      # As long as the website lets others keep a cover.
      case Reads.cached({:website_cover, album_id}, :timer.hours(1), fn -> cover?(url) end) do
        {:ok, true} -> url
        {:error, _} -> nil
      end
    end
  end

  defp cover?(url) do
    with {:ok, %{status: 200} = answer} <- request(:head, url),
         type when type in ["image/jpeg", "image/png", "image/webp", "image/gif"] <- content_type(answer) do
      {:ok, true}
    else
      _ -> {:error, :no_cover}
    end
  end

  defp request(method, url) do
    request = Finch.build(method, url, [{"user-agent", "ahorn (Discord bot)"}])

    with {:error, reason} <- Finch.request(request, Ahorn.Finch, receive_timeout: @timeout, request_timeout: @timeout),
         do: unavailable(url, reason)
  rescue
    # Finch raises when every connection stays taken, as while the website stalls.
    error in RuntimeError -> unavailable(url, error)
  end

  defp unavailable(url, reason) do
    Logger.warning(
      "website picture unavailable url=#{url} err=#{reason |> Exception.message() |> String.split("\n") |> hd()}"
    )

    {:error, reason}
  end

  defp content_type(%{headers: headers}),
    do: Enum.find_value(headers, "", fn {key, value} -> key == "content-type" && value end)
end
