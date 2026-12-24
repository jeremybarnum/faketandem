package state

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jwoglom/faketandem/pkg/log"
)

// PumpState represents the current state of the simulated pump
type PumpState struct {
	// Identity
	SerialNumber    string
	Model           string
	FirmwareVersion string
	APIVersionMajor int
	APIVersionMinor int

	// Time
	TimeSinceReset uint32 // seconds since pump was turned on
	CurrentTime    time.Time
	StartTime      time.Time // When simulation started

	// Authentication
	AuthKey         []byte
	signedStamp     uint32 // the time value the last signed request carried
	PairingCode     string
	IsAuthenticated bool

	// pairingCodeObservers are notified after every pairing code change, so
	// components holding their own copy of it (the pumpX2 bridge) stay in
	// step no matter which API set it. See SetPairingCode.
	pairingCodeObservers []func(string)

	// LongTermKey is the JPAKE-derived secret from a completed full pairing
	// (rounds 1a/1b/2/3/4). Real Tandem apps cache this on the phone and, on a
	// later BLE reconnect, skip straight to a "quick pair" that only re-runs
	// rounds 3/4 (fresh nonce + HKDF session key) against this cached secret
	// instead of repeating the full password-authenticated exchange. It
	// persists across BLE disconnects (unlike AuthKey, which is per-connection)
	// so the emulator can honor that quick-pair flow.
	LongTermKey []byte

	// UnpairForgetsKey makes DisconnectPumpRequest, which Tandem's apps call
	// Unpair, drop LongTermKey. What a real pump forgets at it is not known;
	// this is the worst case, for testing a driver that must not send it.
	UnpairForgetsKey bool

	// Insulin Delivery
	Basal *BasalState
	Bolus *BolusState
	iob   insulinOnBoard
	TDD   float64 // Total daily dose

	// Physical State
	Reservoir *ReservoirState
	Battery   *BatteryState
	Cartridge *CartridgeState

	// CGM
	CGM *CGMState

	// History Log
	HistoryLog *HistoryLogState

	// basalCycle is the 5-minute delivery cycle; see basal_cycle.go.
	basalCycle *basalCycle

	// Pump mode
	PumpingSuspended bool
	workflowMode     WorkflowMode
	// fillTubingTxID and fillTubingButtonDown are fill tubing mode's stream; see workflow.go.
	fillTubingTxID       uint8
	fillTubingButtonDown bool
	// cartridge is the rest of a cartridge change; see cartridge.go.
	cartridge cartridgeProcedure
	// idpProfiles are the insulin delivery profiles in slot order; see idp.go.
	idpProfiles []IDPProfile
	// suspendReason records WHY delivery is suspended ("user", "occlusion",
	// "alarm", ...). A driver cannot see it directly, but it decides which
	// history records and qualifying events a suspend produces, and a harness
	// asserts on it as pump-side truth.
	suspendReason string
	ControlIQMode int // 0=Normal, 1=Sleep, 2=Exercise

	// ClosedLoopEnabled reports whether Control-IQ closed-loop control is on.
	// It defaults to FALSE: a driver that reads closedLoopEnabled=true refuses
	// to enact temp basals and manual boluses at all, so a pump that claims
	// closed loop by default makes most of the control surface untestable.
	ClosedLoopEnabled bool

	// deliveryLimits backs the max bolus and max basal reads and writes, and
	// InitiateBolusRequest refuses a bolus above the max.
	deliveryLimits DeliveryLimits

	// refusals switches off refusals a test does not want; see refusals.go.
	refusals Refusals

	// Weight (kg) and TotalDailyInsulin (units) back the ControlIQInfo response.
	Weight            int
	TotalDailyInsulin int

	// LastBolus is the record of the most recently finished bolus.
	LastBolus *LastBolusRecord

	// Alerts/Alarms
	ActiveAlerts []Alert

	// lastAlertID backs the alert id allocator.
	lastAlertID uint32

	// clearedAlerts is the log of alarms that have been raised and cleared,
	// with the instant each was cleared. See ClearedAlert.
	clearedAlerts []ClearedAlert

	// AlarmBitmask is the pump's active-alarm set as AlarmStatusResponse
	// carries it: a 64-bit mask where bit N is the alarm whose
	// AlarmStatusResponse.AlarmResponseType raw value is N (bit 2 OCCLUSION_ALARM,
	// bit 3 PUMP_RESET_ALARM, bit 8 EMPTY_CARTRIDGE_ALARM, bit 18
	// RESUME_PUMP_ALARM, and so on). Alarms are pump-raised conditions that stop
	// or threaten insulin delivery, which is why they are modeled as a raw mask
	// a scenario can set directly. GetAlarmBitmask also reports the bit of each
	// standing alert a pump raises as an alarm (alertAlarmBits), so it clears
	// with the alert.
	AlarmBitmask uint64

	// nextBolusID backs GetNextBolusID's monotonic allocator.
	nextBolusID uint32
	// nextTempRateID backs NextTempRateID's monotonic allocator.
	nextTempRateID int

	// clock is the source of every "now" this state derives (see Clock). It
	// has its own mutex so Now() can be called with the main state mutex
	// already held, which the simulator does on every tick.
	clock Clock
	// pumpClockOffset skews the pump's own clock away from the clock's time.
	// Every timestamp put on the wire in pump-epoch seconds is shifted by it,
	// while internal durations (bolus progress, temp-rate expiry) are not --
	// which is exactly how a real pump whose clock is set wrong behaves, and
	// what makes a driver's pump-time drift handling testable.
	pumpClockOffset time.Duration
	// pumpTimeZone is the zone the pump's clock was last set to local time in,
	// and pumpUTCOffset that zone's offset at the moment of setting. A real
	// Tandem pump holds local time with no zone attached, and every consumer
	// decodes the pump-epoch seconds on the wire on that assumption, so the
	// offset -- not UTC -- is what PumpTimeFor encodes with. It does not follow
	// DST: the pump's clock only moves when someone sets it (SetPumpTimeZone,
	// SetPumpWallClock). It defaults to the host's local zone and is settable
	// with -pump-timezone, PUT /api/clock, ChangeTimeDateRequest and
	// POST /api/state/time.
	pumpTimeZone  *time.Location
	pumpUTCOffset int
	clockMtx      sync.RWMutex

	// BolusRateUnitsPerSecond is the speed the simulator delivers a bolus at.
	// Real pumps deliver far more slowly than the 0.05 U/s default (a Tandem
	// Mobi is roughly 1/28.7 U/s under 10 U), so a harness that wants driver
	// timing behavior to match hardware sets this explicitly.
	BolusRateUnitsPerSecond float64

	mutex sync.RWMutex
}

