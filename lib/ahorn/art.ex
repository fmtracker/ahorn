defmodule Ahorn.Art do
  @moduledoc """
  Album covers and artist images. A cover is `%{name:, data:, color:, alt:}`, ready to attach.
  """
  require Logger
  alias Ahorn.{Cache, Femme, UI}
  alias Vix.Vips.Image

  @cache :ahorn_covers
  # Covers are up to a few hundred KB each.
  @size 64
  @ttl :timer.hours(1)
  # femme also draws its placeholder when its sources do not answer.
  @missing_ttl :timer.minutes(5)
  # Discord shows these as thumbnails; femme's SVG placeholder it cannot.
  @names %{"image/jpeg" => "cover.jpg", "image/png" => "cover.png", "image/webp" => "cover.webp"}

  def cache, do: @cache
  def size, do: @size
  def ttl, do: @ttl
  def missing_ttl, do: @missing_ttl

  @doc "The image of an artist, `%{\"id\" => id, \"name\" => name}`; nil when femme has none or fails."
  def artist(%{"id" => id, "name" => name}) when is_integer(id) and id > 0, do: cover("artists", id, name)
  def artist(_), do: nil

  @doc "The cover of an album, or without one the image of its artist."
  def album(%{"id" => id, "title" => title}, artist) when is_integer(id) and id > 0,
    do: cover("albums", id, "#{title} by #{artist["name"]}")

  def album(_, artist), do: artist(artist)

  defp cover(kind, id, alt) do
    load = fn ->
      with {:ok, {type, data}} <- Femme.art(%Femme{}, kind, id) do
        case @names do
          %{^type => name} -> {:ok, %{name: name, data: data, color: color_of(data)}, @ttl}
          _ -> {:ok, nil, @missing_ttl}
        end
      end
    end

    case Cache.fetch(@cache, {kind, id}, load) do
      {:ok, nil} ->
        nil

      {:ok, cover} ->
        Map.put(cover, :alt, alt)

      {:error, error} ->
        Logger.debug("cover art unavailable art=#{kind}/#{id} err=#{Exception.message(error)}")
        nil
    end
  end

  @doc """
  A vivid average of an image, or the brand's color when it cannot be read. Pixels are weighted by
  saturation, so a colorful cover does not average out to grey.
  """
  def color_of(data) do
    # Kept operations would keep their images.
    Vix.Vips.cache_set_max(0)

    with {:ok, small} <- vips("thumbnail_buffer", [data, 64]),
         {:ok, rgb} <- vips("colourspace", [small, :VIPS_INTERPRETATION_sRGB]),
         {:ok, flat} <- if(Image.has_alpha?(rgb), do: vips("flatten", [rgb]), else: {:ok, rgb}),
         {:ok, bytes} <- vips("cast", [flat, :VIPS_FORMAT_UCHAR]),
         {:ok, pixels} <- Image.write_to_binary(bytes) do
      average(pixels, 0, 0, 0, 0)
    else
      _ -> UI.color(:brand)
    end
  end

  # As Vix.Vips.Image calls libvips. Vix.Vips.Operation, with a function for each of its hundreds of
  # operations, takes several MB once loaded.
  defp vips(operation, args), do: Vix.Vips.Operation.Helper.operation_call(operation, args, [])

  defp average(<<r, g, b, rest::binary>>, red, green, blue, total) do
    # 255 + 8 × saturation, in whole numbers.
    weight = 255 + 8 * (max(r, max(g, b)) - min(r, min(g, b)))
    average(rest, red + r * weight, green + g * weight, blue + b * weight, total + weight)
  end

  defp average(_, _, _, _, 0), do: UI.color(:brand)

  defp average(_, red, green, blue, total),
    do: div(red, total) * 0x10000 + div(green, total) * 0x100 + div(blue, total)
end
