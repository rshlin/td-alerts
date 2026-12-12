package condition

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMissingKeyIsUnknown(t *testing.T) {
	f := Frame{"price": Of(1.5)}
	if v := f["rsi"]; v.State != Unknown {
		t.Errorf("missing key = %v, want unknown", v.State)
	}
}

func TestFrameJSONRoundTrip(t *testing.T) {
	in := Frame{"price": Of(1.0852), "field": None(), "rsi": {}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"field":{"state":"absent"},"price":{"state":"present","number":1.0852},"rsi":{"state":"unknown"}}`
	if string(b) != want {
		t.Errorf("json = %s, want %s", b, want)
	}
	var out Frame
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Errorf("round trip = %v, want %v", out, in)
	}
}

func TestStateTextRejectsUnknownNames(t *testing.T) {
	var s State
	if err := s.UnmarshalText([]byte("maybe")); err == nil {
		t.Error("want an error for an unknown name")
	}
	if _, err := State(9).MarshalText(); err == nil {
		t.Error("want an error for an invalid state")
	}
}
