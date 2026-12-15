{
  description = "opencode-ci — budget-aware headless OpenCode for CI";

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
      each = f: nixpkgs.lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});

      version = "0.1.0";
      commit = self.shortRev or "unknown";
      date = self.lastModifiedDate or "unknown";

      mkPackage =
        pkgs:
        pkgs.buildGoModule {
          pname = "opencode-ci";
          inherit version;
          src = ./.;
          vendorHash = null;
          subPackages = [ "cmd/opencode-ci" ];
          preBuild = ''
            export CGO_ENABLED=0
          '';
          preCheck = ''
            export CGO_ENABLED=0
          '';
          ldflags = [
            "-s"
            "-w"
            "-X"
            "github.com/Cairnstew-Projects/opencode-ci/internal/version.Version=${version}"
            "-X"
            "github.com/Cairnstew-Projects/opencode-ci/internal/version.Commit=${commit}"
            "-X"
            "github.com/Cairnstew-Projects/opencode-ci/internal/version.Date=${date}"
          ];
          doCheck = true;
          meta = {
            description = "Budget-aware headless OpenCode runner for CI";
            longDescription = ''
              opencode-ci gates OpenCode Go usage before a headless run, selects
              a model from a budget-aware fallback chain, captures structured
              artifacts, and reports results to GitHub Actions.
            '';
            homepage = "https://github.com/Cairnstew-Projects/opencode-ci";
            license = pkgs.lib.licenses.mit;
            mainProgram = "opencode-ci";
            platforms = pkgs.lib.platforms.unix;
          };
        };
    in
    {
      packages = each (system: pkgs: {
        default = self.packages.${system}.opencode-ci;
        opencode-ci = mkPackage pkgs;
      });

      apps = each (system: pkgs: {
        default = {
          type = "app";
          program = "${self.packages.${system}.opencode-ci}/bin/opencode-ci";
          meta = {
            description = "Budget-aware headless OpenCode runner for CI";
          };
        };
        opencode-ci = self.apps.${system}.default;
      });

      devShells = each (system: pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gotools
            golangci-lint
            just
            jq
            curl
            nixfmt
          ];
          shellHook = ''
            echo "opencode-ci dev shell — try: just test"
          '';
        };
      });

      formatter = each (system: pkgs: pkgs.nixfmt);

      checks = each (system: _pkgs: {
        inherit (self.packages.${system}) opencode-ci;
      });

      overlays.default = final: _prev: {
        opencode-ci = self.packages.${final.system}.opencode-ci;
      };
    };
}
