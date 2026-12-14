#!/bin/sh
# Starts SipFleet from bin/sipfleet with a fresh data folder under /tmp,
# runs the end-to-end test against it, then stops it. The data folder is
# left in place so you can read its sipfleet.log afterwards.
#
#   test/e2e/run.sh lab        the built-in Lab, nothing else needed
#   test/e2e/run.sh asterisk   the Asterisk test server from "make pbx-up"
set -eu
mode=${1:-lab}
container=${SIPFLEET_PBX:-sipfleet-asterisk}
data=$(mktemp -d /tmp/sipfleet-e2e.XXXXXX)
pass=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
port=${SIPFLEET_E2E_HTTP_PORT:-18080}

SIPFLEET_ADMIN_PASSWORD=$pass SIPFLEET_DATA_DIR=$data SIPFLEET_LISTEN=127.0.0.1:$port \
	./bin/sipfleet >"$data/sipfleet.log" 2>&1 &
pid=$!
stop() {
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
}
trap stop EXIT

for _ in $(seq 1 40); do
	curl -fsS "http://127.0.0.1:$port/api/v1/health" >/dev/null 2>&1 && break
	sleep 0.25
done

export SIPFLEET_E2E_URL=http://127.0.0.1:$port SIPFLEET_E2E_PASSWORD=$pass SIPFLEET_E2E_MODE=$mode
if [ "$mode" = asterisk ]; then
	export SIPFLEET_E2E_SIP_HOST=${SIPFLEET_E2E_SIP_HOST:-127.0.0.1}
	export SIPFLEET_E2E_CONF=$data/pjsip_sipfleet.conf
	export SIPFLEET_E2E_RELOAD="docker cp $SIPFLEET_E2E_CONF $container:/etc/asterisk/pjsip_sipfleet.conf && docker exec $container asterisk -rx 'pjsip reload'"
fi

if ! go test -tags e2e -count=1 -v ./test/e2e; then
	echo "---- sipfleet log (last 80 lines, full log in $data) ----"
	tail -n 80 "$data/sipfleet.log"
	exit 1
fi
