package relay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdm/nanomdm"
)

func webhook(uuid string) []byte {
	b, _ := json.Marshal(map[string]any{"topic": "mdm.Connect", "created_at": time.Now().UTC(),
		"acknowledge_event": map[string]any{"udid": "U1", "status": "Acknowledged", "command_uuid": uuid,
			"raw_payload": base64.StdEncoding.EncodeToString([]byte("<plist version=\"1.0\"><dict/></plist>"))}})
	return b
}

func post(t *testing.T, url string, secret, body []byte) int {
	req, _ := http.NewRequest(http.MethodPost, url+"/webhook", strings.NewReader(string(body)))
	req.Header.Set(nanomdm.HMACHeader, nanomdm.SignHMAC(secret, body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestRelayEndToEnd(t *testing.T) {
	secret := []byte("hmac")
	token := strings.Repeat("t", 40)
	srv := NewServer(100, token, slog.New(slog.DiscardHandler))
	hs := httptest.NewServer(srv.Handler(secret))
	defer hs.Close()

	cl := &Client{URL: hs.URL, Token: func() string { return token }, Wait: time.Second, Logger: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan mdm.Event, 10)
	states := make(chan mdm.SourceState, 10)
	go func() { _ = cl.Run(ctx, func(e mdm.Event) { events <- e }, func(s mdm.SourceState) { states <- s }) }()

	if s := <-states; !s.Connected {
		t.Fatalf("not connected: %+v", s)
	}
	// events posted after the client connected arrive via long-poll
	if code := post(t, hs.URL, secret, webhook("C1")); code != 200 {
		t.Fatalf("webhook %d", code)
	}
	select {
	case ev := <-events:
		if ev.CommandUUID != "C1" || ev.EnrollmentID != "U1" {
			t.Fatalf("%+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event not relayed")
	}
	// bad signature rejected at the relay
	if code := post(t, hs.URL, []byte("wrong"), webhook("C2")); code != 401 {
		t.Fatalf("bad signature accepted: %d", code)
	}
}

func TestRelayAuthAndGap(t *testing.T) {
	token := strings.Repeat("x", 40)
	srv := NewServer(2, token, slog.New(slog.DiscardHandler))
	hs := httptest.NewServer(srv.Handler([]byte("k")))
	defer hs.Close()
	resp, _ := http.Get(hs.URL + "/v1/events")
	if resp.StatusCode != 401 {
		t.Fatal("events must require the token")
	}
	for i := 0; i < 5; i++ {
		srv.Add(webhook("C"))
	}
	p, _ := srv.page(1, false, 100) // client last saw seq 1, buffer keeps 4..5
	if !p.Gap || len(p.Events) != 2 || p.Next != 5 {
		t.Fatalf("%+v", p)
	}
	p, _ = srv.page(0, true, 100)
	if len(p.Events) != 0 || p.Next != 5 {
		t.Fatalf("from-now cursor: %+v", p)
	}
}
