#!/usr/bin/env bash
# hflock offline full-flow demo: init -> sync -> verify --check -> list against
# local stand-ins for Hugging Face, Gitee AI and ModelScope. No network and no
# platform tokens are needed. Drives docs/demo.cast and docs/demo-results.json.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

STATE="$(mktemp -d "${TMPDIR:-/tmp}/hflock-demo-XXXXXX")"
SERVER_PID=""
cleanup() {
    if [ -n "$SERVER_PID" ]; then kill "$SERVER_PID" 2>/dev/null || true; fi
    rm -rf "$STATE" "$ROOT/hflock"
}
trap cleanup EXIT

run() {
    local shown="$1"; shift
    printf '\n$ %s\n' "$shown"
    "$@"
}

run 'go build -o hflock ./cmd/hflock' go build -o hflock ./cmd/hflock

python3 examples/demo_env.py --state-dir "$STATE" >"$STATE/env.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 100); do
    [ -f "$STATE/env.sh" ] && break
    sleep 0.05
done
[ -f "$STATE/env.sh" ] || { cat "$STATE/env.log" >&2; exit 1; }
# shellcheck disable=SC1091
source "$STATE/env.sh"
cp hflock "$STATE/hflock"
cd "$STATE"

run './hflock init deepseek-ai/DeepSeek-V3 --revision v3.0' \
    ./hflock init deepseek-ai/DeepSeek-V3 --revision v3.0
run './hflock sync weights.lock.yaml --gitee-base "$HFLOCK_GITEE_BASE" --modelscope-base "$HFLOCK_MODELSCOPE_BASE"' \
    ./hflock sync weights.lock.yaml --gitee-base "$HFLOCK_GITEE_BASE" --modelscope-base "$HFLOCK_MODELSCOPE_BASE"
run './hflock verify weights.lock.yaml --manifest verify.manifest.json --check weights.lock.manifest.json' \
    ./hflock verify weights.lock.yaml --manifest verify.manifest.json --check weights.lock.manifest.json
run './hflock list weights.lock.yaml' ./hflock list weights.lock.yaml
