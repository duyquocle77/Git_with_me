// Package iphone wires the iPhone controller module: configuration, secrets, logging,
// the MDM provider, the event source and the application service. The desktop shell
// (Wails) only talks to Module and app.Service; nothing here imports Wails.
package iphone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"

	"carkey-toolbox/internal/iphone/app"
	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdm/nanomdm"
	"carkey-toolbox/internal/iphone/mdm/relay"
	"carkey-toolbox/internal/iphone/store"
)

// ---------------------------------------------------------------------------
// Configuration (non-secret; stored as JSON in the user's config directory)
// ---------------------------------------------------------------------------

// Duration marshals as a Go duration string ("120s").
type Duration struct{ time.Duration }

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// Config is the module configuration.
type Config struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"` // "nanomdm"
	NanoMDM  struct {
		Endpoint       string   `json:"endpoint"` // https://mdm.example.com
		Username       string   `json:"username"` // default "nanomdm"
		APNsTopic      string   `json:"apns_topic"`
		CAFile         string   `json:"ca_file"`
		NoPush         bool     `json:"no_push"`
		RequestTimeout Duration `json:"request_timeout"`
	} `json:"nanomdm"`
	Events struct {
		Mode          string `json:"mode"`      // relay | webhook | none
		RelayURL      string `json:"relay_url"` // https://mdm.example.com/relay
		Listen        string `json:"listen"`    // webhook mode: 0.0.0.0:9443
		Path          string `json:"path"`      // webhook mode path
		TLSCert       string `json:"tls_cert"`
		TLSKey        string `json:"tls_key"`
		AllowUnsigned bool   `json:"allow_unsigned"` // lab only; strongly discouraged
	} `json:"events"`
	Command struct {
		Timeout    Duration `json:"timeout"`
		RetryLimit int      `json:"retry_limit"`
	} `json:"command"`
}

// DefaultConfig returns safe defaults (module disabled until configured).
func DefaultConfig() Config {
	var c Config
	c.Provider = "nanomdm"
	c.NanoMDM.Username = "nanomdm"
	c.NanoMDM.RequestTimeout = Duration{15 * time.Second}
	c.Events.Mode = "relay"
	c.Events.Listen = "0.0.0.0:9443"
	c.Events.Path = "/webhook/nanomdm"
	c.Command.Timeout = Duration{120 * time.Second}
	c.Command.RetryLimit = 2
	return c
}

// Validate checks a configuration before it is applied.
func (c Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if c.Provider != "nanomdm" {
		return domain.NewError(domain.KindConfig, "unsupported MDM provider "+c.Provider, nil)
	}
	if err := requireHTTPS(c.NanoMDM.Endpoint, "NanoMDM endpoint"); err != nil {
		return err
	}
	switch c.Events.Mode {
	case "relay":
		if err := requireHTTPS(c.Events.RelayURL, "relay URL"); err != nil {
			return err
		}
	case "webhook":
		if _, _, err := net.SplitHostPort(c.Events.Listen); err != nil {
			return domain.NewError(domain.KindConfig, "webhook listen address must be host:port", err)
		}
		if (c.Events.TLSCert == "") != (c.Events.TLSKey == "") {
			return domain.NewError(domain.KindConfig, "set both TLS certificate and key, or neither", nil)
		}
	case "none":
	default:
		return domain.NewError(domain.KindConfig, "events mode must be relay, webhook or none", nil)
	}
	if c.Command.Timeout.Duration < 10*time.Second || c.Command.Timeout.Duration > time.Hour {
		return domain.NewError(domain.KindConfig, "command timeout must be between 10s and 1h", nil)
	}
	if c.Command.RetryLimit < 0 || c.Command.RetryLimit > 5 {
		return domain.NewError(domain.KindConfig, "retry limit must be 0..5", nil)
	}
	return nil
}

