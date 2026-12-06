# Home Manager module for chronicle.
#
#   programs.chronicle.enable           CLI, config file, MCP + skill for agents
#   programs.chronicle.collector.enable the collector service (one machine)
self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  inherit (lib)
    mkEnableOption
    mkIf
    mkOption
    types
    ;
  cfg = config.programs.chronicle;
  json = pkgs.formats.json { };
  exe = lib.getExe cfg.package;
in
{
  options.programs.chronicle = {
    enable = mkEnableOption "chronicle, the tinkering-to-blog collector";

    package = mkOption {
      type = types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      description = "The chronicle package.";
    };

    settings = mkOption {
      inherit (json) type;
      default = { };
      example = {
        machine = "legion";
        denylist = [ "/home/me/src/secret" ];
        maxOpenDrafts = 10;
      };
      description = ''
        chronicle's config.json (see internal/config/config.go for every
        field and its default).
      '';
    };

    agents.enable = mkOption {
      type = types.bool;
      default = true;
      description = "Register chronicle's MCP server and skill with Claude Code, OpenCode and Zed.";
    };

    collector = {
      enable = mkEnableOption "the collector service (on one machine only: it owns the archive)";
      host = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "legion";
        description = "Only start the service on this hostname (one home config often serves several machines).";
      };
      extraPath = mkOption {
        type = types.listOf types.str;
        default = [
          "${config.home.profileDirectory}/bin"
          "/run/current-system/sw/bin"
          "/run/wrappers/bin"
        ];
        description = "Extra PATH entries for the service (claude, nvidia-smi, notify-send).";
      };
    };
  };

  config = mkIf cfg.enable (
    lib.mkMerge [
      {
        home.packages = [ cfg.package ];
        xdg.configFile."chronicle/config.json".source = json.generate "chronicle-config.json" cfg.settings;
      }

      (mkIf cfg.agents.enable {
        programs.mcp = {
          enable = true;
          servers.chronicle = {
            command = exe;
            args = [ "mcp" ];
          };
        };
        programs.claude-code = {
          enableMcpIntegration = true;
          skills.chronicle = ../skill;
        };
        programs.opencode = {
          enableMcpIntegration = true;
          skills.chronicle = ../skill;
        };
        programs.zed-editor.enableMcpIntegration = true;
      })

      (mkIf cfg.collector.enable {
        systemd.user.services.chronicle = {
          Unit = {
            Description = "chronicle collector";
            After = [ "graphical-session.target" ];
          }
          // lib.optionalAttrs (cfg.collector.host != null) {
            ConditionHost = cfg.collector.host;
          };
          Service = {
            ExecStart = "${exe} serve";
            Restart = "on-failure";
            RestartSec = 60;
            # Lowest priority: anything Mirza starts wins. GPU work also
            # waits while another model or a game holds the GPU.
            Nice = 19;
            CPUSchedulingPolicy = "idle";
            IOSchedulingClass = "idle";
            Environment = [
              "PATH=${
                lib.makeBinPath (
                  with pkgs;
                  [
                    git
                    gh
                    openssh
                    coreutils
                    # previews: Quartz builds
                    nodejs_24
                    gnutar
                  ]
                )
              }:${lib.concatStringsSep ":" cfg.collector.extraPath}"
              # Push over HTTPS with gh's token instead of the SSH agent,
              # which may ask for approval per use. The helper is a script
              # path: systemd splits Environment values on spaces.
              "GIT_CONFIG_COUNT=3"
              "GIT_CONFIG_KEY_0=url.https://github.com/.insteadOf"
              "GIT_CONFIG_VALUE_0=git@github.com:"
              "GIT_CONFIG_KEY_1=credential.https://github.com.helper"
              "GIT_CONFIG_VALUE_1=${pkgs.writeShellScript "chronicle-git-credential" ''exec ${lib.getExe pkgs.gh} auth git-credential "$@"''}"
              # Commit signing would need the SSH agent too.
              "GIT_CONFIG_KEY_2=commit.gpgsign"
              "GIT_CONFIG_VALUE_2=false"
              # Never prompt: a background service has no one to answer.
              "GIT_TERMINAL_PROMPT=0"
              "GIT_ASKPASS=${pkgs.coreutils}/bin/false"
              "SSH_ASKPASS=${pkgs.coreutils}/bin/false"
            ];
          };
          Install.WantedBy = [ "graphical-session.target" ];
        };
      })
    ]
  );
}
