package harness

import (
	"crypto/rand"
	"net/http"
)

// longTermKeyLength is the size of the key a completed JPAKE pairing derives.
const longTermKeyLength = 32

// actionPairingReplace is another controller pairing with the pump now: POST
// /api/state/pairing/replace. A Mobi holds one long-term key and one link, so
// the pump drops whoever is connected and keeps a key no driver was given. The
// driver that held the old one is refused at key confirmation until it pairs
// again with the code.
func (h *Harness) actionPairingReplace(w http.ResponseWriter, _ *http.Request) {
	key := make([]byte, longTermKeyLength)
	if _, err := rand.Read(key); err != nil {
		writeError(w, http.StatusInternalServerError, "no random key: %v", err)
		return
	}
	if h.transport != nil {
		h.transport.ShutdownConnection()
	}
	if h.router != nil {
		h.router.ResetJPAKESession()
	}
	h.pumpState.ResetAuthentication()
	h.pumpState.SetLongTermKey(key)
	writeJSON(w, http.StatusOK, map[string]interface{}{"state": h.Snapshot()})
}
