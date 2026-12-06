{
  description = "chronicle: turns AI-assisted tinkering into blog drafts";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: rec {
        chronicle = pkgs.buildGoModule {
          pname = "chronicle";
          version = self.shortRev or self.dirtyShortRev or "dev";
          src = self;
          subPackages = [ "cmd/chronicle" ];
          vendorHash = "sha256-CuNFYH41sSga9HHIK0l/GoGdKtW/GnRGrgXkaRnAkjw=";
          env.CGO_ENABLED = 0;
          ldflags = [
            "-s"
            "-w"
            "-X main.version=${self.shortRev or "dev"}"
          ];
          meta.mainProgram = "chronicle";
        };
        default = chronicle;
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            sqlite
          ];
        };
      });

      homeManagerModules.default = import ./nix/home-manager.nix self;
    };
}
