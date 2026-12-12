package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"carkey-toolbox/internal/iphone"
	"carkey-toolbox/internal/iphone/app"
	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
)

// ---------------- iPhone Controller (Apple MDM) ----------------
// Thin Wails bindings over internal/iphone. No MDM logic or payloads live here or in the UI.

type wailsPublisher struct{ ctx context.Context }

func (p wailsPublisher) Publish(topic string, data any) { runtime.EventsEmit(p.ctx, topic, data) }

func iphoneDataDir() (string, error) {
	if d := os.Getenv("CARKEY_DATA_DIR"); d != "" {
		return filepath.Join(d, "iphone"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "carkey-toolbox", "iphone"), nil
}

func (a *App) startIPhone(ctx context.Context) {
	dir, err := iphoneDataDir()
	if err == nil {
		a.iphone, err = iphone.Open(dir, wailsPublisher{ctx})
	}
	if err != nil {
		a.iphoneErr = err.Error()
		runtime.LogError(ctx, "iPhone module: "+err.Error())
		return
	}
	a.iphone.Start(ctx)
}

func (a *App) mod() (*iphone.Module, error) {
	if a.iphone == nil {
		return nil, fmt.Errorf("iPhone module unavailable: %s", a.iphoneErr)
	}
	return a.iphone, nil
}

func (a *App) opCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(a.ctx, d)
}

// IPhoneStatus returns connection / event source / secret status (never secret values).
func (a *App) IPhoneStatus() (iphone.Status, error) {
	m, err := a.mod()
	if err != nil {
		return iphone.Status{}, err
	}
	return m.Status(), nil
}

// IPhoneGetConfig returns the non-secret configuration.
func (a *App) IPhoneGetConfig() (iphone.Config, error) {
	m, err := a.mod()
	if err != nil {
		return iphone.Config{}, err
	}
	return m.Config(), nil
}

// IPhoneSaveConfig validates, stores and applies the configuration.
func (a *App) IPhoneSaveConfig(cfg iphone.Config) error {
	m, err := a.mod()
	if err != nil {
		return err
	}
	return m.SaveConfig(cfg)
}

// IPhoneSetSecret stores a secret (nanomdm_api_key, webhook_hmac_key, relay_token) in the OS
// credential store. An empty value removes it.
func (a *App) IPhoneSetSecret(name, value string) error {
	m, err := a.mod()
	if err != nil {
		return err
	}
	return m.SetSecret(name, value)
}

// IPhoneTestConnection checks NanoMDM reachability, API authentication and the APNs certificate.
func (a *App) IPhoneTestConnection() (*mdm.Health, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(30 * time.Second)
	defer cancel()
	return m.TestConnection(ctx)
}

// IPhoneListDevices returns registered iPhones with their command activity.
func (a *App) IPhoneListDevices() ([]domain.DeviceStatus, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	devs, err := m.Service.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.DeviceStatus, 0, len(devs))
	for _, d := range devs {
		if st, err := m.Service.GetDeviceStatus(ctx, d.ID); err == nil {
			out = append(out, *st)
		}
	}
	return out, nil
}

// IPhoneDiscovered lists enrollments seen in MDM events but not registered yet.
func (a *App) IPhoneDiscovered() ([]app.Discovered, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	return m.Service.Discovered(), nil
}

// IPhoneRegisterDevice registers an enrolled iPhone.
func (a *App) IPhoneRegisterDevice(in domain.DeviceInput) (*domain.Device, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	return m.Service.RegisterDevice(ctx, in)
}

// IPhoneUpdateDevice edits a registered iPhone.
func (a *App) IPhoneUpdateDevice(id string, in domain.DeviceInput) (*domain.Device, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	return m.Service.UpdateDevice(ctx, id, in)
}

