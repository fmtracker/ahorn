defmodule Ahorn.Kind do
  @moduledoc """
  What the bot lists. The index counts artists, albums and tracks, under these numbers; genres,
  countries and years are only in femme's top lists.
  """
  @kinds [
    artist: {"artists", "🎤", "an artist"},
    album: {"albums", "💿", "an album"},
    track: {"tracks", "🎵", "a track"},
    genre: {"genres", "🏷️", "a genre"},
    country: {"countries", "🗺️", "a country"},
    year: {"years", "📅", "a year"}
  ]

  def all, do: Keyword.keys(@kinds)
  def indexed, do: [:artist, :album, :track]

  for {{kind, {plural, icon, article}}, n} <- Enum.with_index(@kinds) do
    def number(unquote(kind)), do: unquote(n)
    def plural(unquote(kind)), do: unquote(plural)
    def icon(unquote(kind)), do: unquote(icon)
    def article(unquote(kind)), do: unquote(article)
    def parse_top(unquote(plural)), do: unquote(kind)
    def parse_top(unquote(to_string(kind))), do: unquote(kind)
  end

  @doc "Any kind by its name, singular or plural; anything else is an artist."
  def parse_top(_), do: :artist

  @doc "A kind the index counts, so a crafted custom ID cannot ask Who Knows about a genre."
  def parse(name) do
    kind = parse_top(name)
    if kind in indexed(), do: kind, else: :artist
  end
end
