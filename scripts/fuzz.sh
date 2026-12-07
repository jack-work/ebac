#!/usr/bin/env bash
# Fuzz runner: runs every fuzz target for FT each (default 150s); run it on a test worker, not a dev box.
# Prints, per target: PASS/FINDING, execs, and every crasher input the fuzzer saved.
# Exit 0 = every target clean; 1 = at least one finding (the crashers are printed and kept in testdata/fuzz).
set -u
FT=${FT:-150s}
ONLY=${ONLY:-}
PART=${PART:-}   # A = targets 1-7, B = 8-14 (one CI job each stays under a 45 min wall cap)
targets=(
  "sdk ./model FuzzParsePRRef"
  "sdk ./model FuzzPrFormKey"
  "sdk ./model FuzzQueueEntryKey"
  "sdk ./model FuzzQueueEntryPraxisID"
  ". ./internal/praxis FuzzValidate"
  ". ./internal/praxis FuzzFromForm"
  ". ./internal/praxis FuzzValidateEdge"
  "plugins/github ./internal/ghcache FuzzParseTitle"
  "plugins/github ./internal/ghcache FuzzParseBody"
  "plugins/github ./internal/ghcache FuzzParseConfig"
  "plugins/github ./internal/ghcache FuzzEitherKey"
  "plugins/github ./internal/scout FuzzScoutDecoders"
  "plugins/keel ./keel FuzzKeelThreadsAndFeed"
  "plugins/keel ./keel FuzzKeelReadReview"
)
root=$(pwd)
rc=0
i=0
for t in "${targets[@]}"; do
  i=$((i+1)); set -- $t; mod=$1; pkg=$2; name=$3
  [ "$PART" = A ] && [ $i -gt 7 ] && continue
  [ "$PART" = B ] && [ $i -le 7 ] && continue
  [ -n "$ONLY" ] && [[ ",$ONLY," != *",$name,"* ]] && continue
  cd "$root/$mod" || { echo "FUZZ $name: NO MODULE $mod"; rc=1; continue; }
  log=$(mktemp)
  go test "$pkg" -run "^${name}\$" -fuzz "^${name}\$" -fuzztime "$FT" -parallel 4 > "$log" 2>&1; r=$?
  execs=$(grep -oE 'execs: [0-9]+' "$log" | tail -n 1)
  if [ $r -eq 0 ]; then
    echo "FUZZ $name: CLEAN ($execs, $FT)"
  else
    rc=1
    echo "FUZZ $name: FINDING rc=$r ($execs)"
    grep -E -- '--- FAIL|fuzz_test.go:[0-9]+:|panic:|Failing input written to|go test -run=' "$log" | head -n 20
    d="$pkg/testdata/fuzz/$name"
    if [ -d "$d" ]; then
      for c in "$d"/*; do echo "  CRASHER $c:"; sed 's/^/    /' "$c" | head -n 12; done
    fi
    [ -d "$d" ] || tail -n 30 "$log"
  fi
  rm -f "$log"
done
echo "FUZZ DONE rc=$rc"
exit $rc
