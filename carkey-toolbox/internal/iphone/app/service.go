package app

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdmcmd"
)

// Options configures the service.
type Options struct {
	CommandTimeout time.Duration    // default 120s: deadline for a device result
	Clock          func() time.Time // default time.Now
	NewID          func() string    // default upper-case UUID v4
	Logger         *slog.Logger
}

// Discovered is an enrollment seen in MDM events that is not registered yet.
type Discovered struct {
	EnrollmentID string    `json:"enrollment_id"`
	UDID         string    `json:"udid,omitempty"`
	EnrollType   string    `json:"enroll_type,omitempty"`
	LastMessage  string    `json:"last_message"`
	Model        string    `json:"model,omitempty"`
	OSVersion    string    `json:"os_version,omitempty"`
	DeviceName   string    `json:"device_name,omitempty"`
	LastSeenAt   time.Time `json:"last_seen_at"`
}

// SubmitOptions are optional per-command settings.
type SubmitOptions struct {
	TraceID string        // automation correlation (job / run id)
	Timeout time.Duration // overrides Options.CommandTimeout
}

// Service implements the iPhone controller use cases.
type Service struct {
	opts     Options
	devices  DeviceRepository
	commands CommandRepository
	pub      Publisher
	log      *slog.Logger

	provMu   sync.RWMutex
	provider mdm.Provider

	devLocks sync.Map // deviceID -> *sync.Mutex (serializes submissions per device)

	mu         sync.Mutex
	active     map[string]*domain.Command // non-terminal commands by id
	early      map[string][]mdm.Event     // results that arrived while still SUBMITTING
	waiters    map[string][]chan struct{}
	discovered map[string]*Discovered
	metrics    metrics
}

// NewService creates the service. provider may be nil until the MDM connection is configured.
func NewService(provider mdm.Provider, devices DeviceRepository, commands CommandRepository, pub Publisher, opts Options) *Service {
	if opts.CommandTimeout <= 0 {
		opts.CommandTimeout = 120 * time.Second
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.NewID == nil {
		opts.NewID = func() string { return strings.ToUpper(uuid.NewString()) }
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if pub == nil {
		pub = nopPublisher{}
	}
	return &Service{
		opts: opts, devices: devices, commands: commands, pub: pub, log: opts.Logger.With("module", "iphone"),
		provider: provider, active: map[string]*domain.Command{}, early: map[string][]mdm.Event{},
		waiters: map[string][]chan struct{}{}, discovered: map[string]*Discovered{},
		metrics: newMetrics(),
	}
}

// SetProvider swaps the MDM provider (after the user changes the configuration).
func (s *Service) SetProvider(p mdm.Provider) {
	s.provMu.Lock()
	s.provider = p
	s.provMu.Unlock()
}

func (s *Service) getProvider() (mdm.Provider, error) {
	s.provMu.RLock()
	defer s.provMu.RUnlock()
	if s.provider == nil {
		return nil, domain.NewError(domain.KindConfig, "MDM connection is not configured", nil)
	}
	return s.provider, nil
}

// Restore reloads commands that were still in flight when the application stopped.
// They keep waiting until their deadline; results that arrived while the app was not
// running can only be seen if the event source still delivers them (relay buffer).
func (s *Service) Restore(ctx context.Context) error {
	cmds, err := s.commands.NonTerminal(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Clock()
	for _, c := range cmds {
		if c.State == domain.StateCreated || c.State == domain.StateSubmitting {
			// Unknown whether the server accepted it: fail closed and say so.
			s.finishLocked(c, domain.StateFailed, now, domain.KindInternal,
				"application stopped while submitting; the command may or may not be queued on the MDM server")
			continue
		}
		s.active[c.ID] = c
	}
	return nil
}

// Run drives deadlines until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick()
		}
	}
}

// ---------------------------------------------------------------------------
// Devices
// ---------------------------------------------------------------------------

