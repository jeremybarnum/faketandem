//go:build linux && !tinygo

package bluetooth

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/jwoglom/faketandem/pkg/log"
	"github.com/paypal/gatt"
	"github.com/paypal/gatt/linux/cmd"
)

const (
	advTypeSomeUUID16 = 0x02
	advTypeTxPower    = 0x0A
)

var _ Transport = (*Ble)(nil)

// Ble represents the Bluetooth Low Energy device
type Ble struct {
	device  *gatt.Device
	central *gatt.Central
	centralMtx sync.RWMutex
	// lifecycleMtx prevents a new peer from using the previous peer's state
	// while its message worker is finishing and disconnect cleanup runs.
	lifecycleMtx sync.Mutex
	writeQueue *writeQueue

	// Notifiers for each characteristic
	notifiers    map[CharacteristicType]gatt.Notifier
	notifiersMtx sync.Mutex

	// Data storage for each characteristic (for reads)
	charData    map[CharacteristicType][]byte
	charDataMtx sync.RWMutex

	extraCharData    map[string][]byte
	extraCharDataMtx sync.RWMutex

	writeNotifyChars        map[CharacteristicType]*gatt.Characteristic
	notifyOnlyChars         map[CharacteristicType]*gatt.Characteristic
	unknownWriteNotifyChars map[string]*gatt.Characteristic
	unknownWriteOnlyChars   map[string]*gatt.Characteristic

	// Handlers
	writeHandler      WriteHandler
	readHandler       ReadHandler
	connectionHandler ConnectionHandler

	// Pairing state
	pairingState    PairingState
	pairingStateMtx sync.RWMutex
	pumpNameForAdv  string
}

// serverOptions are the BLE server's options on Linux, on adapter hci<adapter>
// (-1: the first one found).
func serverOptions(adapter int) []gatt.Option {
	return []gatt.Option{
		gatt.LnxMaxConnections(1),
		gatt.LnxDeviceID(adapter, true),
		gatt.LnxSetAdvertisingParameters(&cmd.LESetAdvertisingParameters{
			AdvertisingIntervalMin: 0x00f4,
			AdvertisingIntervalMax: 0x00f4,
			AdvertisingChannelMap:  0x7,
		}),
	}
}

// New creates a new BLE device with the Tandem pump service on adapter
// hci<adapter>, or the first one found for -1.
func New(adapter int) (*Ble, error) {
	d, err := gatt.NewDevice(serverOptions(adapter)...)
	if err != nil {
		log.Fatalf("pkg bluetooth; failed to open device, err: %s", err)
		return nil, err
	}

	b := &Ble{
		device:                  &d,
		notifiers:               make(map[CharacteristicType]gatt.Notifier),
		charData:                make(map[CharacteristicType][]byte),
		extraCharData:           make(map[string][]byte),
		pairingState:            PairingStateNotDiscoverable,
		writeNotifyChars:        make(map[CharacteristicType]*gatt.Characteristic),
		notifyOnlyChars:         make(map[CharacteristicType]*gatt.Characteristic),
		unknownWriteNotifyChars: make(map[string]*gatt.Characteristic),
		unknownWriteOnlyChars:   make(map[string]*gatt.Characteristic),
	}

	d.Handle(
		gatt.CentralConnected(func(c gatt.Central) {
			b.lifecycleMtx.Lock()
			defer b.lifecycleMtx.Unlock()
			fmt.Println("pkg bluetooth; ** New connection from:", c.ID())

			// Reject connection if not discoverable
			b.pairingStateMtx.RLock()
			state := b.pairingState
			b.pairingStateMtx.RUnlock()

			if state == PairingStateNotDiscoverable {
				log.Warnf("pkg bluetooth; rejecting connection from %s - not discoverable", c.ID())
				if err := c.Close(); err != nil {
					log.Debugf("Error closing rejected connection: %v", err)
				}
				return
			}

			b.centralMtx.Lock()
			b.central = &c
			b.writeQueue = newWriteQueue(func(charType CharacteristicType, data []byte) {
				if b.writeHandler != nil {
					b.writeHandler(charType, data)
				}
			})
			b.centralMtx.Unlock()
			b.reenableCharacteristicHandlers()
			if b.connectionHandler != nil {
				b.connectionHandler(true)
			}
		}),
		gatt.CentralDisconnected(func(c gatt.Central) {
			b.lifecycleMtx.Lock()
			defer b.lifecycleMtx.Unlock()
			log.Debugf("pkg bluetooth; ** disconnect: %s", c.ID())
			b.centralMtx.Lock()
			b.central = nil
			queue := b.writeQueue
			b.writeQueue = nil
			b.centralMtx.Unlock()
			b.notifiersMtx.Lock()
			b.notifiers = make(map[CharacteristicType]gatt.Notifier)
			b.notifiersMtx.Unlock()
			if queue != nil {
				queue.stop()
			}
			if b.connectionHandler != nil {
				b.connectionHandler(false)
			}
		}),
	)

	// Handler for when the device is powered on
	onStateChanged := func(d gatt.Device, s gatt.State) {
		fmt.Printf("Bluetooth state: %s\n", s)
		switch s {
		case gatt.StatePoweredOn:
			b.setupService(d)
		default:
		}
	}

	err = d.Init(onStateChanged)
	if err != nil {
		log.Fatalf("pkg bluetooth; could not init bluetooth: %s", err)
		return nil, err
	}

	return b, nil
}

