{ self, ... }: {
  perSystem = { pkgs, ... }: {
    packages.mcp-relay = pkgs.buildGoModule {
      pname = "mcp-relay";
      version = "0.1.0";
      src = ./src;
      vendorHash = null;
      env.CGO_ENABLED = "0";
      meta.mainProgram = "mcp-relay";
    };
  };

  flake.homeModules.mcpRelay = { pkgs, lib, ... }: {
    options.programs.mcpRelay.package = lib.mkOption {
      type = lib.types.package;
      readOnly = true;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.mcp-relay;
      defaultText = lib.literalExpression "self.packages.<system>.mcp-relay";
      description = ''
        The loopback relay kiro-sandbox starts in the container for the MCP proxy:
        kiro's v3 engine only connects to https or localhost MCP URLs, and the
        proxy is http://mcp-proxy:8080 on the sandbox network.
      '';
    };
  };
}
