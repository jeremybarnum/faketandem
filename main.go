package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/jwoglom/faketandem/pkg/api"
	"github.com/jwoglom/faketandem/pkg/bluetooth"
	"github.com/jwoglom/faketandem/pkg/config"
	"github.com/jwoglom/faketandem/pkg/emulator"
	"github.com/jwoglom/faketandem/pkg/handler"
	"github.com/jwoglom/faketandem/pkg/harness"
	"github.com/jwoglom/faketandem/pkg/pumpx2"
	"github.com/jwoglom/faketandem/pkg/reqlog"
	"github.com/jwoglom/faketandem/pkg/state"

	"github.com/jwoglom/faketandem/pkg/log"
	"github.com/jwoglom/faketandem/pkg/log/logruslog"
	"github.com/sirupsen/logrus"
)

// Transport names accepted by the -transport flag.
const (
	transportBle     = "ble"
	transportVirtual = "virtual"
)

// version is the release tag a binary was built from, set by scripts/build-release.sh.
var version = "dev"

func main() {
	var showVersion = flag.Bool("version", false, "print the version and exit")
	// if both verbose and quiet are chosen, e.g., -v -q, the verbose dominates
	var traceLevel = flag.Bool("v", false, "verbose off by default, TraceLevel")
	var infoLevel = flag.Bool("q", false, "quiet off by default, InfoLevel")
	var messageCodec = flag.String("message-codec", config.MessageCodecNative, "how pump messages are parsed and encoded: 'native' (Go implementations of pumpX2's messages, no JVM), 'pumpx2' (pumpX2's cliparser) or 'compare' (answer in Go, also run cliparser on every message and log any difference)")
	var pumpX2Path = flag.String("pumpx2-path", "", "path to a pumpX2 checkout (or PUMPX2_PATH); used only by -message-codec pumpx2/compare and -jpake-mode pumpx2, and not needed with -pumpx2-jar-path")
	var pumpX2Mode = flag.String("pumpx2-mode", "gradle", "how to run cliparser from -pumpx2-path: 'gradle' or 'jar'")
	var pumpX2JarPath = flag.String("pumpx2-jar-path", "", "path to a prebuilt cliparser jar for -message-codec pumpx2/compare and -jpake-mode pumpx2; skips gradle entirely and implies -pumpx2-mode=jar")
	var jpakeMode = flag.String("jpake-mode", config.JPAKEModeGo, "JPAKE pairing: 'go' (native EC-JPAKE, a port of pumpX2's) or 'pumpx2' (pumpX2's jpake-server subprocess)")
	var jpakeLongTermKey = flag.String("jpake-long-term-key", "", "hex-encoded JPAKE long-term key to pre-seed, letting a previously-paired client quick-pair (reconnect via Jpake3SessionKeyRequest directly) without a fresh full pairing; also displayed/settable in the web UI once derived from a completed pairing")
	var unpairForgetsKey = flag.Bool("unpair-forgets-key", false, "DisconnectPumpRequest, which Tandem's apps call Unpair, drops the pairing's long-term key: the worst case of what a real pump may do")
	var gradleCmd = flag.String("gradle-cmd", "./gradlew", "gradle command to use")
	var javaCmd = flag.String("java-cmd", "java", "java command to use")
	var transportName = flag.String("transport", defaultTransport(), "transport to use: 'ble' (real BLE peripheral, Linux only) or 'virtual' (radio-free virtual GATT link over TCP)")
	var hciAdapter = flag.Int("hci", -1, "ble transport only: the Bluetooth adapter to use, hci<n> (default: the first one found)")
	var virtualAddr = flag.String("virtual-addr", bluetooth.DefaultVirtualAddr, "address the virtual GATT transport listens on")
	var virtualPeripheralID = flag.String("virtual-peripheral-id", "", "stable peripheral UUID reported by the virtual transport (default: derived deterministically from the pump serial number)")
	var virtualMTU = flag.Int("virtual-mtu", bluetooth.DefaultATTMTU, "virtual transport only: ATT MTU to report and fragment responses to. The default 23 is the spec minimum and gives the 20-byte notifications pumpX2 and the cliparser jar produce; a real Mobi over iOS negotiates a much larger one, so most responses arrive in a single notification. Changeable at runtime via PUT /api/transport.")
	var impossibleSocket = flag.String("socket", "", "impossible transport only: the ImpossiBLE provider socket the iOS Simulator's apps reach the pump through")
	var impossibleMTU = flag.Int("impossible-mtu", 185, "impossible transport only: the ATT MTU of an app's link (iOS negotiates 185 with a Mobi)")
	var virtualAckAfterHandling = flag.Bool("virtual-ack-after-handling", false, "virtual transport only: run the write handler synchronously and ack the write afterwards, reproducing the Linux/gatt ordering instead of real-pump ordering")
	var apiAddr = flag.String("api-addr", api.DefaultAddr, "address the HTTP/WebSocket API server listens on")
	var uiDir = flag.String("ui-dir", "", "directory to serve the web UI from instead of the copy built into the binary, to edit it without a rebuild")
	var pumpTimeZone = flag.String("pump-timezone", "", "IANA time zone whose local time the emulated pump's clock is set to at startup, e.g. 'America/New_York' (default: the host's local zone; 'UTC' disables the local-time convention). A Tandem pump holds a date and time with no zone attached and every consumer decodes its wire timestamps as local time; the offset is fixed at startup and does not follow DST. Changeable at runtime via PUT /api/clock, POST /api/state/time and ChangeTimeDateRequest.")
	var scenario = flag.String("scenario", "", "replay hours of pump use before the first connection, so a driver pairing finds history, IOB, a last bolus and a running temp rate: a built-in preset ("+strings.Join(harness.ScenarioPresets(), ", ")+") or a scenario JSON file (see POST /api/state/scenario)")
	var firstID = flag.Int("first-id", 1, "the first bolus ID and temp rate ID (1 to 60000). A host that kept doses from an earlier run ignores new ones under the same IDs, so give a restarted pump a higher one")
	var requestLogSize = flag.Int("request-log-size", reqlog.DefaultCapacity, "how many messages the integration-harness request log (GET /api/log) retains")

	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	// Determine log level
	logruslog.Install()
	logLevel := "debug"
	if *traceLevel {
		logruslog.SetLevel(log.TraceLevel)
		logLevel = "trace"
	} else if *infoLevel {
		logruslog.SetLevel(log.InfoLevel)
		logLevel = "info"
	} else {
		logruslog.SetLevel(log.DebugLevel)
	}

	logrus.SetFormatter(&logrus.TextFormatter{
		DisableQuote: true,
		ForceColors:  true,
	})

	// Initialize configuration
	cfg, err := config.New(config.Options{
		MessageCodec:        *messageCodec,
		PumpX2Path:          *pumpX2Path,
		PumpX2Mode:          *pumpX2Mode,
		PumpX2JarPath:       *pumpX2JarPath,
		JPAKEMode:           *jpakeMode,
		GradleCmd:           *gradleCmd,
		JavaCmd:             *javaCmd,
		LogLevel:            logLevel,
		JPAKELongTermKeyHex: *jpakeLongTermKey,
	})
	if err != nil {
		log.Fatalf("Configuration error: %s", err)
	}

	log.Info("Starting Tandem Pump Emulator")
	log.Info("Service UUID: ", bluetooth.PumpServiceUUID)
	log.Info("Characteristics:")
	log.Info("  CurrentStatus:     ", bluetooth.CurrentStatusCharUUID)
	log.Info("  QualifyingEvents:  ", bluetooth.QualifyingEventsCharUUID)
	log.Info("  HistoryLog:        ", bluetooth.HistoryLogCharUUID)
	log.Info("  Authorization:     ", bluetooth.AuthorizationCharUUID)
	log.Info("  Control:           ", bluetooth.ControlCharUUID)
	log.Info("  ControlStream:     ", bluetooth.ControlStreamCharUUID)

	bridge := newMessageBridge(cfg, *pumpX2Path != "" || *pumpX2JarPath != "")
	defer func() { _ = bridge.Close() }() // Cleanup after the emulator stops.
	if bridge.Codec() != pumpx2.CodecNative {
		log.Info("Warming cliparser before accepting pairing requests...")
		if err := bridge.WarmUp(); err != nil {
			log.Fatalf("Failed to warm cliparser: %s", err)
		}
	}

	// Initialize pump state
	pumpState := state.NewPumpState()
	if *firstID < 1 || *firstID > 60000 {
		log.Fatalf("-first-id %d is not between 1 and 60000", *firstID)
	}
	pumpState.StartIDsAt(*firstID)
	pumpState.UnpairForgetsKey = *unpairForgetsKey
	log.Infof("Pump state initialized: serial=%s, model=%s, API version=%d.%d",
		pumpState.GetSerialNumber(), pumpState.Model, pumpState.GetAPIVersionMajor(), pumpState.GetAPIVersionMinor())
	log.Infof("Initial state: reservoir=%.1f units, battery=%d%%, basal rate=%.2f U/hr",
		pumpState.GetReservoirLevel(), pumpState.GetBatteryLevel(), pumpState.GetBasalRate())

	applyPumpTimeZone(pumpState, *pumpTimeZone)

	ble, err := newTransport(transportConfig{
		name:             *transportName,
		virtualAddr:      *virtualAddr,
		peripheralID:     *virtualPeripheralID,
		ackAfterHandling: *virtualAckAfterHandling,
		attMTU:           *virtualMTU,
		serialNumber:     pumpState.GetSerialNumber(),
		hci:              *hciAdapter,
		socket:           *impossibleSocket,
		impossibleMTU:    *impossibleMTU,
	})
	if err != nil {
		log.Fatalf("Could not start transport: %s", err)
	}

	emu, err := emulator.New(emulator.Options{
		Transport:      ble,
		PumpState:      pumpState,
		Bridge:         bridge,
		JPAKEMode:      cfg.JPAKEMode,
		PumpX2Path:     cfg.PumpX2Path,
		PumpX2Mode:     cfg.PumpX2Mode,
		GradleCmd:      cfg.GradleCmd,
		JavaCmd:        cfg.JavaCmd,
		PumpX2JarPath:  cfg.PumpX2JarPath,
		LongTermKey:    cfg.JPAKELongTermKey,
		RequestLogSize: *requestLogSize,
	})
	if err != nil {
		log.Fatalf("Could not start the pump: %s", err)
	}
	defer emu.Close()
	router := emu.Router
	emu.Start()

	// Create API server
	server := api.New(ble)
	server.SetUIDir(*uiDir)
	server.SetSettingsManager(router.GetSettingsManager())

	h := harness.New(harness.Options{
		PumpState: pumpState,
		Simulator: emu.Simulator,
		Transport: ble,
		Router:    router,
		Requests:  emu.Requests,
		Faults:    emu.Faults,
	})
	server.SetExtraRoutes(h.RegisterRoutes, h.Endpoints())
	if *scenario != "" {
		applyScenario(h, *scenario)
	}

	emu.Attach(server)

	// Set up custom command handler for websocket commands
	configureWebsocketCommands(server, ble, pumpState, router)

	log.Info("Transport initialized, waiting for connections...")
	log.Infof("Starting API server on %s", *apiAddr)

	// Start API server (blocking)
	go server.Start(*apiAddr)

	// Keep the program running
	for {
		time.Sleep(time.Hour)
	}
}

