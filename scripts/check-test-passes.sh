#!/usr/bin/env bash
# Require exact verbose Go results, including named subtests. Read a completed log.
set -euo pipefail
log=${1:?missing log}
shift
(( $# > 0 )) || exit 2
awk -v cases="$*" '
  BEGIN { n = split(cases, required, " ") }
  /testing: warning: no tests to run/ || /^[[:space:]]*--- (SKIP|FAIL):/ { bad = 1 }
  /^[[:space:]]*--- PASS: [^[:space:]]+ \([0-9]+\.[0-9]+s\)$/ { passed[$3]++ }
  END {
    for (i = 1; i <= n; i++) {
      if (!passed[required[i]]) {
        print "ERROR: missing PASS for " required[i]
        bad = 1
      }
    }
    exit bad
  }
' "$log" >&2
