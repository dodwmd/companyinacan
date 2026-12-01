#!/bin/sh
# Self-test for ci-retry-download.sh with a fake download and a fake sleep.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck disable=SC2016 # the $1 belongs to the script being written
printf '#!/bin/sh\necho "$1" >>"%s/pauses"\n' "$tmp" >"$tmp/sleep"
# fake FAILURES: fails with status 22 that many times, then succeeds.
cat >"$tmp/fake" <<'FAKE'
#!/bin/sh
echo run >>"$(dirname "$0")/runs"
[ "$(wc -l <"$(dirname "$0")/runs")" -gt "$1" ] || exit 22
FAKE
chmod +x "$tmp/sleep" "$tmp/fake"

run() { # run FAILURES: sets rc, runs and pauses
	rm -f "$tmp/runs" "$tmp/pauses"
	rc=0
	PATH="$tmp:$PATH" sh "$here/ci-retry-download.sh" "$tmp/fake" "$1" >/dev/null 2>&1 || rc=$?
	runs=$(wc -l <"$tmp/runs" | tr -d ' ')
	pauses=$(cat "$tmp/pauses" 2>/dev/null | tr '\n' ' ' || true)
}
expect() { # expect LABEL RC RUNS PAUSES
	[ "$rc/$runs/$pauses" = "$2/$3/$4" ] || { echo "FAIL: $1: got $rc/$runs/$pauses, want $2/$3/$4"; exit 1; }
}

run 0 && expect "success at once" 0 1 ""
run 2 && expect "success on the third attempt" 0 3 "5 20 "
run 100 && expect "bounded, keeping the status" 22 5 "5 20 45 80 "
if sh "$here/ci-retry-download.sh" >/dev/null 2>&1; then echo "FAIL: no command accepted"; exit 1; fi
echo "ci-retry-download_test: ok"
