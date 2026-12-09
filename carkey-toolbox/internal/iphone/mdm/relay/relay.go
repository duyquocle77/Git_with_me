// Package relay provides a small webhook relay that runs next to NanoMDM and a client
// (mdm.EventSource) used by the desktop application.
//
// Why: NanoMDM must be publicly reachable for devices, but the engineering PC usually sits
// behind NAT / a corporate firewall and cannot receive webhooks. The relay receives NanoMDM
// webhooks (HMAC verified), keeps the last N events in memory, and lets the desktop app
// fetch them with authenticated HTTPS long-polling (outbound connections only).
package relay

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdm/nanomdm"
)

// StoredEvent is one webhook body kept by the relay.
type StoredEvent struct {
	Seq        uint64          `json:"seq"`
	ReceivedAt time.Time       `json:"received_at"`
	Body       json.RawMessage `json:"body"` // verified NanoMDM webhook JSON
}

// Page is the response of GET /v1/events.
type Page struct {
	Events []StoredEvent `json:"events"`
	Next   uint64        `json:"next"` // pass as ?after= next time
	Gap    bool          `json:"gap"`  // events between ?after and the oldest kept event were dropped
}

// Server is the relay HTTP server.
type Server struct {
	capacity int
	token    []byte
	mu       sync.Mutex
	events   []StoredEvent
	seq      uint64
	notify   chan struct{}
	logger   *slog.Logger
}

// NewServer creates a relay keeping up to capacity events. token protects /v1/events.
func NewServer(capacity int, token string, logger *slog.Logger) *Server {
	if capacity <= 0 {
		capacity = 10000
	}
	return &Server{capacity: capacity, token: []byte(token), notify: make(chan struct{}), logger: logger}
}

// Add stores a verified webhook body.
func (s *Server) Add(body []byte) {
	s.mu.Lock()
	s.seq++
	s.events = append(s.events, StoredEvent{Seq: s.seq, ReceivedAt: time.Now().UTC(), Body: append(json.RawMessage(nil), body...)})
	if len(s.events) > s.capacity {
		s.events = s.events[len(s.events)-s.capacity:]
	}
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

// page returns events with seq > after (after == 0 means "from now": only the cursor).
func (s *Server) page(after uint64, fromNow bool, max int) (Page, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := Page{Next: s.seq}
	if fromNow {
		return p, s.notify
	}
	p.Next = after
	if len(s.events) > 0 && after+1 < s.events[0].Seq {
		p.Gap = true
	}
	for _, e := range s.events {
		if e.Seq > after {
			p.Events = append(p.Events, e)
			p.Next = e.Seq
			if len(p.Events) >= max {
				break
			}
		}
	}
	return p, s.notify
}

// Handler returns the relay routes: POST /webhook (from NanoMDM) and GET /v1/events (desktop).
func (s *Server) Handler(webhookSecret []byte) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/webhook", nanomdm.WebhookHandler(webhookSecret, false, s.Add, s.logger))
	mux.HandleFunc("/v1/events", s.serveEvents)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return mux
}

func (s *Server) serveEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if len(s.token) == 0 || subtle.ConstantTimeCompare([]byte(tok), s.token) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	fromNow := q.Get("after") == ""
	after, _ := strconv.ParseUint(q.Get("after"), 10, 64)
	wait, _ := strconv.Atoi(q.Get("wait"))
	if wait < 0 || wait > 55 {
		wait = 25
	}
	p, ch := s.page(after, fromNow, 500)
	if len(p.Events) == 0 && !fromNow && wait > 0 {
		select {
		case <-ch:
			p, _ = s.page(after, false, 500)
		case <-time.After(time.Duration(wait) * time.Second):
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}

// ---------------------------------------------------------------------------
// Client (desktop side)
// ---------------------------------------------------------------------------

// Client long-polls a relay and implements mdm.EventSource.
type Client struct {
	URL        string        // e.g. https://mdm.example.com/relay
	Token      func() string // bearer token, resolved at call time
	HTTPClient *http.Client
	Wait       time.Duration // long-poll duration (default 25s)
	Logger     *slog.Logger
}

// Run implements mdm.EventSource. It reconnects with backoff and reports gaps.
func (c *Client) Run(ctx context.Context, sink func(mdm.Event), state func(mdm.SourceState)) error {
	if c.Wait <= 0 {
		c.Wait = 25 * time.Second
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: c.Wait + 15*time.Second}
	}
	var cursor *uint64
	st := mdm.SourceState{Mode: "relay"}
	backoff := time.Second
	for ctx.Err() == nil {
		p, err := c.fetch(ctx, hc, cursor)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			st.Connected = false
			st.Detail = err.Error()
			state(st)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if !st.Connected {
			st.Connected, st.Detail = true, "connected to "+c.URL
			state(st)
		}
		if p.Gap {
			st.Gaps++
			st.Detail = "some events were dropped by the relay (buffer overflow); waiting commands may time out"
			state(st)
		}
		for _, e := range p.Events {
			ev, ok, err := nanomdm.ParseWebhook(e.Body)
			if err != nil {
				c.Logger.Warn("relay event parse error", "seq", e.Seq, "err", err)
				continue
			}
			if ok {
				sink(ev)
				t := ev.At
				st.LastEventAt = &t
			}
		}
		next := p.Next
		cursor = &next
	}
	st.Connected, st.Detail = false, "stopped"
	state(st)
	return nil
}

func (c *Client) fetch(ctx context.Context, hc *http.Client, cursor *uint64) (*Page, error) {
	u, err := url.Parse(strings.TrimRight(c.URL, "/") + "/v1/events")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("wait", strconv.Itoa(int(c.Wait.Seconds())))
	if cursor != nil {
		q.Set("after", strconv.FormatUint(*cursor, 10))
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token())
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relay not reachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errors.New("relay rejected the token")
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("relay HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var p Page
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&p); err != nil {
		return nil, fmt.Errorf("relay response: %w", err)
	}
	return &p, nil
}
