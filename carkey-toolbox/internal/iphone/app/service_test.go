package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdmcmd"
	"carkey-toolbox/internal/iphone/plist"
	"carkey-toolbox/internal/iphone/store"
)

// ---- fakes ----------------------------------------------------------------

type fakeProvider struct {
	mu       sync.Mutex
	calls    []string // enrollment ids
	payloads [][]byte
	result   mdm.EnqueueResult
	err      error
	onEnq    func(uuid string) // called inside Enqueue (simulates very fast devices)
	delay    time.Duration
}

func (f *fakeProvider) Name() string { return "fake" }
func (f *fakeProvider) HealthCheck(context.Context) (*mdm.Health, error) {
	return &mdm.Health{Reachable: true, AuthOK: true}, nil
}
func (f *fakeProvider) Enqueue(ctx context.Context, id string, payload []byte) (*mdm.EnqueueResult, error) {
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	v, _ := plist.Unmarshal(payload)
	uuid, _ := v.(map[string]any)["CommandUUID"].(string)
	f.mu.Lock()
	f.calls = append(f.calls, id)
	f.payloads = append(f.payloads, payload)
	res, err, hook := f.result, f.err, f.onEnq
	f.mu.Unlock()
	if hook != nil {
		hook(uuid)
	}
	if err != nil {
		return nil, err
	}
	res.CommandUUID = uuid
	return &res, nil
}
func (f *fakeProvider) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type recPub struct {
	mu     sync.Mutex
	topics []string
}

func (r *recPub) Publish(t string, _ any) { r.mu.Lock(); r.topics = append(r.topics, t); r.mu.Unlock() }

func setup(t *testing.T) (*Service, *fakeProvider, *clock, *domain.Device) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC)}
	var n atomic.Int64
	p := &fakeProvider{result: mdm.EnqueueResult{PushID: "APNS-1"}}
	s := NewService(p, st.Devices(), st.Commands(), &recPub{}, Options{
		CommandTimeout: 2 * time.Minute, Clock: clk.Now,
		NewID: func() string { return fmt.Sprintf("CMD-%03d", n.Add(1)) },
	})
	d, err := s.RegisterDevice(context.Background(), domain.DeviceInput{Name: "iPhone 17 Pro", EnrollmentID: "00008140-000A1B2C3D4E5F60"})
	if err != nil {
		t.Fatal(err)
	}
	return s, p, clk, d
}

func report(enroll, uuid, status string, raw string) mdm.Event {
	return mdm.Event{Type: mdm.EventCommandReport, EnrollmentID: enroll, CommandUUID: uuid, Status: status, Raw: []byte(raw), At: time.Now()}
}

func ackRaw(uuid string) string {
	return `<plist version="1.0"><dict><key>CommandUUID</key><string>` + uuid + `</string><key>Status</key><string>Acknowledged</string>
<key>Settings</key><array><dict><key>Item</key><string>Bluetooth</string><key>Status</key><string>Acknowledged</string></dict></array></dict></plist>`
}

// ---- tests ----------------------------------------------------------------

func TestBluetoothOffAcknowledged(t *testing.T) {
	s, p, _, d := setup(t)
	ctx := context.Background()
	cmd, err := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{TraceID: "job-7"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.State != domain.StateWaiting || cmd.PushID != "APNS-1" {
		t.Fatalf("after submit: %s push=%q", cmd.State, cmd.PushID)
	}
	if !strings.Contains(string(p.payloads[0]), "<false/>") {
		t.Fatal("payload is not Bluetooth OFF")
	}
	// enqueue success must not be reported as Bluetooth changed
	st, _ := s.GetDeviceStatus(ctx, d.ID)
	if st.Bluetooth.LastAcknowledged != nil || st.Bluetooth.Pending == nil || *st.Bluetooth.LastRequested {
		t.Fatalf("bluetooth status before ack: %+v", st.Bluetooth)
	}

	s.HandleEvent(report(d.EnrollmentID, "", "Idle", ""))
	if c, _ := s.GetCommandStatus(ctx, cmd.ID); c.State != domain.StateDeviceContacted {
		t.Fatalf("after Idle: %s", c.State)
	}
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "Acknowledged", ackRaw(cmd.ID)))
	c, _ := s.GetCommandStatus(ctx, cmd.ID)
	if c.State != domain.StateAcknowledged || ResultError(c) != nil {
		t.Fatalf("final %s %v", c.State, ResultError(c))
	}
	want := []domain.CommandState{domain.StateCreated, domain.StateSubmitting, domain.StateQueued, domain.StatePushRequested,
		domain.StateWaiting, domain.StateDeviceContacted, domain.StateAcknowledged}
	for i, w := range want {
		if c.History[i].State != w {
			t.Fatalf("history[%d]=%s want %s", i, c.History[i].State, w)
		}
	}
	st, _ = s.GetDeviceStatus(ctx, d.ID)
	if st.Bluetooth.LastAcknowledged == nil || *st.Bluetooth.LastAcknowledged || st.Bluetooth.Pending != nil {
		t.Fatalf("bluetooth status after ack: %+v", st.Bluetooth)
	}
	if st.Device.LastSuccessCommandID != cmd.ID || c.TraceID != "job-7" {
		t.Fatal("last success / trace id not recorded")
	}
}

