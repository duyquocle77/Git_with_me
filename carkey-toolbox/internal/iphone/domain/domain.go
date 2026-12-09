// Package domain holds the provider-independent model of the iPhone controller:
// devices, MDM commands, the command lifecycle state machine and typed errors.
// It has no dependencies on Wails, NanoMDM or storage.
package domain

import (
	"errors"
	"fmt"
	"time"
)

// ---------------------------------------------------------------------------
// Devices
// ---------------------------------------------------------------------------

// Device is an iPhone registered in the application.
type Device struct {
	ID           string `json:"id"`            // application id (stable, generated)
	Name         string `json:"name"`          // display name, e.g. "iPhone 17 Pro (bench 2)"
	EnrollmentID string `json:"enrollment_id"` // MDM enrollment id (NanoMDM: device-channel id, usually the UDID)
	TestConfig   string `json:"test_config"`   // engineering test configuration this phone belongs to
	Notes        string `json:"notes"`

	// Information reported by the device (DeviceInformation query); nil/empty = unknown.
	Supervised    *bool      `json:"supervised,omitempty"`
	Model         string     `json:"model,omitempty"`
	ProductName   string     `json:"product_name,omitempty"`
	OSVersion     string     `json:"os_version,omitempty"`
	SerialNumber  string     `json:"serial_number,omitempty"`
	DeviceName    string     `json:"device_name,omitempty"`
	InfoUpdatedAt *time.Time `json:"info_updated_at,omitempty"`

	// Enrollment / communication state observed through MDM events.
	Enrolled   *bool      `json:"enrolled,omitempty"` // false after a CheckOut event
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`

	// Bluetooth: requested vs. acknowledged are deliberately separate.
	LastRequestedBluetooth *bool      `json:"last_requested_bluetooth,omitempty"`
	LastAckedBluetooth     *bool      `json:"last_acked_bluetooth,omitempty"`
	LastAckedAt            *time.Time `json:"last_acked_at,omitempty"`

	LastCommandID        string `json:"last_command_id,omitempty"`
	LastSuccessCommandID string `json:"last_success_command_id,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DeviceInput is what a user provides to register or edit a device.
type DeviceInput struct {
	Name         string `json:"name"`
	EnrollmentID string `json:"enrollment_id"`
	TestConfig   string `json:"test_config"`
	Notes        string `json:"notes"`
}

// Validate checks the user input.
func (in DeviceInput) Validate() error {
	if in.Name == "" {
		return NewError(KindValidation, "device name is required", nil)
	}
	if in.EnrollmentID == "" {
		return NewError(KindValidation, "enrollment ID is required", nil)
	}
	for _, r := range in.EnrollmentID {
		if r < 0x21 || r > 0x7e || r == '/' || r == '?' || r == '#' || r == ',' {
			return NewError(KindValidation, "enrollment ID contains an invalid character", nil)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

// CommandKind is the application-level operation a command performs.
type CommandKind string

const (
	KindBluetoothSet CommandKind = "bluetooth.set"
	KindDeviceInfo   CommandKind = "device.info"
)

// CommandState is a step of the command lifecycle. Transport delivery
// (submission, queueing, APNs push) and execution on the device are separate states.
type CommandState string

const (
	StateCreated         CommandState = "CREATED"
	StateSubmitting      CommandState = "SUBMITTING"
	StateQueued          CommandState = "QUEUED"             // accepted and queued by the MDM server
	StatePushRequested   CommandState = "PUSH_REQUESTED"     // APNs push accepted by Apple (not delivery!)
	StateWaiting         CommandState = "WAITING_FOR_DEVICE" // waiting for the device to check in
	StateDeviceContacted CommandState = "DEVICE_CONTACTED"   // device checked in and fetched commands
	StateNotNow          CommandState = "NOT_NOW"            // device answered NotNow, it will retry later
	StateAcknowledged    CommandState = "ACKNOWLEDGED"       // device reported Acknowledged
	StateFailed          CommandState = "FAILED"             // submission failed or the device reported an error
	StateTimedOut        CommandState = "TIMED_OUT"          // no result before the deadline
)

// Terminal reports whether no further transition is expected.
func (s CommandState) Terminal() bool {
	return s == StateAcknowledged || s == StateFailed || s == StateTimedOut
}

var transitions = map[CommandState][]CommandState{
	StateCreated:         {StateSubmitting, StateFailed},
	StateSubmitting:      {StateQueued, StatePushRequested, StateFailed},
	StateQueued:          {StatePushRequested, StateWaiting, StateDeviceContacted, StateNotNow, StateAcknowledged, StateFailed, StateTimedOut},
	StatePushRequested:   {StateWaiting, StateDeviceContacted, StateNotNow, StateAcknowledged, StateFailed, StateTimedOut},
	StateWaiting:         {StateDeviceContacted, StateNotNow, StateAcknowledged, StateFailed, StateTimedOut},
	StateDeviceContacted: {StateNotNow, StateAcknowledged, StateFailed, StateTimedOut},
	StateNotNow:          {StateDeviceContacted, StateNotNow, StateAcknowledged, StateFailed, StateTimedOut},
}

// CanTransition validates a lifecycle transition.
func CanTransition(from, to CommandState) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Transition is one recorded lifecycle step.
type Transition struct {
	State CommandState `json:"state"`
	At    time.Time    `json:"at"`
	Note  string       `json:"note,omitempty"`
}

// Command is an MDM command issued by the application and its lifecycle.
type Command struct {
	ID           string       `json:"id"` // == CommandUUID sent to the device; also the correlation id
	DeviceID     string       `json:"device_id"`
	DeviceName   string       `json:"device_name"`
	EnrollmentID string       `json:"enrollment_id"`
	Kind         CommandKind  `json:"kind"`
	RequestType  string       `json:"request_type"`
	Bluetooth    *bool        `json:"bluetooth,omitempty"` // requested Bluetooth state for bluetooth.set
	TraceID      string       `json:"trace_id,omitempty"`  // automation job/run id, if any
	Provider     string       `json:"provider"`
	State        CommandState `json:"state"`
	History      []Transition `json:"history"`

	CreatedAt   time.Time  `json:"created_at"`
	SubmittedAt *time.Time `json:"submitted_at,omitempty"`
	ContactedAt *time.Time `json:"contacted_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	Deadline    time.Time  `json:"deadline"`

	PushID    string `json:"push_id,omitempty"`    // APNs id returned by the MDM server
	PushError string `json:"push_error,omitempty"` // APNs push failure (command may still be delivered later)
	NoPush    bool   `json:"no_push,omitempty"`

	DeviceStatus string   `json:"device_status,omitempty"` // raw MDM status: Acknowledged, Error, NotNow, ...
	ErrorKind    Kind     `json:"error_kind,omitempty"`
	ErrorMessage string   `json:"error_message,omitempty"`
	ErrorChain   []string `json:"error_chain,omitempty"`

	// A result that arrived after the command had already timed out. The device did execute it.
	LateStatus string     `json:"late_status,omitempty"`
	LateAt     *time.Time `json:"late_at,omitempty"`

	Result map[string]any `json:"result,omitempty"` // decoded query results (DeviceInformation)
}

// Operation is a human-readable description, e.g. "Bluetooth OFF".
func (c *Command) Operation() string {
	switch c.Kind {
	case KindBluetoothSet:
		if c.Bluetooth != nil && *c.Bluetooth {
			return "Bluetooth ON"
		}
		return "Bluetooth OFF"
	case KindDeviceInfo:
		return "Device information"
	}
	return string(c.Kind)
}

// Transition moves the command to a new state, recording the step.
func (c *Command) Transition(to CommandState, at time.Time, note string) error {
	if c.State == to && to == StateNotNow { // repeated NotNow answers are allowed
		c.History = append(c.History, Transition{to, at, note})
		return nil
	}
	if !CanTransition(c.State, to) {
		return fmt.Errorf("invalid command transition %s -> %s", c.State, to)
	}
	c.State = to
	c.History = append(c.History, Transition{to, at, note})
	switch to {
	case StateDeviceContacted:
		if c.ContactedAt == nil {
			t := at
			c.ContactedAt = &t
		}
	case StateAcknowledged, StateFailed, StateTimedOut:
		t := at
		c.CompletedAt = &t
	}
	return nil
}

// Clone returns a deep copy safe to hand to other goroutines.
func (c *Command) Clone() *Command {
	cp := *c
	cp.History = append([]Transition(nil), c.History...)
	cp.ErrorChain = append([]string(nil), c.ErrorChain...)
	if c.Bluetooth != nil {
		b := *c.Bluetooth
		cp.Bluetooth = &b
	}
	return &cp
}

// BluetoothStatus is what the application knows about a phone's Bluetooth setting.
// It is derived from MDM acknowledgements only; the radio itself is not measured.
type BluetoothStatus struct {
	DeviceID           string     `json:"device_id"`
	LastRequested      *bool      `json:"last_requested,omitempty"`
	LastAcknowledged   *bool      `json:"last_acknowledged,omitempty"`
	LastAcknowledgedAt *time.Time `json:"last_acknowledged_at,omitempty"`
	Pending            *Command   `json:"pending,omitempty"`
	Note               string     `json:"note"`
}

// DeviceStatus aggregates a device with its current command activity.
type DeviceStatus struct {
	Device      Device          `json:"device"`
	Bluetooth   BluetoothStatus `json:"bluetooth"`
	InFlight    *Command        `json:"in_flight,omitempty"`
	LastCommand *Command        `json:"last_command,omitempty"`
}

// HistoryFilter selects commands for the history view.
type HistoryFilter struct {
	DeviceID string    `json:"device_id"`
	Kind     string    `json:"kind"`  // command kind or "bluetooth.on" / "bluetooth.off"
	State    string    `json:"state"` // a CommandState or "" for all
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Limit    int       `json:"limit"`
}

// Match reports whether c passes the filter.
func (f HistoryFilter) Match(c *Command) bool {
	if f.DeviceID != "" && c.DeviceID != f.DeviceID {
		return false
	}
	switch f.Kind {
	case "":
	case "bluetooth.on":
		if c.Kind != KindBluetoothSet || c.Bluetooth == nil || !*c.Bluetooth {
			return false
		}
	case "bluetooth.off":
		if c.Kind != KindBluetoothSet || c.Bluetooth == nil || *c.Bluetooth {
			return false
		}
	default:
		if string(c.Kind) != f.Kind {
			return false
		}
	}
	if f.State != "" && string(c.State) != f.State {
		return false
	}
	if !f.From.IsZero() && c.CreatedAt.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && c.CreatedAt.After(f.To) {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// Kind classifies failures so the UI and automation can react precisely.
type Kind string

const (
	KindValidation  Kind = "validation"  // bad input
	KindConfig      Kind = "config"      // module not configured
	KindNotFound    Kind = "not_found"   // unknown device / command
	KindConflict    Kind = "conflict"    // a conflicting command is in flight for the device
	KindAPI         Kind = "api"         // MDM server returned an error / unexpected response
	KindUnreachable Kind = "unreachable" // MDM server not reachable (network/TLS)
	KindAuth        Kind = "auth"        // MDM API authentication failed
	KindAPNs        Kind = "apns"        // APNs push failed
	KindEnrollment  Kind = "enrollment"  // enrollment missing / checked out / unsupported channel
	KindOffline     Kind = "offline"     // device never checked in before the deadline
	KindRejected    Kind = "rejected"    // device reported Error / CommandFormatError
	KindTimeout     Kind = "timeout"     // device contacted the server but no result before the deadline
	KindUnsupported Kind = "unsupported" // device does not meet requirements (e.g. not supervised)
	KindCancelled   Kind = "cancelled"   // caller cancelled waiting
	KindInternal    Kind = "internal"
)

// Error is a classified error.
type Error struct {
	Kind      Kind
	Msg       string
	CommandID string
	Err       error
}

func (e *Error) Error() string {
	s := string(e.Kind) + ": " + e.Msg
	if e.CommandID != "" {
		s += " (command " + e.CommandID + ")"
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// NewError creates a classified error.
func NewError(kind Kind, msg string, err error) *Error {
	return &Error{Kind: kind, Msg: msg, Err: err}
}

// KindOf returns the classification of err (KindInternal if unclassified).
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindInternal
}

// MaskID shortens identifiers for display and logs: "00008120-001A…E01E".
func MaskID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:8] + "…" + id[len(id)-4:]
}
