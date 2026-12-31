defmodule Ahorn.Fake do
  @moduledoc """
  One HTTP server standing in for femme, Discord and the website. A test sets the answers with
  `answer/1`, a function of method, path and conn, and reads what was asked with `calls/1`.
  """
  import Plug.Conn

  def start do
    {:ok, _} = Agent.start_link(fn -> %{answer: nil, calls: []} end, name: __MODULE__)
    {:ok, server} = Bandit.start_link(plug: __MODULE__, port: 0, ip: :loopback, startup_log: false)
    {:ok, {_, port}} = ThousandIsland.listener_info(server)
    "http://127.0.0.1:#{port}"
  end

  def answer(fun), do: Agent.update(__MODULE__, fn _ -> %{answer: fun, calls: []} end)

  @doc "The calls so far whose \"METHOD /path\" matches, oldest first, as `%{path:, query:, headers:, body:, files:}`."
  def calls(pattern),
    do: Agent.get(__MODULE__, & &1.calls) |> Enum.reverse() |> Enum.filter(&("#{&1.method} #{&1.path}" =~ pattern))

  def init(opts), do: opts

  def call(conn, _) do
    {:ok, body, conn} = read_body(conn, length: 50_000_000)
    {body, files} = decode(List.first(get_req_header(conn, "content-type")), body)
    conn = fetch_query_params(conn)

    call = %{
      method: conn.method,
      path: conn.request_path,
      query: conn.query_params,
      headers: Map.new(conn.req_headers),
      body: body,
      files: files
    }

    answer = Agent.get_and_update(__MODULE__, &{&1.answer, %{&1 | calls: [call | &1.calls]}})

    case answer.(conn.method, conn.request_path, call) do
      {status, body} when is_map(body) or is_list(body) ->
        conn |> put_resp_content_type("application/json") |> send_resp(status, JSON.encode!(body))

      {status, type, body} ->
        conn |> put_resp_header("content-type", type) |> send_resp(status, body)

      status when is_integer(status) ->
        send_resp(conn, status, "")
    end
  end

  defp decode("application/json" <> _, body), do: {JSON.decode!(body), []}
  defp decode("application/x-www-form" <> _, body), do: {URI.decode_query(body), []}

  defp decode("multipart/form-data; boundary=" <> boundary, body) do
    [json | files] = body |> String.split("--" <> boundary) |> Enum.slice(1..-2//1)
    [_, json] = String.split(json, "\r\n\r\n", parts: 2)
    {JSON.decode!(json), Enum.map(files, &(Regex.run(~r/filename="([^"]+)"/, &1) |> List.last()))}
  end

  defp decode(_, body), do: {body, []}

  def error(status, code, message \\ "no"), do: {status, %{error: %{code: code, message: message}}}

  @doc "A small PNG in one color."
  def png(rgb) do
    {:ok, image} = Vix.Vips.Operation.black(8, 8, bands: 3)
    {:ok, image} = Vix.Vips.Operation.linear(image, [1.0], Enum.map(rgb, &(&1 / 1)))
    {:ok, image} = Vix.Vips.Operation.cast(image, :VIPS_FORMAT_UCHAR)
    {:ok, png} = Vix.Vips.Image.write_to_buffer(image, ".png")
    png
  end
end