// IPhoneRemoveDevice unregisters an iPhone (history is kept).
func (a *App) IPhoneRemoveDevice(id string) error {
	m, err := a.mod()
	if err != nil {
		return err
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	return m.Service.RemoveDevice(ctx, id)
}

// IPhoneEnableBluetooth submits Bluetooth ON and returns immediately with the command;
// progress arrives as "iphone.command" events.
func (a *App) IPhoneEnableBluetooth(deviceID string) (*domain.Command, error) {
	return a.setBluetooth(deviceID, true)
}

// IPhoneDisableBluetooth submits Bluetooth OFF (non-blocking, see IPhoneEnableBluetooth).
func (a *App) IPhoneDisableBluetooth(deviceID string) (*domain.Command, error) {
	return a.setBluetooth(deviceID, false)
}

func (a *App) setBluetooth(deviceID string, on bool) (*domain.Command, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(60 * time.Second) // submission only; waiting is event driven
	defer cancel()
	return m.Service.SetBluetooth(ctx, deviceID, on, app.SubmitOptions{TraceID: "ui"})
}

// IPhoneRefreshInfo queries model, OS version, serial number and supervision state.
func (a *App) IPhoneRefreshInfo(deviceID string) (*domain.Command, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(60 * time.Second)
	defer cancel()
	return m.Service.RefreshDeviceInfo(ctx, deviceID, app.SubmitOptions{TraceID: "ui"})
}

// IPhoneGetCommandStatus returns a command snapshot.
func (a *App) IPhoneGetCommandStatus(id string) (*domain.Command, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	return m.Service.GetCommandStatus(ctx, id)
}

// HistoryQuery is the UI filter (times as RFC 3339 strings, empty = unbounded).
type HistoryQuery struct {
	DeviceID string `json:"device_id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	From     string `json:"from"`
	To       string `json:"to"`
	Limit    int    `json:"limit"`
}

// IPhoneHistory returns the command history.
func (a *App) IPhoneHistory(q HistoryQuery) ([]*domain.Command, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	f := domain.HistoryFilter{DeviceID: q.DeviceID, Kind: q.Kind, State: q.State, Limit: q.Limit}
	if q.From != "" {
		if f.From, err = time.Parse(time.RFC3339, q.From); err != nil {
			return nil, fmt.Errorf("invalid 'from' time: %w", err)
		}
	}
	if q.To != "" {
		if f.To, err = time.Parse(time.RFC3339, q.To); err != nil {
			return nil, fmt.Errorf("invalid 'to' time: %w", err)
		}
	}
	if f.Limit <= 0 || f.Limit > 2000 {
		f.Limit = 500
	}
	ctx, cancel := a.opCtx(10 * time.Second)
	defer cancel()
	return m.Service.History(ctx, f)
}

// IPhoneMetrics returns command statistics.
func (a *App) IPhoneMetrics() (app.Metrics, error) {
	m, err := a.mod()
	if err != nil {
		return app.Metrics{}, err
	}
	return m.Service.Metrics(), nil
}

// ---------------- host calls from Python (pipelines / tools) ----------------

type hostBluetoothReq struct {
	Device   string  `json:"device"`
	Enabled  bool    `json:"enabled"`
	Wait     bool    `json:"wait"`
	TimeoutS float64 `json:"timeout_s"`
	TraceID  string  `json:"trace_id"`
}

type hostResult struct {
	OK        bool            `json:"ok"`
	Command   *domain.Command `json:"command,omitempty"`
	Error     string          `json:"error,omitempty"`
	ErrorKind domain.Kind     `json:"error_kind,omitempty"`
}

func (a *App) hostRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	m, err := a.mod()
	if err != nil {
		return nil, err
	}
	switch method {
	case "iphone.bluetooth.set":
		var p hostBluetoothReq
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		dev, err := m.Service.ResolveDevice(ctx, p.Device)
		if err != nil {
			return hostResult{Error: err.Error(), ErrorKind: domain.KindOf(err)}, nil
		}
		timeout := time.Duration(p.TimeoutS * float64(time.Second))
		opts := app.SubmitOptions{TraceID: p.TraceID, Timeout: timeout}
		var cmd *domain.Command
		if p.Wait {
			wctx := ctx
			if timeout > 0 {
				var cancel context.CancelFunc
				wctx, cancel = context.WithTimeout(ctx, timeout+5*time.Second)
				defer cancel()
			}
			cmd, err = m.Service.SetBluetoothAndWait(wctx, dev.ID, p.Enabled, opts)
		} else {
			cmd, err = m.Service.SetBluetooth(ctx, dev.ID, p.Enabled, opts)
		}
		res := hostResult{OK: err == nil, Command: cmd}
		if err != nil {
			res.Error, res.ErrorKind = err.Error(), domain.KindOf(err)
		}
		return res, nil
	case "iphone.device.status":
		var p struct {
			Device string `json:"device"`
		}
		_ = json.Unmarshal(params, &p)
		dev, err := m.Service.ResolveDevice(ctx, p.Device)
		if err != nil {
			return nil, err
		}
		return m.Service.GetDeviceStatus(ctx, dev.ID)
	case "iphone.history": // command timeline for log correlation (unified_log tool)
		var p struct {
			From       string  `json:"from"`
			To         string  `json:"to"`
			Device     string  `json:"device"`
			PadMinutes float64 `json:"pad_minutes"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		f := domain.HistoryFilter{Limit: 5000}
		pad := time.Duration(p.PadMinutes * float64(time.Minute))
		if p.From != "" {
			t, err := time.Parse(time.RFC3339Nano, p.From)
			if err != nil {
				return nil, fmt.Errorf("from: %w", err)
			}
			f.From = t.Add(-pad)
		}
		if p.To != "" {
			t, err := time.Parse(time.RFC3339Nano, p.To)
			if err != nil {
				return nil, fmt.Errorf("to: %w", err)
			}
			f.To = t.Add(pad)
		}
		if p.Device != "" {
			dev, err := m.Service.ResolveDevice(ctx, p.Device)
			if err != nil {
				return nil, err
			}
			f.DeviceID = dev.ID
		}
		return m.Service.History(ctx, f)
	case "iphone.command.get":
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(params, &p)
		return m.Service.GetCommandStatus(ctx, p.ID)
	}
	return nil, fmt.Errorf("unknown host method %q", method)
}
