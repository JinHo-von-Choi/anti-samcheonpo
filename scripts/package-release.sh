#!/bin/sh
# Build and verify a native release candidate locally. No publishing/network API.
set -eu
if [ "$#" -ne 2 ]; then
  echo 'usage: sh scripts/package-release.sh VERSION NEW_OUTPUT_DIRECTORY' >&2
  exit 2
fi
release_version=$1
release_output=$2
if ! git diff --quiet HEAD --; then
  echo 'release source tree differs from HEAD' >&2
  git diff --name-status HEAD -- >&2
  exit 1
fi
case "$release_version" in ''|*[!A-Za-z0-9._-]*) echo 'invalid version' >&2; exit 2;; esac
if [ "${#release_version}" -gt 64 ]; then echo 'version too long' >&2; exit 2; fi
release_os=$(go env GOOS)
release_arch=$(go env GOARCH)
case "$release_os/$release_arch" in linux/amd64|linux/arm64|darwin/amd64|darwin/arm64|windows/amd64|windows/arm64) ;; *) echo 'unsupported release target' >&2; exit 2;; esac
if [ "$release_os" != "$(go env GOHOSTOS)" ] || [ "$release_arch" != "$(go env GOHOSTARCH)" ]; then
  echo 'native execution verification required; cross-build alone is not a release gate' >&2
  exit 2
fi
# a native Windows program cannot resolve the MSYS form (/tmp/...) of a path
if command -v cygpath >/dev/null 2>&1; then
  release_output=$(cygpath -m "$release_output")
fi
case "$release_output" in /*|[A-Za-z]:*) ;; *) release_output="$(pwd)/$release_output";; esac
release_exe=$(go env GOEXE)
# Refuse to overwrite any existing output directory.
mkdir "$release_output"
release_stage="$release_output/package"
mkdir "$release_stage"
release_ldflags="-s -w -X github.com/JinHo-von-Choi/anti-samcheonpo/internal/cli.Version=$release_version -X github.com/JinHo-von-Choi/anti-samcheonpo/internal/hookclient.Version=$release_version"
CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags "$release_ldflags" -o "$release_stage/samcheonpo$release_exe" ./cmd/samcheonpo
# The hook transport: the Rust build on unix, the Go build on Windows and
# wherever the Rust toolchain is missing. Both satisfy the same contract
# (internal/hookclient/contract_cases.json), so the installed sibling works
# either way. The Rust transport cannot be built for Windows yet: the
# standard library still keeps the unix socket type there behind an
# unstable feature.
hook_impl=go
if [ "$release_os" != "windows" ] && command -v cargo >/dev/null 2>&1; then
  hook_impl=rust
  SAMCHEONPO_VERSION="$release_version" cargo build --release --locked --manifest-path crates/samcheonpo-hook/Cargo.toml
  # the workspace keeps the build output at the repository root
  cp target/release/samcheonpo-hook "$release_stage/samcheonpo-hook$release_exe"
else
  if [ "$release_os" != "windows" ]; then
    printf 'cargo를 찾을 수 없어 Go 훅으로 패키징한다\n' >&2
  fi
  CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags "$release_ldflags" -o "$release_stage/samcheonpo-hook$release_exe" ./cmd/samcheonpo-hook
fi
test "$("$release_stage/samcheonpo-hook$release_exe" --version)" = "$release_version"
test "$("$release_stage/samcheonpo$release_exe" --version)" = "samcheonpo version $release_version"
SAMCHEONPO_SMOKE_BIN="$release_stage/samcheonpo$release_exe" go test ./internal/install -run '^TestCleanEnvironmentBinarySmoke$' -count=1
mkdir "$release_stage/dependencies"
(
  cd "$release_stage"
  go version -m "samcheonpo$release_exe" > dependencies/samcheonpo.go.txt
)
if [ "$hook_impl" = "rust" ]; then
  cp Cargo.lock "$release_stage/dependencies/Cargo.lock"
else
  (
    cd "$release_stage"
    go version -m "samcheonpo-hook$release_exe" > dependencies/samcheonpo-hook.go.txt
  )
fi
cp LICENSE README.md README.en.md docs/getting-started.md docs/support-matrix.md "$release_stage/"
cp CHANGELOG.md "$release_stage/"
# Include the SDK integration and preserve documented relative links. Only
# tracked files are distributed; local plans and caches stay on the host.
git ls-files docs plugins/deepagents | while IFS= read -r release_doc; do
  mkdir -p "$release_stage/$(dirname "$release_doc")"
  cp "$release_doc" "$release_stage/$release_doc"
done
{
  printf 'version=%s\nos=%s\narch=%s\n' "$release_version" "$release_os" "$release_arch"
  printf 'commit=%s\n' "$(git rev-parse --verify HEAD)"
  printf 'toolchain=%s\n' "$(go version)"
  printf 'hook_transport=%s\n' "$hook_impl"
  if [ "$hook_impl" = "rust" ]; then printf 'hook_toolchain=%s\n' "$(cargo --version)"; fi
  if git diff --quiet HEAD --; then
    printf 'tracked_worktree=clean\n'
  else
    echo 'release sources changed during verification' >&2
    git diff --name-status HEAD -- >&2
    exit 1
  fi
  printf 'verification=native install/uninstall, offline audit, basic hook smoke\n'
  printf 'publication=not performed\n'
} > "$release_stage/BUILD.txt"
release_name="samcheonpo_${release_version}_${release_os}_${release_arch}.tar.gz"
# relative paths only: GNU tar reads "C:/..." as host:path
(
  cd "$release_output"
  tar -czf "$release_name" -C package "samcheonpo$release_exe" "samcheonpo-hook$release_exe" LICENSE README.md README.en.md CHANGELOG.md getting-started.md support-matrix.md docs plugins BUILD.txt dependencies
)
(
  cd "$release_output"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$release_name" > SHA256SUMS
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 "$release_name" > SHA256SUMS
    shasum -a 256 -c SHA256SUMS
  fi
)
printf 'release candidate only: %s\n' "$release_output/$release_name"
