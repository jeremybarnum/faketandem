#!/bin/sh
# faketandem behind the Sport Mode Simulator rig's pump-emulator command line
# (jeremybarnum/sportmode-sim, sim.sh): POD_SIM=<this script> in the rig's .sims file.
#
#   sportmode-rig.sh -transport impossible -socket <path> -api :<port> -state <file> [-fresh]
#
# The pump keeps its state in memory: -state and -fresh are accepted and ignored, so a restart is a
# fresh pump that the apps must pair again. The pump is made discoverable once its API answers, and delivers
# basal in 5-minute cycles.
here=$(cd "$(dirname "$0")/.." && pwd)
sock= port=
while [ $# -gt 0 ]; do
	case "$1" in
	-socket) sock=$2; shift 2 ;;
	-api) port=${2##*:}; shift 2 ;;
	-state | -transport) shift 2 ;;
	*) shift ;;
	esac
done
[ -n "$sock" ] && [ -n "$port" ] || { echo "usage: $0 -transport impossible -socket <path> -api :<port> [-state <file>] [-fresh]" >&2; exit 2; }
"$here/build/faketandem" -transport impossible -socket "$sock" -api-addr "127.0.0.1:$port" &
pump=$!
trap 'kill $pump 2>/dev/null' INT TERM EXIT
i=0
until curl -s -m 1 -X POST "http://127.0.0.1:$port/api/bluetooth/pairingstate" -d '{"pairingState":"PairStep1"}' >/dev/null 2>&1; do
	i=$((i + 1)); [ $i -le 100 ] || break
	sleep 0.2
done
# Basal in 5-minute cycles, each with its BasalDelivery and DailyBasal records, as a Mobi delivers it: TandemKit's
# delivered total and basal reconciliation read them.
curl -s -m 3 -X PATCH "http://127.0.0.1:$port/api/state" -d '{"basal_cycle_enabled":true}' >/dev/null
wait $pump
