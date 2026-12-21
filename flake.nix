{
  description = "ressy-clips — clips de pantalla por voz a 1080p60, con TUI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forSystem = nixpkgs.lib.genAttrs systems;
    in
    {
      # Activar el daemon como servicio de usuario: services.ressy-clips.enable = true;
      nixosModules.default = import ./modules/ressy-clips.nix self;
      homeModules.default = import ./modules/ressy-clips.nix self;

      packages = forSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          whisperCpp = pkgs.whisper-cpp.override { vulkanSupport = true; };
        in
        {
          default = pkgs.buildGoModule {
            pname = "ressy-clips";
            version = "0.1.0";
            src = ./.;
            vendorHash = "sha256-OlI8VkX/Jl5YgDNYBhP+2uQ0bZUZyMyJ69PoyVnvRJA=";

            nativeBuildInputs = [ pkgs.makeWrapper ];

            # Dependencias de runtime: el binario las busca en el PATH.
            # gpu-screen-recorder va en --suffix para que /run/wrappers/bin/gsr-kms-server
            # (con cap_sys_admin+ep cuando programs.gpu-screen-recorder.enable = true)
            # tenga prioridad sobre el store sin privilegios.
            postInstall = ''
              wrapProgram $out/bin/ressy-clips \
                --prefix PATH : ${pkgs.lib.makeBinPath [
                  pkgs.wf-recorder
                  whisperCpp
                  pkgs.ffmpeg
                  pkgs.pipewire
                ]} \
                --suffix PATH : ${pkgs.lib.makeBinPath [
                  pkgs.gpu-screen-recorder
                ]}
            '';

            meta = {
              description = "Daemon de clips por voz a 1080p60 (NVENC) con TUI de configuración";
              mainProgram = "ressy-clips";
            };
          };
        }
      );

      apps = forSystem (
        system:
        {
          default = {
            type = "app";
            program = "${self.packages.${system}.default}/bin/ressy-clips";
          };
        }
      );

      devShells = forSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          whisperCpp = pkgs.whisper-cpp.override { vulkanSupport = true; };
        in
        {
          default = pkgs.mkShell {
            packages = [
              pkgs.go
              pkgs.wf-recorder
              whisperCpp
              pkgs.ffmpeg
              pkgs.pipewire
            ];
          };
        }
      );
    };
}
