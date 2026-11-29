{
  description = "ebac";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
        "x86_64-darwin"
      ];
      forAllSystems =
        f: nixpkgs.lib.genAttrs systems (system: f (import nixpkgs { inherit system; overlays = [ self.overlays.default ]; }));
    in
    {
      overlays.default = final: _: {
        ebac = final.buildGoModule {
          pname = "ebac";
          version = self.shortRev or self.dirtyShortRev or "dev";
          src = self;
          vendorHash = "sha256-fmtX87r3nqAG9XtHBOyPUtetewd84F3CnhTnGGIC9iM=";
          subPackages = [
            "cmd/ebac"
            "cmd/praxis"
            "cmd/praxis-check"
            "cmd/praxis-doc"
          ];
          env.CGO_ENABLED = 0;
          ldflags = [
            "-s"
            "-w"
          ];
          meta.mainProgram = "ebac";
        };
      };

      packages = forAllSystems (pkgs: {
        ebac = pkgs.ebac;
        default = pkgs.ebac;
      });
    };
}
