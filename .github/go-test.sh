#!/usr/bin/env bash
# Runs the tests and, if any fail, shows the failures on the pull request.
set -uo pipefail
log=$(mktemp)
go test "$@" ./... 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
if [ "$status" -ne 0 ]; then
  details=$(grep -v -e '^ok ' -e 'no test files' "$log" | head -c 30000 | sed -e 's/%/%25/g' -e 's/\r//g' | awk '{printf "%s%%0A", $0}')
  echo "::error title=Tests failed::$details"
fi
exit "$status"
