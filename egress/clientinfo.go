package egress

import (
	"encoding/json"
	"strings"
)

// clientInfo is what a consumer says about itself in its SOCKS5
// credentials: lantern-box's clientcontext.ClientInfo, decoded from the
// JSON it marshals for its client-info frame. Untagged on purpose, so the
// field names are the JSON keys on both sides. unbounded can't import
// lantern-box (lantern-box imports unbounded), so this is a decode-only
// copy, held in line by testdata/clientinfo.json.
type clientInfo struct {
	DeviceID    string
	Platform    string
	IsPro       bool
	CountryCode string
	Version     string
}

// parseClientInfo decodes the SOCKS5 username and password a consumer
// sent. The password carries the JSON; the username is the device ID,
// kept when the password doesn't parse. false means no device ID was
// sent, which is what the per-device rollup counts. Nothing here is
// verified: like every other proxy, the egress takes the client's word.
func parseClientInfo(user, pass string) (clientInfo, bool) {
	var info clientInfo
	if err := json.Unmarshal([]byte(pass), &info); err != nil {
		info = clientInfo{}
	}
	if info.DeviceID == "" {
		info.DeviceID = user
	}
	// These become proxy.io attribute values, which OTLP sends as
	// protobuf strings. Invalid UTF-8 there can fail a whole export.
	for _, s := range []*string{&info.DeviceID, &info.Platform, &info.CountryCode, &info.Version} {
		*s = strings.ToValidUTF8(*s, "")
	}
	info.CountryCode = countryCode(info.CountryCode)
	return info, info.DeviceID != ""
}

// countryCode returns cc uppercased if it has the shape of an ISO 3166-1
// alpha-2 code, and "" otherwise. It lands on geo.country.iso_code, which
// fleet-wide by-country views group on, so junk is dropped rather than
// becoming a country.
func countryCode(cc string) string {
	if len(cc) != 2 {
		return ""
	}
	// Checked byte by byte before any case mapping: strings.ToUpper maps
	// some two-byte runes (ı, ſ) to a single ASCII letter.
	b := []byte(cc)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c < 'A' || c > 'Z' {
			return ""
		}
		b[i] = c
	}
	return string(b)
}
