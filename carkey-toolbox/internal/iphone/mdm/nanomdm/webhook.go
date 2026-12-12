package nanomdm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"carkey-toolbox/internal/iphone/mdm"
)

// HMACHeader is the header NanoMDM uses with -webhook-hmac-key (base64 HMAC-SHA256 of the body).
const HMACHeader = "X-Hmac-Signature"

// webhookEvent mirrors NanoMDM service/webhook EventJson (MicroMDM-compatible).
type webhookEvent struct {
	Topic       string    `json:"topic"`
	EventID     string    `json:"event_id"`
	CreatedAt   time.Time `json:"created_at"`
	Acknowledge *struct {
		UDID         string `json:"udid"`
		EnrollmentID string `json:"enrollment_id"`
		Status       string `json:"status"`
		CommandUUID  string `json:"command_uuid"`
		RawPayload   string `json:"raw_payload"`
		IDs          *ids   `json:"ids"`
	} `json:"acknowledge_event"`
	Checkin *struct {
		UDID         string `json:"udid"`
		EnrollmentID string `json:"enrollment_id"`
		RawPayload   string `json:"raw_payload"`
		IDs          *ids   `json:"ids"`
	} `json:"checkin_event"`
}

type ids struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

// ParseWebhook converts a NanoMDM webhook body into a provider-independent event.
// ok=false means the event is valid but irrelevant (e.g. DeclarativeManagement).
func ParseWebhook(body []byte) (ev mdm.Event, ok bool, err error) {
	var w webhookEvent
	if err := json.Unmarshal(body, &w); err != nil {
		return ev, false, fmt.Errorf("webhook JSON: %w", err)
	}
	ev.At = w.CreatedAt
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	switch {
	case w.Acknowledge != nil:
		a := w.Acknowledge
		ev.Type = mdm.EventCommandReport
		ev.Status = a.Status
		ev.CommandUUID = a.CommandUUID
		ev.UDID = a.UDID
		ev.EnrollmentID, ev.EnrollType = pickID(a.IDs, a.EnrollmentID, a.UDID)
		ev.Raw, err = decodeRaw(a.RawPayload)
		return ev, true, err
	case w.Checkin != nil:
		c := w.Checkin
		ev.Type = mdm.EventCheckin
		ev.MessageType = strings.TrimPrefix(w.Topic, "mdm.")
		ev.UDID = c.UDID
		ev.EnrollmentID, ev.EnrollType = pickID(c.IDs, c.EnrollmentID, c.UDID)
		ev.Raw, err = decodeRaw(c.RawPayload)
		return ev, true, err
	}
	return ev, false, nil
}

// pickID prefers NanoMDM's normalized enrollment id (device channel: the UDID).
func pickID(i *ids, enrollmentID, udid string) (string, string) {
	if i != nil && i.ID != "" {
		return i.ID, i.Type
	}
	if enrollmentID != "" {
		return enrollmentID, ""
	}
	return udid, ""
}

func decodeRaw(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("raw_payload: %w", err)
	}
	return b, nil
}

// VerifyHMAC checks NanoMDM's X-Hmac-Signature header in constant time.
func VerifyHMAC(secret, body []byte, header string) bool {
	if len(secret) == 0 || header == "" {
		return false
	}
	got, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

// SignHMAC computes the header value (used by tests and the relay).
func SignHMAC(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// WebhookHandler receives NanoMDM webhooks, verifies the HMAC and passes the raw verified body
// to onBody. Requests without a valid signature are rejected unless secret is empty AND
// allowUnsigned is true (explicit opt-in, lab use only).
func WebhookHandler(secret []byte, allowUnsigned bool, onBody func([]byte), logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if len(secret) > 0 {
			if !VerifyHMAC(secret, body, r.Header.Get(HMACHeader)) {
				logger.Warn("webhook rejected: bad HMAC signature", "remote", r.RemoteAddr)
				http.Error(w, "invalid signature", http.StatusUnauthorized)
				return
			}
		} else if !allowUnsigned {
			http.Error(w, "webhook secret not configured", http.StatusUnauthorized)
			return
		}
		onBody(body)
		w.WriteHeader(http.StatusOK) // NanoMDM treats anything but 200 as a failure
	})
}

// Listener is an mdm.EventSource that runs an HTTP(S) server receiving NanoMDM webhooks
// directly. Use it when NanoMDM can reach this PC (same LAN / VPN).
type Listener struct {
	Addr          string // e.g. 0.0.0.0:9443
	Path          string // default /webhook/nanomdm
	TLSCert       string // optional: serve HTTPS
	TLSKey        string
	Secret        func() []byte
	AllowUnsigned bool
	Logger        *slog.Logger
}

// Run implements mdm.EventSource.
func (l *Listener) Run(ctx context.Context, sink func(mdm.Event), state func(mdm.SourceState)) error {
	path := l.Path
	if path == "" {
		path = "/webhook/nanomdm"
	}
	var last atomic.Pointer[time.Time]
	mux := http.NewServeMux()
	mux.Handle(path, WebhookHandler(l.Secret(), l.AllowUnsigned, func(body []byte) {
		ev, ok, err := ParseWebhook(body)
		if err != nil {
			l.Logger.Warn("webhook parse error", "err", err)
			return
		}
		if ok {
			now := time.Now()
			last.Store(&now)
			sink(ev)
		}
	}, l.Logger))
	ln, err := net.Listen("tcp", l.Addr)
	if err != nil {
		state(mdm.SourceState{Mode: "webhook", Detail: "listen failed: " + err.Error()})
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	state(mdm.SourceState{Mode: "webhook", Connected: true, Detail: "listening on " + ln.Addr().String() + path})
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
	}()
	if l.TLSCert != "" {
		err = srv.ServeTLS(ln, l.TLSCert, l.TLSKey)
	} else {
		err = srv.Serve(ln)
	}
	state(mdm.SourceState{Mode: "webhook", Detail: "stopped", LastEventAt: last.Load()})
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