// setupService creates the pump service and all characteristics
func (b *Ble) setupService(d gatt.Device) {
	b.pumpNameForAdv = PumpName

	// Registration order and UUID form (16-bit vs 128-bit) here match a btsnoop
	// capture of a real Tandem Mobi pairing exactly: Generic Access, Generic
	// Attribute, Device Information, then the Tandem Pump service, then the
	// unknown FDFA service, with FDFB/FDFA both declared as short 16-bit UUIDs
	// (0xFDFB is a Bluetooth SIG-assigned 16-bit UUID for Tandem Diabetes Care).
	// A real client's single "Read By Group Type" service-discovery request
	// combines all five services into one response only when they share the
	// same UUID length, since ATT can't mix UUID lengths within one PDU.
	b.addGenericAccessService(d)
	b.addGenericAttributeService(d)
	b.addDeviceInformationService(d)

	serviceUUID := gatt.UUID16(0xFDFB)
	s := gatt.NewService(serviceUUID)

	// Add all characteristics
	b.addWriteNotifyCharacteristic(s, CurrentStatusCharUUID, CharCurrentStatus)
	b.addWriteNotifyCharacteristic(s, QualifyingEventsCharUUID, CharQualifyingEvents)
	b.addNotifyOnlyCharacteristic(s, HistoryLogCharUUID, CharHistoryLog)
	b.addWriteNotifyCharacteristic(s, AuthorizationCharUUID, CharAuthorization)
	b.addWriteNotifyCharacteristic(s, ControlCharUUID, CharControl)
	b.addWriteNotifyCharacteristic(s, ControlStreamCharUUID, CharControlStream)

	err := d.AddService(s)
	if err != nil {
		log.Fatalf("pkg bluetooth; could not add service: %s", err)
	}

	b.addUnknownServiceFDFA(d)

	err = b.advertisePump(d, PumpName)
	if err != nil {
		log.Fatalf("pkg bluetooth; could not advertise: %s", err)
	}

	log.Info("pkg bluetooth; Pump service is now advertising")
	log.Info("pkg bluetooth; Service UUID:", PumpServiceUUID)
	log.Info("pkg bluetooth; Ready for connections (discoverable: false)")
}

func (b *Ble) addGenericAttributeService(d gatt.Device) {
	serviceUUID := gatt.MustParseUUID(GenericAttributeServiceUUID)
	s := gatt.NewService(serviceUUID)
	char := s.AddCharacteristic(gatt.MustParseUUID(ServiceChangedCharUUID))
	char.HandleNotifyFunc(func(r gatt.Request, n gatt.Notifier) {
		log.Infof("pkg bluetooth; service changed indications enabled from %s", r.Central.ID())
	})
	b.addService(d, s, "Generic Attribute")
}

func (b *Ble) addGenericAccessService(d gatt.Device) {
	serviceUUID := gatt.MustParseUUID(GenericAccessServiceUUID)
	s := gatt.NewService(serviceUUID)

	b.addReadWriteCharacteristic(s, DeviceNameCharUUID, []byte(PumpName))
	b.addReadOnlyCharacteristic(s, AppearanceCharUUID, gapAppearance)
	b.addReadOnlyCharacteristic(s, PeripheralPreferredConnectionParametersCharUUID, gapPeripheralPreferredConnectionParameters)
	b.addReadOnlyCharacteristic(s, CentralAddressResolutionCharUUID, gapCentralAddressResolution)

	b.addService(d, s, "Generic Access")
}

