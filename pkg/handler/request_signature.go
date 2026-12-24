package handler

import (
	"errors"
	"fmt"

	"github.com/jwoglom/faketandem/pkg/bluetooth"
	"github.com/jwoglom/faketandem/pkg/log"
	"github.com/jwoglom/faketandem/pkg/protocol"
	"github.com/jwoglom/faketandem/pkg/pumpx2"
	"github.com/jwoglom/faketandem/pkg/pumpx2/messages/currentstatus"
)

// errRequestNotSigned is returned for a signed request whose HMAC does not
// verify under this connection's session key.
var errRequestNotSigned = errors.New("request signature does not verify")

// checkRequestSignature verifies the HMAC-SHA1 trailer of a signed request
// under the session key (see jpake.SessionKey) before anything acts on it.
//
// It only covers what arrived over the link: a message with no RawPacketsHex
// was injected in process, has no bytes to check, and is let through.
//
// A signed request while the pump holds no key fails too. Every signed message
// is on a characteristic that requires authentication, so that only happens
// when a handler is reached out of turn.
func (r *Router) checkRequestSignature(msg *pumpx2.ParsedMessage) error {
	if !protocol.IsSignedMessage(msg.MessageType) {
		return nil
	}
	if len(msg.RawPacketsHex) == 0 {
		log.Debugf("Not verifying %s txID=%d: it did not arrive over the link", msg.MessageType, msg.TxID)
		return nil
	}

	authKey := r.pumpState.GetAuthKey()
	if len(authKey) == 0 {
		return fmt.Errorf("%w: the pump has no session key", errRequestNotSigned)
	}

	trailer, ok, err := protocol.VerifySignedFragmentsHex(msg.RawPacketsHex, authKey)
	if err != nil {
		return fmt.Errorf("%w: %v", errRequestNotSigned, err)
	}
	if !ok {
		return fmt.Errorf("%w: HMAC %x (timeSinceReset %d) is not the session key's", errRequestNotSigned,
			trailer.HMAC, trailer.TimeSinceReset)
	}
	r.pumpState.NoteSignedStamp(trailer.TimeSinceReset)
	return nil
}

// refuseUnsignedRequest answers a request that failed checkRequestSignature
// with an ErrorResponse (INVALID_AUTHENTICATION_ERROR) and does not run its
// handler, so nothing it asked for happens.
//
// Which code firmware answers a bad signature with is unconfirmed; this is the
// one pumpX2 names for it.
func (r *Router) refuseUnsignedRequest(charType bluetooth.CharacteristicType, msg *pumpx2.ParsedMessage, cause error) error {
	log.Warnf("Refusing %s txID=%d: %v", msg.MessageType, msg.TxID, cause)

	refused := &pumpx2.EncodedMessage{MessageType: msg.MessageType, TxID: msg.TxID}
	if ErrorResponseEncoder == nil {
		r.recordSuppressed(charType, refused, "", "bad signature; no ErrorResponseEncoder installed, request dropped")
		return nil
	}

	errMsg, err := ErrorResponseEncoder(msg.TxID, int(currentstatus.ErrorCodeInvalidAuthenticationError), msg.Opcode, msg.MessageType)
	if err != nil {
		return fmt.Errorf("refusing %s: cannot encode the ErrorResponse: %w", msg.MessageType, err)
	}

	errCharType := charType
	if named, ok := bluetooth.CharacteristicTypeFromName(errMsg.Characteristic); ok {
		errCharType = named
	}
	return r.sendAndRecord(errCharType, errMsg, -1, "", fmt.Sprintf("ErrorResponse in place of %s: %v", msg.MessageType, cause))
}
