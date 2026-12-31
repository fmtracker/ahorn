defmodule Ahorn.Config do
  @moduledoc "Settings from the environment, read once at start and kept in persistent_term."

  @default_website "https://fm.elisiei.cc"

  def get(key), do: :persistent_term.get({__MODULE__, key})
  def put(key, value), do: :persistent_term.put({__MODULE__, key}, value)

  @doc "Reads the environment; raises with a message fit for the log."
  def load(env \\ System.get_env()) do
    settings = %{
      discord_token: required(env, "DISCORD_TOKEN"),
      discord_api: Map.get(env, "DISCORD_API_URL", "https://discord.com/api/v10"),
      client_id: required(env, "FEMME_CLIENT_ID", "register an app with POST /v1/me/apps on femme"),
      femme_url: http_url("FEMME_API_URL", present(env, "FEMME_API_URL") || "http://127.0.0.1:5882"),
      database_url:
        required(
          env,
          "AHORN_DATABASE_URL",
          "such as postgres://ahorn@127.0.0.1:5433/ahorn (devenv up starts one)"
        ),
      # Set but empty turns the links off.
      site: http_url("FMTRACKER_WEB_URL", Map.get(env, "FMTRACKER_WEB_URL", @default_website)),
      web_listen: listen(present(env, "AHORN_WEB_LISTEN")),
      trust_proxy: env["AHORN_WEB_TRUST_PROXY"] == "1",
      guild_ids: List.wrap(present(env, "DISCORD_GUILD_ID")),
      indexer: env["AHORN_INDEXER"] != "0",
      dev_ids: dev_ids(env["AHORN_DEV_IDS"] || ""),
      shards: shards(present(env, "DISCORD_SHARD_IDS"), present(env, "DISCORD_SHARD_COUNT")),
      started: System.monotonic_time(:millisecond)
    }

    Enum.each(settings, fn {key, value} -> put(key, value) end)
  end

  def dev?(user_id), do: MapSet.member?(get(:dev_ids), user_id)

  @doc "A Discord ID as it comes in custom IDs and options."
  def snowflake?(id), do: is_binary(id) and id =~ ~r/\A[1-9]\d{0,19}\z/

  defp present(env, key) do
    case env[key] do
      "" -> nil
      value -> value
    end
  end

  defp required(env, key, hint \\ nil) do
    present(env, key) || raise(ArgumentError, "#{key} is required" <> if(hint, do: ": #{hint}", else: ""))
  end

  defp http_url(key, raw) do
    raw = raw |> String.trim() |> String.trim_trailing("/")

    case URI.new(raw) do
      _ when raw == "" and key == "FMTRACKER_WEB_URL" ->
        ""

      {:ok, %URI{scheme: scheme, host: host, query: nil, fragment: nil}}
      when scheme in ["http", "https"] and host not in [nil, ""] ->
        raw

      _ ->
        raise ArgumentError, "#{key}: #{inspect(raw)} is not an http or https address"
    end
  end

  # Go's form of a listen address: "127.0.0.1:5883", "[::1]:5883" or ":5883" for every IPv4 interface.
  defp listen(nil), do: nil

  defp listen(address) do
    with [_, host, port] <- Regex.run(~r/\A(.*):(\d+)\z/, address),
         {:ok, ip} <- listen_ip(String.trim(host, "[") |> String.trim("]")) do
      {ip, String.to_integer(port)}
    else
      _ -> raise ArgumentError, "AHORN_WEB_LISTEN: #{inspect(address)} is not an address and port"
    end
  end

  defp listen_ip(""), do: {:ok, {0, 0, 0, 0}}
  defp listen_ip("localhost"), do: {:ok, {127, 0, 0, 1}}
  defp listen_ip(host), do: :inet.parse_address(String.to_charlist(host))

  defp dev_ids(raw) do
    for part <- String.split(raw, ","), id = String.trim(part), id != "", into: MapSet.new() do
      snowflake?(id) || raise ArgumentError, "AHORN_DEV_IDS: #{inspect(id)} is not a Discord user ID"
      id
    end
  end

  # nil: as many shards as Discord recommends, all in this process.
  defp shards(nil, nil), do: nil

  defp shards(ids, count) do
    total =
      case Integer.parse(count || "") do
        {n, ""} when n > 0 -> n
        _ -> raise ArgumentError, "DISCORD_SHARD_COUNT must be a positive integer when DISCORD_SHARD_IDS is set"
      end

    ids =
      if ids do
        for part <- String.split(ids, ",") do
          case Integer.parse(String.trim(part)) do
            {id, ""} when id in 0..(total - 1)//1 -> id
            _ -> raise ArgumentError, "DISCORD_SHARD_IDS: #{inspect(part)} is not a shard below #{total}"
          end
        end
      else
        Enum.to_list(0..(total - 1))
      end

    {Enum.uniq(ids), total}
  end
end