// RegisterDevice adds an enrolled iPhone.
func (s *Service) RegisterDevice(ctx context.Context, in domain.DeviceInput) (*domain.Device, error) {
	in = trimInput(in)
	if err := in.Validate(); err != nil {
		return nil, err
	}
	list, err := s.devices.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		if strings.EqualFold(d.EnrollmentID, in.EnrollmentID) {
			return nil, domain.NewError(domain.KindValidation, fmt.Sprintf("enrollment ID already registered as %q", d.Name), nil)
		}
	}
	now := s.opts.Clock()
	d := &domain.Device{ID: s.opts.NewID(), Name: in.Name, EnrollmentID: in.EnrollmentID, TestConfig: in.TestConfig,
		Notes: in.Notes, CreatedAt: now, UpdatedAt: now}
	s.mu.Lock()
	if disc, ok := s.discovered[strings.ToLower(in.EnrollmentID)]; ok {
		d.Model, d.OSVersion, d.DeviceName = disc.Model, disc.OSVersion, disc.DeviceName
		seen := disc.LastSeenAt
		d.LastSeenAt = &seen
		delete(s.discovered, strings.ToLower(in.EnrollmentID))
	}
	s.mu.Unlock()
	if err := s.devices.Save(ctx, d); err != nil {
		return nil, err
	}
	s.log.Info("device registered", "device", d.Name, "enrollment", domain.MaskID(d.EnrollmentID))
	s.pub.Publish(TopicDevice, d)
	s.pub.Publish(TopicDiscovered, s.Discovered())
	return d, nil
}

// UpdateDevice edits name / enrollment / test configuration.
func (s *Service) UpdateDevice(ctx context.Context, id string, in domain.DeviceInput) (*domain.Device, error) {
	in = trimInput(in)
	if err := in.Validate(); err != nil {
		return nil, err
	}
	l := s.deviceLock(id)
	l.Lock()
	defer l.Unlock()
	d, err := s.devices.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(d.EnrollmentID, in.EnrollmentID) {
		if s.inFlightFor(id) != nil {
			return nil, domain.NewError(domain.KindConflict, "cannot change the enrollment ID while a command is in flight", nil)
		}
		list, _ := s.devices.List(ctx)
		for _, o := range list {
			if o.ID != id && strings.EqualFold(o.EnrollmentID, in.EnrollmentID) {
				return nil, domain.NewError(domain.KindValidation, fmt.Sprintf("enrollment ID already registered as %q", o.Name), nil)
			}
		}
		d.Supervised, d.Enrolled = nil, nil // information belonged to the previous enrollment
	}
	d.Name, d.EnrollmentID, d.TestConfig, d.Notes = in.Name, in.EnrollmentID, in.TestConfig, in.Notes
	d.UpdatedAt = s.opts.Clock()
	if err := s.devices.Save(ctx, d); err != nil {
		return nil, err
	}
	s.pub.Publish(TopicDevice, d)
	return d, nil
}

// RemoveDevice unregisters a device (its command history is kept).
func (s *Service) RemoveDevice(ctx context.Context, id string) error {
	if s.inFlightFor(id) != nil {
		return domain.NewError(domain.KindConflict, "a command is in flight for this device", nil)
	}
	if err := s.devices.Delete(ctx, id); err != nil {
		return err
	}
	s.pub.Publish(TopicDevice, map[string]any{"id": id, "removed": true})
	return nil
}

// ListDevices returns registered devices sorted by name.
func (s *Service) ListDevices(ctx context.Context) ([]domain.Device, error) {
	list, err := s.devices.List(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	return list, nil
}

// GetDevice returns one device.
func (s *Service) GetDevice(ctx context.Context, id string) (*domain.Device, error) {
	return s.devices.Get(ctx, id)
}

// ResolveDevice finds a device by id, name (case-insensitive) or enrollment id.
func (s *Service) ResolveDevice(ctx context.Context, ref string) (*domain.Device, error) {
	if d, err := s.devices.Get(ctx, ref); err == nil {
		return d, nil
	}
	list, err := s.devices.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if strings.EqualFold(list[i].Name, ref) || strings.EqualFold(list[i].EnrollmentID, ref) {
			return &list[i], nil
		}
	}
	return nil, domain.NewError(domain.KindNotFound, fmt.Sprintf("no registered iPhone %q", ref), nil)
}

