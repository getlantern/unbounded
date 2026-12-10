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
// kept when the password doesn't parse. false means nothing usable was
// sent. Nothing here is verified: like every other proxy, the egress
// takes the client's word.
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
	return info, info != clientInfo{}
}
