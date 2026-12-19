# Módulo de servicio para NixOS / home-manager.
#
# Uso (NixOS):
#   imports = [ inputs.ressy-clips.nixosModules.default ];
#   services.ressy-clips.enable = true;
#
# Uso (home-manager):
#   imports = [ inputs.ressy-clips.homeModules.default ];
#   services.ressy-clips.enable = true;
#
# El daemon corre en segundo plano como servicio de usuario (systemd --user),
# arranca con la sesión gráfica y se reinicia si falla. La TUI sigue siendo
# foreground (`ressy-clips` a secas); no abras ambas a la vez o habrá dos
# capturas/escuchas simultáneas.
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.ressy-clips;
in
{
  options.services.ressy-clips = {
    enable = lib.mkEnableOption "ressy-clips (clips por voz a 1080p60 en segundo plano)";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      description = "Paquete de ressy-clips a ejecutar.";
    };

    waylandDisplay = lib.mkOption {
      type = lib.types.str;
      default = "wayland-1";
      description = "WAYLAND_DISPLAY para el servicio de usuario (wf-recorder lo necesita).";
    };
  };

  config = lib.mkIf cfg.enable {
    systemd.user.services.ressy-clips = {
      description = "ressy-clips — clips por voz a 1080p60";
      wantedBy = [ "default.target" ];
      after = [
        "pipewire.service"
        "wireplumber.service"
      ];
      # Vía serviceConfig.Environment y no environment.*: la definición plana
      # de PATH entra en conflicto con la del sistema para unidades de usuario
      # (conflicting definition values sin mkForce en el consumidor). El PATH
      # del sistema hace falta porque el user manager no siempre lo trae
      # (niri/notify-send viven ahí; sin él la autodetección de salida y las
      # notificaciones fallan en silencio dentro del servicio).
      serviceConfig = {
        Environment = [
          "WAYLAND_DISPLAY=${cfg.waylandDisplay}"
          "PATH=/run/wrappers/bin:/run/current-system/sw/bin"
        ];
        ExecStart = "${lib.getExe cfg.package} daemon";
        Restart = "on-failure";
        RestartSec = 5;
      };
    };
  };
}