func TestEnableBluetoothBlocksUntilAck(t *testing.T) {
	s, _, _, d := setup(t)
	done := make(chan error, 1)
	go func() { done <- s.Bluetooth().Enable(context.Background(), d.ID) }()
	var id string
	for i := 0; i < 200 && id == ""; i++ {
		time.Sleep(5 * time.Millisecond)
		if st, _ := s.GetDeviceStatus(context.Background(), d.ID); st.Bluetooth.Pending != nil {
			id = st.Bluetooth.Pending.ID
		}
	}
	select {
	case err := <-done:
		t.Fatalf("returned before ack: %v", err)
	default:
	}
	s.HandleEvent(report(d.EnrollmentID, id, "Acknowledged", ackRaw(id)))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRejectedWithErrorChain(t *testing.T) {
	s, _, _, d := setup(t)
	cmd, _ := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	raw := `<plist version="1.0"><dict><key>CommandUUID</key><string>` + cmd.ID + `</string><key>Status</key><string>Error</string>
<key>ErrorChain</key><array><dict><key>ErrorCode</key><integer>12021</integer><key>ErrorDomain</key><string>MCMDMErrorDomain</string>
<key>USEnglishDescription</key><string>The device is not supervised.</string></dict></array></dict></plist>`
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "Error", raw))
	c, _ := s.GetCommandStatus(context.Background(), cmd.ID)
	err := ResultError(c)
	if c.State != domain.StateFailed || domain.KindOf(err) != domain.KindRejected || !strings.Contains(err.Error(), "not supervised") {
		t.Fatalf("%s %v", c.State, err)
	}
	if st, _ := s.GetDeviceStatus(context.Background(), d.ID); st.Bluetooth.LastAcknowledged != nil {
		t.Fatal("rejected command must not set acknowledged state")
	}
}

func TestAcknowledgedButSettingFailed(t *testing.T) {
	s, _, _, d := setup(t)
	cmd, _ := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	raw := `<plist version="1.0"><dict><key>CommandUUID</key><string>` + cmd.ID + `</string><key>Status</key><string>Acknowledged</string>
<key>Settings</key><array><dict><key>Item</key><string>Bluetooth</string><key>Status</key><string>Error</string></dict></array></dict></plist>`
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "Acknowledged", raw))
	c, _ := s.GetCommandStatus(context.Background(), cmd.ID)
	if c.State != domain.StateFailed || c.ErrorKind != domain.KindRejected {
		t.Fatalf("per-item error must fail the command: %s %s", c.State, c.ErrorKind)
	}
}

func TestNotNowThenAck(t *testing.T) {
	s, _, _, d := setup(t)
	cmd, _ := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "NotNow", ""))
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "NotNow", ""))
	if c, _ := s.GetCommandStatus(context.Background(), cmd.ID); c.State != domain.StateNotNow {
		t.Fatalf("got %s", c.State)
	}
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "Acknowledged", ackRaw(cmd.ID)))
	if c, _ := s.GetCommandStatus(context.Background(), cmd.ID); c.State != domain.StateAcknowledged {
		t.Fatalf("got %s", c.State)
	}
}

