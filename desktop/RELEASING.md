# Releasing Astonish Desktop

How the macOS desktop app is released, and the one-time GitHub setup it needs.
The design behind it (three jobs, the update feed) is in
[`docs/architecture/desktop-app.md`](../docs/architecture/desktop-app.md)
("macOS beta").

## How a release flows

One tag releases everything, with one version number for the CLI, the web UI
and the desktop app. No other clicks.

```
git tag vX.Y.Z && git push origin vX.Y.Z
  └─► Release (release.yml)              stamps the version, builds the CLI binaries,
        │                                creates release vX.Y.Z (the repository's "latest")
        ├─► Docker Images ─► Homebrew    (unchanged; never wait on the desktop)
        └─► Desktop Release (desktop-release.yml, after Release succeeds)
              build   (macOS, no secrets)       stamps the version, dmg + UNSIGNED
                                                Astonish.app.tar.gz, dmg smoke
              sign    (env desktop-release,     fresh runner, no checkout, pinned
                       the only job with the    @tauri-apps/cli --ignore-scripts;
                       signing key)             signs, writes latest-desktop.json
              publish (contents: write)         uploads dmg, archive, .sig to vX.Y.Z
                                                (--clobber), latest-desktop.json last
              feed    (desktop-feed.yml)        copies latest-desktop.json to the
                                                fixed `desktop-latest` release
installed apps read  https://github.com/SAP/astonish/releases/download/desktop-latest/latest-desktop.json
```

- **One version.** `scripts/set-version.sh vX.Y.Z` writes the tag into
  `web/package.json` (+ lock), `desktop/package.json` (+ lock),
  `tauri.conf.json`, `Cargo.toml` and `Cargo.lock`. Every release build
  (`release.yml`, `docker-images.yml`, `beta-release.yml`,
  `desktop-release.yml`) runs it on its checkout before building, and the CLI
  gets the same tag through `-ldflags`. The numbers committed on `main` are
  only what local builds show; you do not have to bump them to release.
- **The desktop never blocks the CLI.** Desktop Release starts only after
  Release succeeds and runs beside Docker Images and Homebrew. If it fails,
  the CLI release, the images and the formula are unaffected; fix and re-run
  it (see below).
- **The repository's latest release stays the CLI release.** Desktop Release
  never creates or edits a release; it only uploads to `vX.Y.Z`. Its files are
  named `Astonish_<ver>_universal.dmg`, `Astonish.app.tar.gz(.sig)` and
  `latest-desktop.json`, never `astonish-*` (the names `install.sh` and
  Homebrew look up; a CI guard checks this).
- **The feed only moves forward** and only after every file it points to is
  uploaded. A patch tagged on an older line (`v3.8.5` after `v3.9.8`) gets its
  desktop files but leaves the feed on the newer version.
- **Betas** (`beta-release.yml`) are CLI and Docker only; they stamp their
  version but build no desktop app and never touch the feed.

## One-time setup

Done for `SAP/astonish` on 2026-12-30. Repeat it only for a fork, or to rotate
the key (see below). Needs `gh` logged in as a repository admin.

### 1. Signing key pair

```bash
umask 077 && mkdir -p ~/.tauri
openssl rand -base64 33 | tr -d '\n' > ~/.tauri/astonish-desktop.key.password
npx --prefix desktop tauri signer generate --ci \
  -p "$(cat ~/.tauri/astonish-desktop.key.password)" \
  -w ~/.tauri/astonish-desktop.key
```

This writes `astonish-desktop.key` (private, password-protected),
`astonish-desktop.key.password` and `astonish-desktop.key.pub` (public).

**Back up the private key and its password** (password manager or vault).
Installed apps accept only updates signed with this key; if it is lost, they
can no longer be updated and users must reinstall. Never commit these files.

### 2. Environment `desktop-release` and the release-tag ruleset