func requireHTTPS(raw, what string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return domain.NewError(domain.KindConfig, what+" is not a valid URL", err)
	}
	h := u.Hostname()
	loop := h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback())
	if u.Scheme != "https" && !loop {
		return domain.NewError(domain.KindConfig, what+" must use https", nil)
	}
	if u.User != nil {
		return domain.NewError(domain.KindConfig, what+" must not contain credentials; use the secret fields", nil)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Secrets: environment variable (wins) or OS credential store (Windows Credential Manager,
// macOS Keychain, Secret Service). Never written to config files or logs, never sent to the UI.
// ---------------------------------------------------------------------------

// Secret names.
const (
	SecretAPIKey      = "nanomdm_api_key"
	SecretWebhookHMAC = "webhook_hmac_key"
	SecretRelayToken  = "relay_token"
	keyringService    = "carkey-toolbox/iphone"
)

var secretEnv = map[string]string{
	SecretAPIKey:      "NANOMDM_API_KEY",
	SecretWebhookHMAC: "NANOMDM_WEBHOOK_HMAC_KEY",
	SecretRelayToken:  "MDM_RELAY_TOKEN",
}

// Secrets resolves secrets with a short cache.
type Secrets struct {
	mu    sync.Mutex
	cache map[string]string
}

// Get returns the secret value and its source ("env", "credential store" or "").
func (s *Secrets) Get(name string) (string, string) {
	if v := os.Getenv(secretEnv[name]); v != "" {
		return v, "env " + secretEnv[name]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.cache[name]; ok {
		return v, "credential store"
	}
	v, err := keyring.Get(keyringService, name)
	if err != nil || v == "" {
		return "", ""
	}
	if s.cache == nil {
		s.cache = map[string]string{}
	}
	s.cache[name] = v
	return v, "credential store"
}

// Set stores (or with an empty value deletes) a secret in the OS credential store.
func (s *Secrets) Set(name, value string) error {
	if _, ok := secretEnv[name]; !ok {
		return domain.NewError(domain.KindValidation, "unknown secret "+name, nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, name)
	var err error
	if value == "" {
		err = keyring.Delete(keyringService, name)
		if errors.Is(err, keyring.ErrNotFound) {
			err = nil
		}
	} else {
		err = keyring.Set(keyringService, name, value)
	}
	if err != nil {
		return domain.NewError(domain.KindConfig,
			fmt.Sprintf("OS credential store unavailable; set the environment variable %s instead", secretEnv[name]), err)
	}
	return nil
}

// Status reports where each secret comes from (never the value).
func (s *Secrets) Status() map[string]string {
	out := map[string]string{}
	for name := range secretEnv {
		_, src := s.Get(name)
		if src == "" {
			src = "not set"
		}
		out[name] = src
	}
	return out
}

// ---------------------------------------------------------------------------
// Module
// ---------------------------------------------------------------------------

// Module owns the iPhone controller for the desktop application.
type Module struct {
	dir     string
	log     *slog.Logger
	logFile io.Closer
	pub     app.Publisher
	secrets *Secrets
	store   *store.Store

	Service *app.Service

	mu        sync.Mutex
	cfg       Config
	ctx       context.Context
	stopSrc   context.CancelFunc
	srcState  mdm.SourceState
	health    *mdm.Health
	healthErr string
}

// Status is the module state shown in the UI.
type Status struct {
	Enabled     bool              `json:"enabled"`
	Configured  bool              `json:"configured"`
	Provider    string            `json:"provider"`
	Endpoint    string            `json:"endpoint"`
	Events      mdm.SourceState   `json:"events"`
	Health      *mdm.Health       `json:"health,omitempty"`
	HealthError string            `json:"health_error,omitempty"`
	Secrets     map[string]string `json:"secrets"`
	DataDir     string            `json:"data_dir"`
	SpecRef     string            `json:"spec_ref"`
}

// Open loads configuration and history from dir (created if needed).
func Open(dir string, pub app.Publisher) (*Module, error) {
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		return nil, err
	}
	lf, logger, err := openLog(filepath.Join(dir, "logs", "iphone.jsonl"))
	if err != nil {
		return nil, err
	}
	st, err := store.Open(dir)
	if err != nil {
		lf.Close()
		return nil, err
	}
	cfg := DefaultConfig()
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			logger.Error("config.json is invalid; using defaults", "err", err)
			cfg = DefaultConfig()
		}
	}
	m := &Module{dir: dir, log: logger, logFile: lf, pub: pub, secrets: &Secrets{}, store: st, cfg: cfg}
	m.Service = app.NewService(nil, st.Devices(), st.Commands(), pub, app.Options{
		CommandTimeout: cfg.Command.Timeout.Duration, Logger: logger,
	})
	return m, nil
}

// openLog opens an append-only JSONL log (rotated at 10 MB) and returns a logger.
func openLog(path string) (io.Closer, *slog.Logger, error) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 10<<20 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return f, slog.New(slog.NewJSONHandler(f, &slog.HandlerOptions{Level: slog.LevelInfo})), nil
}

