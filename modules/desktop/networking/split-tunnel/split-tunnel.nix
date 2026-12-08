_: {
  flake.nixosModules.splitTunnel = { pkgs, lib, ... }:
  let
    splitTunnel = pkgs.writeShellApplication {
      name = "split-tunnel";
      runtimeInputs = [ pkgs.coreutils pkgs.iproute2 pkgs.nftables pkgs.systemd ];
      text = builtins.readFile ./split-tunnel.sh;
    };

    dispatch = pkgs.writeShellScript "split-tunnel-dispatch" ''
      exec ${lib.getExe splitTunnel} dispatch "$@"
    '';
  in {
    environment.systemPackages = [ splitTunnel pkgs.nftables ];

    systemd.tmpfiles.rules = [ "d /etc/split-tunnel 0755 root root -" ];

    systemd.services.split-tunnel = {
      description = "Split tunnels: nftables sets, marks and policy rules";
      wantedBy = [ "multi-user.target" ];
      wants = [ "systemd-resolved.service" ];
      after = [ "systemd-resolved.service" "firewall.service" ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${lib.getExe splitTunnel} apply";
      };
    };

    systemd.services.split-tunnel-dnsmasq = {
      description = "Split tunnels: DNS for the tunnelled domains";
      serviceConfig = {
        ExecStart = "${pkgs.dnsmasq}/bin/dnsmasq --keep-in-foreground --pid-file=/run/split-tunnel-dnsmasq/pid --conf-file=/run/split-tunnel/dnsmasq.conf";
        DynamicUser = true;
        RuntimeDirectory = "split-tunnel-dnsmasq";
        AmbientCapabilities = [ "CAP_NET_ADMIN" "CAP_NET_BIND_SERVICE" ];
        CapabilityBoundingSet = [ "CAP_NET_ADMIN" "CAP_NET_BIND_SERVICE" ];
        Restart = "on-failure";
        ProtectHome = true;
        ProtectSystem = "strict";
      };
    };

    networking.networkmanager.dispatcherScripts = [
      {
        source = dispatch;
        type = "basic";
      }
    ];
  };
}
