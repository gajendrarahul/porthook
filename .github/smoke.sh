#!/usr/bin/env bash
# Tries a finished program for real: finds a port, captures a webhook, replays
# it, exports it and stops the listener. Touches only its own files and process.
set -euo pipefail
bin=$1
trap 'echo "::error title=Smoke test failed::line $LINENO: $BASH_COMMAND"' ERR
dir=$(mktemp -d)
listener=
trap '[ -z "$listener" ] || kill "$listener" 2>/dev/null || true; rm -rf "$dir" 2>/dev/null || true' EXIT
if command -v cygpath >/dev/null; then native=$(cygpath -w "$dir"); else native=$dir; fi
export XDG_DATA_HOME=$native XDG_CONFIG_HOME=$native HOME=$native LOCALAPPDATA=$native APPDATA=$native

check() { # name, text to find, output
  if ! grep -qF -- "$2" <<<"$3"; then
    echo "::error title=Smoke test failed::$1: did not find '$2' in: $(head -c 1500 <<<"$3" | tr '\r\n' '  ')"
    exit 1
  fi
  echo "ok: $1"
}

check version "porthook" "$("$bin" version)"

"$bin" webhook listen --port 0 >"$dir/out" 2>"$dir/err" &
listener=$!
url=
for _ in $(seq 100); do
  url=$(grep -o 'http://[0-9.:]*' "$dir/err" || true)
  [ -z "$url" ] || break
  sleep 0.1
done
check listen "http://127.0.0.1:" "$url"
port=${url##*:}

curl -fsS -o /dev/null -H 'Authorization: Bearer hunter2' -d '{"id":"evt_smoke"}' "$url/hook?a=1"
list=$("$bin" webhook list --search evt_smoke)
check capture "/hook?a=1" "$list"
id=$(awk 'NR==2 {print $1}' <<<"$list")
shown=$("$bin" webhook inspect "$id")
check inspect "Authorization: [redacted]" "$shown"
check replay "200 OK" "$("$bin" webhook replay "$id" --to "$url")"
check history "200 OK" "$("$bin" webhook history "$id")"
check export "--data-raw" "$("$bin" webhook export "$id")"

found=$("$bin" ports inspect "$port" 2>&1)
check "find port owner" "porthook" "$found"
check "stop port owner" "free" "$("$bin" ports stop "$port" --force --yes 2>&1)"
wait "$listener" || true
listener=
check purge "Deleted 2 requests" "$("$bin" webhook purge --all --yes)"
