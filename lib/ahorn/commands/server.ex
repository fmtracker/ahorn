defmodule Ahorn.Commands.Server do
  @moduledoc """
  /server: what a server's members play the most, from the index of the members ahorn has seen there,
  so over all time. Summing every member's counts is the heaviest read ahorn makes, so it is kept.
  """
  import Ahorn.UI
  import Ahorn.Reads, only: [get!: 1]
  import Ahorn.Router, only: [owned!: 4, page!: 1]
  alias Ahorn.{Interaction, Items, Kind, Members, Reads, Store}

  @ttl :timer.minutes(5)
  @page 10
  @note "-# Members who have used ahorn here, private profiles left out. Refreshed every few minutes."

  def ttl, do: @ttl
  def note, do: @note

  def in_server!(i) do
    i.guild_id || Interaction.halt(:muted, "Only in servers", "Run this in a server to see what its members play.")
  end

  def run(i) do
    guild_id = in_server!(i)
    kind = Kind.parse(Interaction.subcommand(i))
    Interaction.respond(i, :public, fn -> view(guild_id, i.user["id"], kind, 1) end)
  end

  def flip(i, owner, kind, page) do
    page = page!(page)
    owned!(i, owner, "list", "/server")
    guild_id = in_server!(i)
    Interaction.respond(i, :update, fn -> view(guild_id, owner, Kind.parse(kind), page) end)
  end

  defp view(guild_id, owner, kind, page) do
    {rows, members} =
      get!(
        Reads.cached({:server, guild_id, kind, page}, @ttl, fn ->
          rows = Store.guild_top(guild_id: guild_id, kind: Kind.number(kind), lim: @page + 1, off: (page - 1) * @page)
          {:ok, {rows, Store.guild_members(guild_id: guild_id).count}}
        end)
      )

    first = with [row | _] <- rows, do: %{"id" => row.id, "name" => row.name, "artist" => row.artist}, else: (_ -> nil)

    s = %{
      owner: owner,
      scope: Members.guild_name(guild_id),
      kind: kind,
      page: page,
      members: members,
      rows: Enum.take(rows, @page),
      more: length(rows) > @page,
      cover: Items.list_cover(kind, first)
    }

    fitted(&render(&1, s))
  end

  def render(site, s) do
    rows = Enum.with_index(s.rows, (s.page - 1) * @page + 1)

    ranking =
      for {row, n} <- rows do
        by = if row.artist == "", do: "", else: " — #{md(row.artist, 40)}"

        "#{rank_mark(n)} **#{item(site, s.kind, row.id, row.name, 60)}**#{by} · #{plural(row.plays, "play")} · #{plural(row.listeners, "listener")}"
      end

    choices =
      for {row, n} <- rows do
        by = if row.artist == "", do: "", else: " — " <> row.artist
        choice(row.name <> by, "#{row.id}", description: "##{n} · #{num(row.plays)} plays here")
      end

    empty =
      if s.page > 1,
        do: "That's everything.",
        else: "Nobody here has plays ahorn knows of yet. Members show up once they use ahorn in this server."

    card(
      :brand,
      [
        section(s.cover, [
          "-# #{Kind.icon(s.kind)} Server top #{Kind.plural(s.kind)} · all time",
          "## " <> md(s.scope, 60),
          "-# from #{plural(s.members, "member")} ahorn knows · page #{s.page}"
        ]),
        separator(),
        text(if ranking == [], do: empty, else: lines(ranking)),
        separator(),
        if(choices != [], do: menu("/srvwk/#{s.kind}", "Who knows…", choices)),
        pager("/srv/#{s.owner}/#{s.kind}", s.page, s.more),
        text(@note)
      ],
      s.cover
    )
  end
end
