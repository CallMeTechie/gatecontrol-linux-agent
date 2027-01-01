#!/usr/bin/env bash
# Packages for test/update/run.sh: 97.0.0 and 98.0.0 are this version under other numbers, 99.0.0 does not start. What is special
# about them: their update program (-tags updatetest) asks the release page of the test and compares checksums instead of a signature.
#
#   test/update/packages.sh <deb | rpm | archlinux> <dir>      → <dir>/<version>/<package>, gatecontrol-agent.sigstore.json
set -euo pipefail
kind=$1 out=$2
cd "$(dirname "$0")/../.."
[ ! -e dist/stage ] || { echo 'dist/stage is in use' >&2; exit 1; }
mkdir -p dist/stage
trap 'rm -rf dist/stage' EXIT
for v in 97.0.0 98.0.0 99.0.0; do
  flags="-s -w -X github.com/CallMeTechie/gatecontrol-linux-agent/internal/version.Version=$v"
  CGO_ENABLED=0 go build -trimpath -ldflags "$flags" -o dist/stage/gatecontrol-agent ./cmd/gatecontrol-agent
  CGO_ENABLED=0 go build -trimpath -tags updatetest -ldflags "$flags" -o dist/stage/update ./cmd/gatecontrol-agent-update
  if [ "$v" = 99.0.0 ]; then
    printf '%s\n' '#!/bin/sh' "case \$1 in version) echo 'gatecontrol-agent $v' ;; run) echo 'this version is broken' >&2; exit 1 ;; esac" >dist/stage/gatecontrol-agent
  fi
  mkdir -p "$out/$v"
  VERSION=$v NFPM_ARCH=$(go env GOARCH) nfpm package -p "$kind" -t "$out/$v/"
  (cd "$out/$v" && sha256sum -- gatecontrol-agent* | awk 'BEGIN { printf "{" } { printf "%s\"%s\":\"%s\"", (NR > 1 ? "," : ""), $2, $1 } END { print "}" }' >sig && mv sig gatecontrol-agent.sigstore.json)
done
