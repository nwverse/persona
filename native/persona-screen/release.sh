#!/usr/bin/env bash
# Release build of persona-screen for Windows, for scripts/release/publish.sh.
#
#   native/persona-screen/release.sh <out dir> [<os>/<arch> ...]
#
# Writes <out dir>/persona-screen-windows-amd64.exe. It needs cargo, the Rust target x86_64-pc-windows-gnu and the
# mingw-w64 linker (x86_64-w64-mingw32-gcc). A platform this computer cannot build is skipped with a "note:" line and
# the script exits 0: a release never waits for a missing helper toolchain. The last line is
# "SCREEN-RELEASE: <n> built, <m> skipped". Exits 1 only when a build that could run failed.
#
# Paths of this computer (the home directory, the checkout) are cut from the binary's panic locations
# (--remap-path-prefix), so it carries nothing private (scripts/release/check_bundle_privacy.py).
set -uo pipefail

main() {
  local out="${1:?usage: release.sh <out dir> [<os>/<arch> ...]}"
  shift
  local dir
  dir="$(cd "$(dirname "$0")" && pwd)"
  mkdir -p "$out" || return 1
  out="$(cd "$out" && pwd)"
  PATH="${HOME:+$HOME/.cargo/bin:}$PATH"
  local platforms=("$@")
  [ ${#platforms[@]} -gt 0 ] || platforms=(windows/amd64)
  local built=0 skipped=0 failed=0 p
  for p in "${platforms[@]}"; do
    build_one "$dir" "$out" "$p"
    case $? in
      0) built=$((built + 1)) ;;
      2) skipped=$((skipped + 1)) ;;
      *) failed=$((failed + 1)) ;;
    esac
  done
  local summary="SCREEN-RELEASE: $built built, $skipped skipped"
  [ "$failed" -gt 0 ] && summary+=", $failed failed"
  echo "$summary"
  [ "$failed" -eq 0 ]
}

# build_one <crate dir> <out dir> <os>/<arch>: 0 built, 2 skipped (this computer cannot), 1 failed.
build_one() {
  local dir="$1" out="$2" os="${3%/*}" arch="${3#*/}" target log repo sysroot target_dir remap
  if [ "$os" != windows ] || [ "$arch" != amd64 ]; then
    echo "note: persona-screen $os/$arch: no build (Windows amd64 only)"
    return 2
  fi
  if ! command -v cargo >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: no Rust toolchain here (install rustup)"
    return 2
  fi
  if ! command -v rustc >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: no Rust compiler here (install rustup)"
    return 2
  fi
  target=x86_64-pc-windows-gnu
  # The target is installed when its standard library is in the sysroot; that holds with or without rustup.
  sysroot="$(rustc --print sysroot 2>/dev/null)"
  if [ -z "$sysroot" ] || [ ! -d "$sysroot/lib/rustlib/$target" ]; then
    echo "note: persona-screen $os/$arch: the Rust target $target isn't installed (rustup target add $target)"
    return 2
  fi
  if ! command -v x86_64-w64-mingw32-gcc >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: needs the mingw-w64 linker x86_64-w64-mingw32-gcc"
    return 2
  fi
  repo="$(cd "$dir/../.." && pwd -P)"
  # rustc keeps the last matching remap, so the checkout is remapped after (and wins over) the home directory.
  remap="--remap-path-prefix=$repo=."
  [ -z "${HOME:-}" ] || remap="--remap-path-prefix=$HOME=~ $remap"
  # cargo reads a relative CARGO_TARGET_DIR against the crate directory; make it absolute so the copy agrees.
  target_dir="${CARGO_TARGET_DIR:-$dir/target}"
  case "$target_dir" in
    /*) ;;
    *) target_dir="$dir/$target_dir" ;;
  esac
  # The build's output stays out of <out dir>: the release scans everything there for private values.
  log="${TMPDIR:-/tmp}/persona-screen-$os-$arch-$$.log"
  if ! (cd "$dir" && RUSTFLAGS="${RUSTFLAGS:-} $remap -C target-feature=+crt-static" \
      CARGO_TARGET_DIR="$target_dir" CARGO_TERM_QUIET=true \
      cargo build --locked --release --target "$target" >"$log" 2>&1); then
    echo "persona-screen $os/$arch: FAILED (see $log)"
    return 1
  fi
  rm -f "$log"
  cp "$target_dir/$target/release/persona-screen.exe" "$out/persona-screen-windows-amd64.exe" || return 1
  chmod 755 "$out/persona-screen-windows-amd64.exe"
  echo "persona-screen $os/$arch: built"
  return 0
}

main "$@"
