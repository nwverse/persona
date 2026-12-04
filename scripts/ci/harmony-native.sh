#!/usr/bin/env bash
# Single-entrypoint verification gate for HarmonyOS native, ArkTS, host, and Python checks.
set -euo pipefail

source "$(dirname "$0")/common.sh"

HOST_ONLY=0
WITH_RUST="auto"
BUILD_RELEASE=0
SKIP_HAP=0
RUN_EMULATORS=0
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: scripts/ci/harmony-native.sh [options]

Options:
  --host-only      Run host Node, domain, Python, and privacy checks without HAP builds
  --with-rust      Ensure native/app-core host_replay binary if PERSONA_CORE_HOST_REPLAY is unset
  --without-rust   Skip Rust host_replay build even when cargo is installed
  --skip-rust      Alias for --without-rust
  --release        Also build unsigned Release HAP via hvigorw
  --skip-hap       Skip hvigorw HAP builds (useful on Linux or non-DevEco hosts)
  --emulators      Run optional emulator tri-device smoke hook on a Studio runner
  --dry-run        Print planned stages and discovered toolchains without executing heavy steps
  -h, --help       Show this help message
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --host-only)
      HOST_ONLY=1
      SKIP_HAP=1
      ;;
    --with-rust)
      WITH_RUST="1"
      ;;
    --without-rust|--skip-rust)
      WITH_RUST="0"
      ;;
    --release)
      BUILD_RELEASE=1
      ;;
    --skip-hap)
      SKIP_HAP=1
      ;;
    --emulators)
      RUN_EMULATORS=1
      ;;
    --dry-run)
      DRY_RUN=1
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'harmony-native: FAIL unknown option: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

if [ "$HOST_ONLY" -eq 1 ]; then
  SKIP_HAP=1
  RUN_EMULATORS=0
fi

prepend_path_if_dir() {
  local dir="$1"
  [ -d "$dir" ] || return 0
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) PATH="$dir:$PATH" ;;
  esac
}

discover_deveco_toolchain() {
  local deveco_contents="${DEVECO_APP_CONTENTS:-/Applications/DevEco-Studio.app/Contents}"

  if [ -z "${DEVECO_SDK_HOME:-}" ] && [ -d "$deveco_contents/sdk" ]; then
    export DEVECO_SDK_HOME="$deveco_contents/sdk"
  fi
  if [ -z "${JAVA_HOME:-}" ] && [ -d "$deveco_contents/jbr/Contents/Home" ]; then
    export JAVA_HOME="$deveco_contents/jbr/Contents/Home"
  fi

  prepend_path_if_dir "$deveco_contents/tools/node/bin"
  prepend_path_if_dir "$deveco_contents/tools/ohpm/bin"
  prepend_path_if_dir "$deveco_contents/tools/hvigor/bin"
  if [ -n "${DEVECO_SDK_HOME:-}" ]; then
    prepend_path_if_dir "$DEVECO_SDK_HOME/default/openharmony/toolchains"
    if [ -z "${OHOS_SDK_NATIVE:-}" ] && [ -d "$DEVECO_SDK_HOME/default/openharmony/native" ]; then
      export OHOS_SDK_NATIVE="$DEVECO_SDK_HOME/default/openharmony/native"
    fi
  fi
  export PATH
}

run_step() {
  local label="$1"
  local timeout_sec="$2"
  shift 2
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] %s (%ss):' "$label" "$timeout_sec"
    local arg
    for arg in "$@"; do
      printf ' %q' "${arg#$CI_ROOT/}"
    done
    printf '\n'
    return 0
  fi
  ci_run "$label" "$timeout_sec" "$@"
}

run_in_dir_step() {
  local dir="$1"
  local label="$2"
  local timeout_sec="$3"
  shift 3
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] %s (%ss, cwd=%s):' "$label" "$timeout_sec" "${dir#$CI_ROOT/}"
    local arg
    for arg in "$@"; do
      printf ' %q' "${arg#$CI_ROOT/}"
    done
    printf '\n'
    return 0
  fi
  (
    cd "$dir"
    ci_run "$label" "$timeout_sec" "$@"
  )
}

resolve_yaml_python() {
  if python3 -c "import yaml" >/dev/null 2>&1; then
    YAML_PYTHON=(python3)
  elif command -v uv >/dev/null 2>&1; then
    YAML_PYTHON=(uv run --with pyyaml python3)
  elif [ "$DRY_RUN" -eq 1 ]; then
    YAML_PYTHON=(python3)
  else
    printf 'harmony-native: FAIL PyYAML (or uv) is required for cross_client_tracking.py\n' >&2
    return 1
  fi
}