func TestTimeoutOfflineVsContacted(t *testing.T) {
	s, _, clk, d := setup(t)
	ctx := context.Background()
	c1, _ := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	clk.Advance(3 * time.Minute)
	s.Tick()
	c, _ := s.GetCommandStatus(ctx, c1.ID)
	if c.State != domain.StateTimedOut || c.ErrorKind != domain.KindOffline {
		t.Fatalf("never contacted: %s %s", c.State, c.ErrorKind)
	}
	c2, _ := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	s.HandleEvent(report(d.EnrollmentID, "", "Idle", ""))
	clk.Advance(3 * time.Minute)
	s.Tick()
	c, _ = s.GetCommandStatus(ctx, c2.ID)
	if c.State != domain.StateTimedOut || c.ErrorKind != domain.KindTimeout || !strings.Contains(c.ErrorMessage, "may still execute") {
		t.Fatalf("contacted: %s %s %q", c.State, c.ErrorKind, c.ErrorMessage)
	}
}

func TestLateResultAfterTimeout(t *testing.T) {
	s, _, clk, d := setup(t)
	ctx := context.Background()
	cmd, _ := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	clk.Advance(3 * time.Minute)
	s.Tick()
	s.HandleEvent(report(d.EnrollmentID, cmd.ID, "Acknowledged", ackRaw(cmd.ID)))
	c, _ := s.GetCommandStatus(ctx, cmd.ID)
	if c.State != domain.StateTimedOut || c.LateStatus != "Acknowledged" {
		t.Fatalf("late: %s %q", c.State, c.LateStatus)
	}
	if st, _ := s.GetDeviceStatus(ctx, d.ID); st.Bluetooth.LastAcknowledged == nil || *st.Bluetooth.LastAcknowledged {
		t.Fatal("late acknowledgement must update the acknowledged state (the device did execute it)")
	}
}

func TestPushFailureKeepsWaitingAndClassifiesTimeout(t *testing.T) {
	s, p, clk, d := setup(t)
	p.result = mdm.EnqueueResult{PushError: "BadDeviceToken"}
	cmd, err := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	if err != nil || cmd.State != domain.StateWaiting || cmd.PushError == "" {
		t.Fatalf("%v %s %q", err, cmd.State, cmd.PushError)
	}
	clk.Advance(3 * time.Minute)
	s.Tick()
	c, _ := s.GetCommandStatus(context.Background(), cmd.ID)
	if c.ErrorKind != domain.KindAPNs {
		t.Fatalf("kind %s", c.ErrorKind)
	}
}

func TestSubmissionErrorsAreClassified(t *testing.T) {
	for _, k := range []domain.Kind{domain.KindAuth, domain.KindUnreachable, domain.KindEnrollment, domain.KindAPI} {
		s, p, _, d := setup(t)
		p.err = domain.NewError(k, "boom", nil)
		cmd, err := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
		if domain.KindOf(err) != k || cmd.State != domain.StateFailed || cmd.ErrorKind != k {
			t.Fatalf("%s: got %v %s", k, err, cmd.State)
		}
		if st, _ := s.GetDeviceStatus(context.Background(), d.ID); st.InFlight != nil {
			t.Fatal("failed submission must not stay in flight")
		}
	}
}

func TestDuplicateAndConflict(t *testing.T) {
	s, p, _, d := setup(t)
	ctx := context.Background()
	a, _ := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	b, err := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	if err != nil || b.ID != a.ID || p.count() != 1 {
		t.Fatalf("duplicate request must join the in-flight command: %v %s %s calls=%d", err, a.ID, b.ID, p.count())
	}
	_, err = s.SetBluetooth(ctx, d.ID, true, SubmitOptions{})
	if domain.KindOf(err) != domain.KindConflict || p.count() != 1 {
		t.Fatalf("opposite request must conflict: %v", err)
	}
	s.HandleEvent(report(d.EnrollmentID, a.ID, "Acknowledged", ackRaw(a.ID)))
	if _, err := s.SetBluetooth(ctx, d.ID, true, SubmitOptions{}); err != nil {
		t.Fatalf("after completion a new command is allowed: %v", err)
	}
}

func TestConcurrentSameDeviceSerialized(t *testing.T) {
	s, p, _, d := setup(t)
	p.delay = 20 * time.Millisecond
	var wg sync.WaitGroup
	ids := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, err := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{}); err == nil {
				ids <- c.ID
			}
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if p.count() != 1 || len(seen) != 1 {
		t.Fatalf("expected exactly one enqueue, got %d calls, ids %v", p.count(), seen)
	}
}