// BasalState represents basal delivery state
type BasalState struct {
	CurrentRate     float64 // units/hr
	TempBasalActive bool
	TempBasalRate   float64
	TempBasalEnd    time.Time

	// TempBasalPercent, TempBasalStart and TempRateID mirror what
	// SetTempRateRequest asked for, so TempRateResponse can report the temp
	// rate back to the driver instead of a static "inactive" constant.
	TempBasalPercent int
	TempBasalStart   time.Time
	TempRateID       int
}

// Bolus source IDs, matching pumpX2's BolusDeliveryHistoryLog.BolusSource
// ordinals. A driver uses this to tell a bolus it commanded itself from one a
// user programmed on the pump's own screen, so an app-commanded bolus must
// report BolusSourceBluetoothRemote and not the quickBolus default of 0.
const (
	// BolusSourceQuickBolus is a bolus started from the pump's quick-bolus buttons.
	BolusSourceQuickBolus = 0
	// BolusSourceBluetoothRemote is a bolus commanded by a paired app over BLE.
	BolusSourceBluetoothRemote = 8
)

// Bolus end-reason IDs, matching pumpX2's
// LastBolusStatusAbstractResponse.BolusStatus and TandemKit's
// LastBolusStatusAbstractResponseBolusStatus. These are the ids the enum
// carries, verified against both the cliparser jar's compiled enum and the
// Swift declaration -- not ordinals invented here. The same value is what goes
// in BolusCompletedHistoryLog's completionStatusId, so a driver reading the
// history log and one reading LastBolusStatus see the same end reason.
const (
	// BolusEndReasonStopped marks a bolus cut short: STOPPED_USER_TERMINATED.
	// This was 2 here, which is STOPPED_MALFUNCTION -- so every canceled bolus
	// this emulator reported looked, to a driver, like a pump malfunction.
	BolusEndReasonStopped = 0
	// BolusEndReasonStoppedAlarm marks a bolus stopped by an alarm.
	BolusEndReasonStoppedAlarm = 1
	// BolusEndReasonStoppedMalfunction marks a bolus stopped by a hardware fault.
	BolusEndReasonStoppedMalfunction = 2
	// BolusEndReasonCompleted marks a bolus that delivered its full requested volume.
	BolusEndReasonCompleted = 3
	// BolusEndReasonStoppedWireless marks a bolus stopped over the wireless link.
	BolusEndReasonStoppedWireless = 4
	// BolusEndReasonRejectedWireless marks a bolus a wireless request was refused for.
	BolusEndReasonRejectedWireless = 5
	// BolusEndReasonTerminatedPLGS marks a bolus terminated by predictive low-glucose suspend.
	BolusEndReasonTerminatedPLGS = 6
)

// BolusState represents active bolus state
type BolusState struct {
	Active         bool
	UnitsDelivered float64
	UnitsTotal     float64
	StartTime      time.Time
	BolusID        uint32

	// SourceID is the pumpX2 BolusSource ordinal for how this bolus was
	// commanded (see BolusSource* constants).
	SourceID int
	// TypeBitmask is the pumpX2 BolusType bitmask carried by InitiateBolusRequest.
	TypeBitmask int
	// FoodVolume and CorrectionVolume are the optional metadata split the
	// client attributed to carbs and to a correction, in units.
	FoodVolume       float64
	CorrectionVolume float64

	// Stalled freezes delivery progress without ending the bolus: the pump
	// still reports the bolus as in progress and still answers
	// CurrentBolusStatus for it, but no further insulin goes in. It models a
	// pump that has stopped making progress (occlusion detection pending, a
	// paused delivery) and gives a harness a way to hold a bolus open for as
	// long as a test needs.
	Stalled bool
	// StalledAt records when Stalled was set, so resuming can shift StartTime
	// forward by the stall duration and keep delivered-volume arithmetic
	// continuous.
	StalledAt time.Time
}

