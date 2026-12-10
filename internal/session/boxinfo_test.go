package session

import (
	"encoding/json"
	"strings"
	"testing"
)

// The box a session runs in is on its listing row (#425), so the web layer can
// name the sessions a refused start must wait for; a Host session has none.
func TestInfoCarriesBox(t *testing.T) {
	in := (&Session{ID: "a", Runtime: "box", Box: "culibox-box-1"}).Info()
	if in.Box != "culibox-box-1" {
		t.Fatalf("Info.Box = %q, want the container name", in.Box)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"box":"culibox-box-1"`) {
		t.Errorf("row JSON lacks box: %s", b)
	}
	host, _ := json.Marshal((&Session{ID: "h", Runtime: "host"}).Info())
	if strings.Contains(string(host), `"box"`) {
		t.Errorf("a Host row carries box: %s", host)
	}
}