// applyScenario replays -scenario before the API serves and the transport has a
// driver to connect.
func applyScenario(h *harness.Harness, nameOrPath string) {
	s, err := harness.LoadScenario(nameOrPath)
	if err != nil {
		log.Fatalf("-scenario: %s", err)
	}
	result, err := h.ApplyScenario(s)
	if err != nil {
		log.Fatalf("-scenario %s: %s", nameOrPath, err)
	}
	log.Infof("Scenario %s: %d boluses, %d temp rates, %d history records since %s; IOB %.2f U, basal %.3f U/hr",
		result.Name, len(result.Boluses), len(result.Temps), result.Records, result.Start, result.Final.IOB, result.Final.CurrentRate)
}

// newMessageBridge says which codec and JPAKE mode the emulator runs and
// starts the codec. pumpX2Given is whether a pumpX2 location was passed,
// which only the pumpX2 codecs and JPAKE mode use.
func newMessageBridge(cfg *config.Config, pumpX2Given bool) *pumpx2.Bridge {
	log.Infof("Message codec: %s", cfg.MessageCodec)
	log.Infof("JPAKE mode: %s", cfg.JPAKEMode)
	if cfg.UsesPumpX2() {
		log.Infof("pumpX2: repository %q, jar %q, mode %s", cfg.PumpX2Path, cfg.PumpX2JarPath, cfg.PumpX2Mode)
	} else if pumpX2Given {
		log.Warn("A pumpX2 path was given but nothing uses it; pass -message-codec pumpx2 (or compare) and/or -jpake-mode pumpx2 to run pumpX2")
	}
	bridge, err := pumpx2.NewBridgeWithCodec(cfg.MessageCodec, cfg.PumpX2Path, cfg.PumpX2Mode, cfg.GradleCmd, cfg.JavaCmd, cfg.PumpX2JarPath)
	if err != nil {
		log.Fatalf("Failed to initialize the %s message codec: %s", cfg.MessageCodec, err)
	}
	return bridge
}

