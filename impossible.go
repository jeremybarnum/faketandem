//go:build !tinygo

package main

// The impossible transport: the pump served to apps in the iOS Simulator through ImpossiBLE, a
// CoreBluetooth stand-in that speaks newline-delimited JSON on a Unix socket (the provider's end),
// behind the Sport Mode harness's impossible-mux, which gives one app the link at a time. The pump
// runs behind a bluetooth.HostedTransport: this file reports what the app does and sends what the
// pump asks. Adapted from g6-sim's radio.go (jeremybarnum/g6-sim).

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jwoglom/faketandem/pkg/bluetooth"
	log "github.com/sirupsen/logrus"
)

const transportImpossible = "impossible"

const (
	propRead            = 0x02
	propWriteNoResponse = 0x04
	propWrite           = 0x08
	propNotify          = 0x10
	propIndicate        = 0x20
)

type impChar struct {
	uuid     string
	props    int
	pump     bool // one of the pump service's, handled by the emulator
	charType bluetooth.CharacteristicType
	value    []byte // a fixed value (GAP, device information)
}

type impService struct {
	uuid  string
	chars []impChar
}

// impossibleRadio is the radio of a HostedTransport on the ImpossiBLE socket.
type impossibleRadio struct {
	transport *bluetooth.HostedTransport
	id        string
	mtu       int
	services  []impService

	mu          sync.Mutex
	client      *impClient
	scanning    bool
	advertising bool
	manuf       []byte
	connected   bool
	notifying   map[string]bool // characteristic ids
	writes      chan func()     // the link's writes, handled one at a time in order
}

type impClient struct {
	conn   net.Conn
	bundle string
	mu     sync.Mutex
	closed bool
}

func (c *impClient) send(msg map[string]interface{}) {
	b, err := json.Marshal(msg)
	if err != nil {
		log.Warnf("impossible: encoding %v: %v", msg["type"], err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		log.Warnf("impossible: send %v: %v", msg["type"], err)
	}
}

func (c *impClient) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	_ = c.conn.Close()
}

// impossiblePeripheralID derives the identifier from the pump's serial number, so the apps find the
// same peripheral again after either side restarts.
func impossiblePeripheralID(serial string) string {
	h := sha256.Sum256([]byte("faketandem impossible " + serial))
	h[6] = h[6]&0x0f | 0x40
	h[8] = h[8]&0x3f | 0x80
	x := strings.ToUpper(hex.EncodeToString(h[:16]))
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

// newImpossibleTransport serves the pump on the ImpossiBLE socket at path.
func newImpossibleTransport(path, serial, peripheralID string, attMTU int) (*bluetooth.HostedTransport, error) {
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("%s is served by another provider; stop it first", path)
	}
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if peripheralID == "" {
		peripheralID = impossiblePeripheralID(serial)
	}
	r := &impossibleRadio{id: peripheralID, mtu: attMTU, notifying: map[string]bool{}}
	r.services = impossibleServices()
	r.transport = bluetooth.NewHosted(r)
	r.manuf = bluetooth.ManufacturerData(r.transport.GetPairingState())
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				log.Fatalf("impossible: accept: %v", err)
			}
			go r.serve(&impClient{conn: conn})
		}
	}()
	log.Infof("impossible: serving the iOS Simulator on %s as peripheral %s (%s, ATT MTU %d)", path, r.id,
		bluetooth.PumpName, attMTU)
	return r.transport, nil
}

