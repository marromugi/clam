package credential

import "testing"

// Of refusals told before Keep looks, the one of the latest value counts.
func TestRefusedLatest(t *testing.T) {
	var r Renewer
	r.Refused(2)
	r.Refused(1)
	if !r.takeRefusal(2) {
		t.Error("refusal of 2 lost")
	}
	r.Refused(1)
	if r.takeRefusal(2) {
		t.Error("refusal of 1 taken as of 2")
	}
	r.Refused(0)
	if !r.takeRefusal(5) {
		t.Error("Refused not taken as of the value given last")
	}
}
