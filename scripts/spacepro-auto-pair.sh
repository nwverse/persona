#!/usr/bin/env bash
# Zero-friction Persona auto-pairing for PICO Space Pro (PICO OS 6) over wireless/USB ADB.
# Binds loopback reverse tunnels (18660 HTTP + 18662 TLS), generates a short-lived pairing URI
# silently in-process via `persona-hub pair --android`, rewrites the endpoint to 127.0.0.1,
# and dispatches the auto-pair deep link to LaunchActivity without ever echoing secrets.

set -euo pipefail

APP_ID="${PERSONA_SPACEPRO_APP_ID:-com.example.persona.spacepro}"
ACTIVITY_CLASS="persona.spacepro.platform.LaunchActivity"
HTTP_PORT="${PERSONA_HUB_HTTP_PORT:-18660}"
TLS_PORT="${PERSONA_HUB_TLS_PORT:-18662}"
ADB_SERIAL="${ADB_SERIAL:-}"
HUB_BIN="${PERSONA_HUB_BIN:-}"
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: scripts/spacepro-auto-pair.sh [options]

Options:
  --serial <id>       ADB device serial (default: wireless 127.0.0.1:15555 if online, else sole device)
  --app-id <pkg>      Android applicationId (default: com.example.persona.spacepro)
  --http-port <port>  Local Persona Hub HTTP port (default: 18660)
  --tls-port <port>   Local Persona Hub TLS port (default: 18662)
  --hub-bin <path>    Path to persona-hub binary (default: ~/.persona/bin/persona-hub or PATH)
  --dry-run           Verify local Hub health, ADB target, and reverse tunnels without pairing
  -h, --help          Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --serial)
      ADB_SERIAL="${2:-}"
      shift 2
      ;;
    --app-id)
      APP_ID="${2:-}"
      shift 2
      ;;
    --http-port)
      HTTP_PORT="${2:-}"
      shift 2
      ;;
    --tls-port)
      TLS_PORT="${2:-}"
      shift 2
      ;;
    --hub-bin)
      HUB_BIN="${2:-}"
      shift 2
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

for port in "$HTTP_PORT" "$TLS_PORT"; do
  if ! [[ "$port" =~ ^[0-9]+$ ]] || (( port < 1 || port > 65535 )); then
    echo "error: invalid port: $port" >&2
    exit 2
  fi
done

if ! command -v adb >/dev/null 2>&1; then
  echo "error: adb not found in PATH" >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "error: python3 not found in PATH" >&2
  exit 1
fi

if [[ -z "$HUB_BIN" ]]; then
  if [[ -x "${HOME}/.persona/bin/persona-hub" ]]; then
    HUB_BIN="${HOME}/.persona/bin/persona-hub"
  elif command -v persona-hub >/dev/null 2>&1; then
    HUB_BIN="$(command -v persona-hub)"
  fi
fi

if [[ -z "$HUB_BIN" || ! -x "$HUB_BIN" ]]; then
  echo "error: persona-hub binary not found (checked ~/.persona/bin/persona-hub and PATH)" >&2
  exit 1
fi

resolve_adb_serial() {
  if [[ -n "$ADB_SERIAL" ]]; then
    echo "$ADB_SERIAL"
    return 0
  fi
  local devices
  devices="$(adb devices | awk 'NR>1 && $2=="device" {print $1}')"
  if echo "$devices" | grep -qx '127\.0\.0\.1:15555'; then
    echo "127.0.0.1:15555"
    return 0
  fi
  local count
  count="$(echo "$devices" | awk 'NF>0' | wc -l | tr -d ' ')"
  if [[ "$count" == "1" ]]; then
    echo "$devices" | awk 'NF>0 {print; exit}'
    return 0
  fi
  if [[ "$count" == "0" ]]; then
    echo "error: no online ADB device found (connect Space Pro wirelessly or via USB)" >&2
  else
    echo "error: multiple ADB devices online; specify --serial <id>:" >&2
    echo "$devices" >&2
  fi
  return 1
}

# 1. Verify local Mac Persona Hub is reachable over loopback and check local Agent runtime availability.
if ! curl -fsS --max-time 3 "http://127.0.0.1:${HTTP_PORT}/api/v1/health" >/dev/null 2>&1; then
  echo "error: local Persona Hub is not responding at http://127.0.0.1:${HTTP_PORT}/api/v1/health" >&2
  exit 1
fi
echo "[spacepro-auto-pair] local Persona Hub healthy on 127.0.0.1:${HTTP_PORT}"

detected_agents=()
for bin in claude codex agy herdr orca; do
  if command -v "$bin" >/dev/null 2>&1 || pgrep -x "$bin" >/dev/null 2>&1; then
    detected_agents+=("$bin")
  fi
