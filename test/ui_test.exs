defmodule Ahorn.UITest do
  use ExUnit.Case, async: true
  import Ahorn.UI

  test "md escapes markdown, joins lines and cuts" do
    assert md("**bold** <@1> [x](y) #tag", 100) == ~S"\*\*bold\*\* \<@1\> \[x\](y) \#tag"
    assert md("abcdefghij", 5) == "abcd…"
    assert md("abc defghij", 5) == "abc…"
    assert md("a\n\nb   c", 10) == "a b c"
    assert md("坂本龍一", 3) == "坂本…"
    assert multiline("*a*\n\nb", 100) == "\\*a\\*\n\nb"
  end

  test "numbers, lengths and sizes" do
    assert Enum.map([0, 999, 1000, 1_234_567, -1500], &num/1) == ["0", "999", "1,000", "1,234,567", "-1,500"]
    assert {plural(1, "play"), plural(1200, "play")} == {"1 play", "1,200 plays"}
    assert Enum.map([220_400, 59_600, 3_723_000], &clock/1) == ["3:40", "1:00", "1:02:03"]
    assert Enum.map([2_520_000, 18_720_000, 273_600_000], &span/1) == ["42m", "5h 12m", "3d 4h"]
    assert Enum.map([400, 12_000, 1_200_000], &latency/1) == ["0.4 ms", "12 ms", "1.2 s"]
    assert Enum.map([512, 3_565_158, 5_368_709_120], &bytesize/1) == ["512 B", "3.4 MiB", "5.0 GiB"]
    assert Enum.map([1, 2, 3, 4, 11, 12, 113, 121], &ordinal/1) == ~w(1st 2nd 3rd 4th 11th 12th 113th 121st)
    assert {flag("GB"), flag("se"), flag("X"), flag(nil)} == {"🇬🇧", "🇸🇪", "", ""}
  end

  test "names link to the website, and nothing in them can end the link" do
    assert user("http://w", "a_b", 40) == "[a\\_b](<http://w/user/a_b>)"
    assert item("http://w", :artist, 7, "x](y)", 40) == "[x\\](y)](<http://w/artist/7>)"
    assert item("http://w", :genre, 7, "pop", 40) == "[pop](<http://w/genres/7>)"
    assert item("http://w", :country, 7, "GB", 40) == "GB"
    assert item("http://w", :artist, nil, "x", 40) == "x"
    assert item("", :artist, 7, "x", 40) == "x"
  end

  test "text counts as Discord does, in UTF-16 units" do
    assert text_length(card(:brand, [text("a🎤"), section(nil, ["bc", " "])]).components) == 5
  end

  test "a message lists its files and pings nobody" do
    cover = %{name: "cover.png", data: "x", color: 1, alt: "@everyone"}
    message = :brand |> card([section(cover, ["a"])], cover) |> message(true)
    assert message.attachments == [%{id: 0, filename: "cover.png", description: "@everyone"}]
    assert message.allowed_mentions == %{parse: [], roles: [], users: []}
    assert message.flags == 0x8040

    assert [%{accent_color: 1, components: [%{accessory: %{media: %{url: "attachment://cover.png"}}}]}] =
             message.components
  end

  test "covers color their cards by their vivid part" do
    assert Ahorn.Art.color_of(Ahorn.Fake.png([220, 30, 40])) == 0xDC1E28
    assert Ahorn.Art.color_of("not an image") == color(:brand)
  end
end