func TestIndependentDevicesRunConcurrently(t *testing.T) {
	s, p, _, _ := setup(t)
	p.delay = 100 * time.Millisecond
	var devs []*domain.Device
	for i := 0; i < 5; i++ {
		d, err := s.RegisterDevice(context.Background(), domain.DeviceInput{Name: fmt.Sprintf("phone %d", i), EnrollmentID: fmt.Sprintf("ENR-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		devs = append(devs, d)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for _, d := range devs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := s.SetBluetooth(context.Background(), id, false, SubmitOptions{}); err != nil {
				t.Error(err)
			}
		}(d.ID)
	}
	wg.Wait()
	if el := time.Since(start); el > 350*time.Millisecond {
		t.Fatalf("devices were serialized (%v)", el)
	}
	if p.count() != 5 {
		t.Fatalf("calls %d", p.count())
	}
}

func TestEarlyResultBeforeEnqueueReturns(t *testing.T) {
	s, p, _, d := setup(t)
	p.onEnq = func(uuid string) { // device answers before NanoMDM's HTTP response is processed
		s.HandleEvent(report(d.EnrollmentID, uuid, "Acknowledged", ackRaw(uuid)))
	}
	cmd, err := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.State != domain.StateAcknowledged {
		t.Fatalf("early result lost: %s", cmd.State)
	}
}

func TestUnsupervisedAndCheckedOutAreRefused(t *testing.T) {
	s, p, _, d := setup(t)
	ctx := context.Background()
	info, _ := s.RefreshDeviceInfo(ctx, d.ID, SubmitOptions{})
	s.HandleEvent(report(d.EnrollmentID, info.ID, "Acknowledged", `<plist version="1.0"><dict><key>CommandUUID</key><string>`+info.ID+
		`</string><key>Status</key><string>Acknowledged</string><key>QueryResponses</key><dict><key>IsSupervised</key><false/>
<key>OSVersion</key><string>26.1</string></dict></dict></plist>`))
	_, err := s.SetBluetooth(ctx, d.ID, false, SubmitOptions{})
	if domain.KindOf(err) != domain.KindUnsupported {
		t.Fatalf("unsupervised: %v", err)
	}
	dev, _ := s.GetDevice(ctx, d.ID)
	if dev.OSVersion != "26.1" || dev.Supervised == nil || *dev.Supervised {
		t.Fatalf("device info not applied: %+v", dev)
	}
	s.HandleEvent(mdm.Event{Type: mdm.EventCheckin, MessageType: "CheckOut", EnrollmentID: d.EnrollmentID, At: time.Now()})
	_, err = s.RefreshDeviceInfo(ctx, d.ID, SubmitOptions{})
	if domain.KindOf(err) != domain.KindEnrollment {
		t.Fatalf("checked out: %v", err)
	}
	if p.count() != 1 {
		t.Fatalf("refused commands must not be submitted (calls=%d)", p.count())
	}
}

func TestWaitCancelledReportsQueuedCommand(t *testing.T) {
	s, _, _, d := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := s.SetBluetoothAndWait(ctx, d.ID, true, SubmitOptions{})
	if domain.KindOf(err) != domain.KindCancelled || !strings.Contains(err.Error(), "remains queued") {
		t.Fatalf("got %v", err)
	}
}

func TestNotConfigured(t *testing.T) {
	s, _, _, d := setup(t)
	s.SetProvider(nil)
	_, err := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	if domain.KindOf(err) != domain.KindConfig {
		t.Fatalf("got %v", err)
	}
}

func TestDiscoveryAndRegistration(t *testing.T) {
	s, _, _, _ := setup(t)
	auth := `<plist version="1.0"><dict><key>MessageType</key><string>Authenticate</string><key>Model</key><string>iPhone18,1</string>
<key>OSVersion</key><string>26.1</string><key>DeviceName</key><string>Lab Phone</string></dict></plist>`
	s.HandleEvent(mdm.Event{Type: mdm.EventCheckin, MessageType: "Authenticate", EnrollmentID: "NEW-ENR", Raw: []byte(auth), At: time.Now()})
	disc := s.Discovered()
	if len(disc) != 1 || disc[0].Model != "iPhone18,1" {
		t.Fatalf("%+v", disc)
	}
	d, err := s.RegisterDevice(context.Background(), domain.DeviceInput{Name: "Lab", EnrollmentID: "NEW-ENR"})
	if err != nil || d.Model != "iPhone18,1" || len(s.Discovered()) != 0 {
		t.Fatalf("%v %+v", err, d)
	}
	if _, err := s.RegisterDevice(context.Background(), domain.DeviceInput{Name: "Dup", EnrollmentID: "new-enr"}); err == nil {
		t.Fatal("duplicate enrollment must be rejected")
	}
}

func TestHistoryFilterAndRestore(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	clk := &clock{t: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}
	p := &fakeProvider{}
	s := NewService(p, st.Devices(), st.Commands(), nil, Options{Clock: clk.Now})
	d, _ := s.RegisterDevice(context.Background(), domain.DeviceInput{Name: "P", EnrollmentID: "E1"})
	off, _ := s.SetBluetooth(context.Background(), d.ID, false, SubmitOptions{})
	s.HandleEvent(report("E1", off.ID, "Acknowledged", ackRaw(off.ID)))
	clk.Advance(time.Minute)
	on, _ := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{}) // left in flight

	h, _ := s.History(context.Background(), domain.HistoryFilter{Kind: "bluetooth.off"})
	if len(h) != 1 || h[0].ID != off.ID {
		t.Fatalf("filter off: %d", len(h))
	}
	h, _ = s.History(context.Background(), domain.HistoryFilter{State: string(domain.StateWaiting)})
	if len(h) != 1 || h[0].ID != on.ID {
		t.Fatalf("filter state: %d", len(h))
	}

	// "restart": a new service on the same files resumes tracking the in-flight command
	st2, _ := store.Open(dir)
	s2 := NewService(p, st2.Devices(), st2.Commands(), nil, Options{Clock: clk.Now})
	if err := s2.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	s2.HandleEvent(report("E1", on.ID, "Acknowledged", ackRaw(on.ID)))
	if c, _ := s2.GetCommandStatus(context.Background(), on.ID); c.State != domain.StateAcknowledged {
		t.Fatalf("restored command not tracked: %s", c.State)
	}
}

