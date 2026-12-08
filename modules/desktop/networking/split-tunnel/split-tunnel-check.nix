_: {
  perSystem = { pkgs, ... }: {
    checks.split-tunnel = pkgs.runCommand "split-tunnel-check"
      {
        nativeBuildInputs = [ pkgs.bash pkgs.shellcheck pkgs.coreutils pkgs.gnugrep pkgs.dnsmasq ];
      }
      ''
        shellcheck -s bash ${./split-tunnel.sh} ${./split-tunnel-test.sh}
        bash ${./split-tunnel-test.sh} ${./split-tunnel.sh}
        touch $out
      '';
  };
}