// LastBolusRecord is the pump's record of the most recently finished bolus,
// whether it completed or was cut short. It is what LastBolusStatus(V1/V2/V3)
// reports, and it is how a driver reconciles the bolus it commanded with what
// the pump actually delivered: it compares BolusID and reads DeliveredUnits and
// the end timestamp. Keeping it as live state (rather than the static zeros the
// generic settings table used to serve) is what makes a bolus initiated through
// InitiateBolusRequest observable afterwards.
type LastBolusRecord struct {
	BolusID           uint32
	RequestedUnits    float64
	DeliveredUnits    float64
	SourceID          int
	TypeBitmask       int
	EndReasonID       int
	EndTime           time.Time
	SecondsSinceReset uint32
	// Valid is false until a bolus has actually finished, so the response can
	// report "no last bolus" rather than a fabricated zeroed record.
	Valid bool
}

// ReservoirState represents reservoir state
type ReservoirState struct {
	CurrentUnits float64
	MaxUnits     float64
	LastFill     time.Time
}

// BatteryState represents battery state
type BatteryState struct {
	Percentage int
	Charging   bool
}

// CartridgeState represents cartridge/infusion set state
type CartridgeState struct {
	DaysSinceChange int
	LastPrime       time.Time
}

// CGMState represents CGM sensor state
type CGMState struct {
	SensorType    int    // CGM sensor type ordinal
	SessionActive bool   // Whether a CGM session is active
	CurrentEGV    int    // Current estimated glucose value (mg/dL)
	TransmitterID string // CGM transmitter ID
}

// HistoryLogEntry represents a single history log entry
type HistoryLogEntry struct {
	Sequence  uint32
	TypeID    int    // Numeric type ID matching pumpX2 history log types
	Type      string // Human-readable type name
	Timestamp time.Time
	// PumpTime is Timestamp expressed the way the wire format carries it:
	// seconds since the Tandem epoch (2008-01-01). Every history-log record
	// pumpX2 and TandemKit decode reads its pumpTimeSec field this way, so it
	// is captured at write time rather than converted at send time -- a later
	// controllable pump clock then cannot retroactively change the timestamp on
	// records already written.
	PumpTime uint32
	// Data carries the record's own fields, named exactly as pumpX2 and
	// TandemKit name them (see encodeHistoryPayload). Only these reach the
	// wire.
	Data map[string]interface{}
	// Extra carries pump-side context that the record format has no room for
	// -- a temp rate's delivered volume, the string reason behind a suspend,
	// the alert type behind an alarm. It NEVER reaches the wire; it exists so
	// the JSON snapshot and GET /api/history can say more than 26 bytes can,
	// without a test mistaking invented fields for record fields.
	Extra map[string]interface{}
	// SourceNibble is the high nibble of the record's type-ID word. The driver
	// masks it off when reading the type, so it only matters when reproducing a
	// captured record byte-for-byte (Mobi captures carry 1, older ones 0).
	SourceNibble uint8
}

// HistoryLogState represents history log storage
type HistoryLogState struct {
	NextSequence uint32
	Entries      []HistoryLogEntry
	mutex        sync.Mutex
}

// Alert represents an alert or alarm
type Alert struct {
	ID           uint32
	Type         AlertType
	Priority     AlertPriority
	Message      string
	Timestamp    time.Time
	Acknowledged bool

	// Category and Bit are the pump bitmask the alert sets (see
	// notifications.go); an alert raised by Type alone gets its type's.
	Category NotificationCategory
	Bit      uint
	// FaultID is a malfunction's fault code, which HighestAam reports.
	FaultID uint32
}

// AlertType identifies the type of alert
type AlertType int

const (
	AlertLowReservoir AlertType = iota
	AlertLowBattery
	AlertCartridgeExpired
	AlertOcclusion
	AlertBasalSuspended
	// AlertNotification is an alert raised by its pumpX2 name through the HTTP
	// API; its Category and Bit say which.
	AlertNotification
)

// AlertPriority indicates alert severity
type AlertPriority int

const (
	PriorityInfo AlertPriority = iota
	PriorityWarning
	PriorityCritical
)

// NewPumpState creates a new pump state with default values
func NewPumpState() *PumpState {
	ps := newDefaultPumpState(time.Now())
	ps.clock = RealClock{}
	ps.applyAPIVersionOverride()
	return ps
}

