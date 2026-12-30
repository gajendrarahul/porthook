#!/usr/bin/env bash
# Collects the licences of everything compiled into the program, which must
# accompany it.
set -euo pipefail
out=$1
modules=$(for os in linux darwin windows; do
  GOOS=$os CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/porthook
done | sort -u)
{
  echo "Porthook contains the following third-party software."
  printf '\n==== Go standard library %s ====\n\n' "$(go env GOVERSION)"
  cat "$(go env GOROOT)/LICENSE"
  while read -r path version dir; do
    printf '\n==== %s %s ====\n' "$path" "$version"
    found=0
    for file in "$dir"/LICEN[SC]E* "$dir"/COPYING* "$dir"/NOTICE*; do
      [ -f "$file" ] || continue
      found=1
      echo
      cat "$file"
    done
    if [ "$found" = 0 ]; then
      echo "no licence file in $path" >&2
      exit 1
    fi
  done <<<"$modules"
} >"$out"