ensure_host_replay() {
  if [ -n "${PERSONA_CORE_HOST_REPLAY:-}" ]; then
    if [ "$DRY_RUN" -eq 0 ] && [ ! -x "$PERSONA_CORE_HOST_REPLAY" ]; then
      printf 'harmony-native: FAIL PERSONA_CORE_HOST_REPLAY is not executable: %s\n' "$PERSONA_CORE_HOST_REPLAY" >&2
      return 1
    fi
    if [ "$DRY_RUN" -eq 1 ]; then
      printf '[dry-run] Using prebuilt PERSONA_CORE_HOST_REPLAY=%s\n' "$PERSONA_CORE_HOST_REPLAY"
    fi
    return 0
  fi

  local want_rust="$WITH_RUST"
  if [ "$want_rust" = "auto" ]; then
    if command -v cargo >/dev/null 2>&1; then
      want_rust="1"
    else
      want_rust="0"
    fi
  fi

  if [ "$want_rust" = "1" ]; then
    if [ "$DRY_RUN" -eq 0 ]; then
      if ! command -v cargo >/dev/null 2>&1; then
        printf 'harmony-native: FAIL --with-rust requested but cargo is not available\n' >&2
        return 1
      fi
      ci_rust_toolchain
    fi
    run_in_dir_step "$CI_ROOT/native/app-core" 'ArkTS host replay helper' 600 \
      cargo build --locked -p persona-core-ohos --example host_replay
    local target_dir="${CARGO_TARGET_DIR:-$CI_ROOT/native/app-core/target}"
    export PERSONA_CORE_HOST_REPLAY="$target_dir/debug/examples/host_replay"
    if [ "$DRY_RUN" -eq 1 ]; then
      printf '[dry-run] Export PERSONA_CORE_HOST_REPLAY=%s\n' "${PERSONA_CORE_HOST_REPLAY#$CI_ROOT/}"
    fi
  else
    if [ "$DRY_RUN" -eq 1 ]; then
      printf '[dry-run] Skipping Rust host_replay build (cargo absent or disabled)\n'
    else
      printf 'harmony-native: note: PERSONA_CORE_HOST_REPLAY unset and Rust helper skipped\n'
    fi
  fi
}

run_hvigor_build() {
  local mode="$1"
  local label="$2"
  local cxx_dir="$CI_ROOT/harmony/entry/.cxx"
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] Clean CMake cache: rm -rf harmony/entry/.cxx\n'
  else
    rm -rf "$cxx_dir"
  fi
  run_in_dir_step "$CI_ROOT/harmony" "$label" 1200 \
    hvigorw --no-daemon assembleHap -p product=default -p "buildMode=$mode" --no-parallel
}

ensure_ohpm_deps() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] HarmonyOS OHPM install (cwd=harmony): ohpm install\n'
    printf '[dry-run] HarmonyOS entry OHPM install (cwd=harmony/entry): ohpm install\n'
    return 0
  fi
  if command -v ohpm >/dev/null 2>&1; then
    run_in_dir_step "$CI_ROOT/harmony" 'HarmonyOS OHPM install' 300 ohpm install
    run_in_dir_step "$CI_ROOT/harmony/entry" 'HarmonyOS entry OHPM install' 300 ohpm install
  fi
}

run_emulator_smoke() {
  if [ -n "${HARMONY_EMULATOR_SMOKE_CMD:-}" ]; then
    run_step 'HarmonyOS emulator tri-device smoke' 900 bash -c "$HARMONY_EMULATOR_SMOKE_CMD"
    return
  fi

  if [ -x "$CI_ROOT/harmony/scripts/emulator-smoke.sh" ]; then
    run_step 'HarmonyOS emulator tri-device smoke' 900 bash "$CI_ROOT/harmony/scripts/emulator-smoke.sh"
    return
  fi

  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] HarmonyOS emulator tri-device smoke: hdc list targets\n'
    return 0
  fi

  if ! command -v hdc >/dev/null 2>&1; then
    printf 'harmony-native: FAIL --emulators requested but hdc was not found\n' >&2
    return 1
  fi
  local targets
  targets="$(hdc list targets 2>/dev/null | tr -d '\r' | sed '/^$/d;/^\[Empty\]$/d')"
  if [ -z "$targets" ]; then
    printf 'harmony-native: FAIL --emulators requested but no HarmonyOS emulator/device targets are online\n' >&2
    return 1
  fi
  printf 'harmony-native: online hdc targets:\n%s\n' "$targets"
}