// Discovered returns enrollments seen in MDM events but not registered.
func (s *Service) Discovered() []Discovered {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Discovered, 0, len(s.discovered))
	for _, d := range s.discovered {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeenAt.After(out[j].LastSeenAt) })
	return out
}

func trimInput(in domain.DeviceInput) domain.DeviceInput {
	in.Name = strings.TrimSpace(in.Name)
	in.EnrollmentID = strings.TrimSpace(in.EnrollmentID)
	in.TestConfig = strings.TrimSpace(in.TestConfig)
	in.Notes = strings.TrimSpace(in.Notes)
	return in
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

// EnableBluetooth submits Bluetooth ON and waits for the device result.
// Returns nil only when the device acknowledged the command.
func (s *Service) EnableBluetooth(ctx context.Context, deviceID string) error {
	_, err := s.SetBluetoothAndWait(ctx, deviceID, true, SubmitOptions{})
	return err
}

// DisableBluetooth submits Bluetooth OFF and waits for the device result.
func (s *Service) DisableBluetooth(ctx context.Context, deviceID string) error {
	_, err := s.SetBluetoothAndWait(ctx, deviceID, false, SubmitOptions{})
	return err
}

// SetBluetoothAndWait submits and waits; the returned command is the final snapshot.
func (s *Service) SetBluetoothAndWait(ctx context.Context, deviceID string, enabled bool, o SubmitOptions) (*domain.Command, error) {
	cmd, err := s.SetBluetooth(ctx, deviceID, enabled, o)
	if err != nil {
		return cmd, err
	}
	return s.waitResult(ctx, cmd)
}

// SetBluetooth submits a Bluetooth Settings command and returns as soon as the MDM server
// accepted it (non-blocking for the UI). Follow progress with WaitCommand / events.
//
// Concurrency: submissions for the same device are serialized. If a Bluetooth command for
// the device is still in flight, a request for the same state returns that command
// (idempotent) and a request for the opposite state fails with KindConflict.
func (s *Service) SetBluetooth(ctx context.Context, deviceID string, enabled bool, o SubmitOptions) (*domain.Command, error) {
	return s.submit(ctx, deviceID, domain.KindBluetoothSet, &enabled, o)
}

// RefreshDeviceInfo queries device name, model, OS version, serial number and supervision.
func (s *Service) RefreshDeviceInfo(ctx context.Context, deviceID string, o SubmitOptions) (*domain.Command, error) {
	return s.submit(ctx, deviceID, domain.KindDeviceInfo, nil, o)
}

func (s *Service) submit(ctx context.Context, deviceID string, kind domain.CommandKind, bt *bool, o SubmitOptions) (*domain.Command, error) {
	provider, err := s.getProvider()
	if err != nil {
		return nil, err
	}
	l := s.deviceLock(deviceID)
	l.Lock()
	defer l.Unlock()

	dev, err := s.devices.Get(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	if dev.Enrolled != nil && !*dev.Enrolled {
		return nil, domain.NewError(domain.KindEnrollment, "the device checked out of MDM (unenrolled)", nil)
	}
	if kind == domain.KindBluetoothSet && dev.Supervised != nil && !*dev.Supervised {
		return nil, domain.NewError(domain.KindUnsupported,
			"Bluetooth Settings require a supervised iPhone; this device reported IsSupervised=false", nil)
	}

	// Idempotency / conflict check against the in-flight command of the same kind.
	s.mu.Lock()
	if cur := s.activeForDeviceLocked(deviceID, kind); cur != nil {
		same := kind != domain.KindBluetoothSet || (cur.Bluetooth != nil && bt != nil && *cur.Bluetooth == *bt)
		snap := cur.Clone()
		s.mu.Unlock()
		if same {
			s.log.Info("duplicate request joined in-flight command", "command_uuid", snap.ID, "device", dev.Name)
			return snap, nil
		}
		return snap, &domain.Error{Kind: domain.KindConflict, CommandID: snap.ID,
			Msg: fmt.Sprintf("%s is still in flight (%s); wait for it to finish", snap.Operation(), snap.State)}
	}

	now := s.opts.Clock()
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = s.opts.CommandTimeout
	}
	cmd := &domain.Command{
		ID: s.opts.NewID(), DeviceID: dev.ID, DeviceName: dev.Name, EnrollmentID: dev.EnrollmentID,
		Kind: kind, Bluetooth: bt, TraceID: o.TraceID, Provider: provider.Name(),
		State: domain.StateCreated, CreatedAt: now, Deadline: now.Add(timeout),
		History: []domain.Transition{{State: domain.StateCreated, At: now}},
	}
	var payload []byte
	switch kind {
	case domain.KindBluetoothSet:
		cmd.RequestType = "Settings"
		payload, err = mdmcmd.BluetoothSettings(cmd.ID, *bt)
	case domain.KindDeviceInfo:
		cmd.RequestType = "DeviceInformation"
		payload, err = mdmcmd.DeviceInformation(cmd.ID, mdmcmd.DeviceInfoQueries)
	}
	if err != nil {
		s.mu.Unlock()
		return nil, domain.NewError(domain.KindInternal, "build command payload", err)
	}
	_ = cmd.Transition(domain.StateSubmitting, now, "")
	s.active[cmd.ID] = cmd // registered before enqueue so an early result is not lost
	s.persistLocked(cmd)
	s.mu.Unlock()

	log := s.log.With("command_uuid", cmd.ID, "device", dev.Name, "enrollment", domain.MaskID(dev.EnrollmentID),
		"operation", cmd.Operation(), "trace_id", o.TraceID)
	log.Info("command requested")

	start := s.opts.Clock()
	res, err := provider.Enqueue(ctx, dev.EnrollmentID, payload)
	end := s.opts.Clock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		kindErr := domain.KindOf(err)
		s.finishLocked(cmd, domain.StateFailed, end, kindErr, err.Error())
		log.Error("submission failed", "error_kind", kindErr, "err", err)
		return cmd.Clone(), &domain.Error{Kind: kindErr, CommandID: cmd.ID, Msg: "command submission failed", Err: err}
	}
	s.metrics.submitted(end.Sub(start))
	if res.CommandUUID != "" && !strings.EqualFold(res.CommandUUID, cmd.ID) {
		log.Warn("MDM server reported a different command UUID", "server_uuid", res.CommandUUID)
	}
	t := end
	cmd.SubmittedAt = &t
	cmd.NoPush, cmd.PushID, cmd.PushError = res.NoPush, res.PushID, res.PushError
	_ = cmd.Transition(domain.StateQueued, end, "accepted and queued by "+provider.Name())
	log.Info("command queued")
	switch {
	case res.PushID != "":
		_ = cmd.Transition(domain.StatePushRequested, end, "APNs push accepted (apns-id "+res.PushID+")")
		log.Info("APNs push submitted", "apns_id", res.PushID)
	case res.PushError != "":
		log.Warn("APNs push failed; command stays queued until the device checks in", "push_error", res.PushError)
	case res.NoPush:
		log.Info("no APNs push requested (nopush)")
	}
	note := "waiting for the device to check in"
	if res.PushError != "" {
		note = "APNs push failed (" + res.PushError + "); the device gets the command at its next check-in"
	}
	_ = cmd.Transition(domain.StateWaiting, end, note)

	dev.LastCommandID = cmd.ID
	if bt != nil {
		v := *bt
		dev.LastRequestedBluetooth = &v
	}
	dev.UpdatedAt = end
	_ = s.devices.Save(ctx, dev)
	s.pub.Publish(TopicDevice, dev)
	s.persistLocked(cmd)

	// Apply results that arrived while we were still waiting for the enqueue response.
	for _, ev := range s.early[cmd.ID] {
		s.applyReportLocked(cmd, ev)
	}
	delete(s.early, cmd.ID)
	return cmd.Clone(), nil
}