// defaultTransport picks the transport appropriate for the build platform:
// real BLE on Linux (where the gatt peripheral implementation exists) and the
// virtual link everywhere else.
func defaultTransport() string {
	if runtime.GOOS == "linux" {
		return transportBle
	}
	return transportVirtual
}

// transportConfig is the transport half of the command line, grouped so
// newTransport does not take a half-dozen positional strings and bools.
type transportConfig struct {
	name             string
	virtualAddr      string
	peripheralID     string
	ackAfterHandling bool
	attMTU           int
	serialNumber     string
	hci              int
	socket           string
	impossibleMTU    int
}

// newTransport constructs the selected transport.
func newTransport(cfg transportConfig) (bluetooth.Transport, error) {
	switch cfg.name {
	case transportBle:
		if cfg.hci < 0 {
			log.Info("Using BLE transport (the first adapter found)")
		} else {
			log.Infof("Using BLE transport (adapter hci%d)", cfg.hci)
		}
		return bluetooth.New(cfg.hci)
	case transportVirtual:
		log.Infof("Using virtual GATT transport on %s (ATT MTU %d, %d-byte notifications)",
			cfg.virtualAddr, cfg.attMTU, bluetooth.MaxNotificationBytes(cfg.attMTU))
		return bluetooth.NewVirtual(bluetooth.VirtualOptions{
			Addr:             cfg.virtualAddr,
			PeripheralID:     cfg.peripheralID,
			SerialNumber:     cfg.serialNumber,
			AckAfterHandling: cfg.ackAfterHandling,
			ATTMTU:           cfg.attMTU,
		})
	case transportImpossible:
		if cfg.socket == "" {
			return nil, fmt.Errorf("-transport impossible needs -socket")
		}
		return newImpossibleTransport(cfg.socket, cfg.serialNumber, cfg.peripheralID, cfg.impossibleMTU)
	default:
		return nil, fmt.Errorf("unknown transport %q (expected %q, %q or %q)", cfg.name, transportBle, transportVirtual, transportImpossible)
	}
}

