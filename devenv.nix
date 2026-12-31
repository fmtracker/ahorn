{pkgs, ...}: {
  # Development database: `devenv up` starts it, the Elixir toolchain stays in the flake shell.
  # Port 5433 leaves 5432 to femme's own devenv database.
  services.postgres = {
    enable = true;
    package = pkgs.postgresql_17;
    listen_addresses = "127.0.0.1";
    port = 5433;
    initialDatabases = [{name = "ahorn";} {name = "ahorn_test";}];
    # A UTF-8 locale, so pg_trgm indexes non-ASCII names too (the default C locale skips them).
    initdbArgs = ["--locale-provider=builtin" "--locale=C.UTF-8" "--encoding=UTF8"];
    # Development only: the role may create the pg_trgm extension the migrations need.
    initialScript = "CREATE ROLE ahorn SUPERUSER LOGIN;";
  };
}
