#!/usr/bin/env bash
# Runs one package's tests in several processes at once, under the race
# detector and with coverage:
#
#   .github/test-shards.sh ./internal/tui 4
#
# For a package whose tests swap package-level stubs, so they can't be
# t.Parallel, and leave most of the machine's cores idle. A process each keeps
# the stubs apart. The tests are dealt out from the binary's own list, and the
# script fails unless every one of them reported a result.
set -euo pipefail

pkg=$1
shards=${2:-4}

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
dir=$(go list -f '{{.Dir}}' "$pkg")
go test -c -race -cover -o "$out/tests" "$pkg" # vets too, as go test does
cd "$dir"

mkdir "$out/list"
"$out/tests" -test.list '.*' -test.gocoverdir="$out/list" </dev/null | grep -E '^(Test|Fuzz|Example)' | sort >"$out/want"

pids=()
for ((i = 0; i < shards; i++)); do
  names=$(awk -v n="$shards" -v i="$i" 'NR % n == i' "$out/want" | paste -sd '|' -)
  mkdir "$out/cover$i"
  # What go test passes, plus this shard's tests.
  "$out/tests" -test.v -test.paniconexit0 -test.timeout=10m \
    -test.gocoverdir="$out/cover$i" -test.run="^(${names:-none})\$" \
    </dev/null >"$out/log$i" 2>&1 &
  pids+=($!)
done

failed=0
for ((i = 0; i < shards; i++)); do
  status=0
  wait "${pids[$i]}" || status=$?
  echo "=== shard $((i + 1)) of $shards: exit $status"
  cat "$out/log$i"
  if [ "$status" -ne 0 ]; then failed=1; fi
done

# A top-level test's result line; a subtest's name has a slash.
cat "$out"/log* | grep -aoE -e '--- (PASS|FAIL|SKIP): [^ /]+ \(' | awk '{print $3}' | sort -u >"$out/got"
missing=$(comm -23 "$out/want" "$out/got")
if [ -n "$missing" ]; then
  echo "These tests gave no result:"
  echo "$missing"
  failed=1
fi

echo "=== $pkg: $(wc -l <"$out/got" | tr -d ' ') of $(wc -l <"$out/want" | tr -d ' ') tests ran in $shards processes"
go tool covdata percent -i="$(printf '%s,' "$out"/cover* | sed 's/,$//')"
if [ "$failed" -ne 0 ]; then
  echo "FAIL $pkg"
  grep -ahE -e '--- FAIL: ' "$out"/log* || true
  exit 1
fi
echo "ok $pkg"