// WaitCommand blocks until the command reaches a terminal state or ctx ends.
func (s *Service) WaitCommand(ctx context.Context, id string) (*domain.Command, error) {
	for {
		s.mu.Lock()
		c, ok := s.active[id]
		if !ok {
			s.mu.Unlock()
			return s.commands.Get(ctx, id)
		}
		if c.State.Terminal() {
			snap := c.Clone()
			s.mu.Unlock()
			return snap, nil
		}
		ch := make(chan struct{}, 1)
		s.waiters[id] = append(s.waiters[id], ch)
		snap := c.Clone()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return snap, &domain.Error{Kind: domain.KindCancelled, CommandID: id,
				Msg: "stopped waiting; the command remains queued on the MDM server and may still execute", Err: ctx.Err()}
		case <-ch:
		}
	}
}

// waitResult waits (bounded by the command deadline when ctx has none) and maps the outcome to an error.
func (s *Service) waitResult(ctx context.Context, cmd *domain.Command) (*domain.Command, error) {
	if _, ok := ctx.Deadline(); !ok {
		// Remaining time measured on the service clock (which may be injected), not wall time.
		remaining := cmd.Deadline.Sub(s.opts.Clock()) + 5*time.Second
		if remaining < 5*time.Second {
			remaining = 5 * time.Second
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remaining)
		defer cancel()
	}
	final, err := s.WaitCommand(ctx, cmd.ID)
	if err != nil {
		return final, err
	}
	return final, ResultError(final)
}

