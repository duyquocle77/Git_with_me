package mdmcmd

import (
	"strings"
	"testing"

	"carkey-toolbox/internal/iphone/plist"
)

const wantOn = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CommandUUID</key>
	<string>7C9E6679-7425-40DE-944B-E07FC1F90AE7</string>
	<key>Command</key>
	<dict>
		<key>RequestType</key>
		<string>Settings</string>
		<key>Settings</key>
		<array>
			<dict>
				<key>Item</key>
				<string>Bluetooth</string>
				<key>Enabled</key>
				<true/>
			</dict>
		</array>
	</dict>
</dict>
</plist>
`

func TestBluetoothOnPayloadExact(t *testing.T) {
	got, err := BluetoothSettings("7C9E6679-7425-40DE-944B-E07FC1F90AE7", true)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantOn {
		t.Fatalf("payload mismatch:\n%s", got)
	}
}

func TestBluetoothOffPayloadRoundTrip(t *testing.T) {
	raw, err := BluetoothSettings("ABC", false)
	if err != nil {
		t.Fatal(err)
	}
	v, err := plist.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	cmd := v.(map[string]any)["Command"].(map[string]any)
	if cmd["RequestType"] != "Settings" {
		t.Fatalf("RequestType = %v", cmd["RequestType"])
	}
	// Apple schema: Settings is an array of dictionaries (not a dictionary keyed by "Bluetooth").
	settings, ok := cmd["Settings"].([]any)
	if !ok || len(settings) != 1 {
		t.Fatalf("Settings must be a one-element array, got %#v", cmd["Settings"])
	}
	item := settings[0].(map[string]any)
	if item["Item"] != "Bluetooth" || item["Enabled"] != false {
		t.Fatalf("bad item %#v", item)
	}
	if v.(map[string]any)["CommandUUID"] != "ABC" {
		t.Fatal("CommandUUID not preserved")
	}
}

func TestPayloadRequiresUUID(t *testing.T) {
	if _, err := BluetoothSettings("", true); err == nil {
		t.Fatal("expected error")
	}
}

func TestEscaping(t *testing.T) {
	raw, err := plist.Marshal(plist.Dict{{Key: "a<b", Value: "x & \"y\" </string>"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "</string></string>") || !strings.Contains(string(raw), "&amp;") {
		t.Fatalf("not escaped: %s", raw)
	}
	v, err := plist.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if v.(map[string]any)["a<b"] != "x & \"y\" </string>" {
		t.Fatalf("round trip failed: %#v", v)
	}
}

// Apple example2.plist (settings response) with the Item changed to Bluetooth.
const ackReport = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CommandUUID</key>
    <string>0001_Settings</string>
    <key>Settings</key>
    <array>
        <dict>
            <key>Item</key>
            <string>Bluetooth</string>
            <key>Status</key>
            <string>Acknowledged</string>
        </dict>
    </array>
    <key>Status</key>
    <string>Acknowledged</string>
    <key>UDID</key>
    <string>00008020-000915083C80012E</string>
</dict>
</plist>`

func TestParseAcknowledged(t *testing.T) {
	r, err := ParseResult([]byte(ackReport))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusAcknowledged || r.CommandUUID != "0001_Settings" || r.UDID != "00008020-000915083C80012E" {
		t.Fatalf("%+v", r)
	}
	if len(r.Settings) != 1 || r.Settings[0].Item != "Bluetooth" || len(r.SettingErrors) != 0 {
		t.Fatalf("settings %+v", r.Settings)
	}
}

const errReport = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CommandUUID</key><string>X</string>
<key>Status</key><string>Error</string>
<key>ErrorChain</key><array><dict>
  <key>ErrorCode</key><integer>12021</integer>
  <key>ErrorDomain</key><string>MCMDMErrorDomain</string>
  <key>LocalizedDescription</key><string>Not supervised</string>
  <key>USEnglishDescription</key><string>The device is not supervised.</string>
</dict></array>
<key>Settings</key><array><dict>
  <key>Item</key><string>Bluetooth</string><key>Status</key><string>Error</string>
</dict></array>
</dict></plist>`

func TestParseError(t *testing.T) {
	r, err := ParseResult([]byte(errReport))
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != StatusError || len(r.ErrorChain) != 1 || !strings.Contains(r.ErrorChain[0], "12021") ||
		!strings.Contains(r.ErrorChain[0], "not supervised") {
		t.Fatalf("%+v", r)
	}
	if len(r.SettingErrors) != 1 {
		t.Fatalf("setting errors %v", r.SettingErrors)
	}
}

func TestDeviceInformationPayloadAndResult(t *testing.T) {
	raw, err := DeviceInformation("Q1", DeviceInfoQueries)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<string>IsSupervised</string>") {
		t.Fatal("missing query")
	}
	r, err := ParseResult([]byte(`<plist version="1.0"><dict><key>CommandUUID</key><string>Q1</string>
<key>Status</key><string>Acknowledged</string><key>QueryResponses</key><dict>
<key>IsSupervised</key><true/><key>OSVersion</key><string>26.1</string></dict></dict></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	if r.QueryResponses["IsSupervised"] != true || r.QueryResponses["OSVersion"] != "26.1" {
		t.Fatalf("%+v", r.QueryResponses)
	}
}

func TestParseRejectsGarbage(t *testing.T) {
	for _, s := range []string{"", "<html></html>", "<plist><dict><string>x</string></dict></plist>"} {
		if _, err := ParseResult([]byte(s)); err == nil {
			t.Fatalf("expected error for %q", s)
		}
	}
}
