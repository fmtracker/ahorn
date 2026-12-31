defmodule Ahorn.Commands.Top do
  @moduledoc "/top: femme's top lists of a user, paged, with a period menu."
  import Ahorn.UI
  import Ahorn.Reads, only: [cached!: 3, get!: 1, ttl: 1]
  import Ahorn.Router, only: [owned!: 4, page!: 1, snowflake!: 1, still_linked!: 1]
  alias Ahorn.{Femme, Interaction, Items, Kind, Reads}

  @page 10
  # Key, label and days; nil is all time.
  @periods [
    {"7d", "Last 7 days", 7},
    {"30d", "Last 30 days", 30},
    {"365d", "Last 12 months", 365},
    {"all", "All time", nil}
  ]

  @countries_file Path.expand("../../../priv/countries.tsv", __DIR__)
  @external_resource @countries_file
  @countries @countries_file
             |> File.stream!()
             |> Map.new(&(&1 |> String.trim() |> String.split("\t") |> List.to_tuple()))

  def periods, do: @periods

  @doc "The period of a key, all time for any other."
  def period(key), do: List.keyfind(@periods, key, 0, List.last(@periods))

  @doc "Since when a period counts, for femme; nil for all time."
  def since({_, _, nil}), do: nil
  def since({_, _, days}), do: System.os_time(:second) - days * 86400

  @doc "How long answers over a period are kept."
  def period_ttl({_, _, nil}), do: ttl(:all_time)
  def period_ttl(_), do: ttl(:window)

  def period_menu(id, {current, _, _}),
    do: menu(id, "Period", for({key, label, _} <- @periods, do: choice(label, key, default: key == current)))

  def run(i) do
    target = Interaction.target(i)
    link = Reads.target_link(i, target)
    kind = Kind.parse_top(Interaction.subcommand(i))
    period = period(Interaction.option(i, "period"))
    Interaction.respond(i, :public, fn -> view(i.user["id"], target["id"], link, kind, period, 1) end)
  end

  @doc """
  Shows another page or period of a list. Owner 0 is a button on someone's profile, which opens a
  private list for whoever presses it.
  """
  def flip(i, owner, target, kind, period, page) do
    page = page!(page)
    unless owner == "0", do: owned!(i, owner, "list", "/top")
    link = still_linked!(target)

    Interaction.respond(i, if(owner == "0", do: :private, else: :update), fn ->
      view(i.user["id"], snowflake!(target), link, Kind.parse_top(kind), period(period), page)
    end)
  end

  defp view(owner, target, link, kind, period, page) do
    reader = Reads.reader(owner, link)
    name = link.fm_username

    items =
      Reads.guard(reader, name, fn ->
        # The play count keys the kept page, so paging and switching periods reuse answers until a
        # play is added or removed.
        version = Reads.version(reader, link, get!(Femme.profile(reader.api, name))["plays"])

        cached!({version, :top, kind, period, page}, period_ttl(period), fn ->
          # One more tells whether there is a next page.
          Femme.top(reader.api, name, Kind.plural(kind),
            from: since(period),
            limit: @page + 1,
            offset: (page - 1) * @page
          )
        end)
      end)

    t = %{
      owner: owner,
      target: target,
      username: name,
      kind: kind,
      period: period,
      page: page,
      items: Enum.take(items, @page),
      more: length(items) > @page,
      cover: Items.list_cover(kind, List.first(items))
    }

    fitted(&render(&1, t))
  end

  def render(site, %{period: {key, label, _}} = t) do
    ranking =
      for {item, n} <- Enum.with_index(t.items, (t.page - 1) * @page + 1) do
        by = if item["artist"] in [nil, ""], do: "", else: " — #{md(item["artist"], 40)}"
        name = linked(entry_name(t.kind, item["name"]), item_url(site, t.kind, item["id"]))
        "#{rank_mark(n)} **#{name}**#{by} · #{plural(item["plays"], "play")}"
      end

    empty = if t.page > 1, do: "That's everything.", else: "Nothing played in this period."
    ids = "#{t.owner}/#{t.target}/#{t.kind}"

    card(
      :brand,
      [
        section(t.cover, [
          "-# #{Kind.icon(t.kind)} Top #{Kind.plural(t.kind)} · #{String.downcase(label)}",
          "## #{user(site, t.username, 40)}",
          "-# page #{t.page}"
        ]),
        separator(),
        text(if ranking == [], do: empty, else: lines(ranking)),
        separator(),
        period_menu("/topp/#{ids}", t.period),
        pager("/top/#{ids}/#{key}", t.page, t.more)
      ],
      t.cover
    )
  end

  # A country reads as its flag and English name.
  defp entry_name(:country, code), do: String.trim("#{flag(code)} #{md(@countries[code] || code, 60)}")
  defp entry_name(_, name), do: md(name, 60)
end
