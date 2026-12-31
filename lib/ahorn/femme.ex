defmodule Ahorn.Femme do
  @moduledoc """
  The FmTracker API. A client is `%Femme{token: token}`, or `%Femme{}` for the bot's own, which has
  only its app's API key. Answers are femme's JSON as it comes, with string keys; fields femme does
  not know are missing or nil. Every call returns `{:ok, answer}` or `{:error, %Femme.Error{}}`.
  """
  alias __MODULE__.Error

  # ip is a visitor of the sign-in pages: femme counts login attempts per address, and reads this
  # one with FEMME_TRUST_PROXY=1.
  defstruct token: nil, ip: nil

  defmodule Error do
    @moduledoc "A failed request. `status` is 0 when femme did not answer."
    defexception status: 0, code: nil, text: nil, retry_after: 0

    @impl true
    def message(%{status: 0, text: text}), do: text
    def message(%{code: nil} = e), do: "femme: #{e.status}: #{e.text}"
    def message(e), do: "femme: #{e.status} #{e.code}: #{e.text}"
  end

  @timeout :timer.seconds(15)
  @form [{"content-type", "application/x-www-form-urlencoded"}]
  @json [{"content-type", "application/json"}]

  # Accounts.
  def me(api), do: get(api, "/v1/me")

  def login(api, username, password),
    do: post(api, "/v1/auth/login", %{username: username, password: password})

  def logout(api), do: request(api, :post, "/v1/auth/logout")

  # Profiles and statistics. `range` holds :from and :to in Unix seconds, and :tz.
  def profile(api, user), do: get(api, user_path(user))
  def summary(api, user, range \\ []), do: get(api, user_path(user) <> "/stats/summary", range)

  def activity(api, user, bucket, range),
    do: api |> get(user_path(user) <> "/stats/activity", [bucket: bucket] ++ range) |> list()

  def top(api, user, kind, opts),
    do: api |> get(user_path(user) <> "/top/" <> kind, opts) |> field("items")

  def similarity(api, user), do: get(api, user_path(user) <> "/similarity")

  @doc "A page of plays, newest first: `scrobbles`, and `next` for the `:before` of the next page."
  def history(api, user, opts), do: get(api, user_path(user) <> "/scrobbles", opts)

  # Catalog, over all users.
  def item(api, kind, id) when kind in ~w(artists albums tracks), do: get(api, "/v1/#{kind}/#{id}")

  @doc "Art as `{content_type, data}`. femme draws an SVG placeholder for what it has none of."
  def art(api, kind, id) do
    with {:ok, headers, body} <- send_request(api, :get, "/v1/art/#{kind}/#{id}?size=medium", [], nil) do
      {:ok, {headers |> header("content-type") |> media_type(), body}}
    end
  end

  # Discovery, with the user's own token.
  def neighbours(api), do: api |> get("/v1/me/neighbours") |> list()

  def recommendations(api, kind, limit),
    do: get(api, "/v1/me/recommendations", kind: kind, limit: limit)

  # Sign-in, for this bot's app.
  def start_device(scope),
    do: form("/oauth/device_authorization", client_id: client_id(), scope: scope)

  def device_token(device_code) do
    form("/oauth/token",
      grant_type: "urn:ietf:params:oauth:grant-type:device_code",
      device_code: device_code,
      client_id: client_id()
    )
  end

  def revoke(token), do: form("/oauth/revoke", token: token)

  # Consent, for the sign-in pages.
  def app(api, client_id), do: get(api, "/v1/apps/" <> encode(client_id))
  def device_request(api, code), do: get(api, "/v1/me/oauth/device/" <> encode(code))

  def decide_device(api, code, approve),
    do: post(api, "/v1/me/oauth/device", %{user_code: code, approve: approve})

  def decide_authorization(api, request, approve),
    do: api |> post("/v1/me/oauth/authorize", Map.put(request, "approve", approve)) |> field("redirect_to")

  # The server.
  def health(api), do: request(api, :get, "/healthz")

  def spec(api) do
    with {:ok, _, body} <- send_request(api, :get, "/openapi.yaml", [], nil), do: {:ok, body}
  end

  def not_found?(%Error{code: code}), do: code == "not_found"
  def unauthorized?(%Error{code: code}), do: code == "unauthorized"
  def forbidden?(%Error{code: code}), do: code == "forbidden"
  def rate_limited?(%Error{code: code}), do: code in ["rate_limited", "temporarily_unavailable"]

  # Requests.

  defp client_id, do: Ahorn.Config.get(:client_id)
  defp user_path(user), do: "/v1/users/" <> encode(user)
  defp encode(part), do: URI.encode(part, &URI.char_unreserved?/1)

  defp get(api, path, query \\ []), do: request(api, :get, path <> query_string(query))
  defp post(api, path, body), do: request(api, :post, path, @json, JSON.encode_to_iodata!(body))
  defp form(path, fields), do: request(%__MODULE__{}, :post, path, @form, URI.encode_query(fields))

  defp query_string(query) do
    case for {key, value} <- query, value not in [nil, "", 0], do: {key, value} do
      [] -> ""
      query -> "?" <> URI.encode_query(query)
    end
  end

  defp request(api, method, path, headers \\ [], body \\ nil) do
    with {:ok, _, body} <- send_request(api, method, path, headers, body) do
      case body != "" && JSON.decode(body) do
        {:ok, answer} -> {:ok, answer}
        # Nothing to read, such as after a logout, or /healthz.
        _ when body == "" or path == "/healthz" -> {:ok, nil}
        _ -> {:error, %Error{text: "femme's answer is not JSON"}}
      end
    end
  end

  defp send_request(api, method, path, headers, body, retry \\ true) do
    headers =
      [{"user-agent", "ahorn (Discord bot)"}, {"x-api-key", client_id()}] ++
        if(api.token, do: [{"authorization", "Bearer " <> api.token}], else: []) ++
        if(api.ip, do: [{"x-forwarded-for", api.ip}], else: []) ++ headers

    request = Finch.build(method, Ahorn.Config.get(:femme_url) <> path, headers, body)

    case Finch.request(request, Ahorn.Finch,
           receive_timeout: @timeout,
           request_timeout: @timeout,
           pool_timeout: @timeout
         ) do
      {:ok, %{status: status} = answer} when status in 200..299 ->
        {:ok, answer.headers, answer.body}

      {:ok, answer} ->
        {:error, error(answer)}

      # The server closed an idle connection just as it was used.
      {:error, %{reason: :closed}} when retry and method == :get ->
        send_request(api, method, path, [], body, false)

      {:error, reason} ->
        {:error, %Error{text: Exception.message(reason)}}
    end
  end

  defp error(%{status: status, headers: headers, body: body}) do
    {code, text} =
      case JSON.decode(body) do
        # /v1: {"error": {"code": "not_found", "message": "..."}}
        {:ok, %{"error" => %{"code" => code} = error}} -> {code, error["message"]}
        # OAuth: {"error": "invalid_grant", "error_description": "..."}
        {:ok, %{"error" => code} = error} when is_binary(code) -> {code, error["error_description"]}
        _ -> {nil, nil}
      end

    retry_after =
      case Integer.parse(header(headers, "retry-after") || "") do
        {seconds, ""} -> max(0, seconds)
        _ -> 0
      end

    %Error{status: status, code: code || status_code(status), text: text || "", retry_after: retry_after}
  end

  # What a status alone says, as from a proxy.
  defp status_code(400), do: "invalid_request"
  defp status_code(401), do: "unauthorized"
  defp status_code(403), do: "forbidden"
  defp status_code(404), do: "not_found"
  defp status_code(429), do: "rate_limited"
  defp status_code(status) when status >= 500, do: "internal"
  defp status_code(_), do: nil

  defp header(headers, name), do: Enum.find_value(headers, fn {key, value} -> key == name && value end)
  defp media_type(nil), do: ""
  defp media_type(value), do: value |> String.split(";") |> hd() |> String.trim() |> String.downcase()

  defp field({:ok, answer}, name), do: {:ok, answer[name] || []}
  defp field(error, _), do: error
  defp list({:ok, nil}), do: {:ok, []}
  defp list(answer), do: answer
end
