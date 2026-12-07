#!/usr/bin/env bash
# usage: retired-names.sh <tree>
set -euo pipefail
cd "$1"
retired='[d]oor'
owner='github\.com/[g]luck/'
figaro_sdk='^\./internal/figaro/(figaro\.go|endpoint_test\.go):[0-9]+:'
bad=0
hits=$(grep -rniI --exclude-dir=.git -e "$retired" . \
  | sed -E "\#$figaro_sdk# s/(sdk\.Addr\{|\ba\.)[D]oor\b/\1_/g" \
  | grep -i -e "$retired" || true)
if [ -n "$hits" ]; then printf 'retired word:\n%s\n' "$hits"; bad=1; fi
names=$(find . -path ./.git -prune -o -iname "*$retired*" -print)
if [ -n "$names" ]; then printf 'retired word in a file name:\n%s\n' "$names"; bad=1; fi
hits=$(grep -rnI --exclude-dir=.git -e "$owner" . || true)
if [ -n "$hits" ]; then printf 'old module path:\n%s\n' "$hits"; bad=1; fi
exit "$bad"