func TestMetrics(t *testing.T) {
	s, _, clk, d := setup(t)
	a, _ := s.SetBluetooth(context.Background(), d.ID, false, SubmitOptions{})
	clk.Advance(4 * time.Second)
	s.HandleEvent(report(d.EnrollmentID, a.ID, "Acknowledged", ackRaw(a.ID)))
	b, _ := s.SetBluetooth(context.Background(), d.ID, true, SubmitOptions{})
	_ = b
	clk.Advance(3 * time.Minute)
	s.Tick()
	m := s.Metrics()
	if m.Submitted != 2 || m.Acknowledged != 1 || m.TimedOut != 1 || m.SuccessRate != 0.5 || m.CompletionAvgMS != 4000 {
		t.Fatalf("%+v", m)
	}
}

// Automation sequence from the specification, run against the automation-facing interface.
func TestAutomationSequence(t *testing.T) {
	s, _, _, d := setup(t)
	var bt BluetoothController = s.Bluetooth()
	autoAck := func() { // a well-behaved device acknowledging every command shortly after it is queued
		for i := 0; i < 400; i++ {
			time.Sleep(5 * time.Millisecond)
			if st, _ := s.GetDeviceStatus(context.Background(), d.ID); st.Bluetooth.Pending != nil &&
				st.Bluetooth.Pending.State == domain.StateWaiting {
				id := st.Bluetooth.Pending.ID
				s.HandleEvent(report(d.EnrollmentID, id, mdmcmd.StatusAcknowledged, ackRaw(id)))
				return
			}
		}
	}
	steps := []string{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go autoAck()
	if err := bt.Disable(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	steps = append(steps, "disabled+acked", "ble advertising test")
	go autoAck()
	if err := bt.Enable(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	steps = append(steps, "enabled+acked", "ble connection test")
	st, _ := bt.Status(ctx, d.ID)
	if st.LastAcknowledged == nil || !*st.LastAcknowledged {
		t.Fatalf("%+v", st)
	}
	if len(steps) != 4 {
		t.Fatal(steps)
	}
	// and a step that times out returns a classified error
	short, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if err := bt.Disable(short, d.ID); !errors.Is(err, context.DeadlineExceeded) && domain.KindOf(err) != domain.KindCancelled {
		t.Fatalf("got %v", err)
	}
}