done
if (( ${#detected_agents[@]} > 0 )); then
  echo "[spacepro-auto-pair] local Mac Agent runtimes detected: ${detected_agents[*]}"
else
  echo "[spacepro-auto-pair] note: no local Agent CLI detected on PATH (Hub sessions still sync automatically)"
fi

# 2. Resolve ADB target and bind loopback reverse tunnels for HTTP + TLS ports.
TARGET_SERIAL="$(resolve_adb_serial)"
echo "[spacepro-auto-pair] target ADB device: ${TARGET_SERIAL}"

adb -s "$TARGET_SERIAL" reverse "tcp:${HTTP_PORT}" "tcp:${HTTP_PORT}" >/dev/null
adb -s "$TARGET_SERIAL" reverse "tcp:${TLS_PORT}" "tcp:${TLS_PORT}" >/dev/null

REVERSE_LIST="$(adb -s "$TARGET_SERIAL" reverse --list)"
if ! echo "$REVERSE_LIST" | grep -q "tcp:${HTTP_PORT} tcp:${HTTP_PORT}"; then
  echo "error: failed to verify adb reverse tcp:${HTTP_PORT}" >&2
  exit 1
fi
if ! echo "$REVERSE_LIST" | grep -q "tcp:${TLS_PORT} tcp:${TLS_PORT}"; then
  echo "error: failed to verify adb reverse tcp:${TLS_PORT}" >&2
  exit 1
fi
echo "[spacepro-auto-pair] adb reverse verified for tcp:${HTTP_PORT} and tcp:${TLS_PORT}"

if [[ "$DRY_RUN" == "1" ]]; then
  echo "[spacepro-auto-pair] dry-run complete (no pairing token generated)"
  exit 0
fi

# 3. Generate short-lived pairing URI silently in-process, rewrite endpoint to 127.0.0.1, and launch Space Pro.
#    NEVER echo, log, or persist the pairing token, fingerprint, or raw am-start command output.
python3 - "$HUB_BIN" "$TARGET_SERIAL" "$APP_ID" "$ACTIVITY_CLASS" "$HTTP_PORT" "$TLS_PORT" <<'PY'
import re
import shlex
import subprocess
import sys
import urllib.parse

hub_bin, serial, app_id, activity_class, http_port, tls_port = sys.argv[1:7]

pair_proc = subprocess.run(
    [hub_bin, "pair", "--android"],
    capture_output=True,
    text=True,
    timeout=20,
    check=False,
)
if pair_proc.returncode != 0:
    sys.stderr.write(f"error: persona-hub pair --android failed (exit {pair_proc.returncode})\n")
    sys.exit(1)

matches = re.findall(r'persona://pair\?[^\s"\'<>]+', pair_proc.stdout)
if not matches:
    sys.stderr.write("error: could not locate persona://pair URI in persona-hub output\n")
    sys.exit(1)

parsed = urllib.parse.urlparse(matches[0])
qs = urllib.parse.parse_qs(parsed.query, keep_blank_values=False)

token = (qs.get("token") or [""])[0].strip()
hub_id = (qs.get("hub") or [""])[0].strip()
fp = (qs.get("fp") or [""])[0].strip()

if not token:
    sys.stderr.write("error: pairing URI missing token parameter\n")
    sys.exit(1)

# Rewrite strictly to local loopback so wireless adb reverse connects immediately with zero hostname leakage.
out_params = [
    ("url", f"http://127.0.0.1:{http_port}"),
    ("token", token),
]
if hub_id:
    out_params.append(("hub", hub_id))
if fp:
    out_params.append(("fp", fp))
    out_params.append(("tls", str(tls_port)))

rewritten_uri = "persona://pair?" + urllib.parse.urlencode(out_params)
if not re.fullmatch(r"[A-Za-z0-9:/?&=._%-]+", rewritten_uri):
    sys.stderr.write("error: rewritten pairing URI failed character safety check\n")
    sys.exit(1)

component = f"{app_id}/{activity_class}"
remote_cmd = (
    f"am start -W -a android.intent.action.VIEW "
    f"-d {shlex.quote(rewritten_uri)} "
    f"--ez persona.spacepro.EXTRA_AUTO_PAIR true "
    f"-n {shlex.quote(component)}"
)

launch_proc = subprocess.run(
    ["adb", "-s", serial, "shell", remote_cmd],
    capture_output=True,
    text=True,
    timeout=25,
    check=False,
)

# Inspect am start output in-process without ever echoing the intent URI, fingerprint, or token.
combined = (launch_proc.stdout or "") + "\n" + (launch_proc.stderr or "")
if launch_proc.returncode != 0 or "Error:" in combined or "Exception" in combined:
    redacted_markers = ("persona://pair", "token=", "fp=", "dat=", "hub=", "jp_", "jd_")
    safe_lines = [
        line for line in combined.splitlines()
        if not any(marker in line for marker in redacted_markers)
    ]
    sys.stderr.write("error: adb am start failed for Space Pro auto-pair\n")
    if safe_lines:
        sys.stderr.write("\n".join(safe_lines[:5]) + "\n")
    sys.exit(1)

print(
    f"[spacepro-auto-pair] ok: auto-pair intent delivered to {app_id} on {serial} "
    f"(loopback {http_port}/{tls_port}, token redacted)"
)
PY
