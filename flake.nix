{
  description = "pocket-id-nix: declarative Pocket ID groups and OIDC clients from Nix (plan/apply)";

  # Locked to a nixpkgs whose pocket-id is the pinned version (checks.pocket-id-version).
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = {
    self,
    nixpkgs,
  }: let
    inherit (nixpkgs) lib;
    systems = ["aarch64-darwin" "x86_64-darwin" "aarch64-linux" "x86_64-linux"];
    forAllSystems = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

    # The Pocket ID version pocket-id-nix is built for, read from the Go source.
    pocketIdVersion = builtins.head (builtins.match ''.*PinnedVersion = "([0-9.]+)".*'' (builtins.readFile ./internal/pidapi/client.go));
  in {
    lib = {
      inherit pocketIdVersion;
      module = ./nix/module.nix;
      # Evaluate pocket-id-nix modules. The desired state is
      # config.pocketId.desired (attrs) and config.pocketId.desiredFile (JSON file).
      evalConfig = {
        pkgs,
        modules,
      }:
        lib.evalModules {
          modules = [./nix/module.nix] ++ modules;
          specialArgs = {inherit pkgs;};
        };
    };

    packages = forAllSystems (pkgs: {
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.pocket-id-nix;
      pocket-id-nix = pkgs.buildGoModule {
        pname = "pocket-id-nix";
        version = "0.1.0";
        src = lib.fileset.toSource {
          root = ./.;
          fileset = lib.fileset.unions [./go.mod ./cmd ./internal];
        };
        vendorHash = null;
        # Only cmd/pocket-id-nix installs a binary; the others are listed so their tests run.
        subPackages = ["cmd/pocket-id-nix" "internal/engine" "internal/pidapi"];
        env.CGO_ENABLED = "0";
        meta.mainProgram = "pocket-id-nix";
      };
      # The pinned Pocket ID server, for `just server-test`.
      inherit (pkgs) pocket-id;
      example-desired =
        (self.lib.evalConfig {
          inherit pkgs;
          modules = [./examples/basic.nix];
        }).config.pocketId.desiredFile;
    });

    checks = forAllSystems (pkgs: let
      p = self.packages.${pkgs.stdenv.hostPlatform.system};
    in {
      inherit (p) pocket-id-nix example-desired;
      pocket-id-version =
        if pkgs.pocket-id.version == pocketIdVersion
        then pkgs.runCommand "pocket-id-version" {} "touch $out"
        else throw "nixpkgs has pocket-id ${pkgs.pocket-id.version}, pocket-id-nix is pinned to ${pocketIdVersion}";
    });

    devShells = forAllSystems (pkgs: {
      default = pkgs.mkShell {
        packages = [pkgs.go pkgs.gopls pkgs.nixd pkgs.bash-language-server pkgs.just pkgs.jq];
        env.GOTOOLCHAIN = "local";
      };
    });

    formatter = forAllSystems (pkgs: pkgs.alejandra);
  };
}
