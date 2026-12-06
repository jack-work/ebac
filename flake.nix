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
        core = "sha256-da90xfeSajzZuSACsJov+A9rDLRiHhteqZWRSHjxC7Y=";
        "plugins/github" = "sha256-yHld48l4WxLbkvb81pw+6+hPPs/qzqp7pBDfFEsxrVw=";
        "plugins/keel" = "sha256-y5RxRBU1FdJtCL69uSmFMbMg59Fit+cNKFnwOgZEy3s=";
        "plugins/bandhub" = "sha256-TJb5Ef7OY1aOIV/+94HxlIKAi+UyTDWTtjDMSWmpUec=";
        "plugins/roster" = "sha256-v9ku5V47grclCCSKTPHDkHqCnAY889GABmrhHb73WIQ=";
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
              "-X github.com/gluck/ebac/internal/pluginrun.BwrapPath=${final.bubblewrap}/bin/bwrap"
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
    };
}
