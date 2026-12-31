{
  description = "ahorn";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forEachSystem = nixpkgs.lib.genAttrs systems;
    in
    {
      devShells = forEachSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          default = pkgs.mkShell {
            packages = with pkgs; [
              beamPackages.elixir
              beamPackages.erlang
              postgresql_17 # initdb for scripts/with-postgres.sh, psql
            ];
            # Names are Unicode; the Erlang VM reads files and prints as the locale says.
            LANG = "C.UTF-8";
          };
        }
      );
    };
}
