defmodule Ahorn.Store do
  @moduledoc """
  ahorn's PostgreSQL database: account links, the play index behind Who Knows and server membership.
  Every query of priv/queries.sql is a function here: `Store.get_link(discord_user_id: id)`. They
  raise when the database fails, and inside `tx/1` they run in its transaction.
  """
  require Logger

  @pool __MODULE__
  # An index rebuild writes hundreds of thousands of rows in one statement.
  @timeout :timer.minutes(2)
  @default_max_conns 20
  # Serializes migrations across processes: "ahorn".
  @migration_lock 0x61686F726E

  # Queries, from the file.

  @queries_file Path.expand("../../priv/queries.sql", __DIR__)
  @external_resource @queries_file

  for block <- @queries_file |> File.read!() |> String.split("-- name: ") |> tl() do
    [head | lines] = String.split(block, "\n")
    [name, ":" <> returns] = String.split(head)
    # A comment may hold a semicolon or an @, and some come after the query's own.
    text = lines |> Enum.reject(&String.starts_with?(String.trim(&1), "--")) |> Enum.join("\n")
    text = text |> String.trim() |> String.trim_trailing(";")
    args = Regex.scan(~r/@(\w+)/, text, capture: :all_but_first) |> List.flatten() |> Enum.uniq()

    sql =
      Regex.replace(~r/@(\w+)/, text, fn _, arg -> "$#{Enum.find_index(args, &(&1 == arg)) + 1}" end)

    keys = Enum.map(args, &String.to_atom/1)

    def unquote(String.to_atom(name))(args \\ []) do
      params = Enum.map(unquote(keys), &Keyword.fetch!(args, &1))
      result = query(unquote(sql), params, cache_statement: unquote(name))
      unquote(String.to_atom("as_" <> returns))(result)
    end
  end

  defp as_one(result), do: result |> rows() |> List.first()
  defp as_many(result), do: rows(result)
  defp as_exec(_), do: :ok
  defp as_execrows(result), do: result.num_rows

  defp rows(%{columns: columns, rows: rows}) do
    keys = Enum.map(columns, &String.to_atom/1)
    Enum.map(rows, fn row -> keys |> Enum.zip(row) |> Map.new() end)
  end

  @doc "Runs a statement, in the transaction this process is in, if any."
  def query(sql, params \\ [], opts \\ []) do
    conn = Process.get({__MODULE__, :conn}, @pool)
    Postgrex.query!(conn, sql, params, Keyword.put_new(opts, :timeout, @timeout))
  end

  @doc "Runs `fun` in a transaction. `rollback/1` inside makes it return `{:error, reason}`."
  def tx(fun) do
    Postgrex.transaction(
      @pool,
      fn conn ->
        Process.put({__MODULE__, :conn}, conn)

        try do
          fun.()
        after
          Process.delete({__MODULE__, :conn})
        end
      end,
      timeout: @timeout
    )
  end

  def rollback(reason), do: Postgrex.rollback(Process.get({__MODULE__, :conn}), reason)

  # The pool and its migrations.

  def child_spec(url) do
    opts = connection(url)
    Ahorn.Config.put(:database, opts)

    %{
      id: __MODULE__,
      type: :supervisor,
      start:
        {Supervisor, :start_link,
         [
           [
             {Postgrex, [{:ssl, ssl(opts[:sslmode], opts)} | Keyword.drop(opts, [:sslmode])]},
             %{id: :migrate, start: {__MODULE__, :migrate, []}}
           ],
           [strategy: :one_for_one]
         ]}
    }
  end

  @doc "Postgrex options of a postgres:// URL, with pgx's `pool_max_conns` and libpq's `sslmode`."
  def connection(url) do
    uri = URI.parse(url)

    uri.scheme in ["postgres", "postgresql"] ||
      raise ArgumentError, "AHORN_DATABASE_URL is not a postgres:// URL"

    {user, password} =
      case String.split(uri.userinfo || "", ":", parts: 2) do
        [user, password] -> {URI.decode(user), URI.decode(password)}
        [user] -> {URI.decode(user), nil}
      end

    {known, runtime} =
      URI.decode_query(uri.query || "")
      |> Map.reject(fn {key, _} -> String.starts_with?(key, "pool_") and key != "pool_max_conns" end)
      |> Map.split(~w(pool_max_conns sslmode host port user password connect_timeout))

    host = known["host"] || present(uri.host) || "localhost"
    where = if String.starts_with?(host, "/"), do: :socket_dir, else: :hostname

    [
      {:name, @pool},
      {where, host},
      port: String.to_integer(known["port"] || to_string(uri.port || 5432)),
      username: known["user"] || present(user),
      password: known["password"] || password,
      database: URI.decode(String.trim_leading(uri.path || "", "/")),
      pool_size: String.to_integer(known["pool_max_conns"] || "#{@default_max_conns}"),
      sslmode: known["sslmode"] || "prefer",
      parameters: for({key, value} <- runtime, do: {String.to_atom(key), value}),
      # A burst waits for a connection rather than failing.
      queue_target: 5_000,
      queue_interval: 10_000
    ]
    |> Enum.reject(fn {_, value} -> value in [nil, ""] end)
  end

  defp present(""), do: nil
  defp present(value), do: value

  defp ssl("disable", _), do: false
  defp ssl("allow", _), do: false
  defp ssl("require", _), do: [verify: :verify_none]
  defp ssl("verify-ca", _), do: true
  defp ssl("verify-full", _), do: true
  # "prefer", the default: TLS when the server has it. It is asked once, with libpq's SSLRequest.
  defp ssl(_, opts) do
    with host when host != nil <- opts[:hostname],
         {:ok, socket} <-
           :gen_tcp.connect(String.to_charlist(host), opts[:port], [:binary, active: false], 5_000) do
      :ok = :gen_tcp.send(socket, <<8::32, 80_877_103::32>>)
      answer = :gen_tcp.recv(socket, 1, 5_000)
      :gen_tcp.close(socket)
      if answer == {:ok, "S"}, do: [verify: :verify_none], else: false
    else
      _ -> false
    end
  end

  @doc "Names the database without its password, for logs."
  def describe do
    opts = Ahorn.Config.get(:database)
    "#{opts[:username]}@#{opts[:hostname] || opts[:socket_dir]}:#{opts[:port]}/#{opts[:database]}"
  end

  @doc """
  Applies priv/migrations/NNNN_*.sql in order in one transaction, recording them in
  schema_migrations. Concurrent starts wait for each other on an advisory lock.
  """
  def migrate do
    {:ok, _} =
      tx(fn ->
        query("SELECT pg_advisory_xact_lock($1)", [@migration_lock])

        query("""
        CREATE TABLE IF NOT EXISTS schema_migrations (
          version integer PRIMARY KEY,
          applied_at timestamptz NOT NULL DEFAULT now())
        """)

        %{rows: [[current]]} = query("SELECT coalesce(max(version), 0) FROM schema_migrations")
        files = :ahorn |> :code.priv_dir() |> Path.join("migrations/*.sql") |> Path.wildcard() |> Enum.sort()

        for file <- files, {version, _} = Integer.parse(Path.basename(file)), version > current do
          file
          |> File.read!()
          |> String.replace(~r/--.*$/m, "")
          |> String.split(";", trim: true)
          |> Enum.reject(&(String.trim(&1) == ""))
          |> Enum.each(&query/1)

          query("INSERT INTO schema_migrations (version) VALUES ($1)", [version])
        end
      end)

    :ignore
  end

  # Operations.

  @doc "The database's version, size, tables and pool, for /dev and /bot-stats."
  def info do
    started = System.monotonic_time(:microsecond)
    query("SELECT 1", [], timeout: 4_000)
    ping = System.monotonic_time(:microsecond) - started

    %{rows: [[version, size, migration]]} =
      query(
        """
        SELECT current_setting('server_version'), pg_database_size(current_database()),
          (SELECT coalesce(max(version), 0) FROM schema_migrations)
        """,
        [],
        timeout: 4_000
      )

    # to_regclass follows search_path, as the queries do.
    tables =
      query(
        """
        SELECT c.relname AS name, greatest(c.reltuples, 0)::bigint AS rows, pg_total_relation_size(c.oid) AS bytes
        FROM pg_class c
        WHERE c.oid = ANY (ARRAY[to_regclass('links'), to_regclass('items'), to_regclass('plays'), to_regclass('guild_users')])
        ORDER BY c.relname
        """,
        [],
        timeout: 4_000
      )

    [%{ready_conn_count: idle, checkout_queue_length: waiting}] = DBConnection.get_connection_metrics(@pool)
    max = Ahorn.Config.get(:database)[:pool_size]

    %{
      version: version,
      size: size,
      migration: migration,
      ping: ping,
      tables: rows(tables),
      pool: %{idle: idle, in_use: max - idle, max: max, waiting: waiting}
    }
  end

  @doc """
  Deletes the names no index counts anymore. plays has no foreign key to items, so the delete must
  not race an index write that counts a name again: it first locks out writes to items, then to
  plays, the order index writers take them in, so it cannot deadlock with them. Index writes wait
  meanwhile; lock_timeout gives up rather than queue behind a long rebuild.
  """
  def prune_unused_items do
    {:ok, n} =
      tx(fn ->
        query("SET LOCAL lock_timeout = '10s'")
        query("LOCK TABLE items IN SHARE ROW EXCLUSIVE MODE")
        query("LOCK TABLE plays IN SHARE MODE")
        prune_items()
      end)

    n
  end

  @doc "Refreshes the planner's statistics, and with them the row estimates of `info/0`."
  def analyze, do: query("ANALYZE links, items, plays, guild_users")

  @doc """
  Names items in one statement. Rows `{kind, id, name, artist}` go in key order, so concurrent
  transactions lock shared items in the same order and cannot deadlock. Each key must appear once.
  """
  def name_items([]), do: :ok

  def name_items(rows) do
    rows = Enum.sort(rows)

    upsert_items(
      kinds: Enum.map(rows, &elem(&1, 0)),
      ids: Enum.map(rows, &elem(&1, 1)),
      names: Enum.map(rows, &elem(&1, 2)),
      artists: Enum.map(rows, &elem(&1, 3)),
      name_keys: Enum.map(rows, &key(elem(&1, 2))),
      artist_keys: Enum.map(rows, &key(elem(&1, 3)))
    )
  end

  @doc "The key names are searched by. A dotted capital I is a plain i, as in the keys stored so far."
  def key(name), do: name |> String.replace("İ", "i") |> String.downcase()
end