// The pump's GATT table, as the virtual transport lays it out (pkg/bluetooth/virtual.go).
func impossibleServices() []impService {
	writeNotify := propWrite | propWriteNoResponse | propNotify | propIndicate
	norm := bluetooth.NormalizeUUID
	pump := impService{uuid: norm(bluetooth.PumpServiceUUID)}
	for _, t := range []bluetooth.CharacteristicType{
		bluetooth.CharCurrentStatus, bluetooth.CharQualifyingEvents, bluetooth.CharHistoryLog,
		bluetooth.CharAuthorization, bluetooth.CharControl, bluetooth.CharControlStream,
	} {
		props := writeNotify
		if t == bluetooth.CharHistoryLog {
			props = propNotify | propIndicate
		}
		pump.chars = append(pump.chars, impChar{uuid: norm(bluetooth.PumpCharacteristicUUID(t)), props: props, pump: true, charType: t})
	}
	return []impService{
		{uuid: norm(bluetooth.GenericAccessServiceUUID), chars: []impChar{
			{uuid: norm(bluetooth.DeviceNameCharUUID), props: propRead | propWrite | propWriteNoResponse, value: []byte(bluetooth.PumpName)},
		}},
		{uuid: norm(bluetooth.DeviceInformationServiceUUID), chars: []impChar{
			{uuid: norm(bluetooth.ManufacturerNameStringCharUUID), props: propRead, value: []byte(bluetooth.DISManufacturerName)},
			{uuid: norm(bluetooth.ModelNumberStringCharUUID), props: propRead, value: []byte(bluetooth.DISModelNumber)},
			{uuid: norm(bluetooth.SerialNumberStringCharUUID), props: propRead, value: []byte(bluetooth.DISSerialNumber())},
			{uuid: norm(bluetooth.SoftwareRevisionStringCharUUID), props: propRead, value: []byte(bluetooth.DISSoftwareRevision)},
		}},
		pump,
	}
}

func (r *impossibleRadio) serviceID(s impService) string { return r.id + ":" + s.uuid }
func (r *impossibleRadio) charID(s impService, c impChar) string {
	return r.serviceID(s) + ":" + c.uuid
}

func (r *impossibleRadio) charFor(charID string) (impChar, bool) {
	for _, s := range r.services {
		for _, c := range s.chars {
			if r.charID(s, c) == charID {
				return c, true
			}
		}
	}
	return impChar{}, false
}

func (r *impossibleRadio) pumpCharID(t bluetooth.CharacteristicType) string {
	for _, s := range r.services {
		for _, c := range s.chars {
			if c.pump && c.charType == t {
				return r.charID(s, c)
			}
		}
	}
	return ""
}

func (r *impossibleRadio) serve(c *impClient) {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			log.Warnf("impossible: bad message: %v", err)
			continue
		}
		r.handle(c, msg)
	}
	r.dropClient(c)
}

func (r *impossibleRadio) dropClient(c *impClient) {
	r.mu.Lock()
	was := false
	if r.client == c {
		r.client = nil
		r.scanning = false
		was = r.connected
	}
	r.mu.Unlock()
	if was {
		log.Infof("impossible: %s went away", c.bundle)
		r.endLink()
	}
	c.close()
}

func impStr(msg map[string]interface{}, key string) string {
	s, _ := msg[key].(string)
	return s
}

func (r *impossibleRadio) current(c *impClient) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.client == c
}