func newDefaultPumpState(now time.Time) *PumpState {
	return &PumpState{
		// A real pump keeps local time, so the emulator's default zone is the
		// host's. -pump-timezone overrides it.
		pumpTimeZone:  time.Local,
		pumpUTCOffset: localOffsetAt(now),

		SerialNumber:    "11223344",
		Model:           "Tandem Mobi",
		FirmwareVersion: "1.0.0.0",
		// Defaults to the Tandem Mobi API version; see defaultAPIVersionMajor.
		// Configurable at startup via FAKETANDEM_API_VERSION and at runtime via
		// SetAPIVersion.
		APIVersionMajor: defaultAPIVersionMajor,
		APIVersionMinor: defaultAPIVersionMinor,

		TimeSinceReset: 0,
		CurrentTime:    now,
		StartTime:      now,

		PairingCode:     "123456", // Default 6-digit pairing code
		IsAuthenticated: false,

		idpProfiles: DefaultIDPProfiles(),

		Basal: &BasalState{
			CurrentRate:     0.85,
			TempBasalActive: false,
		},

		Bolus: &BolusState{
			Active: false,
		},

		LastBolus: &LastBolusRecord{},

		ClosedLoopEnabled: false,
		deliveryLimits:    DefaultDeliveryLimits(),
		refusals:          DefaultRefusals(),
		Weight:            70,

		BolusRateUnitsPerSecond: DefaultBolusRateUnitsPerSecond,
		TotalDailyInsulin:       40,

		TDD: 0.0,

		Reservoir: &ReservoirState{
			CurrentUnits: 200.0,
			MaxUnits:     300.0,
			LastFill:     now,
		},

		Battery: &BatteryState{
			Percentage: 85,
			Charging:   false,
		},

		Cartridge: &CartridgeState{
			DaysSinceChange: 0,
			LastPrime:       now,
		},

		CGM: &CGMState{
			SensorType:    1, // Dexcom G6
			SessionActive: true,
			CurrentEGV:    120,
			TransmitterID: "80AB12",
		},

		basalCycle: newBasalCycle(),
		HistoryLog: &HistoryLogState{
			NextSequence: 1,
			Entries:      make([]HistoryLogEntry, 0),
		},

		ActiveAlerts: make([]Alert, 0),
	}
}

// GetTimeSinceReset returns the current time since reset in seconds
func (ps *PumpState) GetTimeSinceReset() uint32 {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.TimeSinceReset
}

// RestartTimeSinceReset starts the pump's time since reset again from 0, as a
// reset does.
func (ps *PumpState) RestartTimeSinceReset() {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.StartTime = ps.Now()
	ps.CurrentTime = ps.StartTime
	ps.TimeSinceReset = 0
}

// UpdateTimeSinceReset updates the time since reset
func (ps *PumpState) UpdateTimeSinceReset() {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	now := ps.Now()
	elapsed := now.Sub(ps.StartTime)
	ps.TimeSinceReset = uint32(elapsed.Seconds())
	ps.CurrentTime = now
}

// SetAuthenticated marks the pump as authenticated
func (ps *PumpState) SetAuthenticated(authKey []byte) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.IsAuthenticated = true
	ps.AuthKey = authKey

	log.Info("Pump authenticated")
}

// ResetAuthentication clears authentication state
func (ps *PumpState) ResetAuthentication() {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.IsAuthenticated = false
	ps.AuthKey = nil

	log.Info("Pump authentication reset")
}

// SetPairingCode updates the pairing code and tells every registered observer.
//
// Every route that changes the pairing code goes through here -- the websocket
// setPairingCode command, the harness's PUT/PATCH /api/state, and the CLI seed
// at startup -- because the pumpX2 bridge keeps its own copy (it passes the
// code to the cliparser subprocess as the JPAKE password) and must be told.
// Only the websocket command used to tell it, so a code set through
// /api/state changed what the pump reported but not what JPAKE actually
// authenticated against, and pairing failed with the code the harness had just
// set.
func (ps *PumpState) SetPairingCode(code string) {
	ps.mutex.Lock()
	ps.PairingCode = code
	// A new pairing code means a new JPAKE password, so any previously cached
	// long-term key is no longer valid for a quick-pair reconnect.
	ps.LongTermKey = nil
	observers := make([]func(string), len(ps.pairingCodeObservers))
	copy(observers, ps.pairingCodeObservers)
	ps.mutex.Unlock()

	// Observers run outside the lock: they call into other components (the
	// bridge), and holding the state lock across that is how deadlocks start.
	for _, observe := range observers {
		observe(code)
	}
}

// OnPairingCodeChange registers a callback invoked, outside the state lock,
// after every pairing code change. It is not called for the code the pump
// starts with, so a caller that needs the initial value reads it directly.
func (ps *PumpState) OnPairingCodeChange(observe func(code string)) {
	if observe == nil {
		return
	}
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.pairingCodeObservers = append(ps.pairingCodeObservers, observe)
}

// GetLongTermKey returns the cached JPAKE long-term key, if any
func (ps *PumpState) GetLongTermKey() []byte {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.LongTermKey
}

// SetLongTermKey caches the JPAKE long-term key derived from a completed full
// pairing (or seeded via CLI flag), so later quick-pair reconnects can reuse it.
func (ps *PumpState) SetLongTermKey(key []byte) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.LongTermKey = key
}

// Unpaired applies UnpairForgetsKey.
func (ps *PumpState) Unpaired() {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	if ps.UnpairForgetsKey {
		ps.LongTermKey = nil
	}
}

// Authenticated returns whether authentication completed on this connection.
func (ps *PumpState) Authenticated() bool {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()
	return ps.IsAuthenticated
}

// GetAuthKey returns the authentication key
func (ps *PumpState) GetAuthKey() []byte {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.AuthKey
}

// GetPairingCode returns the pairing code
func (ps *PumpState) GetPairingCode() string {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.PairingCode
}

// GetAPIVersionMajor returns the API major version
func (ps *PumpState) GetAPIVersionMajor() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.APIVersionMajor
}

// GetAPIVersionMinor returns the API minor version
func (ps *PumpState) GetAPIVersionMinor() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.APIVersionMinor
}

