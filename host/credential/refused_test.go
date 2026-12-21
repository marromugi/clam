package credential

import "testing"

// Of refusals told before Keep looks, the one of the latest value counts.
func TestRefusedLatest(t *testing.T) {
	var r Renewer
	r.refusedGiven(2)
	r.refusedGiven(1)
	if !r.takeRefusal(2) {
		t.Error("refusal of 2 lost")
	}
	r.refusedGiven(1)
	if r.takeRefusal(2) {
		t.Error("refusal of 1 taken as of 2")
	}
	r.Refused()
	if !r.takeRefusal(5) {
		t.Error("Refused not taken as of the value given last")
	}
}