func (r *impossibleRadio) handle(c *impClient, msg map[string]interface{}) {
	t := impStr(msg, "type")
	if t == "hello" {
		c.bundle = impStr(msg, "bundleId")
		log.Infof("impossible: %s (ImpossiBLE %s, pid %v) attached", c.bundle, impStr(msg, "clientVersion"), msg["pid"])
		r.mu.Lock()
		old := r.client
		r.client = c
		r.mu.Unlock()
		if old != nil {
			old.send(map[string]interface{}{"type": "connectionRejected", "code": "clientBusy",
				"message": "another app connected to the pump simulator"})
			r.dropClient(old)
		}
		return
	}
	if !r.current(c) {
		return
	}
	id := impStr(msg, "id")
	switch t {
	case "scan":
		r.mu.Lock()
		r.scanning = true
		r.mu.Unlock()
		r.discovered()
	case "stopScan":
		r.mu.Lock()
		r.scanning = false
		r.mu.Unlock()
	case "connect":
		if id != r.id {
			c.send(map[string]interface{}{"type": "didFailConnect", "id": id, "error": "unknown peripheral"})
			return
		}
		r.connect(c, impStr(msg, "central"))
	case "cancel":
		r.mu.Lock()
		was := r.connected
		r.mu.Unlock()
		if was {
			r.disconnect("app")
		} else {
			c.send(impDisconnected(r.id, ""))
		}
	case "discoverServices":
		services := []map[string]interface{}{}
		for _, s := range r.services {
			services = append(services, map[string]interface{}{"id": r.serviceID(s), "uuid": s.uuid, "primary": true})
		}
		c.send(map[string]interface{}{"type": "didDiscoverServices", "id": id, "error": "", "services": services})
	case "discoverCharacteristics":
		serviceID := impStr(msg, "serviceId")
		chars := []map[string]interface{}{}
		for _, s := range r.services {
			if r.serviceID(s) != serviceID {
				continue
			}
			for _, ch := range s.chars {
				chars = append(chars, map[string]interface{}{"id": r.charID(s, ch), "uuid": ch.uuid, "properties": ch.props})
			}
		}
		c.send(map[string]interface{}{"type": "didDiscoverCharacteristics", "id": id,
			"serviceId": serviceID, "characteristics": chars, "error": ""})
	case "discoverDescriptors":
		c.send(map[string]interface{}{"type": "didDiscoverDescriptors", "id": id,
			"characteristicId": impStr(msg, "characteristicId"), "descriptors": []interface{}{}, "error": ""})
	case "discoverIncludedServices":
		c.send(map[string]interface{}{"type": "didDiscoverIncludedServices", "id": id,
			"serviceId": impStr(msg, "serviceId"), "includedServices": []interface{}{}, "error": ""})
	case "read":
		charID := impStr(msg, "characteristicId")
		reply := map[string]interface{}{"type": "didUpdateValue", "id": id, "characteristicId": charID, "value": "", "error": ""}
		ch, ok := r.charFor(charID)
		switch {
		case !ok:
			reply["error"] = "unknown characteristic"
		case !r.isConnected():
			reply["error"] = "not connected"
		case ch.pump:
			reply["value"] = base64.StdEncoding.EncodeToString(r.transport.Read(ch.charType))
		default:
			reply["value"] = base64.StdEncoding.EncodeToString(ch.value)
		}
		c.send(reply)
	case "write":
		r.write(c, msg)
	case "setNotify":
		r.setNotify(c, msg)
	case "readRSSI":
		c.send(map[string]interface{}{"type": "didReadRSSI", "id": id, "rssi": -60, "error": ""})
	case "registerForConnectionEvents", "clearMockConfiguration":
	case "setMockConfiguration":
		c.send(map[string]interface{}{"type": "didSetMockConfiguration", "ok": false,
			"error": "faketandem serves its own pump and takes no mock configuration"})
	case "openL2CAP":
		c.send(map[string]interface{}{"type": "didOpenL2CAP", "id": id, "channelId": "", "psm": msg["psm"],
			"error": "the pump has no L2CAP channels"})
	}
}

func impDisconnected(id, errText string) map[string]interface{} {
	return map[string]interface{}{"type": "didDisconnect", "id": id, "error": errText,
		"timestamp": float64(time.Now().UnixNano())/1e9 - 978307200, "isReconnecting": false}
}

func (r *impossibleRadio) isConnected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connected
}

// connect takes the app's link, unless the pump takes none (not discoverable, or a central attached).
func (r *impossibleRadio) connect(c *impClient, app string) {
	if app == "" {
		app = c.bundle
	}
	r.mu.Lock()
	if r.connected {
		r.mu.Unlock()
		c.send(map[string]interface{}{"type": "didConnect", "id": r.id})
		return
	}
	r.mu.Unlock()
	if !r.transport.CentralConnected(r.mtu) {
		log.Infof("impossible: %s's connect refused: the pump takes no connection (%s)", app, r.transport.GetPairingState())
		c.send(map[string]interface{}{"type": "didFailConnect", "id": r.id, "error": "the pump takes no connection"})
		return
	}
	writes := make(chan func(), 256)
	r.mu.Lock()
	r.connected = true
	r.notifying = map[string]bool{}
	r.writes = writes
	r.mu.Unlock()
	go func() {
		for fn := range writes {
			fn()
		}
	}()
	log.Infof("impossible: ** connected: %s", app)
	c.send(map[string]interface{}{"type": "didConnect", "id": r.id})
}

// discovered reports the advertisement to a scanning app.
func (r *impossibleRadio) discovered() {
	r.mu.Lock()
	c, scanning, advertising, connected, manuf := r.client, r.scanning, r.advertising, r.connected, r.manuf
	r.mu.Unlock()
	if c == nil || !scanning || !advertising || connected {
		return
	}
	c.send(map[string]interface{}{"type": "didDiscover", "id": r.id, "name": bluetooth.PumpName, "rssi": -60,
		"adv": map[string]interface{}{
			"kCBAdvDataLocalName":        bluetooth.PumpName,
			"kCBAdvDataIsConnectable":    true,
			"kCBAdvDataServiceUUIDs":     []string{bluetooth.NormalizeUUID(bluetooth.PumpServiceUUID)},
			"kCBAdvDataManufacturerData": base64.StdEncoding.EncodeToString(manuf),
		}})
}