func (b *Ble) addDeviceInformationService(d gatt.Device) {
	serviceUUID := gatt.MustParseUUID(DeviceInformationServiceUUID)
	s := gatt.NewService(serviceUUID)

	b.addReadOnlyCharacteristic(s, ManufacturerNameStringCharUUID, []byte(DISManufacturerName))
	b.addReadOnlyCharacteristic(s, ModelNumberStringCharUUID, []byte(DISModelNumber))
	// A real Tandem Mobi's Serial Number String characteristic reports a truncated
	// suffix of its device name (e.g. name "Tandem Mobi 976" -> serial "bi 976"),
	// confirmed via a btsnoop capture of an official pairing. Reproduce that quirk
	// instead of a real serial number so identity checks match genuine hardware.
	b.addReadOnlyCharacteristic(s, SerialNumberStringCharUUID, []byte(DISSerialNumber()))
	b.addReadOnlyCharacteristic(s, SoftwareRevisionStringCharUUID, []byte(DISSoftwareRevision))

	b.addService(d, s, "Device Information")
}

func (b *Ble) addUnknownServiceFDFA(d gatt.Device) {
	serviceUUID := gatt.UUID16(0xFDFA)
	s := gatt.NewService(serviceUUID)

	b.addUnknownWriteNotifyCharacteristic(s, UnknownCharFFE8UUID)
	b.addUnknownWriteOnlyCharacteristic(s, UnknownCharFFE7UUID)

	b.addService(d, s, "Unknown FDFA")
}

func (b *Ble) advertisePump(d gatt.Device, name string) error {
	b.pairingStateMtx.RLock()
	state := b.pairingState
	b.pairingStateMtx.RUnlock()

	advPacket := &gatt.AdvPacket{}

	// Set flags based on discoverable state
	if state == PairingStateNotDiscoverable {
		advPacket.AppendFlags(0x04) // BR/EDR Not Supported (not discoverable)
	} else {
		advPacket.AppendFlags(0x06) // LE General Discoverable + BR/EDR Not Supported
	}

	advPacket.AppendField(advTypeSomeUUID16, uint16ToBytes(0xFDFB))
	advPacket.AppendField(advTypeTxPower, []byte{0x04})

	// Set manufacturer data based on pairing state
	advPacket.AppendManufacturerData(0x059D, ManufacturerData(state))

	scanPacket := &gatt.AdvPacket{}
	scanPacket.AppendName(name)

	advData := &cmd.LESetAdvertisingData{
		AdvertisingDataLength: uint8(advPacket.Len()),
		AdvertisingData:       advPacket.Bytes(),
	}
	scanData := &cmd.LESetScanResponseData{
		ScanResponseDataLength: uint8(scanPacket.Len()),
		ScanResponseData:       scanPacket.Bytes(),
	}

	if err := d.Option(
		gatt.LnxSetAdvertisingData(advData),
		gatt.LnxSetScanResponseData(scanData),
	); err != nil {
		return err
	}

	return d.Option(gatt.LnxSetAdvertisingEnable(true))
}

func (b *Ble) updateAdvertising(d gatt.Device, name string) error {
	// Disable advertising before updating data
	if err := d.Option(gatt.LnxSetAdvertisingEnable(false)); err != nil {
		return fmt.Errorf("failed to disable advertising: %w", err)
	}

	// Update the advertising data
	if err := b.advertisePump(d, name); err != nil {
		return err
	}

	return nil
}

func uint16ToBytes(value uint16) []byte {
	bytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(bytes, value)
	return bytes
}

func (b *Ble) addService(d gatt.Device, s *gatt.Service, name string) {
	if err := d.AddService(s); err != nil {
		log.Fatalf("pkg bluetooth; could not add %s service: %s", name, err)
	}
}

// addCharacteristic adds a characteristic to the service with read, write, and notify capabilities

func (b *Ble) addWriteNotifyCharacteristic(s *gatt.Service, uuidStr string, charType CharacteristicType) {
	charUUID := gatt.MustParseUUID(uuidStr)
	char := s.AddCharacteristic(charUUID)
	b.writeNotifyChars[charType] = char
	b.bindWriteNotifyHandlers(char, charType)
}

func (b *Ble) addNotifyOnlyCharacteristic(s *gatt.Service, uuidStr string, charType CharacteristicType) {
	charUUID := gatt.MustParseUUID(uuidStr)
	char := s.AddCharacteristic(charUUID)
	b.notifyOnlyChars[charType] = char
	b.bindNotifyHandlers(char, charType)
}

