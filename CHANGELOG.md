# Changelog

## Unreleased

## 1.0.1

- Fixed: a mistyped sub-command, like `kx token lst` or `kx apps show`, said the command "takes
  no arguments". kx now says `kx token has no command called "lst".` and suggests the closest
  one (`Did you mean: kx token list`), or lists the group's commands when none is close; the
  same in `--json`. `kx apps`, `kx token` and `kx completion` on their own do what they did.
- Fixed: a mistyped option, like `kx deploy --imgae`, now suggests the closest one
  (`Did you mean: --image`), also for a long option typed with one dash (`-imgae`) and in
  `--json`.
- Fixed: `kx --version` (and `kx -v`) said kx has no such option; it now prints what
  `kx version` prints.
- Docs: with a committed `.kx.json` that has no app ID, deleting the app means the next CI run
  creates it again; the CI docs say how to stop that (remove `.kx.json` or the workflow, or
  commit the `.kx.json` that `kx link` writes once the app exists).

## 1.0.0

First release.

- Docs: the GitHub Actions example uses `actions/checkout@v7`, so runs show no Node 20
  deprecation notice, and the CI docs say how the first CI deploy gets its app: create it
  first, or let the first run create it from a committed `.kx.json`.
