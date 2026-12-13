# faketandem

Fake Tandem pump implementation, based on the 'pod' OmniPod simulator, for Raspberry Pi 3+.

## Virtual transport (no radio)

The emulator normally acts as a real BLE peripheral, which needs a Bluetooth
adapter and the Linux-only GATT stack. The `virtual` transport replaces the
radio with a TCP link that carries GATT semantics — service discovery, reads,
writes, subscriptions and notifications — as newline-delimited JSON. A client
with its own BLE stack can be pointed at it one layer below CoreBluetooth, and
the emulator runs unchanged on a Mac or in CI.

`-transport` defaults to `ble` on Linux and `virtual` everywhere else. The wire
protocol is documented in [docs/virtual-gatt-protocol.md](docs/virtual-gatt-protocol.md).

Run it:

```bash
go run . -transport virtual -q
```

Nothing else is needed: messages are parsed and encoded by Go implementations
of pumpX2's message types, and pairing runs a Go port of pumpX2's EC-JPAKE (see
[pumpX2 is optional](#pumpx2-is-optional)).

The virtual link then listens on `127.0.0.1:8081` and the web UI and HTTP API on
`http://127.0.0.1:8080/ui/`.

Like a real pump, the emulator starts in `NotDiscoverable` and refuses
connections until the pairing state is set:

```bash
curl -X POST http://127.0.0.1:8080/api/bluetooth/pairingstate \
  -d '{"pairingState":"PairStep1"}'
```

### Over real Bluetooth, from a Mac

The [unified pump simulator](https://github.com/bastiaanv/unified-pump-simulator)'s Tandem tab
is a CoreBluetooth peripheral fronting this transport: it advertises as the pump and forwards
every subscription, write and read the phone makes over the link above, so a phone running
TandemKit (or any other client) pairs and talks to this emulator over the air, unchanged. Start
the emulator with `-transport virtual`, set a pairing state, and start the tab; its panel reads
and drives the pump through the harness API below.

### Releases

[release.yml](.github/workflows/release.yml) builds a static binary for each platform the
emulator runs on and attaches them, with a `SHA256SUMS`, to a GitHub Release. Every push to
`main` publishes a prerelease tagged `main-<date>-<sha>`, so a build can be pinned, and moves the
`latest` prerelease to it, whose assets are the same binaries under fixed names
(`faketandem-latest-darwin-arm64`, ...); main builds past the newest 50 are pruned. A `v*` tag
publishes a release:

| Asset | For |
|---|---|
| `faketandem-<version>-darwin-arm64`, `faketandem-<version>-darwin-amd64` | A Mac, Apple silicon or Intel; what the unified pump simulator bundles. |
| `faketandem-<version>-linux-arm64`, `faketandem-<version>-linux-armv7`, `faketandem-<version>-linux-armv6` | A Raspberry Pi (64-bit, 32-bit, or a Zero/1), with the real BLE transport. |
| `faketandem-<version>-linux-amd64` | A Linux box or CI. |

Each asset is the binary itself, nothing to unpack: the web UI is built in, and CGO is off, so it
needs nothing installed (the Linux BLE transport is pure Go; every other platform builds the
virtual transport only). A download needs its execute bit back:

```bash
curl -fsSLo faketandem https://github.com/jwoglom/faketandem/releases/download/latest/faketandem-latest-darwin-arm64
chmod +x faketandem && ./faketandem -version
```

`faketandem -version` prints the version it was built as, the tag or `main-<date>-<sha>` (`dev`
for a `go build`). `scripts/build-release.sh <goos> <goarch> <version> [outdir]` builds the same
binary locally; a manual run of the workflow builds them all as workflow artifacts without
publishing, to check them before tagging:

```bash
git tag v0.1.0 && git push origin v0.1.0
```

### Web UI smoke test

`scripts/ui-smoke.mjs` loads the web UI in headless Chrome and exercises its
pairing, command, settings-editor and reconnect flows, plus light, dark and
mobile screenshots. It needs Node 22+ and Chrome (set `CHROME_BIN` if it is not
found) but no npm packages. It changes the emulator it points at (pairing mode
and code, a settings save), so aim it at a throwaway instance:

```bash
node scripts/ui-smoke.mjs http://127.0.0.1:8080/ui/ [screenshot-dir]
```

Flags:

| Flag | Default | Purpose |
|---|---|---|
| `-transport` | `ble` on Linux, `virtual` elsewhere | Which link to use. |
| `-virtual-addr` | `127.0.0.1:8081` | Address the virtual link listens on. |
| `-virtual-peripheral-id` | derived from the pump serial number | Stable peripheral UUID reported in `hello`. |
| `-virtual-mtu` | `23` | Virtual transport only: the ATT MTU to announce and fragment responses to. 23 is the Bluetooth spec minimum and gives the 20-byte notifications pumpX2's `Packetize` produces; a real Mobi over iOS negotiates a much larger MTU, so most responses arrive in a single notification. Changeable at runtime via `PUT /api/transport`. |
| `-virtual-ack-after-handling` | `false` | Acknowledge a write only after its handler has run, reproducing the Linux/gatt ordering instead of real-pump ordering (ack first). |
| `-api-addr` | `:8080` | Address of the HTTP/WebSocket API and web UI. |
| `-ui-dir` | the copy built into the binary | Serve the web UI from this directory instead, to edit it without a rebuild. |
| `-pump-timezone` | the host's local zone | IANA zone the emulated pump keeps its clock in, e.g. `America/New_York`. A Tandem pump holds local time with no zone attached and every consumer decodes its wire timestamps on that assumption, so this is the zone pump-epoch seconds are encoded in. `UTC` turns the convention off. Changeable at runtime via `PUT /api/clock`. |
| `-request-log-size` | `4096` | How many messages the harness request log (`GET /api/log`) retains. |
| `-scenario` | | Replay hours of pump use before the first connection: a preset (see the table in [A pump already in use](#a-pump-already-in-use-scenarios)) or a scenario JSON file. See [A pump already in use](#a-pump-already-in-use-scenarios). |
| `-message-codec` | `native` | How messages are parsed and encoded: `native` (the Go message types), `pumpx2` (pumpX2's cliparser) or `compare` (the Go message types, checked against cliparser on every message). |
| `-jpake-mode` | `go` | Pairing: `go` (native EC-JPAKE) or `pumpx2` (pumpX2's `jpake-server` subprocess). |
| `-pumpx2-jar-path`, `-pumpx2-path`, `-pumpx2-mode`, `-java-cmd`, `-gradle-cmd` | | Where pumpX2 is, for `-message-codec pumpx2`/`compare` and `-jpake-mode pumpx2` only. |

## Inside another program (`pkg/emulator`)

`pkg/emulator` is the pump with nothing around it: its state, the message router, the simulator,
the request log and the fault registry, over a `bluetooth.Transport`. The faketandem binary builds
its pump there and adds the HTTP API and the harness. A program with a radio of its own, such as
firmware with a GATT server, uses `bluetooth.HostedTransport`: it reports what the central does and
sends what the pump asks.

```go
transport := bluetooth.NewHosted(radio) // radio: Notify, Disconnect, Advertise
pump, err := emulator.New(emulator.Options{Transport: transport})
pump.Attach(nil) // or an emulator.Events, to follow pairing
pump.Start()
_ = transport.SetPairingState(bluetooth.PairingStatePairStep1)

// From the host's GATT callbacks:
transport.CentralConnected(attMTU)
transport.Subscribed(bluetooth.CharCurrentStatus, true)
transport.Written(bluetooth.CharCurrentStatus, value) // one write at a time, in order
transport.CentralDisconnected()
```

That package and everything under it take the standard library and nothing else, and log through
`pkg/log`, whose lines the host sends where it likes (`log.SetOutput`; the binary sends them through
logrus). With the `tinygo` build tag, which TinyGo sets itself, the code that needs a desktop is left
out: the Linux and virtual transports, pumpX2's cliparser and its jpake-server. `TestCoreStaysPortable`
and CI's `GOOS=wasip1 GOARCH=wasm go build -tags tinygo ./pkg/emulator` hold it to that. It has not
been built with TinyGo itself yet.

## Integration harness API

An automated conformance suite driving a driver against this emulator needs
three things the protocol itself cannot give it: the pump's own record of the
exchange, the ability to make the pump do something the driver did not command,
and the ability to make a message fail in a chosen way. These endpoints provide
them. **Everything here is inert until used** — with nothing armed and no clock
set, the emulator behaves exactly as it did before.

All examples assume the API on `http://127.0.0.1:8080`.

### Clock

Pump time is driven by a controllable clock. In `manual` mode a test can freeze
it, step it, and skew the pump's own clock away from it — so a bolus that takes
50 s of pump time finishes in one call rather than in 50 s of wall time, and a
driver assertion about a dose's start or end second is exact rather than
"within a tolerance".

There are two separate offsets between the emulator's clock and what goes on
the wire, and they mean different things.

**`pump_timezone` is what the pump's clock was set to, not a lie.** A Tandem
pump holds a date and time with no zone attached: its pump-epoch seconds count
from 2008-01-01 00:00:00 *as read on the pump's own clock*, and every consumer
decodes them as local time — TandemKit's `Dates.fromJan12008ToUnixEpochSeconds`
subtracts `TimeZone.current.secondsFromGMT()`. The emulator therefore encodes
with

```
pump_time_seconds = unix(instant) - 1199145600 + pump_timezone_offset_seconds + pump_offset_seconds
```

and a driver whose zone has the same offset decodes exactly the original
instant back out. Emitting UTC-based seconds instead (which this emulator used
to do) puts every timestamp one UTC offset from the pump's own record — four
hours in EDT — which is invisible until something compares a dose's second.

Naming a zone in a `PUT` sets the pump's clock to that zone's local time *at
that moment*, the way a user sets a pump. The offset is then fixed: a pump does
not follow DST, and a `PUT` that leaves `pump_timezone` out does not move its
clock. The default is the host's zone at startup (or `-pump-timezone`); `UTC`
turns the convention off. `pump_timezone_offset_seconds` is read-only: how far
the pump's clock is set ahead of UTC.

**Setting the pump's date and time** moves that offset the way a pump does, and
writes the records a pump writes for it: a `TimeChanged` record (type 13) when
the time of day moves and a `DateChange` record (type 14) when the date does,
both stamped on the new clock, while records already in the log keep their old
stamps. A driver does it with `ChangeTimeDateRequest`; a user on
the pump's own screen with `POST /api/state/time`, which tells no connected
driver. Each record in `/api/history` carries the `wire_offset_seconds` it was
written under, which is how a timeline turns a record from before the change
back into its instant.

**`pump_offset_seconds` is a lie the pump tells about the time**, not a change
to the emulator's clock: it shifts every timestamp on the wire
(`TimeSinceResetResponse.currentTime`, `CurrentBolusStatus.timestamp`,
`LastBolusStatus*.timestamp`, `TempRateResponse.startTimeRaw`, history
`pumpTimeSec`) while leaving delivery arithmetic untouched. It applies in both
modes and stacks on top of the zone.

**One rule governs every time field the harness API reports:**

- wall-clock fields (`time`, `start_time`, `end_time`, `temp_start`,
  `temp_end`, `cleared_time`) are **true instants** on the pump's Clock, RFC3339
  in UTC, with no skew and no zone folded in;
- `*_pump_seconds` / `pump_seconds` / `pump_time` fields are **what went on the
  wire**, with both offsets applied.

Either is derivable from the other with the two offsets `/api/clock` reports,
or for a history record with its own `wire_offset_seconds`, and every path —
protocol handler, harness action, simulator tick, backdated staged record —
obeys it. The live fields (a running bolus's or temp rate's start) are encoded
under the current setting, so they move when the clock is set; what a real pump
reports for them across a clock change has not been checked.

```bash
# What the clock is doing now
curl http://127.0.0.1:8080/api/clock

# Freeze the pump at a chosen instant, with its own clock running 8 s fast
curl -X PUT http://127.0.0.1:8080/api/clock \
  -d '{"mode":"manual","now":"2024-03-05T12:00:00Z","frozen":true,"pump_offset_seconds":8}'

# Step 30 s of pump time; the simulator runs with it
curl -X POST http://127.0.0.1:8080/api/clock/advance -d '{"seconds":30}'

# Step the same 30 s in six pieces, so anything that has to happen partway
# through the jump (a temp rate expiring mid-bolus) happens in order
curl -X POST http://127.0.0.1:8080/api/clock/advance -d '{"seconds":30,"ticks":6}'

# Set the pump's clock to local time in another zone (wire timestamps move,
# delivery does not); it stays at that offset across DST
curl -X PUT http://127.0.0.1:8080/api/clock -d '{"pump_timezone":"America/New_York"}'

# The user sets the pump's clock on the pump: three hours back, or to a date and time
curl -X POST http://127.0.0.1:8080/api/state/time -d '{"delta_seconds":-10800}'
curl -X POST http://127.0.0.1:8080/api/state/time -d '{"local_time":"2024-03-06T01:15:00"}'

# Back to the host wall clock
curl -X PUT http://127.0.0.1:8080/api/clock -d '{"mode":"real","pump_offset_seconds":0}'
```

`GET /api/clock` reports `mode`, `now`, `frozen`, `pump_now`,
`pump_time_seconds`, `pump_offset_seconds`, `pump_timezone`,
`pump_timezone_offset_seconds` and `time_since_reset`. An unknown
`pump_timezone` returns `400`. `POST /api/state/time` takes exactly one of
`delta_seconds` and `local_time` and returns the clock's reading before and
after (`prior_pump_seconds`, `pump_seconds`), the clock and the history tail.

`pump_timezone` and `pump_offset_seconds` move the pump's clock with no history
record, which a pump never does: it records every change a person makes. To
model one, set the time with `POST /api/state/time`; to model a pump losing its
clock, reset it:

```bash
# Reboot a suspended pump: ArmInit and VersionInfo, its clock restarted at
# 2008-01-01 with no record (a NewDay marks it). shelf_mode writes a ShelfMode
# record first, as a pump woken from the shelf has; keep_clock leaves the clock.
curl -X POST http://127.0.0.1:8080/api/state/reset -d '{"shelf_mode":true}'
curl -X POST http://127.0.0.1:8080/api/state/reset -d '{"keep_clock":true}'
```

`POST /api/state/reset` returns `409` while the pump delivers. A connected
driver stays connected, where a pump would drop the link.

A Mobi holds one pairing key and one link, so a second controller (a watch,
another phone) takes the pump only by pairing with it. To stand in for that
controller:

```bash
# Another controller pairs with the pump now: the link drops, and the pump
# holds a key no driver was given. A driver that held the old key is refused
# at key confirmation until it pairs again with the code.
curl -X POST http://127.0.0.1:8080/api/state/pairing/replace
```

`POST /api/clock/advance` returns `409` while the pump is on the real clock.
Advancing is time passing: the simulator delivers over the step. Setting the
clock with a `PUT` is not: the next tick counts from the new reading.

### State snapshot and direct writes

`GET /api/state` returns everything a driver could observe plus the pump-side
truth behind it: identity, clock, auth and pairing, connection and radio, basal
(profile, current, suspend reason, temp rate), the bolus in progress, the last
bolus record, Control-IQ, the delivery `limits`, reservoir, battery, CGM,
`alerts` (every standing notification, each with its `category`, `bit` and
pumpX2 `name`), `notifications` (each category's live bitmask, as a decimal
string, and the names of its bits), `refusals` (see
[Refusals](#refusals)), `alarms_history` (every notification that has been
raised *and cleared*, with both ends of the interval, which `alerts` cannot
show), the tail of the history log, and the request log's current sequence
number.

`connection.subscribed` lists the characteristics the attached central has
subscribed to (`CURRENT_STATUS`, `QUALIFYING_EVENTS`, `HISTORY_LOG`,
`AUTHORIZATION`, `CONTROL`, `CONTROL_STREAM`); it is empty with no central
attached, and absent on a transport that cannot tell (real Bluetooth). A central
is connected before it has re-subscribed after a reconnect, and a notification
sent in between is dropped, so a script that raises a qualifying event should
wait for `QUALIFYING_EVENTS` here. `POST /api/state/qualifyingevent` answers
`409` either way, with `no central attached` or `central attached but not
subscribed to QualifyingEvents` (and what it is subscribed to).

`PUT` (or `PATCH`) sets named fields and nothing else. It is deliberately dumb:
it raises no qualifying events and writes no history, because setting a field is
for staging a starting position (a pump that was already suspended before the
driver connected). For changes that must look to the driver like the pump doing
something, use the actions below.

```bash
curl http://127.0.0.1:8080/api/state

curl -X PUT http://127.0.0.1:8080/api/state \
  -d '{"reservoir_units":42.5,"battery_percent":17,"basal_rate":1.0,"suspended":true}'
```

Settable fields: `reservoir_units`, `battery_percent`, `battery_charging`,
`basal_rate`, `suspended`, `iob`, `tdd`, `closed_loop_enabled`,
`control_iq_mode`, `weight`, `total_daily_insulin`,
`bolus_rate_units_per_second`, `cgm_egv`, `cgm_session_active`, `pairing_code`,
`time_since_reset`, `api_version_major`, `api_version_minor`, `clear_alerts`
(drops every standing notification, malfunctions included, with no history),
`refusals` (see [Refusals](#refusals)), `workflow_mode`, `idp_profiles`, `max_bolus_milliunits`, `max_basal_milliunits`,
`basal_cycle_enabled`, `controliq_algorithm_rate`, `cgm_available` (see
[Basal cycle](#basal-cycle)), and the cartridge procedure's `cartridge_ready_seconds`,
`cartridge_detect_seconds`, `cartridge_detect_on_insert`,
`fill_tubing_units_per_second`, `max_fill_seconds`, `fill_cannula_stream_lost` and
`cartridge_loaded` (see [Cartridge change, tubing and cannula
fills](#cartridge-change-tubing-and-cannula-fills)).

`SetPumpSoundsRequest` sets the sounds it flags in its change bitmask, and the
next `PumpGlobalsResponse` reports them (`bolusAnnun` is pumpX2's name for the
general sound); the CGM alert sounds have no field there and are not kept.

The delivery limits are pump state in milliunits (per hour for basal), as
`GlobalMaxBolusSettingsResponse` and `BasalLimitSettingsResponse` carry them:
`SetMaxBolusLimitRequest` and `SetMaxBasalLimitRequest` change them, and
`InitiateBolusRequest` above the max bolus is answered with status 1 and starts
nothing. The status a real pump refuses with has not been confirmed. A temp rate
above the max basal is refused, as are the other temp rates and boluses a pump
refuses (see [Refusals](#refusals)). `SetTempRateRequest` outside pumpX2's bounds,
0-250% for 15 minutes to 72 hours, is answered with status 1 (also unconfirmed)
and starts nothing.

### Refusals

faketandem refuses what a pump refuses, each answered with status 1 and
nothing started. Which status a pump answers with is unconfirmed on firmware
for all of them; any nonzero status is a refusal to pumpX2 and TandemKit.

| Request | Refused when | Switch | Source |
|---|---|---|---|
| `SetTempRateRequest` | Control-IQ is on (`closed_loop_enabled`) | `temp_rate_under_control_iq` | TandemKit's driver notes: a pump running Control-IQ refuses the host's automatic doses |
| `SetTempRateRequest` | a temp rate already runs; the pump wants `StopTempRateRequest` first | `temp_rate_while_running` | TandemKit's driver notes, observed |
| `SetTempRateRequest` | a non-zero percent whose share of the profile rate is under 0.1 U/hr (0% is always taken) | `temp_rate_below_minimum` | observed: a Mobi refused 17% of 0.58 U/hr |
| `SetTempRateRequest` | the rate is above the max basal (`max_basal_milliunits`) | `temp_rate_above_max_basal` | modelled on the pump's max basal limit; the refusal is unconfirmed |
| `BolusPermissionRequest`, `InitiateBolusRequest` | a bolus runs or delivery is suspended. Permission answers nack reason 1, `INVALID_PUMPING_STATE` (which reason a pump gives is unconfirmed), and grants no bolus id | `bolus_while_busy` | TandemKit #504: the pump's permission nack stopped a second bolus |
| `ResumePumpingRequest` | `RESUME_PUMP_ALARM` or `RESUME_PUMP_ALARM2` stands, until it is dismissed | none | modelled on TandemKit's `ResumeWithAlarmAcknowledgement`, which dismisses those alarms and retries |
| `DismissNotificationRequest` | it names a malfunction (type 4), or a type the pump has none of | none | a pump cannot dismiss a malfunction |

Every switch defaults to on. A test written against the earlier, lenient
emulator turns one off; fields left out keep their value:

```bash
curl -X PUT http://127.0.0.1:8080/api/state -d '{"refusals":{"temp_rate_while_running":false}}'
```

With `temp_rate_while_running` off, a second `SetTempRateRequest` replaces the
running temp rate, ending it with its `TempRateCompleted` record.

`workflow_mode` is the cartridge procedure the pump has open (`none`,
`change_cartridge` or `fill_tubing`), reported in the snapshot too. The pump
refuses to enter a procedure while one is open, and refuses to exit one it is
not in; setting it stages a pump that was left part-way through one.
`fill_tubing_button_down` in the snapshot is whether the pump's button is held
in fill tubing mode (see `filltubing/button` below), and `cartridge` is the rest
of a cartridge change (see [Cartridge change, tubing and cannula
fills](#cartridge-change-tubing-and-cannula-fills)).

`idp_profiles` replaces the pump's insulin delivery profiles, in slot order (slot
0 is the active one); `[]` leaves it with none. Each profile is `{"id", "name",
"insulin_duration", "max_bolus", "carb_entry", "segments"}`, and each segment
`{"start_time", "basal_rate", "carb_ratio", "target_bg", "isf"}` in the wire's
units (minutes after midnight, milliunits/hour). `ProfileStatusRequest`,
`IDPSettingsRequest` and `IDPSegmentRequest` read them, and `CreateIDPRequest`
and `SetIDPSegmentRequest` change them as a pump would: at most 6 profiles and 16
segments, no two segments at one start time, segment 0 fixed at midnight, and a
nonzero status for anything refused. `basal_rate` is the rate in force. A request
that writes the active profile sets it to that profile's segment at the pump's
time of day, rescaling a running temp rate by its percent, as a pump does; it
does not follow later segment boundaries, and staging `idp_profiles` leaves it
alone. With the basal cycle on, it does.

`ChangeControlIQSettingsRequest` switches Control-IQ on or off
(`closed_loop_enabled`) as well as storing its settings, so a driver that turns
Control-IQ on reads it back as on.

### Basal cycle

A Tandem pump delivers basal in 5-minute cycles: at each it writes a
`BasalDelivery` (279) record and delivers the next 300 seconds at that record's
`commandedRate`. A change of rate takes effect at the next 279, so a temp rate
set and replaced between two 279s is never delivered. `CurrentBasalStatus`
shows a command at once; only delivery waits.

The emulator models this when `basal_cycle_enabled` is set, and is off by
default: basal is then delivered continuously and no 279, `DailyBasal`,
`ControlIQPcmChange` or `SetTempRateResponse` record is written, so scenarios
that stage their own 279s are unaffected.

```bash
curl -X PUT http://127.0.0.1:8080/api/state \
  -d '{"basal_rate":1.0,"basal_cycle_enabled":true}'

# Control-IQ, delivering a scripted 2.2 U/hr each cycle
curl -X PUT http://127.0.0.1:8080/api/state \
  -d '{"closed_loop_enabled":true,"controliq_algorithm_rate":2.2}'

# Lose the CGM: Control-IQ runs the profile from the next cycle
curl -X PUT http://127.0.0.1:8080/api/state -d '{"cgm_available":false}'
```

`basal_cycle_enabled` is applied after every other key in the same `PUT`, so
the first 279, written the moment the cycle goes on, sees the rest of the
update, and the cadence runs from that instant. While the cycle is on,
`closed_loop_enabled` is the pump's switch rather than a flag: it writes the
`ControlIQPcmChange` below, and turning Control-IQ on ends a running temp rate
with its `TempRateCompleted`.


- Every 279 carries `commandedRateSource` (0 suspended, 1 profile, 2 temp,
  3 Control-IQ), `commandedRate`, `profileBasalRate`, `tempRate` and
  `algorithmRate`, all in milliunits/hour. A temp rate's is exactly its percent
  of the profile rate, rounded to the milliunit, not to 0.01 U/hr.
- Reservoir and `tdd` move by the cycle's insulin at its 279, and the Swan IOB
  by what it delivers above or below the profile (see
  [Insulin on board](#insulin-on-board)).
- Each cycle's insulin is in the daily total 10 seconds after its 279, and a
  `DailyBasal` record carrying the total is written 90 seconds after it. The
  total starts again at the pump's midnight.
- A suspend does not take back the cycle under way; later 279s say suspended.
  A resume after a suspend that spanned a 279 writes a 279 at the resume and
  restarts the cadence from it. A resume within the suspend's own cycle writes
  none, and delivery restarts at the next 279.
- The active profile's segment boundaries are followed at each 279, rescaling a
  running temp rate as a pump does. A rate staged with `basal_rate` holds until
  the next boundary.
- With Control-IQ on, each 279 is source 3 at `controliq_algorithm_rate` (U/hr;
  negative, the default, runs the profile rate), or source 1 without a CGM.
  Every change of mode is written as a `ControlIQPcmChange` (230) record
  (`currentPcm` 0 no control, 1 open loop, 2 no CGM, 3 closed loop): a suspend,
  a resume or a switch at once, a CGM lost or found at the next 279.
- Every temp rate set over Bluetooth writes a `SetTempRateResponse` (309) record
  with its `tempRateId`; one started with `/api/state/tempbasal/start` (the
  pump's own screen) has none.
- Advancing the clock writes every 279 and record due over the step, in order
  and at its own instant, however coarse the simulator's ticks. Setting the
  clock writes none and keeps the cycle's phase.

`GET /api/state` reports the cycle as `basal_cycle`: `enabled`, `next_cycle`
(and `next_cycle_pump_seconds`), `latest_cycle`, the latest 279's `rate` (U/hr)
and `source`, `daily_total_basal`, `pcm`, `cgm_available` and
`controliq_algorithm_rate`.

### Insulin on board

`ControlIQIOBResponse` carries two figures, and `iobType` says which one the
pump shows (pumpX2's `getPumpDisplayedIOB`):

- `mudaliarIOB` is bolus insulin alone, over the active profile's
  `insulin_duration` (5 hours with no profile). It is shown with Control-IQ off
  (`iobType` 0). `mudaliarTotalIOB` is the full size of the boluses it counts,
  and `timeRemainingSeconds` the time until the last of them stops counting.
- `swan6hrIOB` also counts basal delivered above and below the profile rate (a
  temp rate, Control-IQ, a suspend), over six hours, and never goes below zero.
  It is shown with Control-IQ on (`iobType` 1).

A bolus counts what it has delivered so far, dated at its start, and a bolus
cut short counts what it delivered. Tandem does not publish either curve, so
each dose decays linearly over its duration: what is left of a bolus is never
more than the bolus, and none of it is left once the duration has passed.
`NonControlIQIOBResponse` reports the Mudaliar figures.

`PUT /api/state` with `iob` replaces every dose the pump has counted with one of
that many units given now, which then wears off like a bolus. `GET /api/state`
reports `insulin.iob` (the one shown), `iob_type`, `mudaliar_iob` and
`swan_iob`.

### Pump-initiated actions

Each action moves every driver-visible response consistently and raises the
qualifying events a real pump would raise. A suspend is not a flag: it halts an
in-progress bolus and any running temp rate, records each ending in the history
log, raises an alarm when the reason is one, and emits a qualifying event for
each — the pile-up a driver's reconciliation actually has to survive. An
occlusion stands in `AlarmStatusResponse` as `OCCLUSION_ALARM` until the alarm
is cleared. Any other alarm suspend raises `RESUME_PUMP_ALARM`, modelled on a
pump that asks to be resumed after its alarm (not confirmed on firmware), so
the app's `ResumePumpingRequest` is refused until it is dismissed (see
[Alerts, alarms and malfunctions](#alerts-alarms-and-malfunctions)).

```bash
# A bolus the pump started itself (source id 0, not the app's 8), taking 50 s
curl -X POST http://127.0.0.1:8080/api/state/bolus/start \
  -d '{"units":2.5,"duration_seconds":50}'
# ... or at an explicit delivery rate, with a chosen id and the app as source
curl -X POST http://127.0.0.1:8080/api/state/bolus/start \
  -d '{"units":2.5,"rate":0.05,"bolus_id":77,"source":"remote"}'

# Hold it open: still in progress, delivering nothing
curl -X POST http://127.0.0.1:8080/api/state/bolus/stall
curl -X POST http://127.0.0.1:8080/api/state/bolus/resume

# End it, cut short or in full (both write the LastBolusStatus record)
curl -X POST http://127.0.0.1:8080/api/state/bolus/abort
curl -X POST http://127.0.0.1:8080/api/state/bolus/complete
curl -X POST http://127.0.0.1:8080/api/state/bolus/abort -d '{"delivered_units":1.2}'

# Temp rate, by percentage of the profile rate or as an absolute U/hr
curl -X POST http://127.0.0.1:8080/api/state/tempbasal/start \
  -d '{"percent":150,"duration_minutes":30}'
curl -X POST http://127.0.0.1:8080/api/state/tempbasal/start \
  -d '{"rate":1.2,"duration_minutes":30}'
curl -X POST http://127.0.0.1:8080/api/state/tempbasal/stop

# Stop and restart delivery. reason: user | occlusion | alarm
curl -X POST http://127.0.0.1:8080/api/state/suspend -d '{"reason":"occlusion"}'
# An alarm or occlusion that stops delivery but leaves the temp rate in force:
# no TempRateCompleted, and the temp rate runs again after the resume, to its
# programmed end. Observed on a Mobi for an occlusion stop. Without keep_temp
# the stop ends the temp; a user suspend cannot keep it.
curl -X POST http://127.0.0.1:8080/api/state/suspend -d '{"reason":"alarm","keep_temp":true}'
curl -X POST http://127.0.0.1:8080/api/state/suspend -d '{"reason":"occlusion","keep_temp":true}'
# Resume on the pump's screen, acknowledging every standing notification but a
# malfunction (each with its cleared record) ...
curl -X POST http://127.0.0.1:8080/api/state/resume
# ... or leaving them standing
curl -X POST http://127.0.0.1:8080/api/state/resume -d '{"clear_alarms":false}'

# Stage history that predates the connection
curl -X POST http://127.0.0.1:8080/api/state/history/append \
  -d '{"type":"BolusCompleted","seconds_ago":3600,"data":{"bolusId":9,"unitsDelivered":1.5}}'

# Stage a long history in one call, oldest first ...
curl -X POST http://127.0.0.1:8080/api/state/history/bulk \
  -d '{"records":[{"type":"PumpingSuspended","seconds_ago":7200},{"type":"PumpingResumed","seconds_ago":6600}]}'

# ... or erase it, restarting the sequence numbers (at 1 unless start_sequence says otherwise)
curl -X POST http://127.0.0.1:8080/api/state/history/erase -d '{}'

# Raise an arbitrary qualifying-event bitmask (here: remainingInsulin)
curl -X POST http://127.0.0.1:8080/api/state/qualifyingevent -d '{"bitmask":262144}'

# Press and hold the pump's button in fill tubing mode, as a person does to fill
# the tubing: down, then up, or a hold that releases itself after hold_seconds
curl -X POST http://127.0.0.1:8080/api/state/filltubing/button -d '{"down":true}'
curl -X POST http://127.0.0.1:8080/api/state/filltubing/button -d '{"down":false}'
curl -X POST http://127.0.0.1:8080/api/state/filltubing/button -d '{"hold_seconds":3}'
```

Each press and release is streamed to the app as a signed
`FillTubingStateStreamResponse` (button state 1 down, 0 up) on CONTROL_STREAM,
under the transaction ID of the `EnterFillTubingModeRequest` that opened the
mode, as a pump streams it. The button only fills tubing in that mode, so
outside it, or before the app has authenticated, the action returns `409`.
What a hold fills, and the pump stopping a long one, are under [Cartridge change,
tubing and cannula fills](#cartridge-change-tubing-and-cannula-fills).

Every action returns the full state snapshot, so a test rarely needs a second
call. An action that cannot apply (a second concurrent bolus, resuming an
unsuspended pump) returns `409`.

### Cartridge change, tubing and cannula fills

The pump runs the three procedures a cartridge change takes, streaming each one's
progress to the app as signed messages on CONTROL_STREAM, so a driver's
cartridge, tubing and cannula wizards can run end to end. Delivery has to be
suspended first.

```bash
# Short timings for a test (the defaults are 5 s to retract, 3 s to check the
# cartridge, 0.5 U/s of tubing fill and 60 s the longest one press fills)
curl -X PUT http://127.0.0.1:8080/api/state \
  -d '{"suspended":true,"cartridge_ready_seconds":0.5,"cartridge_detect_seconds":1,"max_fill_seconds":30}'

# After the app's EnterChangeCartridgeModeRequest: finish retracting now
# instead of after cartridge_ready_seconds
curl -X POST http://127.0.0.1:8080/api/state/cartridge/ready -d '{}'

# The person puts in a new cartridge holding 300 U (at most the reservoir's
# capacity, 300 U)
curl -X POST http://127.0.0.1:8080/api/state/cartridge/insert -d '{"units":300}'

# Lose the FillCannulaStateStreamResponse, so the app's fill times out
curl -X PUT http://127.0.0.1:8080/api/state -d '{"fill_cannula_stream_lost":true}'

# Stage a cartridge already checked and waiting for its tubing fill
curl -X PUT http://127.0.0.1:8080/api/state -d '{"cartridge_loaded":true}'
```

- **Change cartridge.** An accepted `EnterChangeCartridgeModeRequest` is followed
  by `EnterChangeCartridgeModeStateStreamResponse` state 0 (retracting) and,
  `cartridge_ready_seconds` later or at `cartridge/ready`, state 2
  (`READY_TO_CHANGE`), both under the request's transaction ID. Only then does
  `cartridge/insert` take a cartridge (`409` before, or outside the mode).
- **Cartridge check.** The pump takes `ExitChangeCartridgeModeRequest` as the new
  cartridge being in and checks it: `DetectingCartridgeStateStreamResponse`
  0, 20, 40, 60, 80 and 100% over `cartridge_detect_seconds`, under the exit's
  transaction ID. Before the 100% it sets the reservoir to the inserted units
  (with nothing inserted, to what the cartridge already held), writes a
  `CartridgeFilled` record (`insulinDisplay` whole units, `insulinActual`) and
  raises the `remainingInsulin` qualifying event. With
  `cartridge_detect_on_insert` the check runs at `cartridge/insert` instead,
  under the `EnterChangeCartridgeModeRequest`'s transaction ID, and the exit
  streams nothing; that is for exercising a driver that listens for the check
  before it exits, which TandemKit's wizard does.
- **Fill tubing.** While the button is held the tubing fills at
  `fill_tubing_units_per_second` of the pump's clock, taken from the reservoir at
  each release. A press held for `max_fill_seconds` is released by the pump
  itself, streaming the button's release. `ExitFillTubingModeRequest` is followed
  by `ExitFillTubingModeStateStreamResponse` under its transaction ID: state 1
  (`TUBING_FILLED`) when the tubing took insulin, with a `TubingFilled` record
  (`primeSize` the units, `completionStatus` 3) and the `remainingInsulin`
  event, or state 0 (`NOT_COMPLETE`) when it took none.
- **Fill cannula.** `FillCannulaRequest` is accepted (status 0) with delivery
  suspended, no procedure open and a nonzero `primeSizeMilliUnits`, and refused
  (status 1) otherwise. `FillCannulaStateStreamResponse` state 0 (filling)
  follows at once, and state 2 (`CANNULA_FILLED`) once the prime has gone in at
  `bolus_rate_units_per_second`, when the reservoir gives it up, a
  `CannulaFilled` record is written (`primeSize`, `completionStatus` 3,
  `infusionSetType` 0) and `remainingInsulin` is raised. With
  `fill_cannula_stream_lost` the fill happens but state 2 is never streamed; a
  `drop_response` fault naming `FillCannulaStateStreamResponse` does the same
  once.
- **Load status.** `LoadStatusResponse` follows the procedure: `CHANGE_CARTRIDGE`
  in change cartridge mode; `LOAD_CARTRIDGE` from the exit until a tubing fill
  takes insulin; `PRIME_TUBING` in fill tubing mode, with prime status `START`
  while the button is held and `ENTERED_CAN_EXIT` otherwise; `PRIME_CANNULA`
  while a cannula fill runs; and not loading otherwise. While a new cartridge
  waits for its tubing fill the pump refuses `EnterChangeCartridgeModeRequest`,
  as a Mobi did after an exit it took as the new cartridge being in, so a
  driver's resume-at-swap and finish-at-tubing-fill paths can both be reached.

The snapshot's `cartridge` object reports `load_state`, `loading_active`,
`ready_to_change`, `inserted_units`, `detecting`, `loaded`, `fill_tubing_units`
(filled since fill tubing mode opened), `fill_cannula_active` and the
`settings` above.

Much of this is modelled, not confirmed on firmware: the timings, the retracting
and filling state IDs (pumpX2 names only `READY_TO_CHANGE` and
`CANNULA_FILLED`), the check's progress steps, the load and prime status values,
the fill rate, a fill tubing exit's state, the refusals of a cannula fill, and
whether a Mobi checks a cartridge with nothing swapped. That the check runs under
the `ExitChangeCartridgeModeRequest`'s transaction ID follows pumpX2's capture.
The pump also raises `FILL_TUBING_STILL_IN_PROGRESS` when it stops a long fill;
the emulator does not yet, so a driver's prompt to confirm a paused fill cannot
be reached.
### Alerts, alarms and malfunctions

The pump's notifications are live state: five 64-bit masks, one per category,
which `AlertStatusResponse`, `AlarmStatusResponse`,
`MalfunctionBitmaskStatusResponse`, `ReminderStatusResponse` and
`CGMAlertStatusResponse` report. `HighestAamResponse` reports the standing
notification of the highest category (malfunction, alarm, alert, CGM alert,
reminder; lowest bit first) as `aamId` and, for a malfunction, its fault as
`faultId`; `ActiveAamBitsResponse` reports the masks of the category its
request byte names (2 alarm, 4 malfunction, as TandemKit asks), or of the
highest standing one, with every standing bit unacknowledged.

Each is raised and cleared by name, pumpX2's and TandemKit's enum name
(`LOW_INSULIN_ALERT`, the category suffix optional: `LOW_INSULIN`), or by bit
(`code`):

```bash
curl -X POST http://127.0.0.1:8080/api/state/alert -d '{"type":"LOW_INSULIN"}'
curl -X POST http://127.0.0.1:8080/api/state/alarm -d '{"type":"RESUME_PUMP_ALARM"}'
curl -X POST http://127.0.0.1:8080/api/state/alarm -d '{"type":"OCCLUSION_ALARM","message":"Occlusion"}'
# A malfunction by bit (9 is MOTOR), with the fault HighestAam reports beside it
curl -X POST http://127.0.0.1:8080/api/state/malfunction -d '{"code":9,"fault_id":8305}'
curl -X POST http://127.0.0.1:8080/api/state/reminder -d '{"type":"SITE_CHANGE"}'
curl -X POST http://127.0.0.1:8080/api/state/cgmalert -d '{"type":"LOW_CGM_ALERT"}'

# Acknowledged on the pump's screen (by body or query)
curl -X DELETE http://127.0.0.1:8080/api/state/alert -d '{"type":"LOW_INSULIN"}'
curl -X DELETE 'http://127.0.0.1:8080/api/state/alarm?code=18'
```

Raising sets the bit, writes the activation record (`AlertActivated`,
`AlarmActivated`, `CgmAlertActivated` or `Malfunction`, naming it by its bit as
`alertId`/`alarmId`/`malfId`; a malfunction's `faultLocatorData` is its fault;
a reminder writes none) and sends the category's qualifying event: `ALERT` (1),
`ALARM` (2), `REMINDER` (4), `MALFUNCTION` (8) or `CGM_ALERT` (16). Clearing
writes `AlertCleared`, `AlarmCleared` or `CgmAlertCleared` and sends the event
again. A notification already standing answers `409`, as does clearing one that
is not; an unknown name `400`. `malfunction` defaults its `fault_id` to `0x2071`
(8305), pumpX2's documented example.

The app clears them with `DismissNotificationRequest`, which writes the same
cleared record, and is answered with status 1 for a malfunction, which stays:
a malfunction is cleared only by `DELETE /api/state/malfunction` or
`clear_alerts`. The emulator's own conditions use the same masks: an occlusion
stop raises `OCCLUSION_ALARM`, another alarm stop `RESUME_PUMP_ALARM`, a
reservoir under 20 U `LOW_INSULIN_ALERT` and a battery under 20%
`LOW_POWER_ALERT`, each once until the level recovers. Only the bits and
records are modelled: a malfunction does not stop delivery, and no alarm but
the two resume-pump alarms refuses a command.

### A pump already in use (scenarios)

A driver pairing with a pump that has been delivering for hours finds boluses
in its history log, insulin on board, a last bolus and perhaps a temp rate
still running. A scenario stages all of that at once, consistently: the
emulator replays the window on a frozen clock, starting its length ago, and
puts each bolus, temp rate, suspend and resume through the same transitions
the protocol and the actions above use, stepping the clock through every
instant in between. So the `BolusActivated`/`BolusCompleted`,
`TempRateActivated`/`TempRateCompleted` and `PumpingSuspended`/`PumpingResumed`
records, a `BasalDelivery` (279) and `DailyBasal` record every 5 minutes, the
reservoir, both IOB figures, `LastBolusStatus` and `CurrentBasalStatus` agree
with each other, as on a pump that ran through them. The clock then goes back
to what it was and carries on from there.

```bash
# At startup, before any driver connects
./faketandem -transport virtual -scenario recent-doses
./faketandem -transport virtual -scenario my-scenario.json

# Or later, with no driver connected
curl -X POST http://127.0.0.1:8080/api/state/scenario -d '{"preset":"recent-doses"}'
curl -X POST http://127.0.0.1:8080/api/state/scenario -d '{
  "hours": 6,
  "basal_profile": [{"start": "00:00", "rate": 0.8}, {"start": "07:00", "rate": 1.1}],
  "events": [
    {"minutes_ago": 200, "type": "bolus", "units": 3.0, "source": "remote"},
    {"minutes_ago": 75,  "type": "bolus", "units": 1.5},
    {"minutes_ago": 30,  "type": "bolus", "units": 2.0, "delivered_units": 1.2},
    {"minutes_ago": 20,  "type": "temp_basal", "percent": 150, "duration_minutes": 60}
  ]}'
```

| Preset | What the pump holds |
|---|---|
| `recent-doses` | Six hours on a 0.85 U/hr profile: boluses from the pump's screen and from an app (one stopped at 1.2 of 2 U, the last bolus), a 0% temp rate, a suspend and resume, and a 150% temp rate with 40 minutes left. A 279 every 5 minutes at the rate in force: 0.85, the temp rates' 0 and 1.275, and 0 while suspended. About 3.2 U IOB with Control-IQ off. |
| `scheduled-basal` | Six hours of the profile's scheduled basal and nothing else: a 279 every 5 minutes at 0.85 U/hr, no bolus, no IOB. |
| `pump-boluses` | Six hours on 0.85 U/hr with boluses from the pump's screen only (4.5, 1.0, 5.0 and 0.8 U, the last 15 minutes ago), no temp rate or suspend. About 4.9 U IOB, none of it from an app. |
| `app-doses` | Six hours on 0.85 U/hr driven by another app over Bluetooth: three app boluses and four app temp rates, each with its `SetTempRateResponse` record, one stopped early and a 50% one still running with 35 minutes left. About 1.5 U IOB. |
| `suspended-now` | Six hours on 0.85 U/hr, two pump boluses, then a suspend 45 minutes ago that is never resumed: the pump reads suspended at the first connection. About 2.0 U IOB. |
| `stopped-boluses` | Six hours on 0.85 U/hr with boluses stopped part-way (3.0 U at 1.0, 2.5 U at 1.8) and a last bolus stopped before it delivered anything, so `LastBolusStatus` reads 0 U. About 2.7 U IOB. |
| `control-iq` | Six hours with Control-IQ on throughout and still on: its rate moves between 0 and 1.4 U/hr, two automatic boluses (source 7) and one from the pump's screen. Every 279 is Control-IQ's. About 3.1 U IOB. |
| `pump-profile-differs` | Six hours on a six-segment profile (0.6 to 1.1 U/hr, every segment at most 4 hours, so any window crosses a change), a pump bolus and a 130% temp rate: a pump whose profile is not the app's. About 1.0 U IOB. |
| `day-of-use` | Twenty-four hours on 0.85 U/hr: boluses from the pump and an app (one stopped short), 0%, 120% and 70% temp rates from an app, a 25-minute suspend. About 290 279s, four times the 6-hour window a setup history load reads. About 3.7 U IOB. |
| `out-of-shelf-mode` | A Mobi as one came to setup in a field log: six boluses 201 days ago on a right clock, a suspend and a `ShelfMode` record; woken 7 h 20 min ago with its clock restarted at 2008-01-01 and no record of it (`NewDay`, `ArmInit`, `VersionInfo`), set to 2020-01-01 on the pump four minutes later (`DateChange`, `TimeChanged`), and suspended since. The clock reads 2020-01-01 07:16, 6.9 years behind. No IOB. |
| `pump-reset` | Six hours on 0.85 U/hr, then a suspend and a reset three hours ago with no `ShelfMode` record: the clock restarts at 2008-01-01 with no record. Resumed on that clock, and a 1.5 U pump bolus an hour ago. About 1.4 U IOB. |
| `reboot-kept-clock` | Six hours on 0.85 U/hr: a 2.0 U pump bolus 45 minutes ago, then a stop and a reboot 30 minutes ago that keeps the clock (`ArmInit`, `VersionInfo`, no clock change), resumed, and a 1.0 U bolus 10 minutes ago. Every record is dated right. About 3.7 U IOB. |
| `clock-set-back` | Six hours on 0.85 U/hr: the user sets the pump's clock back an hour on its screen two hours ago, gives 1.5 U on that clock, and sets it forward again an hour ago (a `TimeChanged` record each way); 1.0 U 30 minutes ago. About 2.0 U IOB. |
| `clock-drifted-ahead` | Six hours on 0.85 U/hr with three pump boluses, on a pump whose clock drifted 7 minutes ahead before the window with no record of it: every record is stamped 7 minutes ahead, and only the pump's clock against the phone's tells. Past TandemKit's 5-minute skew threshold, inside its 24-hour trust limit. About 2.5 U IOB. |
| `clock-nudged-back` | Six hours on 0.85 U/hr, on a pump 3 minutes ahead with no record of it: 1.0 U 35 minutes ago, the clock set back 3 minutes on its screen a minute later (`TimeChanged`), and 0.8 U a minute after that, stamped before the bolus ahead of it. The clock ends right. About 2.0 U IOB. |
| `clock-set-ahead-hours` | Six hours on 0.85 U/hr: the clock set six hours ahead on the pump's screen 150 minutes ago, as for a flight east (`TimeChanged`, and `DateChange` when it crosses midnight), with pump boluses on both sides. The clock ends six hours ahead of the zone it was set in: past the skew threshold, inside the trust limit. About 2.1 U IOB. |
| `clock-date-set-back` | Six hours on 0.85 U/hr: the date set back 31 days on the pump's screen two hours ago, time of day left alone (`DateChange`, no `TimeChanged`), and 1.2 U an hour ago, stamped a month before the boluses ahead of it. The clock ends 31 days behind, past the trust limit. About 1.6 U IOB. |
| `clock-jumped-back` | Six hours on 0.85 U/hr: the clock goes back two days three hours ago with no record and no reboot, so every earlier record is stamped two days after every later one and nothing explains it. No pump is known to do this; a reader can find it only by a stamp running back. One pump bolus after it. The clock ends two days behind. About 1.1 U IOB. |
| `clock-fall-back` | Six hours on 0.85 U/hr across a DST change back the phone made on its own: the pump starts an hour ahead (no record) and is set an hour back on its screen 180 minutes ago, ending on the phone's time; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-spring-forward` | As `clock-fall-back`, the other way: the pump starts an hour behind and is set an hour ahead; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-travel-east` | A trip three hours east with the phone already moved: the pump starts three hours behind (no record) and is set three hours ahead 180 minutes ago, ending on the phone's time; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-travel-west` | As `clock-travel-east`, three hours west; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-travel-12h-east` | As `clock-travel-east`, twelve hours (a `DateChange` too when the change crosses midnight); a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-travel-12h-west` | As `clock-travel-12h-east`, twelve hours west; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-73h-ahead` | The clock set 73 hours ahead on the pump's screen 180 minutes ago (`TimeChanged`, `DateChange`), ending past the 24-hour trust limit, so the app has to set it; a 2.0 U pump bolus before it, a 150% temp rate running across it and a 1.0 U bolus after it. About 1.1 U IOB. |
| `clock-jumped-ahead` | The clock goes nine years ahead with no record and no reboot three hours ago: a 2.0 U pump bolus before it, 1.0 U after. Every stamp still runs forward, so a reader cannot tell the jump from time passing; one that carries the app's clock write back to the earlier bolus dates it nine years early. No pump is known to do this. About 1.1 U IOB. |

- `hours` (default 6) is how far back the replay starts, at least the oldest
  event's age. Event times are `minutes_ago`, before the end of the replay.
- Events: `bolus` (`units`; `delivered_units` to stop it short; `source`
  `pump`, the default, or `remote`, or a `source_id`; `bolus_id`;
  `duration_seconds`, else the pump's bolus rate), `temp_basal` (`percent` or
  `rate` in U/hr, `duration_minutes`; `source` `remote` also writes the
  `SetTempRateResponse` record), `temp_basal_stop`, `suspend` (a user suspend),
  `resume`, and `control_iq_rate` (`rate` in U/hr Control-IQ runs at from its
  next cycle, negative for the profile's; needs `state.closed_loop_enabled`).
  Overlapping boluses and a bolus while suspended are refused.
- Clock events: `shelf_mode` writes a `ShelfMode` record and puts the pump on
  the shelf, where it writes nothing and the replay jumps to the next event;
  `reset` reboots it, writing `ArmInit` and `VersionInfo` and restarting its
  time since reset, and restarts its clock at 2008-01-01 with no record (a
  `NewDay` marks the new date) unless `keep_clock`. Both need delivery
  suspended, as a pump goes on the shelf and comes back from a reset. A pump
  woken from shelf mode lost its clock; whether a reset otherwise does is not
  known. `clock_set` (`delta_seconds`) is a person setting the date and time on
  the pump, with its `TimeChanged`/`DateChange` records, as `POST
  /api/state/time`; `clock_jump` (`delta_seconds`) moves the clock with no
  record at all, which only a reset does on a pump. An event at the window's
  start (`minutes_ago` equal to `hours` × 60) comes before its first
  `BasalDelivery` record, so a `clock_jump` there stands for a drift from before
  the window and moves every stamp.
- `basal_profile` is the active profile's basal schedule, segments from
  `00:00` on the pump's clock with their `rate` in U/hr. Each 279 carries the
  rate in force at its cycle: the segment's, a temp rate's percent of it, or 0
  while suspended. It stays the pump's profile after the replay. Without it the
  pump's active profile stands (one segment at 0.85 U/hr on a fresh emulator).
- `state` is staged at the start of the window, as `PUT /api/state` stages it.
  Reservoir and battery are what the replay leaves of them. With
  `basal_profile`, leave out `state.basal_rate` and `state.idp_profiles`.
- `basal_cycle` (default true) turns the [basal cycle](#basal-cycle) on from
  the window's start, and it stays on. Off, basal is delivered continuously and
  no 279 is written.
- A scenario replaces the pump's past: the history log restarts at sequence 1,
  and the doses IOB counted and the last bolus are forgotten. It is refused
  (`409`) while a driver is connected, a bolus is in progress, a temp rate is
  running or delivery is suspended. No qualifying events are raised.

The response carries the scenario's `boluses`, `temp_rates`, every 279 it
wrote in `basal_deliveries` (sequence, time, `source`: profile, temp, suspended
or control_iq, and the rate), the window's `start` and `end`, how many
`records` it wrote, the `final` readings a driver will see (IOB, profile and
current rate, last bolus id, reservoir), and the state snapshot.

### History log

`GET /api/history?since=<sequence>&limit=N` is the full history feed. The
50-record tail in `GET /api/state` is a convenience and stays as it was, but a
scenario that runs for a while loses records off the front of it without being
told; this endpoint does not.

The snapshot's history also carries `latest_time`, the latest instant any
record was written at, which is not the last record's once the clock has been
moved back.

`since` is exclusive — the last sequence you already have — so a poller hands
back the previous page's `next_since` unchanged. `limit` defaults to 200 and is
capped at 5000; `truncated` says the limit cut the page short.

```bash
curl http://127.0.0.1:8080/api/history
curl 'http://127.0.0.1:8080/api/history?since=120&limit=500'
```

Each entry carries:

| Field | Meaning |
|---|---|
| `sequence` | The record's sequence number, as `HistoryLogStatusResponse` reports it. |
| `type_id` / `type` | The pumpX2 numeric type id and its name. |
| `time` | The record's **true instant** on the pump's Clock (RFC3339, UTC). |
| `pump_seconds` | The same instant **as it went on the wire**: pump-epoch seconds with the skew and the pump's zone applied. `pump_time` is the same value under the name the state snapshot has always used. |
| `data` | The record's own **wire fields**, named exactly as pumpX2 and TandemKit name them. Nothing else is in here. |
| `extra` | Pump-side context the 26-byte record format has no room for — a temp rate's delivered volume, the reason string behind a suspend, the alert type behind an alarm. It never reaches the wire, and is kept separate so it cannot be mistaken for a record field. |
| `source_nibble` | The high nibble of the record's type-id word (1 on Mobi captures, 0 on older ones). The driver masks it off. |

Records are written by one writer per type, whichever path produced them, so a
consumer never has to know whether a record came from the protocol handler, a
harness action or a simulator tick. Old field names (`units`, `minutes`,
`unitsDelivered`, `endReasonId`, …) are still accepted as **input** aliases when
staging history, so existing scenario files keep working.

`TempRateCompleted.timeLeft` is in milliseconds, whole minutes, as a pump writes
it.

### Request log

The pump's own record of the exchange: every parsed inbound message with its
cargo, every outbound response with its fragments and **how many of them
actually went out**, every qualifying-event notification, every connection
change and every armed fault. It is the pump-side equivalent of a driver's
sent-message spy, and the only way to tell "the pump never answered" apart from
"the driver ignored the answer".

Entries live in a ring buffer with monotonically increasing sequence numbers.
`oldest_seq` in the response is the oldest record still held: a poller whose
`since` is below it lost records to the ring's turnover.

```bash
curl http://127.0.0.1:8080/api/log
curl 'http://127.0.0.1:8080/api/log?since=42'
curl -X DELETE http://127.0.0.1:8080/api/log
```

### Link parameters (ATT MTU)

`GET /api/transport` reports the ATT MTU in force and what it lets one
notification carry; `PUT` (or `PATCH`) changes it.

The emulator defaults to 23, the Bluetooth spec minimum, which allows 20-byte
notifications: 2 bytes of `[remainingPackets][txId]` framing plus 18 bytes of
message, exactly what pumpX2's `Packetize` produces. A real
Mobi paired with the official iOS app negotiates a much larger MTU, so most
responses reach the phone as a **single** notification with `remaining=0`
instead of a run of 18-byte fragments.

Raising the MTU here reproduces that: responses are re-framed to the largest
chunk it allows, with the message bytes unchanged. Both receivers handle either
framing without a special case — TandemKit's `BTResponseParser` and pumpX2's
`PacketArrayList` read the remaining-fragment counter and never a fragment's
length — so this is the knob for exercising a driver's reassembler against both
the fragmented and the unfragmented case.

```bash
curl http://127.0.0.1:8080/api/transport
# {"att_mtu":23,"max_notification_bytes":20,"max_message_bytes_per_notification":18,"mtu_configurable":true}

# What a real Mobi over iOS looks like: most responses in one notification.
curl -X PUT http://127.0.0.1:8080/api/transport -d '{"att_mtu":247}'

# Back to the fragmented default.
curl -X PUT http://127.0.0.1:8080/api/transport -d '{"att_mtu":23}'
```

Only the virtual transport supports this (`mtu_configurable` says so): the Linux
GATT transport lets gatt negotiate the MTU with the connecting central and does
not expose the result, so a `PUT` there returns 501. Set the starting value with
`-virtual-mtu`.

### Fault injection

Faults are armed against the next matching message, or against every match.
Scope one with `message` (either half of a request/response pair names the same
exchange, case-insensitively), `opcode` and/or `characteristic`; leave them all
out and the fault applies to the next message of any kind.

```bash
# The pump acts on the next SetTempRate and the answer never arrives.
# State changes are applied BEFORE the drop decision, so this is genuinely
# "applied but the response was lost", not "nothing happened".
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"drop_response","message":"SetTempRateRequest"}'

# Hold every CurrentBolusStatus answer back by 2 s
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"delay_response","message":"CurrentBolusStatusRequest","delay_ms":2000,"every":true}'

# Refuse the next two: answer ErrorResponse and do not act on them
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"error_response","message":"InitiateBolusRequest","error_code":3,"count":2}'

# Cut the link instead of answering at all
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"disconnect","message":"HistoryLogRequest","after":"request"}'

# Cut it after exactly 2 fragments of a multi-fragment response
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"disconnect","message":"BolusCalcDataSnapshotRequest","after":"partial_response","fragments_sent":2}'

# Drop the second fragment of every multi-fragment response on CurrentStatus,
# so the central sees a message that starts and never finishes (virtual only)
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"drop_fragment","characteristic":"CurrentStatus","index":1,"every":true}'

# Lose one record of the next history stream. Natively encoded messages
# (history records, alarm status) only match a fault that names them.
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"drop_response","message":"HistoryLogStreamResponse"}'

# Or thin the stream: lose every 5th notification fragment, wherever it falls
curl -X POST http://127.0.0.1:8080/api/faults \
  -d '{"kind":"drop_fragment","every_nth":5,"every":true}'

# Refuse the next quick-pair reconnect even though a long-term key is cached,
# forcing the client back into a full pairing
curl -X POST http://127.0.0.1:8080/api/faults -d '{"kind":"reject_quick_pair"}'

# Radio off and on (virtual transport only): drops the central and refuses
# new connections until it is restored
curl -X POST http://127.0.0.1:8080/api/faults -d '{"kind":"radio_off"}'
curl -X POST http://127.0.0.1:8080/api/faults -d '{"kind":"radio_on"}'

# List, clear one, clear all
curl http://127.0.0.1:8080/api/faults
curl -X DELETE http://127.0.0.1:8080/api/faults/3
curl -X DELETE http://127.0.0.1:8080/api/faults
```

Fault fields: `kind` (required), `message`, `opcode`, `characteristic`, `count`
(default 1), `every`, `delay_ms`, `error_code`, `after`, `fragments_sent`,
`index`, `every_nth`.
Radio faults are applied immediately rather than stored — "the radio is off" is
a condition, not something that happens to the next message — and return `501`
on a transport that cannot switch its radio (i.e. the real BLE one).

**`drop_fragment`.** The other fault kinds work in whole messages; this one
works in single BLE notifications, which is the loss a real radio actually
produces. Take either `index` — the fragment's position within its own message,
so `0` is the first notification of every message and `1` the second — or
`every_nth`, which drops every Nth fragment seen on the characteristic
regardless of where message boundaries fall. It cannot be scoped by `message`
or `opcode` (a fragment on the wire carries neither; such a request is refused
with `400`), and it returns `501` on a transport that cannot filter
notifications. Arming one restarts the fragment counting. The pump's own
request log still records the response as fully sent — the loss happens below
the router, which is exactly the asymmetry a driver has to cope with.

**`error_response`.** `ErrorResponse` (opcode 77) cannot be produced through
the message codec — `ErrorResponse` is not in pumpX2's `Messages` table, which
is where cliparser's encode looks names up — so it is framed by the encoder
in `pkg/protocol` and sent on `CurrentStatus`, where the
driver looks for it, whatever characteristic the rejected request arrived on.
The cargo is `[requestCodeId][errorCodeId]`: the opcode of the request being
rejected and the `error_code` the fault carries. The request is refused, not
handled, so the pump's state does not change; a fault scoped by a response
opcode alone is only seen on the response path, after the handler ran. Clearing
`handler.ErrorResponseEncoder` makes the fault behave as a drop and say so in
the emulator log and in the request log's `note` field, rather than letting a
harness believe it exercised an error path it did not. Note that a driver may
treat an `ErrorResponse` on a control characteristic as no response at all.

### Signed responses

Most `Control` responses — `SuspendPumpingResponse`, `InitiateBolusResponse`,
`SetTempRateResponse`, `BolusPermissionResponse` and the rest of the set pumpX2
marks `signed` — carry a 24-byte trailer: a little-endian `timeSinceReset`
followed by an HMAC-SHA1 over every preceding byte of the message, keyed with
the session key derived during JPAKE: the HKDF of the pump's round 3 nonce and
the derived secret (`jpake.SessionKey`), new for each connection, which is the
key pumpX2 and TandemKit sign their requests with.

These are now signed correctly. The message codec cannot do it: cliparser takes
its signing inputs only from the environment, and it uses the raw ASCII bytes of
`PUMP_AUTHENTICATION_KEY` as the HMAC key rather than decoding it, so a binary
JPAKE-derived key cannot be handed to it at all — left alone it signs every
signed message with the ASCII of its own `IGNORE_HMAC_SIGNATURE_EXCEPTION`
placeholder, which no driver will accept. The Go codec reproduces that exactly,
so the router re-signs whichever codec encoded the message: the cargo is kept
verbatim, and only the trailer and the CRC are rebuilt, with the pump's real key
and its current time since reset. Responses that are not signed go out exactly
as the codec encoded them, byte for byte.

Which messages are signed comes from `pkg/protocol/signed_messages.go`, a table
generated from TandemKit's `MessageProps` declarations. Regenerate it with:

```bash
go test ./pkg/protocol -run TestSignedMessageTableMatchesTandemKit -update
```

That test also runs as a check: with a TandemKit checkout present (beside this
repo, or at `FAKETANDEM_TANDEMKIT_CORE`) it fails if the table and the catalog
have drifted apart in either direction. A jar-gated test in `pkg/pumpx2`
independently cross-checks the table against pumpX2 itself, by encoding the
same message twice under different keys and seeing whether cliparser's output
changes.

## pumpX2 is optional

faketandem used to run every message through pumpX2's `cliparser` jar (one JVM
for the life of the emulator) and every pairing through pumpX2's `jpake-server`
(one JVM per pairing). Both are now ported to Go and are the defaults:

- **`pkg/pumpx2/messages`** is pumpX2's message library in Go. Each of its 281
  message classes is a Go type, with typed fields, constructors and `Parse`, in
  a package per characteristic (`authentication`, `control`, `controlstream`,
  `currentstatus`, `historylog`), one file per class beside its test. Around
  them are the same `Messages`/`OPCODES` tables, characteristic resolution,
  `PacketArrayList` reassembly and CRC/HMAC checks as `cliparser`, the
  `toString()` that faketandem reads a request's fields from, and `encode`'s
  constructor choice and JSON-to-Java argument conversion. Its
  [README](pkg/pumpx2/messages/README.md) sets out the conventions.
- **`pkg/jpake`** is pumpX2's `EcJpake` (mbed TLS's EC-JPAKE on P-256), and
  `handler.JPAKEAuthenticator` runs the pump's side of pairing with it as
  `jpake-server` does, failing at the same round for a wrong code or a bad proof.

pumpX2 is still there to check against, or to run instead:

```bash
# Answer with the Go codec, but also run every message through cliparser and
# log any difference as "pumpX2 parity mismatch" (an ERROR line).
go run . -transport virtual -message-codec compare -pumpx2-jar-path cliparser.jar

# Run on pumpX2 alone, as faketandem used to.
go run . -transport virtual -message-codec pumpx2 -jpake-mode pumpx2 -pumpx2-jar-path cliparser.jar
```

Tests hold the Go types to the jar:

- Each message type's test runs the jar's recorded answers for that class
  (`<package>/testdata/<Class>.jsonl`, plain JSON lines) through it, and ports
  pumpX2's own test of the class. Across the 281 classes that is ~4,800 framed
  messages to parse (every `OPCODES` entry, with zeroed, random, all-0xFF,
  signed, wrong-size and misdirected cargo, plus framing faults) and ~3,100 to
  build (every class's no-arg form and each of its constructors with zero,
  typical, random, extreme, negative and lossy JSON arguments). Each must print
  the jar's own `toString` or packets exactly, or fail where the jar fails, in
  every `go test`, without a JVM.
- `parity/testdata/catalog.json` is what the jar reports about every class
  (props, printed fields, constructors, the `Messages` and `OPCODES` tables),
  and the registry of Go types is checked against it.
- With `FAKETANDEM_TEST_CLIPARSER_JAR` set, the recorded answers are checked to
  be what the jar answers today, the bridge (the `ParsedMessage`/`EncodedMessage`
  a handler sees) is run against the jar's, and `compare` mode is run over all of
  them expecting no mismatch. The JPAKE tests pair the Go pump side with
  pumpX2's own client, and a Go client with `jpake-server`.

After a pumpX2 change, regenerate the catalog and re-record with the new jar:

```bash
tools/pumpx2catalog/regen.sh path/to/cliparser.jar
FAKETANDEM_TEST_CLIPARSER_JAR=path/to/cliparser.jar \
  go test ./pkg/pumpx2/messages/parity -update-golden
```

A class the new catalog adds fails `TestEveryJarClassIsImplementedWithItsPropsAndConstructors`
until it has a Go type. Two things are deliberately left out:
`HistoryLogStreamResponse` keeps its history log records as raw bytes, where
pumpX2's `toString` prints its 185 history log classes (it is a pump-to-app
stream no client writes, so its parse is not compared), and the jar path's habit
of reading an exception's text as a message name when `cliparser` prints no
message, where the Go codec leaves the name empty; no handler matches either.
