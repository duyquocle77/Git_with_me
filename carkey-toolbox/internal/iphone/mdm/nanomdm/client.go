// Package nanomdm implements the mdm.Provider and event parsing for NanoMDM
// (github.com/micromdm/nanomdm). It talks to NanoMDM's HTTP API only; NanoMDM code
// is not embedded. Verified against nanomdm@349bac5 (2026-11-20):
//
//	PUT  /v1/enqueue/{id}   raw command plist, HTTP Basic auth  → APIResult JSON (200/207/500, 401)
//	GET  /v1/pushcert?topic  push certificate info (auth)        → {topic, not_after}
//	GET  /version            build version (no auth)
//	webhook (-webhook-url)   MicroMDM-compatible JSON events, optional X-Hmac-Signature
package nanomdm

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
)

// Config configures the NanoMDM client.
type Config struct {
	BaseURL        string        // e.g. https://mdm.example.com (NanoMDM API prefix /v1 is appended)
	Username       string        // NanoMDM API username (default "nanomdm")
	APIKey         func() string // resolved at call time; never logged
	APNsTopic      string        // optional: enables certificate expiry check in HealthCheck
	CAFile         string        // optional extra CA bundle (PEM) for private PKI
	NoPush         bool          // enqueue without sending an APNs push (?nopush=1)
	RequestTimeout time.Duration // per HTTP request (default 15s)
	RetryLimit     int           // retries for connection failures that happened before a response
	HTTPClient     *http.Client  // optional (tests)
}

// Client is a NanoMDM API client.
type Client struct {
	cfg  Config
	base *url.URL
	http *http.Client
}

// New validates the configuration and creates a client. HTTPS is required except for
// loopback addresses (local test servers).
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil || u.Host == "" {
		return nil, domain.NewError(domain.KindConfig, "invalid NanoMDM URL", err)
	}
	if u.Scheme != "https" && !isLoopback(u.Hostname()) {
		return nil, domain.NewError(domain.KindConfig, "NanoMDM URL must use https", nil)
	}
	if cfg.Username == "" {
		cfg.Username = "nanomdm"
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 15 * time.Second
	}
	hc := cfg.HTTPClient
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return nil, domain.NewError(domain.KindConfig, "read CA file", err)
			}
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, domain.NewError(domain.KindConfig, "CA file contains no PEM certificates", nil)
			}
			tr.TLSClientConfig.RootCAs = pool
		}
		hc = &http.Client{Transport: tr, Timeout: cfg.RequestTimeout}
	}
	return &Client{cfg: cfg, base: u, http: hc}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Name implements mdm.Provider.
func (c *Client) Name() string { return "nanomdm" }

func (c *Client) endpoint(p string) string { return c.base.String() + p }

// apiResult mirrors NanoMDM api.APIResult (errors are marshalled as strings).
type apiResult struct {
	Status map[string]struct {
		PushError    string `json:"push_error"`
		PushResult   string `json:"push_result"`
		CommandError string `json:"command_error"`
	} `json:"status"`
	NoPush       bool   `json:"no_push"`
	PushError    string `json:"push_error"`
	CommandError string `json:"command_error"`
	CommandUUID  string `json:"command_uuid"`
	RequestType  string `json:"request_type"`
}