// GetSerialNumber returns the serial number
func (ps *PumpState) GetSerialNumber() string {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.SerialNumber
}

// GetReservoirLevel returns the current reservoir level
func (ps *PumpState) GetReservoirLevel() float64 {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.Reservoir.CurrentUnits
}

// GetBatteryLevel returns the current battery percentage
func (ps *PumpState) GetBatteryLevel() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.Battery.Percentage
}

// GetBasalRate returns the current basal rate
func (ps *PumpState) GetBasalRate() float64 {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	if ps.Basal.TempBasalActive {
		return ps.Basal.TempBasalRate
	}
	return ps.Basal.CurrentRate
}

// GetNextBolusID allocates the bolus ID a BolusPermissionResponse hands out.
// A real pump returns a monotonically increasing counter that the following
// InitiateBolusRequest echoes back and that every later LastBolusStatus query
// is matched against; deriving it from the wall clock (as this used to) made
// two permission grants inside the same second collide and made the ID
// unrelated to anything the pump had actually recorded.
func (ps *PumpState) GetNextBolusID() uint32 {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.nextBolusID++
	return ps.nextBolusID
}

// StartIDsAt makes first the next bolus ID and the next temp rate ID. A host keeps doses under the
// pump's serial and these IDs, so a restarted pump counting from 1 again repeats doses it has stored.
func (ps *PumpState) StartIDsAt(first int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.nextBolusID = uint32(first - 1)
	ps.nextTempRateID = first - 1
}

// PeekNextBolusID returns the ID GetNextBolusID last handed out, without
// allocating a new one.
func (ps *PumpState) PeekNextBolusID() uint32 {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.nextBolusID
}

// StartBolus starts a bolus delivery
func (ps *PumpState) StartBolus(units float64, bolusID uint32) {
	ps.StartBolusWithSource(units, bolusID, BolusSourceBluetoothRemote, 0)
}

// StartBolusWithSource starts a bolus delivery, recording how it was commanded.
func (ps *PumpState) StartBolusWithSource(units float64, bolusID uint32, sourceID, typeBitmask int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.Bolus.Active = true
	ps.Bolus.UnitsTotal = units
	ps.Bolus.UnitsDelivered = 0
	ps.Bolus.StartTime = ps.Now()
	ps.Bolus.BolusID = bolusID
	ps.Bolus.SourceID = sourceID
	ps.Bolus.TypeBitmask = typeBitmask
	ps.Bolus.Stalled = false
	ps.Bolus.StalledAt = time.Time{}

	// Keep the allocator ahead of any externally supplied ID so a later
	// permission grant can never reissue one already in use.
	if bolusID > ps.nextBolusID {
		ps.nextBolusID = bolusID
	}

	log.Infof("Started bolus: %.2f units, ID=%d, sourceId=%d", units, bolusID, sourceID)
}

// IsBolusActive returns true if a bolus is currently active
func (ps *PumpState) IsBolusActive() bool {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.Bolus.Active
}

// GetCGMSensorType returns the CGM sensor type
func (ps *PumpState) GetCGMSensorType() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.CGM.SensorType
}

// SetCGMSensorType sets the CGM sensor type
func (ps *PumpState) SetCGMSensorType(sensorType int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.CGM.SensorType = sensorType
	log.Infof("CGM sensor type set to %d", sensorType)
}

// GetCurrentEGV returns the current estimated glucose value
func (ps *PumpState) GetCurrentEGV() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.CGM.CurrentEGV
}

// GetHistoryLogCount returns the number of history log entries
func (ps *PumpState) GetHistoryLogCount() int {
	ps.HistoryLog.mutex.Lock()
	defer ps.HistoryLog.mutex.Unlock()

	return len(ps.HistoryLog.Entries)
}

// AddHistoryLogEntry adds a new history log entry.
// Uses its own mutex so it can be called while pumpState mutex is held.
func (ps *PumpState) AddHistoryLogEntry(entryType string, data map[string]interface{}) {
	ps.AddHistoryLogEntryWithTypeID(0, entryType, data)
}

// AddHistoryLogEntryWithTypeID adds a history log entry with a specific type ID,
// stamped with the pump's current clock. It is a thin wrapper over
// AppendHistory, which is the API to use when the timestamp or the assigned
// sequence number matters.
func (ps *PumpState) AddHistoryLogEntryWithTypeID(typeID int, entryType string, data map[string]interface{}) {
	ps.AddHistoryLogEntryAt(typeID, entryType, ps.Now(), data)
}

// AddHistoryLogEntryAt adds a history log entry stamped at a chosen instant on
// the pump's clock, returning its sequence number. Backdating is what lets a
// harness stage history that predates the connection -- a pump does not start
// its log when a phone shows up. The record itself is built by AppendHistory
// so the wire encoding and sequence allocation live in one place.
func (ps *PumpState) AddHistoryLogEntryAt(typeID int, entryType string, when time.Time, data map[string]interface{}) uint32 {
	return ps.AddHistoryLogEntryAtWithExtra(typeID, entryType, when, data, nil)
}

