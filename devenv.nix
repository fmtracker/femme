{pkgs, ...}: {
  languages.zig.enable = true;

  packages = [pkgs.git pkgs.shellcheck pkgs.typos];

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
