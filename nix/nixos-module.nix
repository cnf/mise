self:
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.mise;

  defaultDataDir = "/var/lib/mise";
  dynamic = cfg.dataDir == defaultDataDir;

  env = lib.filterAttrs (_: v: v != null) {
    PARTDB_BASE_URL = cfg.partdb.baseUrl;
    # LoadCredential below copies the key into the unit's credentials dir,
    # so the source file can stay root-only.
    PARTDB_APIKEY_FILE = if cfg.partdb.apiKeyFile != null then "%d/partdb_apikey" else null;
    MISE_BASE = cfg.basePath;
    MISE_LLM_URL = cfg.llm.url;
    MISE_LLM_MODEL = cfg.llm.model;
  };
in
{
  options.services.mise = {
    enable = lib.mkEnableOption "mise BOM and assembly-manual tool (system service)";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      defaultText = lib.literalExpression "mise.packages.\${system}.default";
      description = "mise package to run.";
    };

    address = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:8055";
      example = ":8055";
      description = "Listen address passed as `-addr`.";
    };

    dataDir = lib.mkOption {
      type = lib.types.str;
      default = defaultDataDir;
      example = "/tank/mise";
      description = ''
        Directory mise keeps its data in. At the default the service runs as a
        systemd dynamic user with `StateDirectory`. Anywhere else it runs as a
        fixed `mise` system user, the directory is created (and owned) by
        tmpfiles, and the unit waits for its mount (e.g. a ZFS dataset).
      '';
    };

    basePath = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/mise";
      description = "URL path prefix when mise is served behind a reverse proxy under a sub path (`MISE_BASE`), e.g. `/mise` for `https://host/mise/`. The proxy may strip the prefix or forward it. Null serves at the root.";
    };

    database = lib.mkOption {
      type = lib.types.str;
      default = "${cfg.dataDir}/mise.db";
      defaultText = lib.literalExpression ''"''${config.services.mise.dataDir}/mise.db"'';
      description = "SQLite database passed as `-db`. Must be inside `dataDir`, the only place the service can write.";
    };

    partdb = {
      baseUrl = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "https://parts.example.net/api";
        description = "Part-DB API base (`PARTDB_BASE_URL`). Null uses mise's built-in default.";
      };

      apiKeyFile = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "/run/secrets/mise-partdb-apikey";
        description = "Part-DB key file, passed in via systemd `LoadCredential` (may be root-only). Part-DB sync fails when null.";
      };
    };

    llm = {
      url = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "http://127.0.0.1:8000/v1";
        description = "OpenAI-compatible API base for the naming assistant (`MISE_LLM_URL`). Off when null.";
      };

      model = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        description = "Model name for the naming assistant (`MISE_LLM_MODEL`).";
      };
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/mise-env";
      description = "systemd EnvironmentFile, e.g. for `MISE_LLM_KEY` (the key is read only from the environment).";
    };

    extraArgs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Extra command-line arguments.";
    };
  };

  config = lib.mkIf cfg.enable {
    users = lib.mkIf (!dynamic) {
      users.mise = {
        isSystemUser = true;
        group = "mise";
        home = cfg.dataDir;
      };
      groups.mise = { };
    };

    systemd.tmpfiles.rules = lib.mkIf (!dynamic) [ "d ${cfg.dataDir} 0750 mise mise - -" ];

    systemd.services.mise = {
      description = "mise BOM and assembly-manual tool";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      unitConfig.RequiresMountsFor = lib.mkIf (!dynamic) [ cfg.dataDir ];

      environment = env;

      serviceConfig = {
        ExecStart = lib.escapeShellArgs (
          [
            (lib.getExe cfg.package)
            "-addr"
            cfg.address
            "-db"
            cfg.database
          ]
          ++ cfg.extraArgs
        );
        DynamicUser = dynamic;
        StateDirectory = lib.mkIf dynamic "mise";
        User = lib.mkIf (!dynamic) "mise";
        Group = lib.mkIf (!dynamic) "mise";
        WorkingDirectory = cfg.dataDir;
        LoadCredential = lib.mkIf (cfg.partdb.apiKeyFile != null) [
          "partdb_apikey:${cfg.partdb.apiKeyFile}"
        ];
        EnvironmentFile = lib.mkIf (cfg.environmentFile != null) cfg.environmentFile;
        Restart = "on-failure";
        RestartSec = 5;
      };
    };
  };
}
