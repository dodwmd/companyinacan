#!/bin/sh
# Runs a download command up to 5 times with growing pauses (5s, 20s, 45s, 80s) and fails with its
# status when none succeeds. For downloads in CI only, never for tests or builds. It verifies nothing:
# check the digest of what was downloaded afterwards. `curl --retry` is not enough on its own because
# GitHub release downloads fail with statuses (618 for one) that curl does not treat as transient.
#
#   sh scripts/ci-retry-download.sh curl -fsSL -o /tmp/file https://example.com/file
set -u
[ $# -gt 0 ] || { echo "usage: ci-retry-download.sh COMMAND..." >&2; exit 2; }
n=1
while :; do
	"$@"
	rc=$?
	[ "$rc" -ne 0 ] || exit 0
	if [ "$n" -ge 5 ]; then
		echo "ci-retry-download: failed $n times, last status $rc: $*" >&2
		exit "$rc"
	fi
	pause=$((n * n * 5))
	echo "::warning title=download retried::attempt $n of 5 failed with status $rc, retrying in ${pause}s: $*"
	sleep "$pause"
	n=$((n + 1))
done
