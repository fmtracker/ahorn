defmodule Ahorn.UI do
  @moduledoc """
  What messages are made of: text formats, links to the website and Discord's Components V2. A view
  is `%{components: [...], files: [...]}`, a rendered message with the files it refers to.
  """

  @colors %{brand: 0x8B5CF6, ok: 0x22C55E, warn: 0xF59E0B, error: 0xEF4444, muted: 0x64748B, gold: 0xF5C542}
  def color(name), do: @colors[name]

  # Text.

  @doc "User-controlled text, escaped for Discord's markdown, on one line and `max` characters at most."
  def md(text, max) do
    text = text |> String.split() |> Enum.join(" ")

    for <<c <- cut(text, max, &String.trim/1)>>, into: "" do
      if c in ~c"\\*_`~|><#[]", do: <<?\\, c>>, else: <<c>>
    end
  end

  @doc "Like `md/2`, but keeps the line breaks."
  def multiline(text, max) do
    text |> String.trim() |> String.split("\n") |> Enum.map_join("\n", &md(&1, max)) |> clip(max)
  end

  @doc "The first `max` characters."
  def clip(text, max), do: cut(text, max, & &1)

  defp cut(text, max, _) when byte_size(text) <= max, do: text

  defp cut(text, max, trim) do
    case text |> String.codepoints() |> Enum.split(max) do
      {_, []} -> text
      {kept, _} -> (kept |> Enum.take(max - 1) |> Enum.join() |> trim.()) <> "…"
    end
  end

  @doc "A number with thousands separators: 12,345."
  def num(n) when n < 0, do: "-" <> num(-n)
  def num(n) when n < 1000, do: Integer.to_string(n)
  def num(n), do: num(div(n, 1000)) <> "," <> String.pad_leading(Integer.to_string(rem(n, 1000)), 3, "0")

  @doc "\"1 play\" or \"12,345 plays\"."
  def plural(1, word), do: "1 " <> word
  def plural(n, word), do: num(n) <> " " <> word <> "s"

  def decimals(x, n), do: :erlang.float_to_binary(x / 1, decimals: n)

  @doc "A track's length: 3:40, or 1:02:03."
  def clock(ms) do
    s = round(ms / 1000)
    minutes = if s >= 3600, do: "#{div(s, 3600)}:#{two(rem(div(s, 60), 60))}", else: div(s, 60)
    "#{minutes}:#{two(rem(s, 60))}"
  end

  defp two(n), do: String.pad_leading(Integer.to_string(n), 2, "0")

  @doc "A listening time in milliseconds: 3d 4h, 5h 12m or 42m."
  def span(ms) do
    minutes = div(ms, 60_000)
    hours = div(minutes, 60)

    cond do
      hours >= 24 -> "#{num(div(hours, 24))}d #{rem(hours, 24)}h"
      hours >= 1 -> "#{hours}h #{rem(minutes, 60)}m"
      true -> "#{minutes}m"
    end
  end

  @doc "A coarse duration in milliseconds, seconds included below a minute."
  def uptime(ms) when ms < 60_000, do: "#{div(ms, 1000)}s"
  def uptime(ms), do: span(ms)

  @doc "A short latency in microseconds: 0.4 ms, 12 ms, 1.2 s."
  def latency(us) when us < 1000, do: decimals(us / 1000, 1) <> " ms"
  def latency(us) when us < 1_000_000, do: "#{div(us, 1000)} ms"
  def latency(us), do: decimals(us / 1_000_000, 1) <> " s"

  @doc "A size in binary units: 512 B, 3.4 MiB."
  def bytesize(n) when n < 1024, do: "#{n} B"
  def bytesize(n), do: bytesize(n / 1024, ~w(KiB MiB GiB TiB PiB))
  defp bytesize(n, [_ | [_ | _] = units]) when n >= 1024, do: bytesize(n / 1024, units)
  defp bytesize(n, [unit | _]), do: decimals(n, 1) <> " " <> unit

  @doc "A country's flag, from its ISO 3166 code."
  def flag(<<a, b>>) when a in ?A..?Z and b in ?A..?Z, do: <<0x1F1E6 + a - ?A::utf8, 0x1F1E6 + b - ?A::utf8>>
  def flag(<<a, b>>) when a in ?a..?z and b in ?a..?z, do: flag(<<a - 32, b - 32>>)
  def flag(_), do: ""

  @doc "The crown for first place, medals for second and third, and the number after."
  def rank_mark(1), do: "👑"
  def rank_mark(2), do: "🥈"
  def rank_mark(3), do: "🥉"
  def rank_mark(n), do: "`#{n}`"

  def ordinal(n) do
    suffix =
      cond do
        rem(n, 100) in 11..13 -> "th"
        rem(n, 10) == 1 -> "st"
        rem(n, 10) == 2 -> "nd"
        rem(n, 10) == 3 -> "rd"
        true -> "th"
      end

    num(n) <> suffix
  end

  @doc "A time Discord shows in the reader's own zone, such as \"R\" for \"2 hours ago\"."
  def timestamp(unix, style), do: "<t:#{unix}:#{style}>"

  def lines(list), do: Enum.join(list, "\n")
  def dots(list), do: Enum.join(list, " · ")

  # Links to the FmTracker website: users at /user/{name}, artists, albums, tracks and genres at
  # /{kind}/{id}. `site` is its address, or "" for plain text.

  def user_url("", _), do: nil
  def user_url(site, name), do: site <> "/user/" <> URI.encode(name, &URI.char_unreserved?/1)

  def item_url(site, kind, id) when site != "" and is_integer(id) and id > 0 and kind in [:artist, :album, :track],
    do: "#{site}/#{kind}/#{id}"

  def item_url(site, :genre, id) when site != "" and is_integer(id) and id > 0, do: "#{site}/genres/#{id}"
  def item_url(_, _, _), do: nil

  @doc "Escaped text as a link. The angle brackets keep Discord from previewing the page."
  def linked("", _), do: ""
  def linked(text, nil), do: text
  def linked(text, url), do: "[#{text}](<#{url}>)"

  def user(site, name, max), do: linked(md(name, max), user_url(site, name))
  def item(site, kind, id, name, max), do: linked(md(name, max), item_url(site, kind, id))

  # What Discord takes in one message's text displays, in UTF-16 units.
  @max_text 4000

  @doc """
  Renders a view with links to the website, or without them when they would push its text past
  Discord's limit, such as a page of long titles.
  """
  def fitted(render) do
    site = Ahorn.Config.get(:site)
    view = render.(site)
    if site == "" or text_length(view.components) <= @max_text, do: view, else: render.("")
  end

  @doc "The text of components as Discord counts it."
  def text_length(components) when is_list(components), do: components |> Enum.map(&text_length/1) |> Enum.sum()
  def text_length(%{components: components}), do: text_length(components)

  def text_length(%{type: 10, content: content}),
    do: content |> :unicode.characters_to_binary(:utf8, :utf16) |> byte_size() |> div(2)

  def text_length(_), do: 0

  # Components.

  def text(content), do: %{type: 10, content: content}
  def separator, do: %{type: 14, divider: true, spacing: 1}
  def row(components), do: %{type: 1, components: components}

  @doc "Pictures, as `{url, description}`."
  def gallery(items),
    do: %{type: 12, items: for({url, about} <- items, do: %{media: %{url: url}, description: clip(about, 1024)})}

  @styles %{primary: 1, secondary: 2, success: 3, danger: 4}

  @doc "A button. Options: `:style`, `:emoji`, `:disabled`."
  def button(label, id, opts \\ []) do
    %{type: 2, style: @styles[opts[:style] || :secondary], label: label, custom_id: id}
    |> with_emoji(opts[:emoji])
    |> Map.merge(if(opts[:disabled], do: %{disabled: true}, else: %{}))
  end

  def link_button(label, url), do: %{type: 2, style: 5, label: label, url: url} |> with_emoji("🔗")

  def menu(id, placeholder, options), do: row([select(id, placeholder, options)])
  def select(id, placeholder, options), do: %{type: 3, custom_id: id, placeholder: placeholder, options: options}

  @doc "A choice of a menu. Options: `:description`, `:emoji`, `:default`."
  def choice(label, value, opts \\ []) do
    %{label: clip(label, 100), value: value}
    |> with_emoji(opts[:emoji])
    |> Map.merge(if(opts[:description], do: %{description: clip(opts[:description], 100)}, else: %{}))
    |> Map.merge(if(opts[:default], do: %{default: true}, else: %{}))
  end

  defp with_emoji(component, nil), do: component
  defp with_emoji(component, emoji), do: Map.put(component, :emoji, %{name: emoji})

  @doc "Previous and Next for a list whose pages are base/1, base/2 and so on."
  def pager(base, page, more) do
    # /0 keeps the ID unique while the button is disabled.
    row([
      button("Previous", "#{base}/#{page - 1}", emoji: "◀️", disabled: page == 1),
      button("Next", "#{base}/#{page + 1}", emoji: "▶️", disabled: not more)
    ])
  end

  @doc "Texts next to a cover, or stacked when there is none."
  def section(cover, texts) do
    # Discord refuses empty text displays.
    texts = Enum.reject(texts, &(String.trim(&1) == ""))
    if cover, do: thumbnail_section(texts, "attachment://" <> cover.name, cover.alt), else: text(lines(texts))
  end

  def thumbnail_section(texts, url, about) do
    thumbnail = %{type: 11, media: %{url: url}, description: clip(about, 1024)}
    %{type: 9, components: Enum.map(texts, &text/1), accessory: thumbnail}
  end

  # Views.

  @doc "A card with a color, or that of a cover, which it then holds."
  def card(color, parts), do: card(color, parts, nil)

  def card(color, parts, cover) do
    # nil and [] stand for parts that are left out.
    parts = parts |> List.flatten() |> Enum.reject(&is_nil/1)
    accent = if cover, do: cover.color, else: if(is_atom(color), do: @colors[color], else: color)

    %{
      components: [%{type: 17, accent_color: accent, components: parts}],
      files: if(cover, do: [%{name: cover.name, data: cover.data, description: clip(cover.alt, 1024)}], else: [])
    }
  end

  @doc "A one-off status card: a title, a body and an optional footnote."
  def notice(color, title, body, foot \\ nil) do
    card(color, [text(lines(["### " <> title, body] ++ if(foot, do: ["-# " <> foot], else: [])))])
  end

  @doc "How an action went, `{:ok, text}` or `{:error, text}`, as a line."
  def flash({:ok, text}), do: "✅ " <> text
  def flash({:error, text}), do: "⚠️ " <> text

  @components_v2 0x8000
  @ephemeral 0x40

  @doc "A view as Discord takes messages. No text in it can ping anyone."
  def message(view, ephemeral \\ false) do
    %{
      flags: if(ephemeral, do: @components_v2 + @ephemeral, else: @components_v2),
      components: view.components,
      allowed_mentions: %{parse: [], roles: [], users: []},
      # Listing them all drops the files of what the message showed before.
      attachments:
        for {file, n} <- Enum.with_index(view.files) do
          %{id: n, filename: file.name, description: file.description}
        end
    }
  end
end
