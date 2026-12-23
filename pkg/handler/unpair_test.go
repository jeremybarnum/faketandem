package handler

import (
	"testing"

	"github.com/jwoglom/faketandem/pkg/pumpx2"
	"github.com/jwoglom/faketandem/pkg/state"
)

func TestUnpairDropsTheKeyOnlyWhenAskedTo(t *testing.T) {
	for _, forgets := range []bool{false, true} {
		ps := state.NewPumpState()
		ps.UnpairForgetsKey = forgets
		ps.SetLongTermKey([]byte{1, 2, 3})
		h := NewSimpleControlHandler(testBridge(t), "DisconnectPumpRequest")
		if _, err := h.HandleMessage(&pumpx2.ParsedMessage{MessageType: "DisconnectPumpRequest", TxID: 1}, ps); err != nil {
			t.Fatal(err)
		}
		if gone := len(ps.LongTermKey) == 0; gone != forgets {
			t.Errorf("UnpairForgetsKey %v: key gone = %v", forgets, gone)
		}
	}
}