func configureWebsocketCommands(server *api.Server, ble bluetooth.Transport, pumpState *state.PumpState, router *handler.Router) {
	server.SetCommandHandler(func(command string, params map[string]interface{}) {
		log.Infof("Received command from websocket: %s, params: %v", command, params)
		switch command {
		case "getPairingState":
			server.SendPairingState(pumpState.GetPairingCode(), pumpState.Authenticated(), pumpState.GetLongTermKey())
			server.SendLatestPairingProgress()
		case "setPairingCode":
			pairingCode, _ := params["pairingCode"].(string)
			if !validPairingCode(pairingCode) {
				server.SendPairingProgress("Pairing code must be exactly 6 digits.", true)
				return
			}
			// The bridge is updated by the observer main() registered on
			// PumpState, so every route that sets the code gets it.
			if pairingCode != pumpState.GetPairingCode() {
				ble.ShutdownConnection()
				pumpState.SetPairingCode(pairingCode)
				pumpState.ResetAuthentication()
			}
			server.SendPairingProgress("Pairing code saved. Use the same PIN in the Tandem app; authentication completes when the app pairs.", false)
			server.SendPairingState(pumpState.GetPairingCode(), pumpState.Authenticated(), pumpState.GetLongTermKey())
		case "resetPairing":
			ble.ShutdownConnection()
			router.ResetJPAKESession()
			pumpState.ResetAuthentication()
			server.SendPairingProgress("Authentication reset. Start a new pairing attempt in the app.", false)
			server.SendPairingState(pumpState.GetPairingCode(), pumpState.Authenticated(), pumpState.GetLongTermKey())
		case "setLongTermKey":
			longTermKeyHex, _ := params["longTermKey"].(string)
			longTermKey, err := hex.DecodeString(longTermKeyHex)
			if longTermKeyHex == "" || err != nil {
				log.Warnf("Invalid long-term key from setLongTermKey command: %q", longTermKeyHex)
				return
			}
			pumpState.SetLongTermKey(longTermKey)
			server.SendPairingState(pumpState.GetPairingCode(), pumpState.Authenticated(), pumpState.GetLongTermKey())
		case "resetLongTermKey":
			pumpState.SetLongTermKey(nil)
			server.SendPairingState(pumpState.GetPairingCode(), pumpState.Authenticated(), pumpState.GetLongTermKey())
		case "disconnectPump":
			ble.ShutdownConnection()
			server.SendPumpState()
		default:
			log.Warnf("Unhandled websocket command: %s", command)
		}
	})
}

func validPairingCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, digit := range code {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

// applyPumpTimeZone puts the pump's clock in the zone named by -pump-timezone,
// or leaves it in the host's, and says which.
//
// A Tandem pump keeps local time with no zone attached: the pump-epoch seconds
// it puts on the wire count from 2008-01-01 00:00:00 as read on its own clock,
// and every consumer decodes them that way. Emitting UTC-based seconds instead
// lands every timestamp one UTC offset from the pump's own record.
func applyPumpTimeZone(pumpState *state.PumpState, zone string) {
	if zone != "" {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			log.Fatalf("Invalid -pump-timezone %q: %s", zone, err)
		}
		pumpState.SetPumpTimeZone(loc)
	}
	log.Infof("Pump clock: set to local time in %s (UTC offset %+d s, fixed until the clock is set again); wire timestamps are seconds since 2008-01-01 as read on that clock",
		pumpState.GetPumpTimeZone(), pumpState.PumpTimeZoneOffsetSeconds())
}
