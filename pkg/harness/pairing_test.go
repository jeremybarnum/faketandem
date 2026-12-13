package harness

import (
	"bytes"
	"net/http"
	"testing"
)

func TestPairingReplaceDropsTheLinkAndLeavesAKeyTheDriverDoesNotHold(t *testing.T) {
	_, ps, transport, mux := testHarness(t)
	held := bytes.Repeat([]byte{0x42}, longTermKeyLength)
	ps.SetLongTermKey(held)
	ps.SetAuthenticated([]byte("session"))

	code, _ := do(t, mux, http.MethodPost, "/api/state/pairing/replace", "")
	if code != http.StatusOK {
		t.Fatalf("status %d; want 200", code)
	}
	if transport.shutdowns != 1 {
		t.Errorf("the link was dropped %d times; want once", transport.shutdowns)
	}
	if ps.Authenticated() {
		t.Error("the pump still counts the old controller's session as authenticated")
	}
	key := ps.GetLongTermKey()
	if len(key) != longTermKeyLength || bytes.Equal(key, held) {
		t.Errorf("long-term key %x; want a new %d-byte key", key, longTermKeyLength)
	}
}

func TestPairingReplaceNeedsAPost(t *testing.T) {
	_, _, _, mux := testHarness(t)
	if code, _ := do(t, mux, http.MethodGet, "/api/state/pairing/replace", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET answered %d; want 405", code)
	}
}