func (b *Ble) addUnknownWriteNotifyCharacteristic(s *gatt.Service, uuidStr string) {
	charUUID := gatt.MustParseUUID(uuidStr)
	char := s.AddCharacteristic(charUUID)
	b.unknownWriteNotifyChars[strings.ToLower(uuidStr)] = char
	b.bindUnknownWriteNotifyHandlers(char, uuidStr)
}

func (b *Ble) addUnknownWriteOnlyCharacteristic(s *gatt.Service, uuidStr string) {
	charUUID := gatt.MustParseUUID(uuidStr)
	char := s.AddCharacteristic(charUUID)
	b.unknownWriteOnlyChars[strings.ToLower(uuidStr)] = char
	b.bindUnknownWriteOnlyHandlers(char, uuidStr)
}

func (b *Ble) addReadOnlyCharacteristic(s *gatt.Service, uuidStr string, initialValue []byte) {
	if initialValue != nil {
		b.setExtraCharacteristicData(uuidStr, initialValue)
	}
	char := s.AddCharacteristic(gatt.MustParseUUID(uuidStr))
	char.HandleReadFunc(func(rsp gatt.ResponseWriter, req *gatt.ReadRequest) {
		data := b.getExtraCharacteristicData(uuidStr)
		if data == nil {
			data = []byte{}
		}
		log.Debugf("pkg bluetooth; read request on %s, responding with: %s", uuidStr, hex.EncodeToString(data))
		if _, err := rsp.Write(data); err != nil {
			log.Warnf("Failed to write BLE response: %v", err)
		}
	})
}

func (b *Ble) addReadWriteCharacteristic(s *gatt.Service, uuidStr string, initialValue []byte) {
	if initialValue != nil {
		b.setExtraCharacteristicData(uuidStr, initialValue)
	}
	char := s.AddCharacteristic(gatt.MustParseUUID(uuidStr))
	char.HandleWriteFunc(func(r gatt.Request, data []byte) (status byte) {
		dataCopy := make([]byte, len(data))
		copy(dataCopy, data)
		b.setExtraCharacteristicData(uuidStr, dataCopy)
		log.Debugf("pkg bluetooth; received write on %s: %s", uuidStr, hex.EncodeToString(dataCopy))
		return 0
	})
	char.HandleReadFunc(func(rsp gatt.ResponseWriter, req *gatt.ReadRequest) {
		data := b.getExtraCharacteristicData(uuidStr)
		if data == nil {
			data = []byte{}
		}
		log.Debugf("pkg bluetooth; read request on %s, responding with: %s", uuidStr, hex.EncodeToString(data))
		if _, err := rsp.Write(data); err != nil {
			log.Warnf("Failed to write BLE response: %v", err)
		}
	})
}

func (b *Ble) bindWriteNotifyHandlers(char *gatt.Characteristic, charType CharacteristicType) {
	char.HandleWriteFunc(func(r gatt.Request, data []byte) (status byte) {
		log.Debugf("pkg bluetooth; received write on %s: %s", charType, hex.EncodeToString(data))

		b.centralMtx.RLock()
		queue := b.writeQueue
		b.centralMtx.RUnlock()
		if queue == nil || !queue.enqueue(charType, data) {
			return 0x11 // ATT insufficient resources; never silently lose a fragment
		}
		return 0
	})

	b.bindNotifyHandlers(char, charType)
}

func (b *Ble) bindNotifyHandlers(char *gatt.Characteristic, charType CharacteristicType) {
	char.HandleNotifyFunc(func(r gatt.Request, n gatt.Notifier) {
		b.notifiersMtx.Lock()
		b.notifiers[charType] = n
		b.notifiersMtx.Unlock()
		log.Infof("pkg bluetooth; notifications enabled for %s from %s", charType, r.Central.ID())
	})
}

func (b *Ble) bindUnknownWriteNotifyHandlers(char *gatt.Characteristic, uuidStr string) {
	char.HandleWriteFunc(func(r gatt.Request, data []byte) (status byte) {
		log.Debugf("pkg bluetooth; received write on %s: %s", uuidStr, hex.EncodeToString(data))
		return 0
	})
	char.HandleNotifyFunc(func(r gatt.Request, n gatt.Notifier) {
		log.Infof("pkg bluetooth; notifications enabled for %s from %s", uuidStr, r.Central.ID())
	})
}

func (b *Ble) bindUnknownWriteOnlyHandlers(char *gatt.Characteristic, uuidStr string) {
	char.HandleWriteFunc(func(r gatt.Request, data []byte) (status byte) {
		log.Debugf("pkg bluetooth; received write on %s: %s", uuidStr, hex.EncodeToString(data))
		return 0
	})
}

