{ pkgs ? import <nixpkgs> {}, rev ? "unknown", buildDate ? "unknown", postgresql ? null }:

let
  lib = pkgs.lib;
  version = lib.strings.removeSuffix "\n" (builtins.readFile ../internal/version/VERSION);
  postgres = if postgresql == null then pkgs.postgresql else postgresql;
  # go.mod requires Go 1.26, and buildGoModule cannot download a toolchain.
  # Prefer Go 1.26 when available; fall back to the default toolchain.
  buildGoModule = pkgs.buildGo126Module or pkgs.buildGoModule;
in
buildGoModule {
  pname = "pgschema";
  inherit version;

  src = lib.cleanSource ../.;
  subPackages = [ "." ];
  proxyVendor = true;
  # buildGoModule runs `go test ./...` by default; disable checks because
  # this repository's integration test setup starts embedded Postgres, which
  # is not reliable in Nix's sandboxed build environment.
  doCheck = false;

  # Update if `nix build` reports a vendorHash mismatch.
  vendorHash = "sha256-JdBxOqnF0lWfYW+IBurD3yZujnb3MA4rv3r5Ncdokys=";

  env = {
    CGO_ENABLED = "0";
  };
  ldflags = [
    "-s"
    "-w"
    "-X"
    "github.com/pgplex/pgschema/cmd.GitCommit=${rev}"
    "-X"
    "github.com/pgplex/pgschema/cmd.BuildDate=${buildDate}"
    "-X"
    "github.com/pgplex/pgschema/internal/postgres.binariesPath=${postgres}"
  ];

  meta = with lib; {
    description = "PostgreSQL schema management tool";
    homepage = "https://www.pgschema.com";
    license = licenses.asl20;
    mainProgram = "pgschema";
    platforms = platforms.unix;
  };
}
