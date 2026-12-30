#!/bin/sh
# page.sh <address> open <key> | get <path> | post <path> <json>: what the page in the browser sends
base=$1 what=$2; shift 2
jar=$HOME/jar
case $what in
  open) set -- post /api/open "{\"key\":\"$1\"}"; what=post; shift ;;
esac
if [ "$what" = post ]; then
  printf '%s' "$2" | curl -sS -m 60 -b "$jar" -c "$jar" -H 'X-GateControl-Setup: 1' -H 'Content-Type: application/json' -H "Origin: $base" --data-binary @- "$base$1"
else
  curl -sS -m 60 -b "$jar" -H 'X-GateControl-Setup: 1' "$base$1"
fi