discover_deveco_toolchain

if [ "$DRY_RUN" -eq 1 ]; then
  printf '[dry-run] Mode: host_only=%s skip_hap=%s release=%s emulators=%s with_rust=%s\n' \
    "$HOST_ONLY" "$SKIP_HAP" "$BUILD_RELEASE" "$RUN_EMULATORS" "$WITH_RUST"
  printf '[dry-run] DEVECO_SDK_HOME=%s\n' "${DEVECO_SDK_HOME:-<unset>}"
  printf '[dry-run] JAVA_HOME=%s\n' "${JAVA_HOME:-<unset>}"
  printf '[dry-run] node=%s\n' "$(command -v node 2>/dev/null || echo '<unset>')"
  if [ "$SKIP_HAP" -eq 0 ]; then
    printf '[dry-run] hvigorw=%s\n' "$(command -v hvigorw 2>/dev/null || echo '<unset>')"
  fi
fi

ensure_host_replay

if [ "$DRY_RUN" -eq 0 ] && ! command -v node >/dev/null 2>&1; then
  printf 'harmony-native: FAIL node is required\n' >&2
  exit 1
fi

shopt -s nullglob
HOST_TEST_FILES=(
  "$CI_ROOT"/harmony/tests/*.test.mjs
  "$CI_ROOT"/harmony/tests/core-host/*.test.mjs
  "$CI_ROOT"/harmony/tests/domain/*.test.mjs
)
shopt -u nullglob

if [ "${#HOST_TEST_FILES[@]}" -eq 0 ]; then
  printf 'harmony-native: FAIL no HarmonyOS host test files found\n' >&2
  exit 1
fi

run_step 'HarmonyOS Node host tests' 900 \
  node --test --test-timeout=60000 "${HOST_TEST_FILES[@]}"

run_step 'HarmonyOS domain fixture suite' 300 \
  node "$CI_ROOT/harmony/tests/run-domain.mjs"

PYTHON_SUITES=(
  scripts/test/test_wire_schema.py
  scripts/test/test_locale_set_parity.py
  scripts/test/test_path_case.py
  scripts/test/test_harmony_core.py
  scripts/test/test_doc_paths.py
  scripts/test/test_doc_go_paths.py
  scripts/test/test_doc_sections.py
  scripts/test/test_doc_wire.py
  scripts/test/test_repo_doc_links.py
)

for suite in "${PYTHON_SUITES[@]}"; do
  run_step "Python suite ($suite)" 300 python3 -B -m unittest -q "$suite"
done

resolve_yaml_python
run_step 'Cross-client tracking check' 120 "${YAML_PYTHON[@]}" scripts/ci/cross_client_tracking.py --check

run_step 'Repository privacy check' 300 python3 scripts/privacy_check.py

if [ "$SKIP_HAP" -eq 0 ]; then
  if [ "$DRY_RUN" -eq 0 ]; then
    if [ -z "${DEVECO_SDK_HOME:-}" ] || [ ! -d "$DEVECO_SDK_HOME" ]; then
      printf 'harmony-native: FAIL DEVECO_SDK_HOME not found (set DEVECO_SDK_HOME or install DevEco Studio)\n' >&2
      exit 1
    fi
    if [ -z "${JAVA_HOME:-}" ] || [ ! -d "$JAVA_HOME" ]; then
      printf 'harmony-native: FAIL JAVA_HOME not found (set JAVA_HOME or install DevEco Studio)\n' >&2
      exit 1
    fi
    if ! command -v hvigorw >/dev/null 2>&1; then
      printf 'harmony-native: FAIL hvigorw not found on PATH (pass --skip-hap for host-only checks)\n' >&2
      exit 1
    fi
  fi

  ensure_ohpm_deps
  run_hvigor_build debug 'HarmonyOS Debug HAP build'

  if [ "$BUILD_RELEASE" -eq 1 ]; then
    run_hvigor_build release 'HarmonyOS unsigned Release HAP build'
  fi
fi

if [ "$RUN_EMULATORS" -eq 1 ]; then
  run_emulator_smoke
fi

printf 'harmony-native: PASS\n'
