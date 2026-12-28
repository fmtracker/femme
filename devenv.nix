{
  config,
  lib,
  pkgs,
  ...
}: {
  languages.go.enable = true;
  # nixpkgs trails the releases of Go, so go fetches the one that go.mod names.
  env.GOTOOLCHAIN = lib.mkForce "auto";

  packages = [pkgs.git pkgs.sqlc pkgs.shellcheck pkgs.typos pkgs.postgresql_17];

  # Development database for `devenv up`. Tests use scripts/with-postgres.sh instead.
  services.postgres = {
    enable = true;
    package = pkgs.postgresql_17;
    listen_addresses = "127.0.0.1";
    initialDatabases = [{name = "femme";}];
    initialScript = "CREATE ROLE femme SUPERUSER LOGIN;";
  };

  # devenv picks another port when 5432 is taken.
  env.FEMME_DATABASE_URL = "postgresql://femme@127.0.0.1:${toString config.processes.postgres.ports.main.value}/femme";

  tasks."femme:migrate" = {
    exec = "go build -o bin/femme ./cmd/femme && bin/femme migrate";
    after = ["devenv:processes:postgres"];
  };
  processes.serve = {
    exec = "exec bin/femme serve";
    after = ["femme:migrate"];
  };
  processes.worker = {
    exec = "exec bin/femme worker";
    after = ["femme:migrate"];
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