// AddHistoryLogEntryAtWithExtra is AddHistoryLogEntryAt plus the JSON-only
// context fields (see HistoryLogEntry.Extra).
//
// `when` is a true instant on the pump's Clock: AppendHistory derives the wire
// timestamp from it, applying the pump-clock skew and the pump's zone exactly
// once. Passing an already-skewed value here would double-count the skew,
// which is what the harness and simulator paths used to do.
func (ps *PumpState) AddHistoryLogEntryAtWithExtra(typeID int, entryType string, when time.Time, data, extra map[string]interface{}) uint32 {
	entry := ps.AppendHistory(HistoryEvent{
		TypeID: typeID,
		Name:   entryType,
		When:   when,
		Fields: data,
		Extra:  extra,
	})
	return entry.Sequence
}

// AddHistoryLogEntryWithExtra stamps a record with the pump's current clock,
// carrying JSON-only context alongside its wire fields.
func (ps *PumpState) AddHistoryLogEntryWithExtra(typeID int, entryType string, data, extra map[string]interface{}) uint32 {
	return ps.AddHistoryLogEntryAtWithExtra(typeID, entryType, ps.Now(), data, extra)
}

// GetHistoryLogEntries returns history log entries in a sequence range
func (ps *PumpState) GetHistoryLogEntries(startSeq, endSeq uint32) []HistoryLogEntry {
	ps.HistoryLog.mutex.Lock()
	defer ps.HistoryLog.mutex.Unlock()

	var entries []HistoryLogEntry
	for _, entry := range ps.HistoryLog.Entries {
		if entry.Sequence >= startSeq && entry.Sequence <= endSeq {
			entries = append(entries, entry)
		}
	}
	return entries
}

// SetPumpingSuspended sets the pumping suspended state.
//
// This is the STAGING setter: it moves the flag and nothing else. It writes no
// history record, ends no bolus and no temp rate, and raises no qualifying
// event, so it is only for putting the pump in a starting position before a
// driver looks at it. A stop that has to look like the pump stopping goes
// through SuspendDelivery, and a restart through ResumeDelivery.
func (ps *PumpState) SetPumpingSuspended(suspended bool) {
	ps.SetPumpingSuspendedWithReason(suspended, "")
}

// SetPumpingSuspendedWithReason is SetPumpingSuspended with a reason recorded
// alongside the flag; the same staging caveats apply. Resuming clears the
// reason.
func (ps *PumpState) SetPumpingSuspendedWithReason(suspended bool, reason string) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.PumpingSuspended = suspended
	if suspended {
		ps.suspendReason = reason
	} else {
		ps.suspendReason = ""
	}
}

// SuspendReason returns why delivery is suspended, or "" when it is not (or
// when the suspend came from a path that did not record a reason). Callers
// holding the state lock read the field through this only when they do not --
// it takes no lock of its own precisely so the snapshot can call it inside
// RLock.
func (ps *PumpState) SuspendReason() string {
	return ps.suspendReason
}

// IsPumpingSuspended returns whether pumping is suspended
func (ps *PumpState) IsPumpingSuspended() bool {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()
	return ps.PumpingSuspended
}

// Lock acquires the write lock on the pump state, for the handful of callers
// (the harness's direct field writes) that need to poke fields with no setter.
func (ps *PumpState) Lock() {
	ps.mutex.Lock()
}

// Unlock releases the write lock on the pump state.
func (ps *PumpState) Unlock() {
	ps.mutex.Unlock()
}

// RLock acquires a read lock on the pump state
func (ps *PumpState) RLock() {
	ps.mutex.RLock()
}

// RUnlock releases the read lock on the pump state
func (ps *PumpState) RUnlock() {
	ps.mutex.RUnlock()
}

// SetBasalState updates the basal state
func (ps *PumpState) SetBasalState(basal *BasalState) {
	ps.AdvanceBasalCycle(ps.Now())
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.Basal = basal
}

// SetReservoirLevel updates the reservoir level
func (ps *PumpState) SetReservoirLevel(units float64) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.Reservoir.CurrentUnits = units
}

// SetBatteryLevel updates the battery percentage
func (ps *PumpState) SetBatteryLevel(pct int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.Battery.Percentage = pct
}

// AddAlert adds an alert to the active alerts list
func (ps *PumpState) AddAlert(alert Alert) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	alert = resolveNotification(alert)
	if alert.ID == 0 {
		alert.ID = ps.allocateAlertIDLocked()
	}
	ps.ActiveAlerts = append(ps.ActiveAlerts, alert)
}

// ClearedAlert is an alarm that stood on the pump and has since been cleared.
//
// A cleared alarm disappears from ActiveAlerts, and until this existed the only
// trace it left was an AlarmCleared history record with no link back to what
// had been raised. A timeline needs both ends -- when the alarm came up and
// when it went away -- to place an alarm interval, so the pump keeps its own
// list of them (reported as `alarms_history` in the snapshot).
type ClearedAlert struct {
	Alert
	// ClearedAt is the instant the alarm stopped standing, on the pump's Clock.
	ClearedAt time.Time
}

// ClearAlerts drops every standing notification but a malfunction, which no
// acknowledgement clears, along with the alarm bits set directly. Each dropped
// alert moves into the cleared-alarm log stamped at `when` (the pump's current
// clock when zero) and is returned in the order they were raised.
func (ps *PumpState) ClearAlerts(when time.Time) []ClearedAlert {
	return ps.clearAlerts(when, func(a Alert) bool { return a.Category != NotificationMalfunction })
}