// Enqueue implements mdm.Provider: PUT /v1/enqueue/{enrollmentID}.
//
// Retries happen only when the connection failed before any HTTP response was received
// (the request did not reach NanoMDM's handler with a result). The same CommandUUID is reused,
// so a duplicate would be rejected by NanoMDM's storage rather than executed twice.
func (c *Client) Enqueue(ctx context.Context, enrollmentID string, payload []byte) (*mdm.EnqueueResult, error) {
	if enrollmentID == "" || strings.ContainsAny(enrollmentID, ",/?#") {
		return nil, domain.NewError(domain.KindValidation, "invalid enrollment ID", nil)
	}
	u := c.endpoint("/v1/enqueue/" + url.PathEscape(enrollmentID))
	if c.cfg.NoPush {
		u += "?nopush=1"
	}
	var lastErr error
	for attempt := 0; attempt <= c.cfg.RetryLimit; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		res, err, retry := c.enqueueOnce(ctx, u, enrollmentID, payload)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

func (c *Client) enqueueOnce(ctx context.Context, u, id string, payload []byte) (*mdm.EnqueueResult, error, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(payload))
	if err != nil {
		return nil, domain.NewError(domain.KindInternal, "build request", err), false
	}
	req.Header.Set("Content-Type", "application/xml")
	req.SetBasicAuth(c.cfg.Username, c.apiKey())
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, domain.NewError(domain.KindCancelled, "enqueue cancelled", ctx.Err()), false
		}
		// Only dial-level failures are known not to have reached the server.
		var opErr *net.OpError
		retry := errors.As(err, &opErr) && opErr.Op == "dial"
		return nil, domain.NewError(domain.KindUnreachable, "NanoMDM not reachable", redactURLError(err)), retry
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, domain.NewError(domain.KindAuth, "NanoMDM rejected the API credentials", nil), false
	case http.StatusOK, http.StatusMultiStatus, http.StatusInternalServerError:
	default:
		return nil, domain.NewError(domain.KindAPI, fmt.Sprintf("unexpected HTTP %d from NanoMDM", resp.StatusCode),
			errors.New(snippet(body))), false
	}
	var r apiResult
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, domain.NewError(domain.KindAPI, fmt.Sprintf("HTTP %d with unreadable body", resp.StatusCode),
			errors.New(snippet(body))), false
	}
	st, hasID := r.Status[id]
	if r.CommandError != "" || (hasID && st.CommandError != "") {
		msg := strings.TrimSpace(st.CommandError + " " + r.CommandError)
		kind := domain.KindAPI
		if strings.Contains(strings.ToLower(msg), "enrollment") || strings.Contains(strings.ToLower(msg), "not found") {
			kind = domain.KindEnrollment
		}
		return nil, domain.NewError(kind, "NanoMDM could not enqueue the command", errors.New(msg)), false
	}
	if resp.StatusCode == http.StatusInternalServerError && !hasID {
		return nil, domain.NewError(domain.KindAPI, "NanoMDM enqueue failed", errors.New(snippet(body))), false
	}
	res := &mdm.EnqueueResult{CommandUUID: r.CommandUUID, RequestType: r.RequestType, NoPush: r.NoPush}
	if hasID {
		res.PushID = st.PushResult
		res.PushError = st.PushError
	}
	if res.PushError == "" {
		res.PushError = r.PushError
	}
	return res, nil, false
}

// HealthCheck implements mdm.Provider without side effects:
// GET /version (reachability) and GET /v1/pushcert (authentication, certificate expiry).
func (c *Client) HealthCheck(ctx context.Context) (*mdm.Health, error) {
	start := time.Now()
	h := &mdm.Health{Endpoint: c.base.String(), APNsTopic: c.cfg.APNsTopic}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/version"), nil)
	resp, err := c.http.Do(req)
	if err != nil {
		h.Message = redactURLError(err).Error()
		return h, domain.NewError(domain.KindUnreachable, "NanoMDM not reachable", redactURLError(err))
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	h.Reachable = true
	h.LatencyMS = time.Since(start).Milliseconds()
	var ver struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &ver) == nil {
		h.Version = ver.Version
	}

	u := c.endpoint("/v1/pushcert")
	if c.cfg.APNsTopic != "" {
		u += "?topic=" + url.QueryEscape(c.cfg.APNsTopic)
	}
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.SetBasicAuth(c.cfg.Username, c.apiKey())
	resp, err = c.http.Do(req)
	if err != nil {
		h.Message = redactURLError(err).Error()
		return h, domain.NewError(domain.KindUnreachable, "NanoMDM API not reachable", redactURLError(err))
	}
	body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		h.Message = "API credentials rejected"
		return h, domain.NewError(domain.KindAuth, "NanoMDM rejected the API credentials", nil)
	case resp.StatusCode == http.StatusNotFound:
		h.Message = "API not found: is NanoMDM started with -api?"
		return h, domain.NewError(domain.KindAPI, h.Message, nil)
	case c.cfg.APNsTopic == "" && resp.StatusCode == http.StatusBadRequest:
		// Authenticated (handler ran) but no topic configured: expected without a topic.
		h.AuthOK = true
		h.Message = "authenticated; set the APNs topic to also check the push certificate"
	case resp.StatusCode == http.StatusOK:
		h.AuthOK = true
		var pc struct {
			NotAfter time.Time `json:"not_after"`
		}
		if json.Unmarshal(body, &pc) == nil && !pc.NotAfter.IsZero() {
			h.APNsNotAfter = &pc.NotAfter
			if days := time.Until(pc.NotAfter).Hours() / 24; days < 30 {
				h.Message = fmt.Sprintf("APNs certificate expires in %.0f days", days)
			}
		}
	default:
		h.AuthOK = resp.StatusCode < 500
		h.Message = fmt.Sprintf("push certificate check: HTTP %d %s", resp.StatusCode, snippet(body))
		if resp.StatusCode >= 500 {
			return h, domain.NewError(domain.KindAPNs, "push certificate not available for the topic", errors.New(snippet(body)))
		}
	}
	return h, nil
}

func (c *Client) apiKey() string {
	if c.cfg.APIKey == nil {
		return ""
	}
	return c.cfg.APIKey()
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// redactURLError strips user info from URLs inside errors (never leak credentials to logs).
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.User = nil
			return &url.Error{Op: ue.Op, URL: u.String(), Err: ue.Err}
		}
	}
	return err
}
