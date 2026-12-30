#!/bin/sh
# page.sh <address> open <key> | get <path> | post <path> <json>: what the page in the browser sends
base=$1 what=$2; shift 2
session=$(cat "$HOME/session" 2>/dev/null || echo none)
case $what in
  open)
    a=$(printf '{"key":"%s"}' "$1" | curl -sS -m 60 -H "X-GateControl-Setup: none" -H 'Content-Type: application/json' -H "Origin: $base" --data-binary @- "$base/api/open")
    printf '%s' "$a" | sed -n 's/.*"session":"\([0-9a-f]*\)".*/\1/p' >"$HOME/session"
    printf '%s\n' "$a"
    exit ;;
esac
if [ "$what" = post ]; then
  printf '%s' "$2" | curl -sS -m 60 -H "X-GateControl-Setup: $session" -H 'Content-Type: application/json' -H "Origin: $base" --data-binary @- "$base$1"
else
  curl -sS -m 60 -H "X-GateControl-Setup: $session" "$base$1"
fi