// ClearAllNotifications is ClearAlerts with the malfunctions too: a pump
// staged afresh, not one acknowledged.
func (ps *PumpState) ClearAllNotifications(when time.Time) []ClearedAlert {
	return ps.clearAlerts(when, func(Alert) bool { return true })
}

func (ps *PumpState) clearAlerts(when time.Time, clear func(Alert) bool) []ClearedAlert {
	if when.IsZero() {
		when = ps.Now()
	}

	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.AlarmBitmask = 0
	var cleared []ClearedAlert
	standing := make([]Alert, 0)
	for _, a := range ps.ActiveAlerts {
		if clear(a) {
			cleared = append(cleared, ClearedAlert{Alert: a, ClearedAt: when})
			continue
		}
		standing = append(standing, a)
	}
	ps.clearedAlerts = append(ps.clearedAlerts, cleared...)
	ps.ActiveAlerts = standing
	return cleared
}

// GetClearedAlerts returns the alarms that have been raised and cleared, oldest
// first.
func (ps *PumpState) GetClearedAlerts() []ClearedAlert {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()
	out := make([]ClearedAlert, len(ps.clearedAlerts))
	copy(out, ps.clearedAlerts)
	return out
}

// SetAlarmBitmask replaces the pump's active-alarm bitmask wholesale.
func (ps *PumpState) SetAlarmBitmask(mask uint64) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.AlarmBitmask = mask
	log.Infof("Alarm bitmask set to 0x%016x", mask)
}

// SetAlarm raises (active) or clears a single alarm bit. bit is the
// AlarmResponseType raw value, 0-63; out-of-range bits are ignored.
func (ps *PumpState) SetAlarm(bit uint, active bool) {
	if bit > 63 {
		log.Warnf("Ignoring out-of-range alarm bit %d", bit)
		return
	}

	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	if active {
		ps.AlarmBitmask |= uint64(1) << bit
	} else {
		ps.AlarmBitmask &^= uint64(1) << bit
	}
}

// DismissAlarm clears one AlarmStatusResponse bit, as acknowledging that alarm
// on the pump does (see ClearNotification).
func (ps *PumpState) DismissAlarm(bit uint, when time.Time) []ClearedAlert {
	return ps.ClearNotification(NotificationAlarm, bit, when)
}

// GetAlarmBitmask returns the pump's active-alarm bitmask: the bits set
// directly, and those of the standing alarms.
func (ps *PumpState) GetAlarmBitmask() uint64 {
	return ps.NotificationBitmask(NotificationAlarm)
}

// SetControlIQMode sets the ControlIQ mode
func (ps *PumpState) SetControlIQMode(mode int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()
	ps.ControlIQMode = mode
	log.Infof("ControlIQ mode set to %d", mode)
}

// GetControlIQMode returns the ControlIQ mode
func (ps *PumpState) GetControlIQMode() int {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()
	return ps.ControlIQMode
}

// RecordLastBolus stores the record of a bolus that has just finished, so
// later LastBolusStatus(V1/V2/V3) queries can report it. Callers must NOT hold
// the pump state mutex.
func (ps *PumpState) RecordLastBolus(record LastBolusRecord) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	record.Valid = true
	if record.EndTime.IsZero() {
		record.EndTime = ps.Now()
	}
	record.SecondsSinceReset = ps.TimeSinceReset
	ps.LastBolus = &record

	log.Infof("Recorded last bolus: ID=%d delivered=%.2f of %.2f units, endReason=%d",
		record.BolusID, record.DeliveredUnits, record.RequestedUnits, record.EndReasonID)
}

// GetLastBolus returns a copy of the last finished bolus record. The second
// result is false when no bolus has finished yet.
func (ps *PumpState) GetLastBolus() (LastBolusRecord, bool) {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	if ps.LastBolus == nil || !ps.LastBolus.Valid {
		return LastBolusRecord{}, false
	}
	return *ps.LastBolus, true
}

// TempRateSnapshot is a point-in-time view of the temp basal, for building a
// TempRateResponse without holding the pump state lock across an encode.
type TempRateSnapshot struct {
	Active     bool
	Percent    int
	Rate       float64
	StartTime  time.Time
	EndTime    time.Time
	TempRateID int
}

// GetTempRate returns the current temp basal state.
func (ps *PumpState) GetTempRate() TempRateSnapshot {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return TempRateSnapshot{
		Active:     ps.Basal.TempBasalActive,
		Percent:    ps.Basal.TempBasalPercent,
		Rate:       ps.Basal.TempBasalRate,
		StartTime:  ps.Basal.TempBasalStart,
		EndTime:    ps.Basal.TempBasalEnd,
		TempRateID: ps.Basal.TempRateID,
	}
}

// GetProfileBasalRate returns the scheduled (profile) basal rate, ignoring any
// temp rate currently in effect. Unlike GetBasalRate this is what a percentage
// temp rate must be applied to: multiplying the *current* rate compounds
// percentages when one temp rate replaces another.
func (ps *PumpState) GetProfileBasalRate() float64 {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.Basal.CurrentRate
}

// SetAPIVersion overrides the API version reported by ApiVersionResponse.
func (ps *PumpState) SetAPIVersion(major, minor int) {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.APIVersionMajor = major
	ps.APIVersionMinor = minor
	log.Infof("Pump API version set to %d.%d", major, minor)
}

