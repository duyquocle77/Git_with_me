// Package nanomdmsim simulates a NanoMDM server (API v1 subset) and supervised iPhones that
// check in and answer commands, sending NanoMDM-format webhooks. It is used by end-to-end tests
// and by cmd/mdm-sim for demos without hardware. It is NOT an MDM server.
package nanomdmsim

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"carkey-toolbox/internal/iphone/mdm/nanomdm"
	"carkey-toolbox/internal/iphone/plist"
)

// Behavior controls how a simulated device answers.
type Behavior struct {
	Supervised   bool          // false: Bluetooth Settings are rejected like a real unsupervised iPhone
	Offline      bool          // never checks in
	NotNow       int           // answer NotNow this many times first
	PushError    string        // simulate an APNs push failure (device still checks in later unless Offline)
	CheckinDelay time.Duration // delay before the device checks in (default 600ms)
	ResultDelay  time.Duration // delay between check-in and result (default 700ms)
}

// Server is the simulator.
type Server struct {
	APIKey     string
	WebhookURL string
	HMACKey    []byte

	mu      sync.Mutex
	devices map[string]*Behavior
	seen    map[string]bool
	client  *http.Client
}

// New creates a simulator posting webhooks to webhookURL.
func New(apiKey, webhookURL string, hmacKey []byte) *Server {
	return &Server{APIKey: apiKey, WebhookURL: webhookURL, HMACKey: hmacKey, devices: map[string]*Behavior{},
		seen: map[string]bool{}, client: &http.Client{Timeout: 5 * time.Second}}
}

// AddDevice registers a simulated enrolled device.
func (s *Server) AddDevice(enrollmentID string, b Behavior) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b.CheckinDelay == 0 {
		b.CheckinDelay = 600 * time.Millisecond
	}
	if b.ResultDelay == 0 {
		b.ResultDelay = 700 * time.Millisecond
	}
	s.devices[enrollmentID] = &b
}

