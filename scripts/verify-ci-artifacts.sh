#!/usr/bin/env sh
# Verify the same CI metadata that the updater requires, before uploading.
# The optional platform list is for local portability checks. CI invokes the
# script with only its full commit SHA and always checks all six archives.
set -eu
sha=${1:?usage: verify-ci-artifacts.sh FULL_SHA [GOOS/GOARCH ...]}
shift
if [ "$#" -eq 0 ]; then
  set -- darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64
fi
if ! printf '%s' "$sha" | grep -Eq '^[0-9a-f]{40}$'; then
  echo "Invalid build commit" >&2; exit 1
fi
if [ "$(git rev-parse HEAD)" != "$sha" ]; then
  echo "Build checkout does not match the requested commit" >&2; exit 1
fi
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT HUP INT TERM
cd dist/ci
for platform do
  goos=${platform%/*}
  goarch=${platform#*/}
  case "$goos/$goarch" in
    linux/amd64|linux/arm64|darwin/amd64|darwin/arm64|windows/amd64|windows/arm64) ;;
    *) echo "Unknown platform $platform" >&2; exit 1 ;;
  esac
  base=paseo-tui_${goos}_${goarch}
  if [ "$goos" = windows ]; then
    archive=$base.zip
    unzip -p "$archive" "$base/paseo-tui.exe" > "$scratch/binary"
  else
    archive=$base.tar.gz
    tar -xOzf "$archive" "$base/paseo-tui" > "$scratch/binary"
  fi
  # The manifest must contain exactly one matching ordinary SHA-256 entry.
  checksum=$(awk -v file="$archive" '$2==file {if (seen++) exit 1; print $1} END {if (!seen) exit 1}' SHA256SUMS)
  if ! printf '%s' "$checksum" | grep -Eq '^[0-9a-f]{64}$'; then
    echo "Invalid manifest digest for $archive" >&2; exit 1
  fi
  printf '%s  %s\n' "$checksum" "$archive" | sha256sum -c --strict -
  go version -m "$scratch/binary" > "$scratch/buildinfo"
  if ! awk -v sha="$sha" -v goos="$goos" -v goarch="$goarch" '
    $1=="path"  && $2=="github.com/emielvangoor/paseo-tui" {pathOK++}
    $1=="build" && $2=="GOOS=" goos {osOK++}
    $1=="build" && $2=="GOARCH=" goarch {archOK++}
    $1=="build" && $2=="vcs=git" {gitOK++}
    $1=="build" && $2=="vcs.revision=" sha {commitOK++}
    $1=="build" && $2=="vcs.modified=false" {cleanOK++}
    $1=="build" && $2=="-buildmode=exe" {exeOK++}
    END {exit !(pathOK==1 && osOK==1 && archOK==1 && gitOK==1 && commitOK==1 && cleanOK==1 && exeOK==1)}
  ' "$scratch/buildinfo"; then
    echo "Invalid Go build metadata for $archive" >&2
    cat "$scratch/buildinfo" >&2
    exit 1
  fi
  echo "Verified $archive: exact clean commit $sha, $platform"
done