// write acknowledges the app's write first, as a pump does, then hands it to the pump on the link's
// own worker, one at a time in the order made.
func (r *impossibleRadio) write(c *impClient, msg map[string]interface{}) {
	id, charID := impStr(msg, "id"), impStr(msg, "characteristicId")
	data, err := base64.StdEncoding.DecodeString(impStr(msg, "value"))
	ch, known := r.charFor(charID)
	reply := map[string]interface{}{"type": "didWriteValue", "id": id, "characteristicId": charID, "error": ""}
	r.mu.Lock()
	writes, connected := r.writes, r.connected
	r.mu.Unlock()
	switch {
	case err != nil:
		reply["error"] = "bad value"
	case !known:
		reply["error"] = "unknown characteristic"
	case !connected:
		reply["error"] = "not connected"
	}
	if wt, _ := msg["writeType"].(float64); wt == 0 {
		c.send(reply)
	}
	if reply["error"] != "" || !ch.pump {
		return
	}
	log.Debugf("impossible: write on %s: %s", ch.charType, hex.EncodeToString(data))
	writes <- func() { r.transport.Written(ch.charType, data) }
}

func (r *impossibleRadio) setNotify(c *impClient, msg map[string]interface{}) {
	id, charID := impStr(msg, "id"), impStr(msg, "characteristicId")
	enabled, _ := msg["enabled"].(bool)
	if n, ok := msg["enabled"].(float64); ok {
		enabled = n != 0
	}
	reply := map[string]interface{}{"type": "didUpdateNotification", "id": id, "characteristicId": charID,
		"enabled": enabled, "error": ""}
	ch, known := r.charFor(charID)
	r.mu.Lock()
	switch {
	case !known:
		reply["error"] = "unknown characteristic"
	case !r.connected:
		reply["error"] = "not connected"
	default:
		r.notifying[charID] = enabled
	}
	r.mu.Unlock()
	if reply["error"] != "" {
		reply["enabled"] = false
	}
	c.send(reply)
	if reply["error"] == "" && ch.pump {
		r.transport.Subscribed(ch.charType, enabled)
	}
}

// disconnect ends the link: by the app (cancel) or by the pump.
func (r *impossibleRadio) disconnect(by string) {
	r.mu.Lock()
	c, was := r.client, r.connected
	r.mu.Unlock()
	if !was {
		return
	}
	r.endLink()
	if c != nil {
		c.send(impDisconnected(r.id, ""))
	}
	log.Infof("impossible: ** disconnected by the %s", by)
}

func (r *impossibleRadio) endLink() {
	r.mu.Lock()
	was, writes := r.connected, r.writes
	r.connected = false
	r.writes = nil
	r.mu.Unlock()
	if !was {
		return
	}
	if writes != nil {
		close(writes)
	}
	r.transport.CentralDisconnected()
}

// ---- bluetooth.Radio: called by the transport without its lock held.

func (r *impossibleRadio) Notify(charType bluetooth.CharacteristicType, data []byte) error {
	charID := r.pumpCharID(charType)
	r.mu.Lock()
	c, connected, subscribed := r.client, r.connected, r.notifying[charID]
	r.mu.Unlock()
	if c == nil || !connected {
		return fmt.Errorf("not connected")
	}
	if !subscribed {
		return fmt.Errorf("%s not subscribed", charType)
	}
	c.send(map[string]interface{}{"type": "didUpdateValue", "id": r.id, "characteristicId": charID,
		"value": base64.StdEncoding.EncodeToString(data), "error": ""})
	return nil
}

func (r *impossibleRadio) Disconnect() { go r.disconnect("pump") }

func (r *impossibleRadio) Advertise(state bluetooth.PairingState) {
	on := state != bluetooth.PairingStateNotDiscoverable
	r.mu.Lock()
	r.advertising, r.manuf = on, bluetooth.ManufacturerData(state)
	r.mu.Unlock()
	log.Infof("impossible: pairing state %s: advertising %v", state, on)
	if on {
		go r.discovered()
	}
}