// Start restores in-flight commands, starts the deadline loop and applies the configuration.
func (m *Module) Start(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	if err := m.Service.Restore(ctx); err != nil {
		m.log.Error("restore commands", "err", err)
	}
	go m.Service.Run(ctx)
	if err := m.apply(); err != nil {
		m.log.Warn("iPhone module not active", "err", err)
	}
}

// Close stops the event source and closes the log.
func (m *Module) Close() {
	m.mu.Lock()
	if m.stopSrc != nil {
		m.stopSrc()
	}
	m.mu.Unlock()
	if m.logFile != nil {
		_ = m.logFile.Close()
	}
}

// Config returns the current configuration.
func (m *Module) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

// SaveConfig validates, persists and applies a configuration.
func (m *Module) SaveConfig(cfg Config) error {
	cfg.Events.Path = "/" + strings.TrimLeft(cfg.Events.Path, "/")
	if err := cfg.Validate(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	tmp := filepath.Join(m.dir, "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(m.dir, "config.json")); err != nil {
		return err
	}
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	m.log.Info("configuration saved", "endpoint", cfg.NanoMDM.Endpoint, "events", cfg.Events.Mode, "enabled", cfg.Enabled)
	return m.apply()
}

// SetSecret stores a secret in the OS credential store and re-applies the configuration.
func (m *Module) SetSecret(name, value string) error {
	if err := m.secrets.Set(name, value); err != nil {
		return err
	}
	m.log.Info("secret updated", "name", name, "cleared", value == "") // never the value
	return m.apply()
}

// apply (re)creates the provider and the event source from the current configuration.
func (m *Module) apply() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopSrc != nil {
		m.stopSrc()
		m.stopSrc = nil
	}
	m.srcState = mdm.SourceState{Mode: m.cfg.Events.Mode, Detail: "not started"}
	m.Service.SetProvider(nil)
	if !m.cfg.Enabled {
		m.srcState.Detail = "module disabled"
		m.publishStateLocked()
		return nil
	}
	if err := m.cfg.Validate(); err != nil {
		return err
	}
	cl, err := nanomdm.New(nanomdm.Config{
		BaseURL: m.cfg.NanoMDM.Endpoint, Username: m.cfg.NanoMDM.Username,
		APIKey:    func() string { v, _ := m.secrets.Get(SecretAPIKey); return v },
		APNsTopic: m.cfg.NanoMDM.APNsTopic, CAFile: m.cfg.NanoMDM.CAFile, NoPush: m.cfg.NanoMDM.NoPush,
		RequestTimeout: m.cfg.NanoMDM.RequestTimeout.Duration, RetryLimit: m.cfg.Command.RetryLimit,
	})
	if err != nil {
		return err
	}
	m.Service.SetProvider(cl)

	var src mdm.EventSource
	switch m.cfg.Events.Mode {
	case "relay":
		src = &relay.Client{URL: m.cfg.Events.RelayURL, Logger: m.log,
			Token: func() string { v, _ := m.secrets.Get(SecretRelayToken); return v }}
	case "webhook":
		secret, _ := m.secrets.Get(SecretWebhookHMAC)
		if secret == "" && !m.cfg.Events.AllowUnsigned {
			m.srcState.Detail = "webhook HMAC key not set"
			m.publishStateLocked()
			return domain.NewError(domain.KindConfig, "set the webhook HMAC key (same as NanoMDM -webhook-hmac-key)", nil)
		}
		src = &nanomdm.Listener{Addr: m.cfg.Events.Listen, Path: m.cfg.Events.Path, TLSCert: m.cfg.Events.TLSCert,
			TLSKey: m.cfg.Events.TLSKey, AllowUnsigned: m.cfg.Events.AllowUnsigned, Logger: m.log,
			Secret: func() []byte { return []byte(secret) }}
	case "none":
		m.srcState.Detail = "no event source: command results cannot be tracked (commands will time out)"
		m.publishStateLocked()
		return nil
	}
	base := m.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	m.stopSrc = cancel
	go func() {
		err := src.Run(ctx, m.Service.HandleEvent, func(st mdm.SourceState) {
			m.mu.Lock()
			if ctx.Err() == nil { // ignore states from a replaced source
				m.srcState = st
				m.publishStateLocked()
			}
			m.mu.Unlock()
			m.log.Info("event source", "mode", st.Mode, "connected", st.Connected, "detail", st.Detail)
		})
		if err != nil && ctx.Err() == nil {
			m.log.Error("event source stopped", "err", err)
		}
	}()
	return nil
}

