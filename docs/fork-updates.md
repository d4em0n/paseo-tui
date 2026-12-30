# Updating the fork

`paseo-tui update` follows the latest eligible build of **d4em0n/paseo-tui
main**, not the upstream project. `paseo-tui update --check` reports eligibility
without downloading/installing a binary. A new main commit may still be
building; the updater then uses the latest unexpired eligible main artifact,
and explicitly refuses to downgrade a newer installed fork build. It also
refuses to switch to a divergent history automatically.

An eligible platform has successful bridge tests, security lint (including
govulncheck), package compilation/upload, and the corresponding native test job
for Linux, Windows or macOS. If a different platform runner is cancelled or
still queued, the CLI reports its platform gates and the aggregate workflow
status separately. The artifact must belong to a push of main in this exact
fork, match the full commit and workflow run, be unexpired, and be produced
during the successful cross-build job. PR and feature-branch artifacts are not
update candidates. CI artifacts are retained for 14 days; an expired last build
requires a new CI run.

## macOS development cross-build (explicit opt-in)

If GitHub cannot allocate its native macOS runner, check eligibility with
`paseo-tui update --allow-cross-built --check`, then omit `--check` to
install. This macOS-only development policy requires all shared checks,
successful native Linux tests, successful compilation of both Darwin test
executables on Ubuntu (without running them), and real authenticated artifact
download/verification. The macOS job must be uniquely identified, unallocated,
and either waiting in the queue or cancelled before any steps ran. A failed,
started, missing, or ambiguous macOS job never qualifies. The installer
rechecks the job policy immediately before replacement, after verifying the
download; it stops if native CI eligibility changed during the download.

This is not a native-tested build. The option applies only to the explicit
command, never to background notices, default updates or signed stable
releases. The default updater and stable release gate still require native
macOS tests.

GitHub's artifact ZIP endpoint requires authentication, even for a public
repository. Public metadata checks need no credentials. On the first actual
download, if GitHub rejects anonymous access, authenticate once using:

```sh
gh auth login --hostname github.com
paseo-tui update
```

Alternatively set a GitHub token with read-only Actions access in the shell's
`GH_TOKEN` (or `GITHUB_TOKEN`). The updater uses `gh auth token` only if needed;
it never stores or logs the token or sends it to redirected download storage.
The fetched ZIP is checked against GitHub's SHA-256 artifact digest, the selected
platform archive is checked against SHA256SUMS, and the Go executable's source
revision, clean-build metadata, operating system and architecture must match.
CI artifacts are not signed stable releases.

The executable is replaced by a complete same-directory rename, not a copy over
a running inode. If installed manually in protected root-owned
`/usr/local/bin/paseo-tui`, the updater may prompt for sudo *after* verifying
the download, solely to install the verified bytes via a root-created sibling
temporary file and rename. Networking and GitHub credentials stay with the
ordinary user. No sudo is needed for a user-owned installation. Package-manager
owned binaries are never overwritten. On Windows, if the running executable
cannot be renamed, close other sessions and try again; the old executable is
preserved on failure.

## Stable release channel

`paseo-tui update --stable` follows only signed stable releases of the fork. The
fork currently has no configured trust anchor. It will refuse to install a stable
release until a fork-specific Ed25519 public key is committed to
`keys/fork-release.pub.pem` (the client embeds it) and the matching private key is
securely configured as the release environment's `RELEASE_SIGNING_KEY` secret.
Never commit the private key, reuse the upstream key, or disable signature
verification. The release workflow checks the fork key before building, signs
checksums.txt and verifies against that same public key; upstream Homebrew,
Scoop and AUR publishing/verification are disabled in the fork. Stable releases
require full CI, not merely a platform gate. No release tag or private signing
key is created by CI self-update setup.