The signing key lives in the `desktop-release` environment, which only accepts
deployments from `main`. Desktop Release runs from `main` both when Release
triggers it (`workflow_run` always runs the default branch's workflow) and when
started by hand. There is no reviewer: releases are fully automatic, so what
protects the key and installed apps is who may create release tags.

```bash
R=SAP/astonish
gh api -X PUT repos/$R/environments/desktop-release --input - <<EOF
{"wait_timer":0,"prevent_self_review":false,"reviewers":[],
 "deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}
EOF
gh api -X POST repos/$R/environments/desktop-release/deployment-branch-policies -f name=main -f type=branch
```

Ruleset **release tags**: only repository admins and maintainers can create,
move or delete `v*` tags (this protects the CLI release too):

```bash
gh api -X POST repos/$R/rulesets --input - <<'EOF'
{"name":"release tags","target":"tag","enforcement":"active",
 "conditions":{"ref_name":{"include":["refs/tags/v*"],"exclude":[]}},
 "rules":[{"type":"creation"},{"type":"update"},{"type":"deletion"}],
 "bypass_actors":[
   {"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"},
   {"actor_id":2,"actor_type":"RepositoryRole","bypass_mode":"always"}]}
EOF
```

(`5` is the Admin role, `2` Maintain.) Changes to the workflows themselves go
through the `main` branch ruleset (pull request review).

### 3. Secrets (environment) and public key (repository variable)

```bash
gh secret set TAURI_SIGNING_PRIVATE_KEY          -R $R --env desktop-release < ~/.tauri/astonish-desktop.key
gh secret set TAURI_SIGNING_PRIVATE_KEY_PASSWORD -R $R --env desktop-release < ~/.tauri/astonish-desktop.key.password
gh variable set TAURI_UPDATER_PUBKEY -R $R < ~/.tauri/astonish-desktop.key.pub
```

- The two secrets are **environment** secrets: only the `sign` job runs in
  `desktop-release`, and only from `main`.
- `TAURI_UPDATER_PUBKEY` is a **repository** variable: the `build` job (not
  in the environment) compiles it into the app. Without it the build disables
  updates and releases only the dmg.

### 4. Check the setup

```bash
gh api repos/$R/environments/desktop-release --jq '[.protection_rules[].type]'   # ["branch_policy"]
gh api repos/$R/environments/desktop-release/deployment-branch-policies \
  --jq '[.branch_policies[]|"\(.type):\(.name)"]'   # ["branch:main"]
gh api repos/$R/rulesets --jq '.[]|select(.target=="tag")|{name,enforcement}'
gh secret list -R $R --env desktop-release           # both TAURI_SIGNING_* names
gh secret list -R $R | grep -i tauri                 # must print nothing
gh variable get TAURI_UPDATER_PUBKEY -R $R           # equals ~/.tauri/astonish-desktop.key.pub
```

### 5. Dry run

Before the first tag (and after changing the workflow), run it from `main`
without a tag. It builds, smoke-tests and signs, and publishes nothing:

```bash
gh workflow run desktop-release.yml -R $R --ref main
gh run watch -R $R "$(gh run list -R $R --workflow desktop-release.yml --limit 1 --json databaseId --jq '.[0].databaseId')"
```

`build` and `sign` must pass; `publish` and `feed` are skipped. The signed
files are kept as the run's `desktop-dmg` and `desktop-updater-signed`
artifacts for 7 days.

## Making a release

```bash
git fetch origin && git tag vX.Y.Z origin/main && git push origin vX.Y.Z
```

That is all. About 10 minutes later the CLI release exists; about 20–30
minutes later the dmg, the updater files and the feed are updated, and
installed apps see the update on their next check. Watch it with
`gh run list -R $R --workflow desktop-release.yml --limit 1`.

### Re-running a failed desktop release

Every upload uses `--clobber` and the feed is written last, so re-running is
safe. Re-run the failed run from its page (*Re-run failed jobs*), or rebuild
the release from current `main`'s workflow:

```bash
gh workflow run desktop-release.yml -R $R --ref main -f tag=vX.Y.Z
```

(The app is always built from the tag's commit; `--ref main` only selects the
workflow definition.)

### Rollback

If a desktop release is bad, point the feed back to the previous good release.
This stops new installs from updating to it; apps that already updated stay
on it until a newer release ships (the updater only installs newer versions):

```bash
gh workflow run desktop-feed.yml -R $R --ref main -f tag=v<previous good> -f force=true
```

Then fix, and tag a new patch release (`vX.Y.Z+1`); the feed moves forward
again automatically. To check what the feed serves:

```bash
curl -sL https://github.com/$R/releases/download/desktop-latest/latest-desktop.json | jq .version
```

## Key rotation

Installed apps trust only the public key compiled into them. To rotate:

1. Generate a new key pair (step 1, new file names).
2. Ship one last release signed with the **old** key whose build has the
   **new** public key (`gh variable set TAURI_UPDATER_PUBKEY` with the new
   `.pub` before tagging; keep the old secrets).
3. After that release is published, replace both secrets with the new private
   key and password. Later releases are signed with the new key.

If the old private key is lost, step 2 is impossible: users must download and
install the new dmg by hand.

## Troubleshooting

| Symptom | Cause |
|---|---|
| Desktop Release did not start after a tag | Release failed (the desktop runs only after it succeeds), or the tag is not `vX.Y.Z`. |
| `build` warns "No updater archive (TAURI_UPDATER_PUBKEY unset)" | The repository variable is missing; the release gets the dmg only and the feed is unchanged. |
| `sign` fails "TAURI_SIGNING_PRIVATE_KEY is not set" | The secret is missing in the `desktop-release` environment (or was set at repository level). |
| `sign` fails "incorrect updater private key password" | `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` does not match the key. |
| Run rejected by the environment | It was started from a ref other than `main`. |
| `publish` fails "release vX.Y.Z does not exist" | A manual run named a tag that Release has not published. |
| `feed` says the feed serves a newer version | Expected for a patch on an older line; use `force` only to roll back. |
| Pushing a `v*` tag is rejected | Only admins and maintainers may create release tags (ruleset *release tags*). |
