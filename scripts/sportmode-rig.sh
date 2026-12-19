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
# Each line gets the clock time the rig's tests read the pump's log by; the pump stamps seconds since its start.
# Through a fifo, so that $pump is the pump and the stamper ends with it.
fifo=$(mktemp -u -t faketandem-log); mkfifo "$fifo"
perl -MPOSIX -pe 'BEGIN { $| = 1 } $_ = strftime("%Y-%m-%dT%H:%M:%S ", localtime) . $_' <"$fifo" &
"$here/build/faketandem" -transport impossible -socket "$sock" -api-addr "127.0.0.1:$port" >"$fifo" 2>&1 &
pump=$!
trap 'kill $pump 2>/dev/null; rm -f "$fifo"' INT TERM EXIT
i=0
until curl -s -m 1 -X POST "http://127.0.0.1:$port/api/bluetooth/pairingstate" -d '{"pairingState":"PairStep1"}' >/dev/null 2>&1; do
	i=$((i + 1)); [ $i -le 100 ] || break
	sleep 0.2
done
# Basal in 5-minute cycles, each with its BasalDelivery and DailyBasal records, as a Mobi delivers it: TandemKit's
# delivered total and basal reconciliation read them. Boluses at a Mobi's speed under 10 U (TandemKit's
# bolusSpeedUnder10U): the driver dates a bolus's end no earlier than that speed allows, so a faster pump ends
# boluses before the driver's ledger does.
curl -s -m 3 -X PATCH "http://127.0.0.1:$port/api/state" \
	-d '{"basal_cycle_enabled":true,"bolus_rate_units_per_second":0.034787}' >/dev/null
wait $pump
