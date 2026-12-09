// Package app is the application layer of the iPhone controller. It orchestrates
// devices and MDM commands through the mdm.Provider interface and never imports a
// concrete provider, storage or UI framework.
package app

import (
	"context"

	"carkey-toolbox/internal/iphone/domain"
)

// DeviceRepository persists registered devices.
type DeviceRepository interface {
	List(ctx context.Context) ([]domain.Device, error)
	Get(ctx context.Context, id string) (*domain.Device, error) // domain KindNotFound if missing
	Save(ctx context.Context, d *domain.Device) error
	Delete(ctx context.Context, id string) error
}

// CommandRepository persists commands (the execution history).
type CommandRepository interface {
	Save(ctx context.Context, c *domain.Command) error
	Get(ctx context.Context, id string) (*domain.Command, error)                 // domain KindNotFound if missing
	List(ctx context.Context, f domain.HistoryFilter) ([]*domain.Command, error) // newest first
	NonTerminal(ctx context.Context) ([]*domain.Command, error)
}

// Publisher publishes lifecycle events (Wails events in the desktop app, nothing in tests).
type Publisher interface {
	Publish(topic string, data any)
}

// Event topics published by the service.
const (
	TopicCommand    = "iphone.command"    // *domain.Command snapshot on every transition
	TopicDevice     = "iphone.device"     // domain.Device snapshot
	TopicDiscovered = "iphone.discovered" // []Discovered
	TopicLate       = "iphone.command.late"
)

// BluetoothController is the automation-facing API.
type BluetoothController interface {
	// Enable submits Bluetooth ON and waits for the device result (or ctx / command deadline).
	Enable(ctx context.Context, deviceID string) error
	// Disable submits Bluetooth OFF and waits for the device result.
	Disable(ctx context.Context, deviceID string) error
	// Status returns what is known from MDM acknowledgements (not a radio measurement).
	Status(ctx context.Context, deviceID string) (domain.BluetoothStatus, error)
}

type nopPublisher struct{}

func (nopPublisher) Publish(string, any) {}
