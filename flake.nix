{
  description = "mise — BOM and assembly-manual tool";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAll = f: nixpkgs.lib.genAttrs systems (s: f nixpkgs.legacyPackages.${s});
    in
    {
      packages = forAll (pkgs: rec {
        mise = pkgs.callPackage ./nix/package.nix { };
        default = mise;
      });

      overlays.default = final: _prev: {
        mise = final.callPackage ./nix/package.nix { };
      };

      homeManagerModules.default = import ./nix/hm-module.nix self;
      homeModules.default = self.homeManagerModules.default;

      nixosModules.default = import ./nix/nixos-module.nix self;

      apps = forAll (pkgs: rec {
        mise = { type = "app"; program = "${self.packages.${pkgs.system}.mise}/bin/mise"; };
        default = mise;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [ go gotools sqlite git ];
        };
      });
    };
}
