package egress

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"unicode/utf8"
)

// fixtureClientInfo loads testdata/clientinfo.json, the payload lantern-box
// marshals into the SOCKS5 password. lantern-box keeps a byte-for-byte copy
// and asserts its encoder produces it, so drift on either side fails a test.
func fixtureClientInfo(t *testing.T) (raw string, info clientInfo) {
	t.Helper()
	b, err := os.ReadFile("testdata/clientinfo.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	b = bytes.TrimRight(b, "\n")
	if err := json.Unmarshal(b, &info); err != nil {
		t.Fatalf("decoding fixture: %v", err)
	}
	return string(b), info
}

func TestParseClientInfo_Fixture(t *testing.T) {
	raw, _ := fixtureClientInfo(t)
	got, ok := parseClientInfo("9f1c2e4a-0b7d-4c1e-8a2f-3d5e6f708192", raw)
	if !ok {
		t.Fatal("parseClientInfo returned false for the fixture")
	}
	want := clientInfo{
		DeviceID:    "9f1c2e4a-0b7d-4c1e-8a2f-3d5e6f708192",
		Platform:    "android",
		IsPro:       true,
		CountryCode: "IR",
		Version:     "9.0.12",
	}
	if got != want {
		t.Errorf("parseClientInfo = %+v, want %+v", got, want)
	}
}

func TestParseClientInfo_MalformedPasswordKeepsUsername(t *testing.T) {
	got, ok := parseClientInfo("dev-1", "not json")
	if !ok {
		t.Fatal("parseClientInfo returned false with a usable username")
	}
	if want := (clientInfo{DeviceID: "dev-1"}); got != want {
		t.Errorf("parseClientInfo = %+v, want %+v", got, want)
	}
}

func TestParseClientInfo_Empty(t *testing.T) {
	if got, ok := parseClientInfo("", ""); ok {
		t.Errorf("parseClientInfo(\"\", \"\") = %+v, true; want false", got)
	}
}

// Client strings land on proxy.io as attribute values, and OTLP encodes
// those as protobuf strings, which must be valid UTF-8. One bad value
// could fail a whole export batch, so junk bytes are dropped at parse.
func TestParseClientInfo_InvalidUTF8IsDropped(t *testing.T) {
	got, ok := parseClientInfo("dev-\xff1", `{"Platform":"and\xffroid"}`)
	if !ok {
		t.Fatal("parseClientInfo returned false")
	}
	for name, s := range map[string]string{
		"DeviceID": got.DeviceID,
		"Platform": got.Platform,
	} {
		if !utf8.ValidString(s) {
			t.Errorf("%s = %q is not valid UTF-8", name, s)
		}
	}
	if got.DeviceID != "dev-1" {
		t.Errorf("DeviceID = %q, want \"dev-1\"", got.DeviceID)
	}
}

// The client's country goes on geo.country.iso_code, which fleet-wide
// by-country views group on. Anything that isn't an ISO 3166-1 alpha-2
// shape is dropped rather than becoming a new country.
func TestParseClientInfo_CountryCodeShape(t *testing.T) {
	for in, want := range map[string]string{
		"IR":       "IR",
		"ir":       "IR",
		"IRN":      "",
		"I":        "",
		"I1":       "",
		"Iran":     "",
		"ÍR":       "",
		"<script>": "",
		"\u0131":   "",
		"\u017f":   "",
	} {
		got, _ := parseClientInfo("dev-1", `{"CountryCode":"`+in+`"}`)
		if got.CountryCode != want {
			t.Errorf("CountryCode %q parsed as %q, want %q", in, got.CountryCode, want)
		}
	}
}

// client.device_id is what the per-device rollup counts. Info without one
// would lock the session (first identify wins) to device_id="".
func TestParseClientInfo_NoDeviceIDIsUnidentified(t *testing.T) {
	if got, ok := parseClientInfo("", `{"IsPro":true}`); ok {
		t.Errorf("parseClientInfo = %+v, true; want false", got)
	}
}
