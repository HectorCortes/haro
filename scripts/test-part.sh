#!/usr/bin/env bash
# test-part.sh <part> <parts>: runs one part of the end-to-end tests, chosen by
# their position in the list. The first part also runs the other packages.
set -euo pipefail
part=$1 parts=$2
cd "$(dirname "$0")/.."
names=$(go test ./e2e -list '^Test' | grep '^Test' | awk -v p="$part" -v n="$parts" 'NR % n == p % n' | paste -sd '|' -)
if [ -z "$names" ]; then
  echo "no tests in part $part of $parts" >&2
  exit 1
fi
if [ "$part" = 1 ]; then
  go list ./... | grep -v '/e2e$' | xargs go test
fi
go test ./e2e -timeout 20m -run "^($names)\$"