// Handler serves /version, /v1/pushcert and /v1/enqueue/{id}.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"sim-1.0"}`))
	})
	mux.HandleFunc("/v1/pushcert", func(w http.ResponseWriter, r *http.Request) {
		if !s.auth(w, r) {
			return
		}
		topic := r.URL.Query().Get("topic")
		if topic == "" {
			http.Error(w, `{"error":"missing required query parameter: topic"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"topic": topic, "not_after": time.Now().Add(200 * 24 * time.Hour).UTC()})
	})
	mux.HandleFunc("/v1/enqueue/", func(w http.ResponseWriter, r *http.Request) {
		if !s.auth(w, r) {
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/v1/enqueue/")
		body, _ := io.ReadAll(r.Body)
		v, err := plist.Unmarshal(body)
		cmd, _ := v.(map[string]any)
		uuid, _ := cmd["CommandUUID"].(string)
		inner, _ := cmd["Command"].(map[string]any)
		rt, _ := inner["RequestType"].(string)
		if err != nil || uuid == "" || rt == "" {
			http.Error(w, "invalid command plist", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		b := s.devices[id]
		dup := s.seen[uuid]
		s.seen[uuid] = true
		s.mu.Unlock()
		res := map[string]any{"command_uuid": uuid, "request_type": rt}
		switch {
		case b == nil:
			w.WriteHeader(http.StatusInternalServerError)
			res["status"] = map[string]any{id: map[string]any{"command_error": "enrollment not found"}}
		case dup:
			w.WriteHeader(http.StatusInternalServerError)
			res["status"] = map[string]any{id: map[string]any{"command_error": "duplicate command UUID"}}
		default:
			st := map[string]any{}
			if b.PushError != "" {
				st["push_error"] = b.PushError
				w.WriteHeader(http.StatusMultiStatus)
			} else {
				st["push_result"] = "SIM-" + uuid[:8]
			}
			res["status"] = map[string]any{id: st}
			go s.device(id, *b, uuid, rt, inner)
		}
		_ = json.NewEncoder(w).Encode(res)
	})
	return mux
}

func (s *Server) auth(w http.ResponseWriter, r *http.Request) bool {
	if _, p, ok := r.BasicAuth(); !ok || p != s.APIKey {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// device plays the device side for one command.
func (s *Server) device(id string, b Behavior, uuid, rt string, cmd map[string]any) {
	if b.Offline {
		return
	}
	time.Sleep(b.CheckinDelay)
	s.report(id, "", "Idle", nil)
	for i := 0; i < b.NotNow; i++ {
		time.Sleep(b.ResultDelay)
		s.report(id, uuid, "NotNow", plist.Dict{{Key: "CommandUUID", Value: uuid}, {Key: "Status", Value: "NotNow"}})
	}
	time.Sleep(b.ResultDelay)
	result := plist.Dict{{Key: "CommandUUID", Value: uuid}, {Key: "UDID", Value: id}}
	switch {
	case rt == "Settings" && !b.Supervised:
		result = append(result, plist.KV{Key: "Status", Value: "Error"}, plist.KV{Key: "ErrorChain", Value: []any{plist.Dict{
			{Key: "ErrorCode", Value: 12021}, {Key: "ErrorDomain", Value: "MCMDMErrorDomain"},
			{Key: "USEnglishDescription", Value: "The device is not supervised."}}}})
		s.report(id, uuid, "Error", result)
	case rt == "Settings":
		var items []any
		if arr, ok := cmd["Settings"].([]any); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]any); ok {
					item, _ := m["Item"].(string)
					items = append(items, plist.Dict{{Key: "Item", Value: item}, {Key: "Status", Value: "Acknowledged"}})
				}
			}
		}
		result = append(result, plist.KV{Key: "Settings", Value: items}, plist.KV{Key: "Status", Value: "Acknowledged"})
		s.report(id, uuid, "Acknowledged", result)
	case rt == "DeviceInformation":
		result = append(result, plist.KV{Key: "Status", Value: "Acknowledged"}, plist.KV{Key: "QueryResponses", Value: plist.Dict{
			{Key: "DeviceName", Value: "Lab iPhone"}, {Key: "IsSupervised", Value: b.Supervised},
			{Key: "Model", Value: "MG8M3"}, {Key: "OSVersion", Value: "26.1"}, {Key: "ProductName", Value: "iPhone18,1"},
			{Key: "SerialNumber", Value: "SIMSERIAL01"}}})
		s.report(id, uuid, "Acknowledged", result)
	default:
		result = append(result, plist.KV{Key: "Status", Value: "CommandFormatError"})
		s.report(id, uuid, "CommandFormatError", result)
	}
}

// report posts a NanoMDM mdm.Connect webhook.
func (s *Server) report(id, uuid, status string, payload plist.Dict) {
	if payload == nil {
		payload = plist.Dict{{Key: "Status", Value: status}, {Key: "UDID", Value: id}}
	}
	raw, _ := plist.Marshal(payload)
	ev := map[string]any{"topic": "mdm.Connect", "created_at": time.Now().UTC(),
		"acknowledge_event": map[string]any{"udid": id, "status": status, "command_uuid": uuid,
			"raw_payload": base64.StdEncoding.EncodeToString(raw), "ids": map[string]any{"id": id, "type": "Device"}}}
	if uuid == "" {
		delete(ev["acknowledge_event"].(map[string]any), "command_uuid")
	}
	body, _ := json.Marshal(ev)
	req, _ := http.NewRequest(http.MethodPost, s.WebhookURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if len(s.HMACKey) > 0 {
		req.Header.Set(nanomdm.HMACHeader, nanomdm.SignHMAC(s.HMACKey, body))
	}
	if resp, err := s.client.Do(req); err == nil {
		resp.Body.Close()
	} else {
		fmt.Println("sim: webhook failed:", err)
	}
}
