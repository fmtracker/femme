{pkgs, ...}: {
  languages.zig.enable = true;

  packages = [pkgs.git pkgs.shellcheck pkgs.typos pkgs.postgresql_17];

  # Development database for `devenv up`. Tests use scripts/with-postgres.sh instead.
  services.postgres = {
    enable = true;
    package = pkgs.postgresql_17;
    listen_addresses = "127.0.0.1";
    initialDatabases = [{name = "femme";}];
    initialScript = "CREATE ROLE femme SUPERUSER LOGIN;";
  };

  # scripts/check.sh is the single gate; `check fast` is its cheap tier.
  scripts.check.exec = ''
    exec "$DEVENV_ROOT/scripts/check.sh" "$@"
  '';

  enterShell = ''
    echo "femme: run 'check'"
  '';

  git-hooks.hooks = {
    convco.enable = true;
    ripsecrets.enable = true;
    typos.enable = true;
    shellcheck = {
      enable = true;
      excludes = ["^\\.envrc$"];
    };
  };
}
