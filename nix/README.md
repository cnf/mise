# Nix flake

The flake builds mise from the pinned commit and ships three ways to run it as a
service:

| output | for |
|---|---|
| `packages.<system>.default` | the binary (`bin/mise`) plus a plain user unit |
| `overlays.default` | adds `pkgs.mise` |
| `homeManagerModules.default` (alias `homeModules.default`) | `services.mise` as a systemd **user** service |
| `nixosModules.default` | `services.mise` as a systemd **system** service |

Files: `package.nix` (the build), `hm-module.nix`, `nixos-module.nix`.

## Adding the input

```nix
inputs.mise = {
  url = "github:cnf/mise";
  inputs.nixpkgs.follows = "nixpkgs"; # build against your own channel
};
```

The flake follows `nixpkgs-unstable`. With `follows`, your channel's Go has to
satisfy the `go` directive in `go.mod`.

## NixOS (system service)

```nix
{ inputs, ... }:
{
  imports = [ inputs.mise.nixosModules.default ];

  services.mise = {
    enable = true;
    partdb = {
      baseUrl = "https://parts.example.net/api";
      apiKeyFile = "/run/secrets/mise-partdb-apikey";
    };
    llm = {
      url = "http://127.0.0.1:8000/v1";
      model = "some-model";
    };
    environmentFile = "/run/secrets/mise-env"; # MISE_LLM_KEY=...
  };
}
```

- By default the service runs as a systemd `DynamicUser`. Its data lives in
  `/var/lib/mise`, and the database defaults to `/var/lib/mise/mise.db`.
- To keep the data elsewhere (e.g. a ZFS dataset), set `dataDir`:

  ```nix
  services.mise.dataDir = "/tank/mise";
  ```

  The service then runs as a fixed `mise` system user. tmpfiles creates the
  directory (owner `mise:mise`, mode 0750), and the unit waits for its mount
  (`RequiresMountsFor`). The database defaults to `<dataDir>/mise.db`; it must
  stay inside `dataDir`. Moving an existing database there: stop the service,
  copy `mise.db` (and any `-wal`/`-shm` files), `chown mise:mise` them, start.
- systemd's `LoadCredential` passes `apiKeyFile` to the service, so the file can
  stay readable by root only. Without it, Part-DB sync fails: the service has no
  home directory to fall back to.
- The service starts at boot (`multi-user.target`). Check it with
  `systemctl status mise` and `journalctl -u mise`.

## Home Manager (user service)

```nix
{ inputs, ... }:
{
  imports = [ inputs.mise.homeManagerModules.default ];

  services.mise = {
    enable = true;
    # database = "%h/mise/mise.db";            # default: ~/.local/share/mise/mise.db
    # partdb.apiKeyFile = "%h/.config/mise/partdb_apikey"; # this is the default
    environmentFile = "%h/.config/mise/env";    # MISE_LLM_KEY=...
  };
}
```

The user service also installs the package. To keep it running without a login
session, enable lingering with `loginctl enable-linger <user>`.

## Without a module

```sh
nix run github:cnf/mise -- -addr 127.0.0.1:8055
```

On a non-NixOS machine without Home Manager, link the plain user unit the package
ships:

```sh
nix build github:cnf/mise
systemctl --user link ./result/lib/systemd/user/mise.service
systemctl --user enable --now mise
```

That unit listens on `127.0.0.1:8055` and reads `~/.config/mise/env`
(optional) for environment variables.

## Options

Both modules share these options under `services.mise`:

| option | default | maps to |
|---|---|---|
| `enable` | `false` | |
| `package` | this flake's build | |
| `address` | `127.0.0.1:8055` | `-addr` |
| `basePath` | null (served at the root) | `MISE_BASE` (`-base`) |
| `dataDir` (NixOS only) | `/var/lib/mise` (dynamic user) | working dir; any other path → fixed `mise` user |
| `database` | NixOS: `<dataDir>/mise.db`; HM: null (XDG default) | `-db` |
| `partdb.baseUrl` | null (built-in default) | `PARTDB_BASE_URL` |
| `partdb.apiKeyFile` | null | `PARTDB_APIKEY_FILE` (NixOS: via `LoadCredential`) |
| `llm.url` | null (assistant off) | `MISE_LLM_URL` |
| `llm.model` | null | `MISE_LLM_MODEL` |
| `environmentFile` | null | systemd `EnvironmentFile` (use it for `MISE_LLM_KEY`) |
| `extraArgs` | `[ ]` | appended to the command line |

Keep secrets out of the options above: they end up in the world-readable Nix
store. Pass them as files (`apiKeyFile`, `environmentFile`) instead.

## Maintaining

The build's source is an allow-list (`go.mod`, `go.sum`, `cmd/`, `internal/`),
so a stray database or key can never be copied into the store. After changing Go
dependencies, set `vendorHash` in `package.nix` to `lib.fakeHash`, build, and
paste the hash Nix reports.