func (m *Module) publishStateLocked() {
	m.pub.Publish("iphone.events", m.srcState)
}

// TestConnection runs the provider health check (no side effects on devices).
func (m *Module) TestConnection(ctx context.Context) (*mdm.Health, error) {
	cfg := m.Config()
	if !cfg.Enabled {
		return nil, domain.NewError(domain.KindConfig, "enable the iPhone module and set the NanoMDM endpoint first", nil)
	}
	if key, _ := m.secrets.Get(SecretAPIKey); key == "" {
		return nil, domain.NewError(domain.KindConfig, "NanoMDM API key is not set", nil)
	}
	cl, err := nanomdm.New(nanomdm.Config{BaseURL: cfg.NanoMDM.Endpoint, Username: cfg.NanoMDM.Username,
		APIKey:    func() string { v, _ := m.secrets.Get(SecretAPIKey); return v },
		APNsTopic: cfg.NanoMDM.APNsTopic, CAFile: cfg.NanoMDM.CAFile, RequestTimeout: cfg.NanoMDM.RequestTimeout.Duration})
	if err != nil {
		return nil, err
	}
	h, err := cl.HealthCheck(ctx)
	m.mu.Lock()
	m.health = h
	m.healthErr = ""
	if err != nil {
		m.healthErr = err.Error()
	}
	m.mu.Unlock()
	m.log.Info("connection test", "reachable", h != nil && h.Reachable, "auth_ok", h != nil && h.AuthOK, "err", errString(err))
	return h, err
}

// Status returns the module status for the UI.
func (m *Module) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, _ := m.secrets.Get(SecretAPIKey)
	return Status{
		Enabled: m.cfg.Enabled, Configured: m.cfg.Enabled && m.cfg.NanoMDM.Endpoint != "" && key != "",
		Provider: m.cfg.Provider, Endpoint: m.cfg.NanoMDM.Endpoint, Events: m.srcState, Health: m.health,
		HealthError: m.healthErr, Secrets: m.secrets.Status(), DataDir: m.dir, SpecRef: specRef,
	}
}

const specRef = "Apple device-management@release (settings.yaml) · NanoMDM API v1"

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
