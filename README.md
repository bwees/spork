# spork

Keep your changes on top of upstream.

spork saves each of your changes as a patch in the fork. When upstream publishes a release, it puts the patches on top of the new code. If a patch conflicts, it opens a pull request with the conflict, and you fix it there.

## Install

```sh
mise use -g github:bwees/spork
```

spork needs Git 2.41 or later. It uses the sign-in of the `gh` CLI.

## Set up a fork

Run these commands in a clone of the fork, on its default branch:

```sh
spork init --verify "go test ./..."
spork save my-feature -m "What the change is for, and why."
git add -A && git commit -m "chore: set up spork" && git push
```

If the fork has more than one feature, save each one. Start with the oldest:

```sh
spork save dark-mode -m "Add a dark theme." --commits a1b2c3d
spork save login -m "Sign in with a passkey." --commits a1b2c3d..e4f5a6b
spork save the-rest -m "Use our logo." assets/ src/logo.ts
```

Then change two GitHub settings of the fork:

- In the Actions tab, enable the workflows.
- In Settings, Actions, General, let GitHub Actions create pull requests.

## Commands

| Command | Function |
| --- | --- |
| `spork status` | Show the base, the patches, and the files that no patch has |
| `spork save <patch>` | Save your changes in a new patch or an existing patch |
| `spork sync` | Move the patches to the latest upstream |
| `spork continue` | Continue after you fix a conflict |
| `spork abort` | Stop the current operation |
| `spork drop <patch>` | Remove a patch and its changes |
| `spork release` | Push the next release tag |

`sync` and `drop` make a commit, but they do not push it. When upstream has the same change as a patch, `sync` removes the patch.

## Configuration

`.spork/config.yaml`:

```yaml
upstream: owner/repo
follow: releases
verify: go test ./...
release:
  prefix: mac-
  workflow: release.yml
```

- `follow`: `releases`, a tag pattern such as `v*-beta*`, or a branch.
- `verify`: a command that must pass before a sync lands.
- `release`: remove it if you do not publish releases. After each new tag, the Action starts `workflow` on that tag, so this workflow needs a `workflow_dispatch` trigger. If the workflow fails, the next run of the Action starts it again.
  - Tags have the format `<prefix><upstream tag>.<n>`, such as `mac-v2.2.0.1`. When a patch changes, `n` increases.
  - With `exact: true`, the tag is `<prefix><upstream tag>`, such as `mac-v2.2.0`. Then there is one release for each upstream release, and a changed patch waits for the next one.

The files in `.github/workflows` belong to the fork. spork does not change them, and patches do not contain them.

## GitHub Actions

`spork init` writes `.github/workflows/spork.yml`. It runs every 24 hours, and when you push a change to `.spork`. A clean sync goes directly to the default branch.

If a patch conflicts or `verify` fails, the Action opens a draft pull request from the `spork/sync` branch. Fix the code on that branch, and save it in the patch:

```sh
git fetch && git switch spork/sync
# fix the files
spork save dark-mode
git add -A && git commit -m "fix: resolve the conflicts" && git push
```

The Action does not change the branch after you push to it.

`verify` runs code from upstream in the same job that has the write token of the workflow. spork removes the token from the environment of `verify`, but this does not isolate it fully. Use `verify` only with an upstream that you trust.

## Credits

The idea to keep a fork as named patches with a written purpose comes from [autofork](https://github.com/AVGVSTVS96/autofork).

## License

MIT
