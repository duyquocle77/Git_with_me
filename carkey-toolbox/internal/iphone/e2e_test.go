package iphone

import (
	"context"
	"log/slog"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"carkey-toolbox/internal/iphone/app"
	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/mdm"
	"carkey-toolbox/internal/iphone/mdm/nanomdm"
	"carkey-toolbox/internal/iphone/mdm/nanomdm/nanomdmsim"
	"carkey-toolbox/internal/iphone/store"
)

// End to end through real HTTP: service -> NanoMDM API (simulated) -> device simulator ->
// NanoMDM webhook (HMAC) -> webhook listener -> service. Only the MDM server and phones are fake.
func TestEndToEndWithSimulator(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	hookAddr := ln.Addr().String()
	ln.Close()
	hmacKey := []byte("e2e-hmac")

	sim := nanomdmsim.New("e2e-key", "http://"+hookAddr+"/webhook/nanomdm", hmacKey)
	sim.AddDevice("UDID-SUP", nanomdmsim.Behavior{Supervised: true, CheckinDelay: 50 * time.Millisecond, ResultDelay: 50 * time.Millisecond})
	sim.AddDevice("UDID-NOTSUP", nanomdmsim.Behavior{Supervised: false, CheckinDelay: 50 * time.Millisecond, ResultDelay: 50 * time.Millisecond})
	sim.AddDevice("UDID-OFF", nanomdmsim.Behavior{Offline: true})
	sim.AddDevice("UDID-BUSY", nanomdmsim.Behavior{Supervised: true, NotNow: 2, CheckinDelay: 30 * time.Millisecond, ResultDelay: 30 * time.Millisecond})
	srv := httptest.NewServer(sim.Handler())
	defer srv.Close()

	client, err := nanomdm.New(nanomdm.Config{BaseURL: srv.URL, APIKey: func() string { return "e2e-key" }})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := store.Open(t.TempDir())
	svc := app.NewService(client, st.Devices(), st.Commands(), nil, app.Options{CommandTimeout: 3 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	ready := make(chan struct{})
	listener := &nanomdm.Listener{Addr: hookAddr, Secret: func() []byte { return hmacKey }, Logger: slog.New(slog.DiscardHandler)}
	go func() {
		_ = listener.Run(ctx, svc.HandleEvent, func(s mdm.SourceState) {
			if s.Connected {
				close(ready)
			}
		})
	}()
	<-ready

	reg := func(name, enr string) string {
		d, err := svc.RegisterDevice(ctx, domain.DeviceInput{Name: name, EnrollmentID: enr})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	sup, notsup, off, busy := reg("Supervised", "UDID-SUP"), reg("Unsupervised", "UDID-NOTSUP"), reg("Offline", "UDID-OFF"), reg("Busy", "UDID-BUSY")
	bt := svc.Bluetooth()

	// OFF then ON on a supervised phone
	if err := bt.Disable(ctx, sup); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := bt.Enable(ctx, sup); err != nil {
		t.Fatalf("enable: %v", err)
	}
	s, _ := bt.Status(ctx, sup)
	if s.LastAcknowledged == nil || !*s.LastAcknowledged {
		t.Fatalf("status %+v", s)
	}

	// unsupervised phone rejects the Settings command (as iOS does)
	if err := bt.Disable(ctx, notsup); domain.KindOf(err) != domain.KindRejected {
		t.Fatalf("unsupervised: %v", err)
	}
	// device information marks it unsupervised; the next request is refused locally
	info, _ := svc.RefreshDeviceInfo(ctx, notsup, app.SubmitOptions{})
	if final, _ := svc.WaitCommand(ctx, info.ID); final.State != domain.StateAcknowledged {
		t.Fatalf("info: %s", final.State)
	}
	if err := bt.Disable(ctx, notsup); domain.KindOf(err) != domain.KindUnsupported {
		t.Fatalf("expected local refusal, got %v", err)
	}

	// NotNow twice, then acknowledged
	if err := bt.Disable(ctx, busy); err != nil {
		t.Fatalf("busy: %v", err)
	}

	// offline phone -> offline timeout
	if err := bt.Disable(ctx, off); domain.KindOf(err) != domain.KindOffline {
		t.Fatalf("offline: %v", err)
	}

	// unknown enrollment on the server
	ghost := reg("Ghost", "UDID-GHOST")
	if err := bt.Enable(ctx, ghost); domain.KindOf(err) != domain.KindEnrollment {
		t.Fatalf("ghost: %v", err)
	}

	m := svc.Metrics()
	if m.Acknowledged < 4 || m.TimedOut != 1 {
		t.Fatalf("metrics %+v", m)
	}
}