// IsClosedLoopEnabled reports whether Control-IQ closed-loop control is on.
func (ps *PumpState) IsClosedLoopEnabled() bool {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ps.ClosedLoopEnabled
}

// SetClosedLoopEnabled turns Control-IQ closed-loop control on or off.
//
// With the basal cycle on, the switch is the pump's: the change is written as a
// ControlIQPcmChange, and turning Control-IQ on ends a running temp rate.
func (ps *PumpState) SetClosedLoopEnabled(enabled bool) {
	now := ps.Now()
	ps.AdvanceBasalCycle(now)
	ps.mutex.Lock()
	changed := ps.ClosedLoopEnabled != enabled
	ps.ClosedLoopEnabled = enabled
	ps.mutex.Unlock()
	log.Infof("Control-IQ closed loop set to %v", enabled)

	if !changed || !ps.BasalCycleEnabled() {
		return
	}
	if enabled {
		ps.EndTempRate(now)
	}
	ps.basalCycleClosedLoopChanged(now)
}

// ControlIQSnapshot is a point-in-time view of the Control-IQ related state
// that ControlIQInfoV1/V2 responses report.
type ControlIQSnapshot struct {
	ClosedLoopEnabled   bool
	Weight              int
	TotalDailyInsulin   int
	CurrentUserModeType int
}

// GetControlIQInfo returns the Control-IQ state backing ControlIQInfo responses.
func (ps *PumpState) GetControlIQInfo() ControlIQSnapshot {
	ps.mutex.RLock()
	defer ps.mutex.RUnlock()

	return ControlIQSnapshot{
		ClosedLoopEnabled:   ps.ClosedLoopEnabled,
		Weight:              ps.Weight,
		TotalDailyInsulin:   ps.TotalDailyInsulin,
		CurrentUserModeType: ps.ControlIQMode,
	}
}

// NextTempRateID allocates the ID reported by SetTempRateResponse and echoed by
// the matching TempRateActivated history-log record. A real pump increments
// this per temp rate; it was previously hard-coded to 1, so a driver could not
// tell one temp rate from the next.
func (ps *PumpState) NextTempRateID() int {
	ps.mutex.Lock()
	defer ps.mutex.Unlock()

	ps.nextTempRateID++
	return ps.nextTempRateID
}

// GetHistoryLogSequenceRange returns the first and last sequence numbers
// currently held in the history log. Both are 0 when the log is empty.
func (ps *PumpState) GetHistoryLogSequenceRange() (first, last uint32) {
	ps.HistoryLog.mutex.Lock()
	defer ps.HistoryLog.mutex.Unlock()

	if len(ps.HistoryLog.Entries) == 0 {
		return 0, 0
	}
	return ps.HistoryLog.Entries[0].Sequence, ps.HistoryLog.Entries[len(ps.HistoryLog.Entries)-1].Sequence
}

// Default API version reported by ApiVersionResponse. 3.5 is the Tandem Mobi
// initial-release API. It is chosen to match the captured Mobi
// PumpVersionResponse fixture this emulator serves (modelNum 1004000): a
// driver combines pump model and API version to decide which message variants
// a pump supports, and the Mobi-only paths (LastBolusStatusV3, SetTempRate,
// StopTempRate) all declare minApi 3.5. Reporting the t:slim X2's 2.5 while
// claiming a Mobi model number produced an incoherent pump -- the driver took
// the legacy V2 last-bolus path while still sending Mobi-only control
// messages.
const (
	defaultAPIVersionMajor = 3
	defaultAPIVersionMinor = 5
)

// apiVersionEnvVar overrides the default API version at startup, as
// "<major>.<minor>" (e.g. "2.5" to emulate a t:slim X2 on software v7.6).
// Deliberately an environment variable rather than a CLI flag so the emulator's
// entry point does not have to change.
const apiVersionEnvVar = "FAKETANDEM_API_VERSION"

// applyAPIVersionOverride applies the FAKETANDEM_API_VERSION override, if set.
// A malformed value is logged and ignored rather than being fatal: an
// unparseable version should not stop the emulator from starting.
func (ps *PumpState) applyAPIVersionOverride() {
	raw := strings.TrimSpace(os.Getenv(apiVersionEnvVar))
	if raw == "" {
		return
	}

	major, minor, err := parseAPIVersion(raw)
	if err != nil {
		log.Warnf("Ignoring invalid %s=%q: %v", apiVersionEnvVar, raw, err)
		return
	}

	ps.APIVersionMajor = major
	ps.APIVersionMinor = minor
	log.Infof("Pump API version overridden by %s: %d.%d", apiVersionEnvVar, major, minor)
}

// parseAPIVersion parses a "<major>.<minor>" API version string.
func parseAPIVersion(raw string) (major, minor int, err error) {
	parts := strings.SplitN(raw, ".", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("expected \"<major>.<minor>\"")
	}
	major, err = strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid major version: %w", err)
	}
	minor, err = strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("invalid minor version: %w", err)
	}
	if major < 0 || minor < 0 {
		return 0, 0, fmt.Errorf("version components must not be negative")
	}
	return major, minor, nil
}

func localOffsetAt(t time.Time) int {
	_, offset := t.In(time.Local).Zone()
	return offset
}
