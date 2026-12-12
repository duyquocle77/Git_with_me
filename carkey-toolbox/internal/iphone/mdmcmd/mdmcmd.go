// Package mdmcmd builds Apple MDM command payloads and parses command results.
// It follows Apple's Device Management specification (github.com/apple/device-management,
// branch "release"): mdm/commands/settings.yaml and mdm/commands/information.device.yaml.
// It is independent of any MDM server implementation.
package mdmcmd

import (
	"fmt"
	"strings"

	"carkey-toolbox/internal/iphone/plist"
)

// SpecRef documents which Apple schema revision the payloads were validated against.
const SpecRef = "apple/device-management@release 9e7fdbe (2026-10-26): mdm/commands/settings.yaml"

// BluetoothSettings returns a Settings command that turns the Bluetooth setting on or off.
//
// Per settings.yaml: Command.Settings is an ARRAY of dictionaries; the Bluetooth entry has
// Item = "Bluetooth" and Enabled (boolean). Requirements (iOS 11.3+): supervised device,
// device channel only, not available with User Enrollment, Network Information access right.
// It is a one-time setting change; the user may change it afterwards.
func BluetoothSettings(commandUUID string, enabled bool) ([]byte, error) {
	if commandUUID == "" {
		return nil, fmt.Errorf("command UUID is required")
	}
	return plist.Marshal(plist.Dict{
		{Key: "CommandUUID", Value: commandUUID},
		{Key: "Command", Value: plist.Dict{
			{Key: "RequestType", Value: "Settings"},
			{Key: "Settings", Value: []any{
				plist.Dict{
					{Key: "Item", Value: "Bluetooth"},
					{Key: "Enabled", Value: enabled},
				},
			}},
		}},
	})
}

// DeviceInfoQueries are the read-only queries used to display device / supervision information.
var DeviceInfoQueries = []string{"DeviceName", "ProductName", "Model", "OSVersion", "SerialNumber", "IsSupervised"}

// DeviceInformation returns a DeviceInformation command for the given queries.
func DeviceInformation(commandUUID string, queries []string) ([]byte, error) {
	if commandUUID == "" {
		return nil, fmt.Errorf("command UUID is required")
	}
	q := make([]any, len(queries))
	for i, s := range queries {
		q[i] = s
	}
	return plist.Marshal(plist.Dict{
		{Key: "CommandUUID", Value: commandUUID},
		{Key: "Command", Value: plist.Dict{
			{Key: "RequestType", Value: "DeviceInformation"},
			{Key: "Queries", Value: q},
		}},
	})
}

// Result is a decoded MDM command report sent by the device.
type Result struct {
	CommandUUID string
	Status      string // Acknowledged | Error | CommandFormatError | NotNow | Idle
	UDID        string
	ErrorChain  []string
	// Per-item results of a Settings command (Item -> Status, plus errors).
	SettingErrors []string
	Settings      []SettingResult
	// QueryResponses of a DeviceInformation command.
	QueryResponses map[string]any
}

// SettingResult is the outcome of one item of a Settings command.
type SettingResult struct {
	Item   string
	Status string
	Errors []string
}

// Statuses reported by devices in a command report.
const (
	StatusAcknowledged       = "Acknowledged"
	StatusError              = "Error"
	StatusCommandFormatError = "CommandFormatError"
	StatusNotNow             = "NotNow"
	StatusIdle               = "Idle"
)

// ParseResult decodes a command report plist.
func ParseResult(raw []byte) (*Result, error) {
	v, err := plist.Unmarshal(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("command report is not a dictionary")
	}
	r := &Result{
		CommandUUID: str(m["CommandUUID"]),
		Status:      str(m["Status"]),
		UDID:        str(m["UDID"]),
		ErrorChain:  errorChain(m["ErrorChain"]),
	}
	// settings.yaml documents "Settings" in the response as a dictionary while Apple's own
	// example (example2.plist) returns an array of per-item dictionaries; accept both.
	switch s := m["Settings"].(type) {
	case []any:
		for _, e := range s {
			if d, ok := e.(map[string]any); ok {
				r.Settings = append(r.Settings, settingResult(d))
			}
		}
	case map[string]any:
		r.Settings = append(r.Settings, settingResult(s))
	}
	for _, s := range r.Settings {
		if s.Status != "" && s.Status != StatusAcknowledged {
			msg := fmt.Sprintf("%s: %s", nonEmpty(s.Item, "setting"), s.Status)
			if len(s.Errors) > 0 {
				msg += " (" + strings.Join(s.Errors, "; ") + ")"
			}
			r.SettingErrors = append(r.SettingErrors, msg)
		}
	}
	if q, ok := m["QueryResponses"].(map[string]any); ok {
		r.QueryResponses = q
	}
	return r, nil
}

func settingResult(d map[string]any) SettingResult {
	return SettingResult{Item: str(d["Item"]), Status: str(d["Status"]), Errors: errorChain(d["ErrorChain"])}
}

// errorChain flattens an ErrorChain array into readable strings.
func errorChain(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, e := range arr {
		d, ok := e.(map[string]any)
		if !ok {
			continue
		}
		desc := nonEmpty(str(d["USEnglishDescription"]), str(d["LocalizedDescription"]))
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %v: %s", str(d["ErrorDomain"]), d["ErrorCode"], desc)))
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
