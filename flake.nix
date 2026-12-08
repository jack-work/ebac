{
  description = "ebac";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems =
        f:
        nixpkgs.lib.genAttrs systems (
          system:
          f (
            import nixpkgs {
              inherit system;
              overlays = [ self.overlays.default ];
            }
          )
        );
      version = self.shortRev or self.dirtyShortRev or "dev";
      packagesAsChecks =
        pkgs:
        nixpkgs.lib.mapAttrs' (name: nixpkgs.lib.nameValuePair "pkg-${name}") (
          removeAttrs self.packages.${pkgs.stdenv.hostPlatform.system} [ "default" ]
        );

      plugins = {
        gh = {
          modRoot = "plugins/github";
          sources = [
            "github-pr"
            "github-author"
            "github-releases"
            "github-scout"
            "github-cache"
            "goal-beat"
          ];
        };
        approve = {
          modRoot = "plugins/github";
          sources = [
            "approve-requests"
            "org-approve"
          ];
        };
        keel = {
          modRoot = "plugins/keel";
          sources = [
            "keel-threads"
            "keel-branches"
          ];
        };
        bandhub = {
          modRoot = "plugins/bandhub";
          sources = [ "band-hub" ];
        };
        roster = {
          modRoot = "plugins/roster";
          sources = [ "aria-roster" ];
        };
      };

      vendorHashes = {
        core = "sha256-+Ws0PCnveeJzkHLd7opMDSNcUpqauWq9+VmyCSuitkM=";
        "plugins/github" = "sha256-osKBWcQ07vUfUJLJaSGds7Pq8YCN3iyVR8+Uy6+5cXo=";
        "plugins/keel" = "sha256-Er2zTjkN7xIvvLHruxPQmvTGs6pZu33jaWNnlxlrHG8=";
        "plugins/bandhub" = "sha256-YI2s+WKn4GMdMPTMBhjeThPxuDrJt428hxTImZjUyuo=";
        "plugins/roster" = "sha256-yn5h814svGR8p1J7g985rlIdN7wynTWjL6YX32IaxPg=";
      };
    in
    {
      overlays.default =
        final: _:
        let
          lib = final.lib;

          goBuild =
            args:
            final.buildGoModule (
              {
                inherit version;
                src = self;
                env.CGO_ENABLED = 0;
                doCheck = false;
              }
              // args
            );

          pluginModule =
            modRoot:
            goBuild {
              pname = "ebac-" + baseNameOf modRoot;
              inherit modRoot;
              vendorHash = vendorHashes.${modRoot};
              subPackages = [ "cmd/..." ];
              ldflags = [
                "-s"
                "-w"
              ];
            };

          modules = lib.genAttrs (lib.unique (lib.mapAttrsToList (_: p: p.modRoot) plugins)) pluginModule;

          manifest =
            name: p:
            ''
              install -Dm755 ${modules.${p.modRoot}}/bin/ebac-${name} $out/bin/ebac-${name}
              sha=$(sha256sum $out/bin/ebac-${name} | cut -d' ' -f1)
              printf '{"name":"%s","exe":"bin/ebac-%s","sha256":"%s","protocol":{"major":1,"minor":1},"sources":%s}\n' \
                ${name} ${name} "$sha" ${lib.escapeShellArg (builtins.toJSON p.sources)} > $out/${name}.plugin.json
            '';
        in
        {
          ebac-plugins = final.runCommand "ebac-plugins-${version}" { } (
            lib.concatStrings (lib.mapAttrsToList manifest plugins)
          );

          ebac-unwrapped = goBuild {
            pname = "ebac-unwrapped";
            vendorHash = vendorHashes.core;
            doCheck = true;
            subPackages = [
              "cmd/ebac"
              "cmd/praxis"
              "cmd/praxis-check"
              "cmd/praxis-doc"
            ];
            ldflags = [
              "-s"
              "-w"
              "-X github.com/jack-work/ebac/internal/pluginrun.BwrapPath=${final.bubblewrap}/bin/bwrap"
            ];
          };

          ebac = final.symlinkJoin {
            name = "ebac-${version}";
            paths = [ final.ebac-unwrapped ];
            nativeBuildInputs = [ final.makeWrapper ];
            postBuild = ''
              wrapProgram $out/bin/ebac --set EBAC_PLUGIN_DIR ${final.ebac-plugins}
            '';
            meta.mainProgram = "ebac";
          };
        };

      packages = forAllSystems (pkgs: {
        inherit (pkgs) ebac ebac-plugins ebac-unwrapped;
        default = pkgs.ebac;
      });

      checks = forAllSystems (pkgs: packagesAsChecks pkgs // {
        mutant-rows = pkgs.runCommand "ebac-mutant-rows" { nativeBuildInputs = [ pkgs.python3 ]; } ''
          python3 ${self}/scripts/mutate.py --check ${self}/scripts/mutants-*.tsv
          touch $out
        '';
        retired-names = pkgs.runCommand "ebac-retired-names" { } ''
          bash ${self}/scripts/retired-names.sh ${self}
          touch $out
        '';
      });
    };
}
