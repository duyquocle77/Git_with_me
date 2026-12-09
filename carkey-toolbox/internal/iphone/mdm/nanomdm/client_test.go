package nanomdm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdmcmd"
)

const key = "s3cret-api-key"

func newClient(t *testing.T, url string, mod ...func(*Config)) *Client {
	t.Helper()
	cfg := Config{BaseURL: url, APIKey: func() string { return key }, RequestTimeout: 3 * time.Second}
	for _, m := range mod {
		m(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEnqueueRequestAndSuccess(t *testing.T) {
	var gotPath, gotCT, gotMethod, gotQuery string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "nanomdm" || p != key {
			http.Error(w, "unauthorized", 401)
			return
		}
		gotMethod, gotPath, gotCT, gotQuery = r.Method, r.URL.EscapedPath(), r.Header.Get("Content-Type"), r.URL.RawQuery
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"status":{"00008140-000A1B2C3D4E5F60":{"push_result":"6E14E52F-7F07-42C7-8367-4D81441DC85F"}},
			"command_uuid":"CMD-1","request_type":"Settings"}`))
	}))
	defer srv.Close()
	payload, _ := mdmcmd.BluetoothSettings("CMD-1", false)
	res, err := newClient(t, srv.URL).Enqueue(context.Background(), "00008140-000A1B2C3D4E5F60", payload)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/enqueue/00008140-000A1B2C3D4E5F60" || gotCT != "application/xml" || gotQuery != "" {
		t.Fatalf("request %s %s %s %q", gotMethod, gotPath, gotCT, gotQuery)
	}
	if string(gotBody) != string(payload) {
		t.Fatal("body must be the raw plist")
	}
	if res.CommandUUID != "CMD-1" || res.RequestType != "Settings" || res.PushID == "" || res.PushError != "" {
		t.Fatalf("%+v", res)
	}
}

func TestEnqueueNoPushAndPushFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("nopush") == "1" {
			_, _ = w.Write([]byte(`{"no_push":true,"command_uuid":"A"}`))
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`{"status":{"E1":{"push_error":"Unregistered"}},"command_uuid":"A"}`))
	}))
	defer srv.Close()
	res, err := newClient(t, srv.URL, func(c *Config) { c.NoPush = true }).Enqueue(context.Background(), "E1", []byte("x"))
	if err != nil || !res.NoPush {
		t.Fatalf("%v %+v", err, res)
	}
	res, err = newClient(t, srv.URL).Enqueue(context.Background(), "E1", []byte("x"))
	if err != nil || res.PushError != "Unregistered" {
		t.Fatalf("push failure must still be an accepted enqueue: %v %+v", err, res)
	}
}

func TestEnqueueErrorClassification(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		kind   domain.Kind
	}{
		{"auth", 401, "Unauthorized", domain.KindAuth},
		{"enrollment", 500, `{"status":{"E1":{"command_error":"enrollment not found"}},"command_error":"all failed"}`, domain.KindEnrollment},
		{"storage", 500, `{"status":{"E1":{"command_error":"database is locked"}}}`, domain.KindAPI},
		{"server unavailable", 503, "upstream connect error", domain.KindAPI},
		{"garbage", 200, "<html>proxy</html>", domain.KindAPI},
		{"duplicate uuid", 500, `{"status":{"E1":{"command_error":"UNIQUE constraint failed: commands.command_uuid"}}}`, domain.KindAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := newClient(t, srv.URL).Enqueue(context.Background(), "E1", []byte("x"))
			if domain.KindOf(err) != tc.kind {
				t.Fatalf("got %v", err)
			}
			if strings.Contains(err.Error(), key) {
				t.Fatal("secret leaked in error")
			}
		})
	}
}

func TestEnqueueRetriesOnlyDialFailures(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listens: connection refused (dial error)
	c := newClient(t, "http://"+addr, func(c *Config) { c.RetryLimit = 2 })
	start := time.Now()
	_, err := c.Enqueue(context.Background(), "E1", []byte("x"))
	if domain.KindOf(err) != domain.KindUnreachable || time.Since(start) < 1400*time.Millisecond {
		t.Fatalf("expected 2 retries with backoff, got %v after %v", err, time.Since(start))
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"command_error":"x"}`))
	}))
	defer srv.Close()
	_, _ = newClient(t, srv.URL, func(c *Config) { c.RetryLimit = 2 }).Enqueue(context.Background(), "E1", []byte("x"))
	if calls.Load() != 1 {
		t.Fatalf("server answered: must not retry (calls=%d)", calls.Load())
	}
}

func TestConfigValidation(t *testing.T) {
	if _, err := New(Config{BaseURL: "http://mdm.example.com"}); domain.KindOf(err) != domain.KindConfig {
		t.Fatalf("plain http to a remote host must be refused: %v", err)
	}
	if _, err := New(Config{BaseURL: "https://mdm.example.com", CAFile: "/nonexistent.pem"}); err == nil {
		t.Fatal("missing CA file must fail")
	}
	c, _ := New(Config{BaseURL: "https://mdm.example.com/"})
	if _, err := c.Enqueue(context.Background(), "a/b", nil); domain.KindOf(err) != domain.KindValidation {
		t.Fatal("enrollment id with a slash must be rejected")
	}
}