// ResultError converts a terminal command into nil (Acknowledged) or a classified error.
func ResultError(c *domain.Command) error {
	switch c.State {
	case domain.StateAcknowledged:
		return nil
	case domain.StateFailed, domain.StateTimedOut:
		return &domain.Error{Kind: c.ErrorKind, CommandID: c.ID, Msg: c.Operation() + ": " + c.ErrorMessage}
	}
	return &domain.Error{Kind: domain.KindInternal, CommandID: c.ID, Msg: "command not finished: " + string(c.State)}
}

// GetCommandStatus returns the current snapshot of a command.
func (s *Service) GetCommandStatus(ctx context.Context, id string) (*domain.Command, error) {
	s.mu.Lock()
	if c, ok := s.active[id]; ok {
		snap := c.Clone()
		s.mu.Unlock()
		return snap, nil
	}
	s.mu.Unlock()
	return s.commands.Get(ctx, id)
}

// GetDeviceStatus returns a device with its Bluetooth knowledge and command activity.
func (s *Service) GetDeviceStatus(ctx context.Context, deviceID string) (*domain.DeviceStatus, error) {
	dev, err := s.devices.Get(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	st := &domain.DeviceStatus{Device: *dev}
	st.InFlight = s.inFlightFor(deviceID)
	if dev.LastCommandID != "" {
		st.LastCommand, _ = s.GetCommandStatus(ctx, dev.LastCommandID)
	}
	st.Bluetooth = domain.BluetoothStatus{
		DeviceID: dev.ID, LastRequested: dev.LastRequestedBluetooth, LastAcknowledged: dev.LastAckedBluetooth,
		LastAcknowledgedAt: dev.LastAckedAt,
		Note:               "Derived from MDM acknowledgements; it does not prove the radio state. The user may change the setting afterwards.",
	}
	s.mu.Lock()
	if c := s.activeForDeviceLocked(deviceID, domain.KindBluetoothSet); c != nil {
		st.Bluetooth.Pending = c.Clone()
	}
	s.mu.Unlock()
	return st, nil
}

// History returns commands matching the filter, newest first.
func (s *Service) History(ctx context.Context, f domain.HistoryFilter) ([]*domain.Command, error) {
	list, err := s.commands.List(ctx, f)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	for i, c := range list { // prefer live snapshots for in-flight commands
		if a, ok := s.active[c.ID]; ok {
			list[i] = a.Clone()
		}
	}
	s.mu.Unlock()
	return list, nil
}

// Bluetooth returns the automation-facing controller.
func (s *Service) Bluetooth() BluetoothController { return bluetoothAdapter{s} }

type bluetoothAdapter struct{ s *Service }

func (b bluetoothAdapter) Enable(ctx context.Context, id string) error {
	return b.s.EnableBluetooth(ctx, id)
}
func (b bluetoothAdapter) Disable(ctx context.Context, id string) error {
	return b.s.DisableBluetooth(ctx, id)
}
func (b bluetoothAdapter) Status(ctx context.Context, id string) (domain.BluetoothStatus, error) {
	st, err := b.s.GetDeviceStatus(ctx, id)
	if err != nil {
		return domain.BluetoothStatus{}, err
	}
	return st.Bluetooth, nil
}

// ---------------------------------------------------------------------------
// Events from the MDM provider
// ---------------------------------------------------------------------------

// HandleEvent processes a provider event (command report or check-in).
//
// Lifecycle timestamps use the local receive time, not the MDM server's event time, so
// latencies stay correct even if the server clock is skewed relative to this PC.
func (s *Service) HandleEvent(ev mdm.Event) {
	ctx := context.Background()
	ev.At = s.opts.Clock()
	dev := s.deviceByEnrollment(ctx, ev.EnrollmentID, ev.UDID)

	s.mu.Lock()
	defer s.mu.Unlock()
	if dev != nil {
		changed := false
		if dev.LastSeenAt == nil || ev.At.After(*dev.LastSeenAt) {
			t := ev.At
			dev.LastSeenAt = &t
			changed = true
		}
		if ev.Type == mdm.EventCheckin {
			switch ev.MessageType {
			case "CheckOut":
				f := false
				dev.Enrolled = &f
				changed = true
				s.log.Warn("device checked out of MDM", "device", dev.Name)
			case "Authenticate", "TokenUpdate":
				t := true
				dev.Enrolled = &t
				changed = true
			}
		}
		if changed {
			_ = s.devices.Save(ctx, dev)
			s.pub.Publish(TopicDevice, dev)
		}
	} else if ev.EnrollmentID != "" {
		s.noteDiscoveredLocked(ev)
	}
	if ev.Type != mdm.EventCommandReport {
		return
	}

	// Idle / empty report: the device contacted the server and is fetching queued commands.
	if ev.CommandUUID == "" || ev.Status == mdmcmd.StatusIdle {
		for _, c := range s.active {
			if strings.EqualFold(c.EnrollmentID, ev.EnrollmentID) &&
				(c.State == domain.StateQueued || c.State == domain.StatePushRequested || c.State == domain.StateWaiting) {
				_ = c.Transition(domain.StateDeviceContacted, ev.At, "device checked in")
				s.persistLocked(c)
			}
		}
		return
	}
	c, ok := s.active[ev.CommandUUID]
	if !ok {
		s.lateResultLocked(ctx, ev)
		return
	}
	if c.State == domain.StateSubmitting || c.State == domain.StateCreated {
		s.early[c.ID] = append(s.early[c.ID], ev)
		return
	}
	s.applyReportLocked(c, ev)
}

// applyReportLocked applies a device result for one of our commands.
func (s *Service) applyReportLocked(c *domain.Command, ev mdm.Event) {
	var res *mdmcmd.Result
	if len(ev.Raw) > 0 {
		if r, err := mdmcmd.ParseResult(ev.Raw); err == nil {
			res = r
		} else {
			s.log.Warn("cannot parse command report", "command_uuid", c.ID, "err", err)
		}
	}
	c.DeviceStatus = ev.Status
	log := s.log.With("command_uuid", c.ID, "device", c.DeviceName, "operation", c.Operation())
	switch ev.Status {
	case mdmcmd.StatusAcknowledged:
		if res != nil && len(res.SettingErrors) > 0 {
			c.ErrorChain = append(res.ErrorChain, res.SettingErrors...)
			s.finishLocked(c, domain.StateFailed, ev.At, domain.KindRejected,
				"device acknowledged the command but rejected the setting: "+strings.Join(res.SettingErrors, "; "))
			log.Error("setting rejected by device", "errors", res.SettingErrors)
			return
		}
		if res != nil && res.QueryResponses != nil {
			c.Result = res.QueryResponses
		}
		s.finishLocked(c, domain.StateAcknowledged, ev.At, "", "")
		s.onAcknowledgedLocked(c, ev.At)
		log.Info("command acknowledged by device")
	case mdmcmd.StatusNotNow:
		if c.State != domain.StateNotNow && c.State != domain.StateDeviceContacted {
			_ = c.Transition(domain.StateDeviceContacted, ev.At, "device checked in")
		}
		_ = c.Transition(domain.StateNotNow, ev.At, "device answered NotNow (busy or locked); it will retry later")
		s.persistLocked(c)
		log.Warn("device answered NotNow")
	case mdmcmd.StatusError, mdmcmd.StatusCommandFormatError:
		if res != nil {
			c.ErrorChain = append(res.ErrorChain, res.SettingErrors...)
		}
		msg := "device rejected the command (" + ev.Status + ")"
		if len(c.ErrorChain) > 0 {
			msg += ": " + strings.Join(c.ErrorChain, "; ")
		}
		s.finishLocked(c, domain.StateFailed, ev.At, domain.KindRejected, msg)
		log.Error("command rejected by device", "status", ev.Status, "errors", c.ErrorChain)
	default:
		log.Warn("unexpected command status", "status", ev.Status)
	}
}

// onAcknowledgedLocked updates the device after an acknowledged command.
func (s *Service) onAcknowledgedLocked(c *domain.Command, at time.Time) {
	ctx := context.Background()
	dev, err := s.devices.Get(ctx, c.DeviceID)
	if err != nil {
		return
	}
	dev.LastSuccessCommandID = c.ID
	switch c.Kind {
	case domain.KindBluetoothSet:
		v := *c.Bluetooth
		t := at
		dev.LastAckedBluetooth, dev.LastAckedAt = &v, &t
	case domain.KindDeviceInfo:
		applyDeviceInfo(dev, c.Result, at)
	}
	dev.UpdatedAt = at
	_ = s.devices.Save(ctx, dev)
	s.pub.Publish(TopicDevice, dev)
}

func applyDeviceInfo(d *domain.Device, q map[string]any, at time.Time) {
	str := func(k string) string { v, _ := q[k].(string); return v }
	if v, ok := q["IsSupervised"].(bool); ok {
		d.Supervised = &v
	}
	d.DeviceName, d.ProductName, d.Model = str("DeviceName"), str("ProductName"), str("Model")
	d.OSVersion, d.SerialNumber = str("OSVersion"), str("SerialNumber")
	t := at
	d.InfoUpdatedAt = &t
}

// lateResultLocked records a result for a command that already timed out.
func (s *Service) lateResultLocked(ctx context.Context, ev mdm.Event) {
	if ev.Status == mdmcmd.StatusNotNow {
		return
	}
	c, err := s.commands.Get(ctx, ev.CommandUUID)
	if err != nil || c.State != domain.StateTimedOut {
		return // not ours (issued by another tool) or already final
	}
	t := ev.At
	c.LateStatus, c.LateAt = ev.Status, &t
	_ = s.commands.Save(ctx, c)
	s.log.Warn("late result for a timed-out command: the device executed it after the deadline",
		"command_uuid", c.ID, "status", ev.Status, "device", c.DeviceName)
	if ev.Status == mdmcmd.StatusAcknowledged {
		s.onAcknowledgedLocked(c, ev.At)
	}
	s.pub.Publish(TopicLate, c)
	s.pub.Publish(TopicCommand, c)
}

func (s *Service) noteDiscoveredLocked(ev mdm.Event) {
	key := strings.ToLower(ev.EnrollmentID)
	d := s.discovered[key]
	if d == nil {
		d = &Discovered{EnrollmentID: ev.EnrollmentID}
		s.discovered[key] = d
	}
	d.UDID, d.EnrollType, d.LastSeenAt = ev.UDID, ev.EnrollType, ev.At
	d.LastMessage = ev.MessageType
	if ev.Type == mdm.EventCommandReport {
		d.LastMessage = "command report (" + ev.Status + ")"
	}
	if ev.MessageType == "Authenticate" && len(ev.Raw) > 0 {
		if m, err := parseDict(ev.Raw); err == nil {
			d.Model, _ = m["Model"].(string)
			d.OSVersion, _ = m["OSVersion"].(string)
			d.DeviceName, _ = m["DeviceName"].(string)
		}
	}
	if ev.MessageType == "CheckOut" {
		delete(s.discovered, key)
	}
	snap := make([]Discovered, 0, len(s.discovered))
	for _, v := range s.discovered {
		snap = append(snap, *v)
	}
	s.pub.Publish(TopicDiscovered, snap)
}

// ---------------------------------------------------------------------------
// Deadlines
// ---------------------------------------------------------------------------

// Tick times out commands whose deadline passed.
func (s *Service) Tick() {
	now := s.opts.Clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.active {
		if c.State.Terminal() || c.State == domain.StateSubmitting || c.State == domain.StateCreated || now.Before(c.Deadline) {
			continue
		}
		kind, msg := domain.KindTimeout, "no result from the device before the deadline"
		switch {
		case c.ContactedAt == nil && c.PushError != "":
			kind, msg = domain.KindAPNs, "APNs push failed and the device did not check in before the deadline"
		case c.ContactedAt == nil:
			kind, msg = domain.KindOffline, "the device did not contact the MDM server before the deadline (offline, asleep without network, or push not delivered)"
		case c.State == domain.StateNotNow:
			msg = "the device kept answering NotNow (busy or locked) until the deadline"
		}
		msg += "; the command remains queued on the MDM server and may still execute later"
		s.finishLocked(c, domain.StateTimedOut, now, kind, msg)
		s.log.Warn("command timed out", "command_uuid", c.ID, "device", c.DeviceName, "error_kind", kind)
	}
}

// ---------------------------------------------------------------------------
// helpers (callers hold s.mu where the name ends in Locked)
// ---------------------------------------------------------------------------

func (s *Service) finishLocked(c *domain.Command, st domain.CommandState, at time.Time, kind domain.Kind, msg string) {
	if err := c.Transition(st, at, msg); err != nil {
		s.log.Error("invalid transition", "command_uuid", c.ID, "err", err)
		c.State = st // never leave a command stuck; record the forced transition
		c.History = append(c.History, domain.Transition{State: st, At: at, Note: "forced: " + msg})
		t := at
		c.CompletedAt = &t
	}
	if kind != "" {
		c.ErrorKind, c.ErrorMessage = kind, msg
	}
	s.metrics.finished(c)
	s.persistLocked(c)
	delete(s.active, c.ID)
	delete(s.early, c.ID)
	for _, ch := range s.waiters[c.ID] {
		ch <- struct{}{}
	}
	delete(s.waiters, c.ID)
}

func (s *Service) persistLocked(c *domain.Command) {
	if err := s.commands.Save(context.Background(), c); err != nil {
		s.log.Error("persist command", "command_uuid", c.ID, "err", err)
	}
	s.pub.Publish(TopicCommand, c.Clone())
	for _, ch := range s.waiters[c.ID] { // wake waiters so they observe intermediate states
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	delete(s.waiters, c.ID)
}

func (s *Service) activeForDeviceLocked(deviceID string, kind domain.CommandKind) *domain.Command {
	for _, c := range s.active {
		if c.DeviceID == deviceID && c.Kind == kind && !c.State.Terminal() {
			return c
		}
	}
	return nil
}

func (s *Service) inFlightFor(deviceID string) *domain.Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	var newest *domain.Command
	for _, c := range s.active {
		if c.DeviceID == deviceID && (newest == nil || c.CreatedAt.After(newest.CreatedAt)) {
			newest = c
		}
	}
	if newest == nil {
		return nil
	}
	return newest.Clone()
}

func (s *Service) deviceLock(id string) *sync.Mutex {
	l, _ := s.devLocks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

func (s *Service) deviceByEnrollment(ctx context.Context, enrollmentID, udid string) *domain.Device {
	if enrollmentID == "" && udid == "" {
		return nil
	}
	list, err := s.devices.List(ctx)
	if err != nil {
		return nil
	}
	for i := range list {
		e := list[i].EnrollmentID
		if (enrollmentID != "" && strings.EqualFold(e, enrollmentID)) || (udid != "" && strings.EqualFold(e, udid)) {
			return &list[i]
		}
	}
	return nil
}
