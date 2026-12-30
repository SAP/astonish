# Releasing Astonish Desktop

How the macOS desktop app is released, and the one-time GitHub setup it needs.
The design behind it (three jobs, the update feed) is in
[`docs/architecture/desktop-app.md`](../docs/architecture/desktop-app.md)
("macOS beta").

## How a release flows

```
tag desktop-v<version> ──► Desktop Release workflow (.github/workflows/desktop-release.yml)
   build   (macOS, no secrets)        dmg + UNSIGNED Astonish.app.tar.gz  ──► artifacts
   sign    (env desktop-release,      waits for a reviewer; fresh runner, no checkout,
            the only job with the     pinned @tauri-apps/cli --ignore-scripts; signs and
            signing key)              writes latest-desktop.json            ──► artifacts
   publish (contents: write)          DRAFT prerelease desktop-v<version>, --latest=false
you publish the draft ──► Desktop Update Feed workflow (.github/workflows/desktop-feed.yml)
                          copies latest-desktop.json to the fixed `desktop-latest` release
installed apps read  https://github.com/SAP/astonish/releases/download/desktop-latest/latest-desktop.json
```

Desktop releases are **prereleases and never "latest"**: the repository's
latest release is the CLI release that `install.sh`, the CLI update check and
the router-weights download use.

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

### 2. Protected environment `desktop-release`

Required reviewers, and deployments only from `main` and `desktop-v*` tags:

```bash
R=SAP/astonish
ME=$(gh api user --jq .id)          # or the id of each reviewer
gh api -X PUT repos/$R/environments/desktop-release --input - <<EOF
{"wait_timer":0,"prevent_self_review":false,
 "reviewers":[{"type":"User","id":$ME}],
 "deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}
EOF
gh api -X POST repos/$R/environments/desktop-release/deployment-branch-policies -f name=main -f type=branch
gh api -X POST repos/$R/environments/desktop-release/deployment-branch-policies -f name='desktop-v*' -f type=tag
```

Add more reviewers (users `{"type":"User","id":N}` or teams
`{"type":"Team","id":N}`) by repeating the `PUT` with the full list. With two
or more reviewers, consider `"prevent_self_review": true`.

### 3. Secrets (environment) and public key (repository variable)

```bash
gh secret set TAURI_SIGNING_PRIVATE_KEY          -R $R --env desktop-release < ~/.tauri/astonish-desktop.key
gh secret set TAURI_SIGNING_PRIVATE_KEY_PASSWORD -R $R --env desktop-release < ~/.tauri/astonish-desktop.key.password
gh variable set TAURI_UPDATER_PUBKEY -R $R < ~/.tauri/astonish-desktop.key.pub
```

- The two secrets are **environment** secrets: only the `sign` job runs in
  `desktop-release`, and only after a reviewer approves.
- `TAURI_UPDATER_PUBKEY` is a **repository** variable: the `build` job (not
  in the environment) compiles it into the app. Without it the build disables
  updates and releases only the dmg.

### 4. Check the setup

```bash
gh api repos/$R/environments/desktop-release \
  --jq '{rules:[.protection_rules[]|{type,reviewers:[.reviewers[]?.reviewer.login]}]}'
gh api repos/$R/environments/desktop-release/deployment-branch-policies \
  --jq '[.branch_policies[]|"\(.type):\(.name)"]'   # ["branch:main","tag:desktop-v*"]
gh secret list -R $R --env desktop-release           # both TAURI_SIGNING_* names
gh secret list -R $R | grep -i tauri                 # must print nothing
gh variable get TAURI_UPDATER_PUBKEY -R $R           # equals ~/.tauri/astonish-desktop.key.pub
```

### 5. Dry run

Run the workflow once from `main` to prove all three jobs:

```bash
gh workflow run desktop-release.yml -R $R --ref main
gh run watch -R $R "$(gh run list -R $R --workflow desktop-release.yml --limit 1 --json databaseId --jq '.[0].databaseId')"
```

Approve the **sign** job when it waits (run page → *Review deployments*). The
draft prerelease `desktop-v<version>` must contain the dmg,
`Astonish.app.tar.gz`, `Astonish.app.tar.gz.sig` and `latest-desktop.json`.
**Delete the draft** afterwards (do not publish a dry run: publishing updates
the feed installed apps read):

```bash
gh release delete desktop-v<version> -R $R --yes   # removes the draft only; no tag was pushed
```

## Making a release

1. Set the new version in all four places (the build fails if they differ,
   `desktop/scripts/check-version.sh`): `web/package.json`,
   `desktop/package.json`, `desktop/src-tauri/tauri.conf.json`,
   `desktop/src-tauri/Cargo.toml`. Merge that change to `main`.
2. Tag and push:
   ```bash
   git fetch origin && git tag desktop-v<version> origin/main && git push origin desktop-v<version>
   ```
3. Approve the **sign** job when the run waits for review.
4. Check the draft release, then **Publish release**. Keep *Set as a pre-release*
   checked and *Set as the latest release* **unchecked**. Publishing runs the
   *Desktop Update Feed* workflow, which updates `desktop-latest`; installed apps
   see the update on their next check.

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
| `build` warns "No updater archive (TAURI_UPDATER_PUBKEY unset)" | The repository variable is missing; the release has the dmg only. |
| `sign` stays "Waiting" | A reviewer must approve it on the run page. |
| `sign` fails "TAURI_SIGNING_PRIVATE_KEY is not set" | The secret is missing in the `desktop-release` environment (or was set at repository level). |
| `sign` fails "incorrect updater private key password" | `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` does not match the key. |
| Run rejected by the environment | It was started from a ref other than `main` or a `desktop-v*` tag. |
| "Tag … does not match tauri.conf.json version" | The pushed tag and the version in the four files differ. |
| Installed apps do not see the update | The draft was not published, or `desktop-feed.yml` failed (check its run). |