func TestHealthCheck(t *testing.T) {
	notAfter := time.Now().Add(20 * 24 * time.Hour).UTC().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"version":"v0.9.0"}`))
		case "/v1/pushcert":
			if _, p, _ := r.BasicAuth(); p != key {
				http.Error(w, "unauthorized", 401)
				return
			}
			if r.URL.Query().Get("topic") == "" {
				http.Error(w, `{"error":"missing topic"}`, 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"topic": r.URL.Query().Get("topic"), "not_after": notAfter})
		}
	}))
	defer srv.Close()
	h, err := newClient(t, srv.URL).HealthCheck(context.Background())
	if err != nil || !h.Reachable || !h.AuthOK || h.Version != "v0.9.0" {
		t.Fatalf("%v %+v", err, h)
	}
	h, err = newClient(t, srv.URL, func(c *Config) { c.APNsTopic = "com.apple.mgmt.External.x" }).HealthCheck(context.Background())
	if err != nil || h.APNsNotAfter == nil || !h.APNsNotAfter.Equal(notAfter) || !strings.Contains(h.Message, "expires") {
		t.Fatalf("%v %+v", err, h)
	}
	_, err = newClient(t, srv.URL, func(c *Config) { c.APIKey = func() string { return "wrong" } }).HealthCheck(context.Background())
	if domain.KindOf(err) != domain.KindAuth {
		t.Fatalf("got %v", err)
	}
	srv.Close()
	if _, err = newClient(t, srv.URL).HealthCheck(context.Background()); domain.KindOf(err) != domain.KindUnreachable {
		t.Fatalf("got %v", err)
	}
}

// ---- webhook ----------------------------------------------------------------

func ackWebhook(uuid, status string) []byte {
	raw := `<plist version="1.0"><dict><key>CommandUUID</key><string>` + uuid + `</string><key>Status</key><string>` + status + `</string></dict></plist>`
	b, _ := json.Marshal(map[string]any{
		"topic": "mdm.Connect", "created_at": time.Now().UTC(),
		"acknowledge_event": map[string]any{
			"udid": "UDID-1", "status": status, "command_uuid": uuid,
			"raw_payload": base64.StdEncoding.EncodeToString([]byte(raw)),
			"ids":         map[string]any{"id": "UDID-1", "type": "Device"},
		},
	})
	return b
}

func TestParseWebhook(t *testing.T) {
	ev, ok, err := ParseWebhook(ackWebhook("C1", "Acknowledged"))
	if err != nil || !ok || ev.Type != mdm.EventCommandReport || ev.CommandUUID != "C1" || ev.EnrollmentID != "UDID-1" ||
		ev.EnrollType != "Device" || !strings.Contains(string(ev.Raw), "Acknowledged") {
		t.Fatalf("%v %v %+v", err, ok, ev)
	}
	b, _ := json.Marshal(map[string]any{"topic": "mdm.CheckOut", "checkin_event": map[string]any{"udid": "U2", "raw_payload": ""}})
	ev, ok, _ = ParseWebhook(b)
	if !ok || ev.Type != mdm.EventCheckin || ev.MessageType != "CheckOut" || ev.EnrollmentID != "U2" {
		t.Fatalf("%+v", ev)
	}
	if _, ok, _ := ParseWebhook([]byte(`{"topic":"mdm.DeclarativeManagement"}`)); ok {
		t.Fatal("irrelevant topic must be ignored")
	}
}

func TestWebhookHandlerHMAC(t *testing.T) {
	secret := []byte("hmac-key")
	var got int
	h := WebhookHandler(secret, false, func([]byte) { got++ }, slog.New(slog.DiscardHandler))
	body := ackWebhook("C1", "Acknowledged")
	post := func(sig string) int {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
		if sig != "" {
			r.Header.Set(HMACHeader, sig)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if post(SignHMAC(secret, body)) != 200 || got != 1 {
		t.Fatal("valid signature rejected")
	}
	if post(SignHMAC([]byte("other"), body)) != 401 || post("") != 401 || got != 1 {
		t.Fatal("invalid signature accepted")
	}
	unsigned := WebhookHandler(nil, false, func([]byte) {}, slog.New(slog.DiscardHandler))
	w := httptest.NewRecorder()
	unsigned.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if w.Code != 401 {
		t.Fatal("without a secret, unsigned webhooks must be refused unless explicitly allowed")
	}
}

func TestListenerDeliversEvents(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	secret := []byte("k")
	l := &Listener{Addr: addr, Secret: func() []byte { return secret }, Logger: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan mdm.Event, 1)
	go func() { _ = l.Run(ctx, func(e mdm.Event) { events <- e }, func(mdm.SourceState) {}) }()
	body := ackWebhook("C9", "NotNow")
	var resp *http.Response
	var err error
	for i := 0; i < 50; i++ {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/webhook/nanomdm", strings.NewReader(string(body)))
		req.Header.Set(HMACHeader, SignHMAC(secret, body))
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v", err)
	}
	select {
	case ev := <-events:
		if ev.CommandUUID != "C9" || ev.Status != "NotNow" {
			t.Fatalf("%+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}
