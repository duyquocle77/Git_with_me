// Package mdm defines the provider abstraction used by the iPhone controller.
// Concrete providers (NanoMDM today) live in sub-packages; the application layer
// depends only on these interfaces.
package mdm

import (
	"context"
	"time"
)

// EnqueueResult is what the MDM server reports when a command is submitted.
// It describes transport only: acceptance, queueing and the APNs push request.
// It never means the device executed the command.
type EnqueueResult struct {
	CommandUUID string
	RequestType string
	NoPush      bool   // the server did not send an APNs push (e.g. nopush mode)
	PushID      string // APNs apns-id when the push request was accepted by Apple
	PushError   string // APNs push failed; the command is still queued
}

// Health describes the MDM server connection.
type Health struct {
	Endpoint     string     `json:"endpoint"`
	Reachable    bool       `json:"reachable"`
	Version      string     `json:"version,omitempty"`
	AuthOK       bool       `json:"auth_ok"`
	APNsTopic    string     `json:"apns_topic,omitempty"`
	APNsNotAfter *time.Time `json:"apns_not_after,omitempty"` // APNs certificate expiry, when known
	LatencyMS    int64      `json:"latency_ms"`
	Message      string     `json:"message,omitempty"`
}

// Provider submits commands to an MDM server.
//
// Note: there is intentionally no GetCommandStatus here. NanoMDM (and Apple's protocol)
// report command results asynchronously when the device checks in; providers expose
// those results as Events and the application layer tracks command status.
type Provider interface {
	Name() string
	Enqueue(ctx context.Context, enrollmentID string, payload []byte) (*EnqueueResult, error)
	HealthCheck(ctx context.Context) (*Health, error)
}

// EventType classifies MDM events.
type EventType string

const (
	EventCommandReport EventType = "command_report" // device reported a command status (incl. Idle)
	EventCheckin       EventType = "checkin"        // Authenticate / TokenUpdate / CheckOut ...
)

// Event is a provider-independent MDM event.
type Event struct {
	Type         EventType `json:"type"`
	EnrollmentID string    `json:"enrollment_id"`
	UDID         string    `json:"udid,omitempty"`
	EnrollType   string    `json:"enroll_type,omitempty"` // Device, User, User Enrollment, ...
	CommandUUID  string    `json:"command_uuid,omitempty"`
	Status       string    `json:"status,omitempty"`       // Acknowledged, Error, NotNow, Idle, ...
	MessageType  string    `json:"message_type,omitempty"` // for check-ins
	Raw          []byte    `json:"-"`                      // raw plist (command report or check-in)
	At           time.Time `json:"at"`
}

// SourceState is the connection state of an event source.
type SourceState struct {
	Mode        string     `json:"mode"` // relay | webhook | none
	Connected   bool       `json:"connected"`
	Detail      string     `json:"detail,omitempty"`
	LastEventAt *time.Time `json:"last_event_at,omitempty"`
	Gaps        int        `json:"gaps"` // times events may have been lost
}

// EventSource delivers MDM events until ctx is cancelled.
type EventSource interface {
	Run(ctx context.Context, sink func(Event), state func(SourceState)) error
}
