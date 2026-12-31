defmodule Ahorn.Web do
  @moduledoc """
  The femme "website" for a self-hosted femme: the consent pages femme sends browsers to when its
  FEMME_WEB_URL points at ahorn. /oauth/device serves the device flow (ahorn's own /login, and any
  other app's), /oauth/authorize the authorization code flow. A femme with a real website does not
  need this; ahorn then only uses the device flow.

  It is stateless, so any number of ahorn processes can serve it: the femme session lives in an
  HttpOnly cookie for the few minutes between signing in and deciding, and is logged out after.
  """
  use Plug.Router
  require EEx
  require Logger
  alias Ahorn.{Config, Femme}

  @session "ahorn_session"
  @csrf "ahorn_csrf"
  @session_max_age 15 * 60
  @csrf_max_age 24 * 3600
  @max_form 16 * 1024
  @scopes %{
    "scrobble" => "Add plays and set what you're listening to",
    "read:private" => "Read your plays and stats, even if your profile is private"
  }
  @request ~w(client_id redirect_uri scope state code_challenge)

  @page Path.expand("../../priv/page.html.eex", __DIR__)
  EEx.function_from_file(:defp, :page, @page, [:p], engine: Ahorn.Web.Escape)

  plug(:security_headers)
  plug(:match)
  plug(:fetch_cookies)
  plug(:fetch_query_params)
  plug(:form)
  plug(:dispatch)

  get "/healthz" do
    send_resp(conn, 200, "ok\n")
  end

  # Device flow: the user types, or follows a link with, the code an app showed them.

  get "/oauth/device" do
    code = normalize_code(conn.query_params["user_code"] || "")
    session = session(conn)
    {conn, page} = device_page(conn, code)

    if session == nil or code == "" do
      render(conn, 200, page)
    else
      api = api(conn, session)

      with {:me, {:ok, me}} <- {:me, Femme.me(api)},
           {:request, _, {:ok, request}} <- {:request, me, Femme.device_request(api, code)} do
        render(
          conn,
          200,
          review("Connect #{request["name"]}?", page, me, request, String.split(request["scope"] || ""), %{
            "user_code" => code
          })
        )
      else
        {:me, {:error, error}} ->
          render(conn, 200, if(signed_out?(error), do: page, else: %{page | error: failure(error)}))

        {:request, me, {:error, error}} ->
          why =
            if Femme.not_found?(error),
              do: "That code is wrong or has expired. Check it, or get a new one from the app.",
              else: failure(error)

          render(conn, 200, %{page | error: why, username: me["username"]})
      end
    end
  end

  post "/oauth/device" do
    form = conn.body_params
    code = normalize_code(form["user_code"] || "")
    back = "/oauth/device?" <> URI.encode_query(user_code: code)
    session = session(conn)

    case form["action"] do
      "login" ->
        {conn, page} = device_page(conn, code)
        sign_in(conn, page, back)

      action when action in ["approve", "deny"] and session != nil ->
        case Femme.decide_device(api(conn, session), code, action == "approve") do
          {:error, error} ->
            cond do
              signed_out?(error) ->
                redirect(conn, back)

              Femme.not_found?(error) ->
                conn
                |> end_session(session)
                |> render(410, done("Code expired", "Get a new code from the app and try again."))

              true ->
                conn |> end_session(session) |> render(502, done("Something went wrong", failure(error)))
            end

          {:ok, _} ->
            page =
              if action == "approve",
                do: %{
                  done("Connected", "You can close this tab. The app finishes signing in within a few seconds.")
                  | ok: true
                },
                else: done("Request denied", "Nothing was shared. You can close this tab.")

            conn |> end_session(session) |> render(200, page)
        end

      _ ->
        redirect(conn, back)
    end
  end

  # Authorization code flow: femme's /oauth/authorize checked the request and sent the browser here.

  get "/oauth/authorize" do
    request = request(conn.query_params)

    if Enum.any?(["client_id", "redirect_uri", "code_challenge"], &(request[&1] == "")) do
      render(conn, 400, done("Invalid sign-in link", "Start signing in from the app again."))
    else
      case Femme.app(api(conn, nil), request["client_id"]) do
        {:ok, app} ->
          authorize_page(conn, request, app)

        {:error, error} ->
          if Femme.not_found?(error),
            do: render(conn, 404, done("Unknown app", "This app is not registered with FmTracker.")),
            else: render(conn, 502, done("Something went wrong", failure(error)))
      end
    end
  end

  post "/oauth/authorize" do
    form = conn.body_params
    request = request(form)
    back = "/oauth/authorize?" <> (request |> given() |> URI.encode_query())
    session = session(conn)

    case form["action"] do
      "login" ->
        {conn, page} = login_page(conn, "/oauth/authorize", "Sign in", "Sign in to FmTracker to continue.", request)
        sign_in(conn, page, back)

      action when action in ["approve", "deny"] and session != nil ->
        case Femme.decide_authorization(api(conn, session), given(request), action == "approve") do
          # femme builds this from the app's registered redirect URI.
          {:ok, address} ->
            conn |> end_session(session) |> redirect(address)

          {:error, error} ->
            if signed_out?(error),
              do: redirect(conn, back),
              else: conn |> end_session(session) |> render(400, done("Could not continue", failure(error)))
        end

      _ ->
        redirect(conn, back)
    end
  end

  match _ do
    send_resp(conn, 404, "not found\n")
  end

  defp authorize_page(conn, request, app) do
    name = app["name"]

    {conn, page} =
      login_page(
        conn,
        "/oauth/authorize",
        "Sign in to continue to #{name}",
        "Sign in to FmTracker to review what #{name} is asking for.",
        request
      )

    case session(conn) && Femme.me(api(conn, session(conn))) do
      nil ->
        render(conn, 200, page)

      {:ok, me} ->
        page = review("Allow #{name}?", page, me, app, String.split(request["scope"]), request)
        render(conn, 200, %{page | return_to: return_to(request["redirect_uri"])})

      {:error, error} ->
        render(conn, 200, if(signed_out?(error), do: page, else: %{page | error: failure(error)}))
    end
  end

  # Pages.

  @blank %{
    # login, review or done
    step: "done",
    title: "",
    lead: "",
    error: nil,
    action: nil,
    csrf: nil,
    ask_code: false,
    user_code: "",
    username: "",
    app: nil,
    return_to: nil,
    scopes: [],
    hidden: [],
    ok: false
  }

  defp done(title, lead), do: %{@blank | title: title, lead: lead}

  defp login_page(conn, action, title, lead, hidden) do
    {conn, csrf} = csrf(conn)

    {conn,
     %{@blank | step: "login", title: title, lead: lead, action: action, csrf: csrf, hidden: Enum.to_list(hidden)}}
  end

  defp device_page(conn, code) do
    lead = "Enter the code the app showed you, then sign in to FmTracker."
    {conn, page} = login_page(conn, "/oauth/device", "Connect an app", lead, [])
    {conn, %{page | ask_code: true, user_code: code}}
  end

  defp review(title, page, me, app, scopes, hidden) do
    %{
      @blank
      | step: "review",
        title: title,
        action: page.action,
        csrf: page.csrf,
        username: me["username"],
        app: app,
        scopes: ["See your username and public profile" | Enum.map(scopes, &Map.get(@scopes, &1, &1))],
        hidden: Enum.to_list(hidden)
    }
  end

  defp render(conn, status, page) do
    conn |> put_resp_content_type("text/html") |> send_resp(status, page(page))
  end

  defp redirect(conn, address), do: conn |> put_resp_header("location", address) |> send_resp(303, "")

  defp initial(name), do: (name || "") |> String.first() |> Kernel.||("?") |> String.upcase()

  # Requests.

  defp security_headers(conn, _) do
    merge_resp_headers(conn, [
      # No form-action: approving redirects to the app's own redirect URI.
      {"content-security-policy",
       "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'"},
      {"x-frame-options", "DENY"},
      {"x-content-type-options", "nosniff"},
      {"referrer-policy", "no-referrer"},
      {"cache-control", "no-store"}
    ])
  end

  # Reads a posted form and checks its double-submit token: a cookie the page echoes in every form.
  defp form(%{method: "POST"} = conn, _) do
    case read_body(conn, length: @max_form) do
      {:ok, body, conn} ->
        form = decode_form(body)
        cookie = hex_cookie(conn, @csrf)

        if cookie != nil and is_binary(form["csrf"]) and Plug.Crypto.secure_compare(cookie, form["csrf"]),
          do: %{conn | body_params: form},
          else: conn |> render(403, done("Page expired", "Go back, reload the page and try again.")) |> halt()

      _ ->
        conn
        |> render(400, done("Something went wrong", "The form could not be read. Go back and try again."))
        |> halt()
    end
  end

  defp form(conn, _), do: conn

  # Flat, so no field can arrive as a list or map.
  defp decode_form(body) do
    URI.decode_query(body)
  rescue
    ArgumentError -> %{}
  end

  defp request(params), do: Map.new(@request, &{&1, if(is_binary(params[&1]), do: params[&1], else: "")})
  defp given(request), do: Map.reject(request, fn {_, value} -> value == "" end)

  defp api(conn, session), do: %Femme{token: session, ip: client_ip(conn)}

  @doc false
  def client_ip(conn) do
    forwarded =
      if Config.get(:trust_proxy) do
        conn |> get_req_header("x-forwarded-for") |> Enum.join(",") |> String.split(",") |> List.last() |> String.trim()
      end

    if forwarded in [nil, ""], do: conn.remote_ip |> :inet.ntoa() |> to_string(), else: forwarded
  end

  # Signs in to femme with the posted name and password, or shows the page again with why not.
  defp sign_in(conn, page, back) do
    username = String.trim(conn.body_params["username"] || "")

    case Femme.login(api(conn, nil), username, conn.body_params["password"] || "") do
      {:ok, session} ->
        conn |> put_cookie(@session, session["token"], @session_max_age) |> redirect(back)

      {:error, error} ->
        {status, why} =
          cond do
            Femme.rate_limited?(error) ->
              {429, "Too many attempts. Wait a few minutes and try again."}

            error.code in ["unauthorized", "invalid_request"] ->
              {401, "Wrong username or password."}

            true ->
              Logger.warning("femme login failed err=#{Exception.message(error)}")
              {502, "FmTracker is unreachable. Try again in a moment."}
          end

        render(conn, status, %{page | username: username, error: why})
    end
  end

  # The femme session is not needed anymore once a decision is made.
  defp end_session(conn, session) do
    with {:error, error} <- Femme.logout(api(conn, session)),
         do: Logger.warning("femme logout failed err=#{Exception.message(error)}")

    delete_resp_cookie(conn, @session, path: "/oauth")
  end

  # A session femme no longer knows: sign in again.
  defp signed_out?(error), do: Femme.unauthorized?(error) or Femme.forbidden?(error)

  defp failure(error) do
    cond do
      Femme.rate_limited?(error) ->
        "Too many attempts. Wait a few minutes and try again."

      error.status in 1..499 and error.text != "" ->
        {first, rest} = String.split_at(error.text, 1)
        String.upcase(first) <> rest <> "."

      true ->
        "FmTracker is unreachable. Try again in a moment."
    end
  end

  # Cookies.

  defp session(conn), do: hex_cookie(conn, @session)

  defp hex_cookie(conn, name) do
    value = conn.cookies[name]
    if is_binary(value) and value =~ ~r/\A[0-9a-fA-F]{32}\z/, do: value
  end

  defp csrf(conn) do
    case hex_cookie(conn, @csrf) do
      nil ->
        token = Base.encode16(:crypto.strong_rand_bytes(16), case: :lower)
        {put_cookie(conn, @csrf, token, @csrf_max_age), token}

      token ->
        {conn, token}
    end
  end

  defp put_cookie(conn, name, value, max_age) do
    secure =
      conn.scheme == :https or (Config.get(:trust_proxy) and get_req_header(conn, "x-forwarded-proto") == ["https"])

    put_resp_cookie(conn, name, value,
      path: "/oauth",
      max_age: max_age,
      http_only: true,
      secure: secure,
      same_site: "Strict"
    )
  end

  # Text.

  @doc "The letters of a typed code, the way femme prints it: ABCD-EFGH."
  def normalize_code(text) do
    case text |> String.upcase() |> String.replace(~r/[^A-Z]/, "") |> String.slice(0, 16) do
      <<a::binary-size(4), b::binary-size(4)>> -> "#{a}-#{b}"
      code -> code
    end
  end

  @doc "The host, or app scheme, a redirect URI leads to, for the consent page."
  def return_to(uri) do
    case URI.new(uri) do
      {:ok, %{host: host}} when host not in [nil, ""] -> host
      {:ok, %{scheme: scheme}} -> scheme
      _ -> nil
    end
  end
end
