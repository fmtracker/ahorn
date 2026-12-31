defmodule Ahorn.Commands.Crowns do
  @moduledoc "/crowns: the artists someone plays more than anyone else in the server, and who holds the most."
  import Ahorn.UI
  import Ahorn.Reads, only: [get!: 1]
  import Ahorn.Router, only: [owned!: 4, page!: 1, snowflake!: 1]
  alias Ahorn.{Interaction, Members, Reads, Store}
  alias Ahorn.Commands.Server

  # Fewer plays than this hold no crown.
  @min_plays 30
  @page 10

  def run(i) do
    guild_id = Server.in_server!(i)
    target = Interaction.target(i)
    if target["bot"], do: Interaction.halt(:muted, "Bots don't scrobble", "Pick a person instead.")
    name = Interaction.display_name(target)
    Interaction.respond(i, :public, fn -> view(guild_id, i.user["id"], target["id"], name, 1) end)
  end

  def flip(i, owner, target, page) do
    page = page!(page)
    owned!(i, owner, "list", "/crowns")
    guild_id = Server.in_server!(i)
    target = snowflake!(target)
    Interaction.respond(i, :update, fn -> view(guild_id, owner, target, nil, page) end)
  end

  defp view(guild_id, owner, target, name, page) do
    {crowns, holders} =
      get!(
        Reads.cached({:crowns, guild_id}, Server.ttl(), fn ->
          {:ok, board(Store.guild_crowns(guild_id: guild_id, min_plays: @min_plays))}
        end)
      )

    link = Reads.link(target)
    holder = Enum.find(holders, &(&1.user_id == target))

    c = %{
      owner: owner,
      target: target,
      name: name || (holder && holder.name) || (link && link.fm_username),
      scope: Members.guild_name(guild_id),
      fm_name: link && link.fm_username,
      private: link != nil and link.is_private,
      crowns: crowns[target] || [],
      page: page,
      holders: Enum.take(holders, 5)
    }

    fitted(&render(&1, c))
  end

  @doc """
  A server's crowns from rows ordered by artist, then place: each member's, most played first, and
  who holds the most.
  """
  def board(rows) do
    crowns =
      rows
      |> Enum.chunk_by(& &1.item_id)
      |> Enum.map(fn [holder | next] -> {holder, List.first(next)} end)
      |> Enum.group_by(fn {holder, _} -> holder.discord_user_id end)
      |> Map.new(fn {id, crowns} ->
        {id, Enum.sort_by(crowns, fn {holder, _} -> {-holder.plays, holder.name} end)}
      end)

    holders =
      for {id, [{holder, _} | _] = own} <- crowns do
        %{user_id: id, name: holder.display_name, fm_name: holder.fm_username, crowns: length(own)}
      end

    {crowns, Enum.sort_by(holders, &{-&1.crowns, &1.user_id})}
  end

  def render(site, c) do
    count = length(c.crowns)
    pages = max(1, div(count + @page - 1, @page))
    page = min(c.page, pages)
    who = if c.name, do: md(c.name, 40), else: "<@#{c.target}>"
    fm_name = if c.fm_name, do: " " <> user(site, c.fm_name, 32), else: ""

    ranking =
      for {{crown, next}, n} <-
            c.crowns |> Enum.slice((page - 1) * @page, @page) |> Enum.with_index((page - 1) * @page + 1) do
        lead =
          if next,
            do: "ahead of #{user(site, next.fm_username, 24)} by #{num(crown.plays - next.plays)}",
            else: "unchallenged"

        "`#{n}` **#{item(site, :artist, crown.item_id, crown.name, 50)}** · #{plural(crown.plays, "play")} · #{lead}"
      end

    foot =
      cond do
        c.private -> ["Private profiles hold no crowns."]
        ranking == [] -> ["No crowns yet: play an artist more than anyone else here, at least #{@min_plays} times."]
        true -> []
      end

    holders =
      for {h, n} <- Enum.with_index(c.holders, 1) do
        name = user(site, h.fm_name, 24)
        name = if h.user_id == c.target, do: "**#{name}**", else: name
        "#{rank_mark(n)} <@#{h.user_id}> #{name} · #{num(h.crowns)}"
      end

    card(:gold, [
      text(
        "-# 👑 Crowns · #{md(c.scope, 60)}\n## #{who} · #{plural(count, "crown")}\n" <>
          "-# <@#{c.target}>#{fm_name} · artists they play more than anyone else here, with at least #{@min_plays} plays"
      ),
      separator(),
      text(lines(ranking ++ foot)),
      if(holders != [], do: [separator(), text(lines(["**Most crowns here**" | holders]))]),
      if(pages > 1, do: pager("/crowns/#{c.owner}/#{c.target}", page, page < pages)),
      text(Server.note())
    ])
  end
end
