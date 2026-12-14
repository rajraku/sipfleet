#!/bin/sh
# Starts a throwaway Asterisk 24 with phones 2001..LAST on 127.0.0.1:5060 (host network).
# Usage: ./run.sh [LAST]   (default 2050). Stop with: docker rm -f sipfleet-ast24
set -e
cd "$(dirname "$0")"
./gen.sh 2001 "${1:-2050}"
docker rm -f sipfleet-ast24 >/dev/null 2>&1 || true
docker run -d --name sipfleet-ast24 --network host \
  -v "$PWD/pjsip.conf:/etc/asterisk/pjsip.conf:ro" \
  -v "$PWD/pjsip_sipfleet.conf:/etc/asterisk/pjsip_sipfleet.conf:ro" \
  -v "$PWD/extensions.conf:/etc/asterisk/extensions.conf:ro" \
  andrius/asterisk:latest
sleep 8
docker exec sipfleet-ast24 asterisk -rx "core show version"
