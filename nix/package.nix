{
  lib,
  buildGoModule,
  version ? "0.1.0",
}:

buildGoModule {
  pname = "mise";
  inherit version;

  # An allow-list, so a stray database or the Part-DB key in the working
  # tree can never be copied into the (world-readable) Nix store.
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
    ];
  };

  subPackages = [ "cmd/mise" ];
  vendorHash = "sha256-7IC/p5GlD2EZkDXQzkaZ7E19S/ABKEBsg68vt8pykis=";
  env.CGO_ENABLED = "0"; # modernc.org/sqlite is pure Go

  postInstall = ''
    # Plain user unit for non-home-manager setups:
    #   systemctl --user link $out/lib/systemd/user/mise.service
    mkdir -p $out/lib/systemd/user
    cat > $out/lib/systemd/user/mise.service <<EOF
    [Unit]
    Description=mise BOM and assembly-manual tool

    [Service]
    ExecStart=$out/bin/mise -addr 127.0.0.1:8055
    EnvironmentFile=-%E/mise/env
    Restart=on-failure
    RestartSec=5

    [Install]
    WantedBy=default.target
    EOF
  '';

  meta = {
    description = "BOM and assembly-manual tool";
    homepage = "https://github.com/cnf/mise";
    license = lib.licenses.gpl3Only;
    platforms = lib.platforms.unix;
    mainProgram = "mise";
  };
}
