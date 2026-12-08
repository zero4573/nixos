{ self, ... }: {
  flake.nixosModules.herdr = { config, pkgs, ... }: {
    environment.systemPackages = [ pkgs.herdr ];
    home-manager.users.${config.hostConfig.user.name}.imports = [ self.homeModules.herdr ];
  };

  flake.homeModules.herdr = { lib, pkgs, ... }:
  let
    herdr = lib.getExe pkgs.herdr;
    toml = pkgs.formats.toml { };
  in {
    xdg.configFile."herdr/config.toml".source =
      toml.generate "herdr-config.toml" {
        # herdr would record `onboarding = false` once chosen, but this file is read-only; updates come from nixpkgs
        onboarding = false;
        update = {
          version_check = false;
          manifest_check = false;
        };
        session.resume_agents_on_restore = false;
        terminal.new_cwd = "home";
        ui.prompt_new_workspace_name = true;
        ui.toast.delivery = "system";
        ui.sidebar.agents.rows_by_agent.claude = [
          [ "state_icon" "machine" "workspace" "tab" ]
          [ "agent" ]
          [
            "$ctx_ok"
            { token = "$ctx_warn"; fg = "#e5c07b"; }
            { token = "$ctx_hot"; fg = "#e06c75"; bold = true; }
          ]
          [
            "$five_hour"
            { token = "$five_hour_warn"; fg = "#e5c07b"; }
            { token = "$five_hour_hot"; fg = "#e06c75"; bold = true; }
          ]
          [
            "$seven_day"
            { token = "$seven_day_warn"; fg = "#e5c07b"; }
            { token = "$seven_day_hot"; fg = "#e06c75"; bold = true; }
          ]
          [ { token = "$reset"; dim = true; } ]
          [ { token = "$questions"; fg = "#e5c07b"; bold = true; } ]
          [ { token = "$actions"; fg = "#56b6c2"; bold = true; } ]
        ];
        ui.sidebar.agents.rows_by_agent.kiro = [
          [ "state_icon" "machine" "workspace" "tab" ]
          [ "agent" ]
          [
            "$ctx_ok"
            { token = "$ctx_warn"; fg = "#e5c07b"; }
            { token = "$ctx_hot"; fg = "#e06c75"; bold = true; }
          ]
          [ { token = "$credits"; dim = true; } ]
          [ { token = "$usage_error"; fg = "#e06c75"; bold = true; } ]
          [ { token = "$questions"; fg = "#e5c07b"; bold = true; } ]
          [ { token = "$actions"; fg = "#56b6c2"; bold = true; } ]
        ];
      };

    # a running herdr server keeps the config it started with
    home.activation.herdrReloadConfig = lib.hm.dag.entryAfter [ "linkGeneration" ] ''
      run ${herdr} server reload-config >/dev/null 2>&1 || true
    '';
  };
}
