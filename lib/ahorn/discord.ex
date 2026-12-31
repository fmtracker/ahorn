defmodule Ahorn.Discord do
  @moduledoc "Discord's REST API. Answers are its JSON with string keys."
  alias __MODULE__.Error

  defmodule Error do
    @moduledoc "A refused or failed request. `status` is 0 when Discord did not answer."
    defexception status: 0, code: 0, text: "", errors: nil

    @impl true
    def message(%{errors: nil, text: text}), do: text
    def message(%{errors: errors, text: text}), do: text <> ": " <> JSON.encode!(errors)
  end

  # shortcut: no per-bucket bookkeeping, a 429 waits as long as Discord says. Interaction answers,
  # nearly all of the traffic, have their own limits; count buckets when other calls get common.
  @attempts 5
  @timeout :timer.seconds(30)

  # Interactions.

  @doc "Answers an interaction: `type` is Discord's callback type, `data` the message, modal or choices."
  def respond(interaction, type, data \\ nil, files \\ []) do
    body = if data, do: %{type: type, data: data}, else: %{type: type}
    request(:post, "/interactions/#{interaction.id}/#{interaction.token}/callback", body, files: files)
  end

  def edit_response(app_id, token, message, files \\ []),
    do: request(:patch, "/webhooks/#{app_id}/#{token}/messages/@original", message, files: files)

  def delete_response(app_id, token), do: request(:delete, "/webhooks/#{app_id}/#{token}/messages/@original")

  def follow_up(app_id, token, message, files \\ []),
    do: request(:post, "/webhooks/#{app_id}/#{token}", message, files: files)

  # The bot.
  def application, do: request(:get, "/applications/@me")
  def gateway, do: request(:get, "/gateway/bot")
  def guild(id), do: request(:get, "/guilds/#{id}")
  def member(guild_id, user_id), do: request(:get, "/guilds/#{guild_id}/members/#{user_id}")

  def update_own_member(guild_id, changes, reason),
    do: request(:patch, "/guilds/#{guild_id}/members/@me", changes, reason: reason)

  @doc "Replaces the bot's commands, in the servers given or, without any, everywhere."
  def put_commands(commands, guild_ids) do
    with {:ok, %{"id" => app_id}} <- application() do
      Ahorn.State.put(:app_id, app_id)

      paths =
        case guild_ids do
          [] -> ["/applications/#{app_id}/commands"]
          ids -> Enum.map(ids, &"/applications/#{app_id}/guilds/#{&1}/commands")
        end

      Enum.reduce_while(paths, {:ok, nil}, fn path, _ ->
        case request(:put, path, commands) do
          {:ok, _} = ok -> {:cont, ok}
          error -> {:halt, error}
        end
      end)
    end
  end

  defp request(method, path, body \\ nil, opts \\ []) do
    {type, body} = encode(body, opts[:files] || [])

    headers =
      [
        {"authorization", "Bot " <> Ahorn.Config.get(:discord_token)},
        {"user-agent", "DiscordBot (https://github.com/elisiei/ahorn, 1.0)"}
      ] ++
        if(type, do: [{"content-type", type}], else: []) ++
        if(opts[:reason], do: [{"x-audit-log-reason", URI.encode(opts[:reason])}], else: [])

    method
    |> Finch.build(Ahorn.Config.get(:discord_api) <> path, headers, body)
    |> send_request(@attempts)
  end

  defp send_request(request, attempts) do
    case Finch.request(request, Ahorn.Finch, receive_timeout: @timeout, pool_timeout: @timeout) do
      {:ok, %{status: status, body: body}} when status in 200..299 ->
        {:ok, if(body == "", do: nil, else: JSON.decode!(body))}

      {:ok, %{status: 429} = answer} when attempts > 1 ->
        Process.sleep(retry_after(answer))
        send_request(request, attempts - 1)

      {:ok, %{status: status, body: body}} ->
        {:error, error(status, JSON.decode(body))}

      # Discord closed an idle connection just as it was used.
      {:error, %{reason: :closed}} when attempts > 1 ->
        send_request(request, 1)

      {:error, reason} ->
        {:error, %Error{text: Exception.message(reason)}}
    end
  end

  defp retry_after(%{body: body}) do
    case JSON.decode(body) do
      {:ok, %{"retry_after" => seconds}} -> ceil(seconds * 1000)
      _ -> 1000
    end
  end

  defp error(status, {:ok, %{"message" => text} = body}),
    do: %Error{status: status, code: body["code"] || 0, text: text, errors: body["errors"]}

  defp error(status, _), do: %Error{status: status, text: "HTTP #{status}"}

  defp encode(nil, _), do: {nil, nil}
  defp encode(body, []), do: {"application/json", JSON.encode_to_iodata!(body)}

  defp encode(body, files) do
    boundary = "ahorn-" <> Base.encode16(:crypto.strong_rand_bytes(16))

    parts =
      for {file, n} <- Enum.with_index(files) do
        [
          "--#{boundary}\r\ncontent-disposition: form-data; name=\"files[#{n}]\"; filename=\"#{file.name}\"\r\n",
          "content-type: application/octet-stream\r\n\r\n",
          file.data,
          "\r\n"
        ]
      end

    json = [
      "--#{boundary}\r\ncontent-disposition: form-data; name=\"payload_json\"\r\n",
      "content-type: application/json\r\n\r\n",
      JSON.encode_to_iodata!(body),
      "\r\n"
    ]

    {"multipart/form-data; boundary=" <> boundary, [json, parts, "--#{boundary}--\r\n"]}
  end
end
