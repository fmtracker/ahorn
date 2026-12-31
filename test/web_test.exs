defmodule Ahorn.WebTest do
  use ExUnit.Case
  import Plug.Test
  import Plug.Conn
  alias Ahorn.{Config, Fake, Web}

  @session "0123456789abcdef0123456789abcdef"
  @authorize %{
    "client_id" => "c1",
    "redirect_uri" => "https://app.example/cb",
    "scope" => "scrobble",
    "state" => "s1",
    "code_challenge" => "aaa"
  }

  setup do
    Fake.answer(fn method, path, call ->
      authed = call.headers["authorization"] == "Bearer " <> @session

      case {method, path} do
        {"POST", "/v1/auth/login"} ->
          if call.body["password"] == "right", do: {200, %{token: @session}}, else: Fake.error(401, "unauthorized")

        {"GET", "/v1/me"} ->
          if authed, do: {200, %{username: "elis"}}, else: 401

        {"GET", "/v1/me/oauth/device/BCDF-GHJK"} ->
          {200, %{name: "ahorn", owner: "elis", scope: "read:private"}}

        {"GET", "/v1/apps/c1"} ->
          {200, %{name: "<script>x</script>", owner: "dev"}}

        {"POST", "/v1/me/oauth/authorize"} ->
          {200, %{redirect_to: "https://app.example/cb?code=abc"}}

        {"POST", _} ->
          204

        _ ->
          Fake.error(404, "not_found", "no such code")
      end
    end)
  end

  # A browser: keeps the cookies of the answer before.
  defp visit(before \\ nil, method, path, form \\ nil) do
    conn = conn(method, path, if(form, do: URI.encode_query(form)))
    conn = if before, do: recycle_cookies(conn, before), else: conn
    conn |> put_req_header("content-type", "application/x-www-form-urlencoded") |> Web.call([])
  end

  defp csrf(conn), do: Regex.run(~r/name="csrf" value="([0-9a-f]{32})"/, conn.resp_body) |> List.last()

  test "a device is approved after signing in, and the session ends" do
    page = visit(:get, "/oauth/device?user_code=bcdf-ghjk")
    assert page.status == 200
    assert page.resp_body =~ ~s(value="BCDF-GHJK")
    assert get_resp_header(page, "x-frame-options") == ["DENY"]
    form = %{"action" => "login", "user_code" => "BCDF-GHJK", "username" => "elis", "password" => "wrong"}
    assert visit(page, :post, "/oauth/device", form).status == 403

    form = Map.put(form, "csrf", csrf(page))
    wrong = visit(page, :post, "/oauth/device", form)
    assert wrong.status == 401
    assert wrong.resp_body =~ "Wrong username or password"
    assert wrong.resp_body =~ ~s(value="elis")

    signed_in = visit(page, :post, "/oauth/device", %{form | "password" => "right"})
    assert signed_in.status == 303
    assert %{http_only: true, same_site: "Strict", path: "/oauth"} = signed_in.resp_cookies["ahorn_session"]
    review = visit(signed_in, :get, List.first(get_resp_header(signed_in, "location")))
    assert review.resp_body =~ "Connect ahorn?"
    assert review.resp_body =~ "even if your profile is private"

    done =
      visit(review, :post, "/oauth/device", %{"csrf" => csrf(page), "action" => "approve", "user_code" => "BCDF-GHJK"})

    assert done.resp_body =~ "Connected"
    assert done.resp_cookies["ahorn_session"].max_age == 0
    assert [%{body: %{"user_code" => "BCDF-GHJK", "approve" => true}}] = Fake.calls(~r/oauth.device$/)
    assert [_] = Fake.calls(~r/logout/)
    assert Enum.all?(Fake.calls(~r/login/), &(&1.headers["x-forwarded-for"] == "127.0.0.1"))
  end

  test "an app is approved, its name escaped, and the browser sent back" do
    path = "/oauth/authorize?" <> URI.encode_query(@authorize)
    page = visit(:get, path)
    refute page.resp_body =~ "<script>x"
    assert page.resp_body =~ "&lt;script&gt;"

    form =
      Map.merge(@authorize, %{"csrf" => csrf(page), "action" => "login", "username" => "elis", "password" => "right"})

    signed_in = visit(page, :post, "/oauth/authorize", form)
    review = visit(signed_in, :get, path)
    assert review.resp_body =~ "app.example"
    assert review.resp_body =~ "Add plays"

    done = visit(review, :post, "/oauth/authorize", %{form | "action" => "approve"})
    assert {done.status, get_resp_header(done, "location")} == {303, ["https://app.example/cb?code=abc"]}
    assert [%{body: body}] = Fake.calls(~r/me.oauth.authorize/)
    assert body == Map.put(@authorize, "approve", true)

    assert visit(:get, "/oauth/authorize?client_id=c1").status == 400
    assert visit(:get, "/oauth/authorize?" <> URI.encode_query(%{@authorize | "client_id" => "c2"})).status == 404
  end

  test "addresses, codes and places" do
    conn = conn(:get, "/") |> put_req_header("x-forwarded-for", "6.6.6.6, 1.2.3.4")
    assert Web.client_ip(conn) == "127.0.0.1"
    Config.put(:trust_proxy, true)
    on_exit(fn -> Config.put(:trust_proxy, false) end)
    # The last one is the proxy's own; those before it are whatever the visitor sent.
    assert Web.client_ip(conn) == "1.2.3.4"

    assert Enum.map(["bcdf ghjk", "abc1", "<b>"], &Web.normalize_code/1) == ["BCDF-GHJK", "ABC", "B"]
    assert Web.return_to("https://app.example/cb") == "app.example"
    assert Web.return_to("com.example.app:/cb") == "com.example.app"
    assert visit(:get, "/healthz").resp_body == "ok\n"
  end
end