func (b *Ble) reenableCharacteristicHandlers() {
	for charType, char := range b.writeNotifyChars {
		if char == nil {
			continue
		}
		b.bindWriteNotifyHandlers(char, charType)
	}

	for charType, char := range b.notifyOnlyChars {
		if char == nil {
			continue
		}
		b.bindNotifyHandlers(char, charType)
	}

	for uuidStr, char := range b.unknownWriteNotifyChars {
		if char == nil {
			continue
		}
		b.bindUnknownWriteNotifyHandlers(char, uuidStr)
	}

	for uuidStr, char := range b.unknownWriteOnlyChars {
		if char == nil {
			continue
		}
		b.bindUnknownWriteOnlyHandlers(char, uuidStr)
	}
}

func (b *Ble) setExtraCharacteristicData(uuidStr string, data []byte) {
	if data == nil {
		return
	}
	key := strings.ToLower(uuidStr)
	dataCopy := make([]byte, len(data))
	copy(dataCopy, data)
	b.extraCharDataMtx.Lock()
	b.extraCharData[key] = dataCopy
	b.extraCharDataMtx.Unlock()
}

func (b *Ble) getExtraCharacteristicData(uuidStr string) []byte {
	key := strings.ToLower(uuidStr)
	b.extraCharDataMtx.RLock()
	data := b.extraCharData[key]
	b.extraCharDataMtx.RUnlock()
	if data == nil {
		return nil
	}
	dataCopy := make([]byte, len(data))
	copy(dataCopy, data)
	return dataCopy
}

// SetWriteHandler sets the callback for when data is written to any characteristic
func (b *Ble) SetWriteHandler(handler WriteHandler) {
	b.writeHandler = handler
}

// SetReadHandler sets the callback for when data is read from any characteristic
func (b *Ble) SetReadHandler(handler ReadHandler) {
	b.readHandler = handler
}

// SetConnectionHandler sets the callback for when a central connects or disconnects
func (b *Ble) SetConnectionHandler(handler ConnectionHandler) {
	b.connectionHandler = handler
}

// SetCharacteristicData sets the data that will be returned when a characteristic is read
func (b *Ble) SetCharacteristicData(charType CharacteristicType, data []byte) {
	b.charDataMtx.Lock()
	defer b.charDataMtx.Unlock()
	b.charData[charType] = data
}

// Notify sends a notification on the specified characteristic
func (b *Ble) Notify(charType CharacteristicType, data []byte) error {
	b.notifiersMtx.Lock()
	notifier, exists := b.notifiers[charType]
	b.notifiersMtx.Unlock()

	if !exists || notifier == nil {
		return fmt.Errorf("no notifier registered for %s", charType)
	}

	if notifier.Done() {
		return fmt.Errorf("notifier for %s is closed", charType)
	}

	log.Debugf("pkg bluetooth; sending notification on %s: %s", charType, hex.EncodeToString(data))
	_, err := notifier.Write(data)
	return err
}

// IsConnected returns true if a central device is connected
func (b *Ble) IsConnected() bool {
	b.centralMtx.RLock()
	defer b.centralMtx.RUnlock()
	return b.central != nil
}

// ShutdownConnection closes the connection with the central device
func (b *Ble) ShutdownConnection() {
	b.centralMtx.RLock()
	central := b.central
	b.centralMtx.RUnlock()
	if central != nil {
		if err := (*central).Close(); err != nil {
			log.Debugf("Error closing central connection: %v", err)
		}
	}
}

// SetPairingState sets the pairing/discoverable state
func (b *Ble) SetPairingState(state PairingState) error {
	b.pairingStateMtx.Lock()
	b.pairingState = state
	b.pairingStateMtx.Unlock()

	if b.device == nil {
		return fmt.Errorf("device not initialized")
	}

	// If setting to not discoverable, disconnect any existing connection
	if state == PairingStateNotDiscoverable && b.IsConnected() {
		log.Info("pkg bluetooth; disconnecting existing connection due to non-discoverable mode")
		b.ShutdownConnection()
	}

	// Update the advertising data (disables, updates, re-enables)
	if err := b.updateAdvertising(*b.device, b.pumpNameForAdv); err != nil {
		return fmt.Errorf("failed to update advertising: %w", err)
	}

	b.reenableCharacteristicHandlers()

	log.Infof("Pairing state set to: %v", state)
	return nil
}

// GetPairingState returns the current pairing state
func (b *Ble) GetPairingState() PairingState {
	b.pairingStateMtx.RLock()
	defer b.pairingStateMtx.RUnlock()
	return b.pairingState
}
