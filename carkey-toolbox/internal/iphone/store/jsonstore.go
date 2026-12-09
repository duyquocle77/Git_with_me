// Package store implements the device and command repositories as JSON files.
// Writes are atomic (temp file + rename). Intended for the M0/M1 desktop app; the
// repositories are interfaces in the application layer so SQLite can replace this later.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"carkey-toolbox/internal/iphone/domain"
)

// MaxCommands caps the persisted history (oldest finished commands are dropped first).
const MaxCommands = 20000

// Store holds both repositories backed by files in Dir.
type Store struct {
	dir      string
	mu       sync.Mutex
	devices  map[string]domain.Device
	commands map[string]*domain.Command
}

// Open loads (or creates) the store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, devices: map[string]domain.Device{}, commands: map[string]*domain.Command{}}
	var devs []domain.Device
	if err := readJSON(filepath.Join(dir, "devices.json"), &devs); err != nil {
		return nil, err
	}
	for _, d := range devs {
		s.devices[d.ID] = d
	}
	var cmds []*domain.Command
	if err := readJSON(filepath.Join(dir, "commands.json"), &cmds); err != nil {
		return nil, err
	}
	for _, c := range cmds {
		s.commands[c.ID] = c
	}
	return s, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s is corrupt: %w", filepath.Base(path), err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Devices returns the device repository view.
func (s *Store) Devices() *DeviceRepo { return &DeviceRepo{s} }

// Commands returns the command repository view.
func (s *Store) Commands() *CommandRepo { return &CommandRepo{s} }

// DeviceRepo implements app.DeviceRepository.
type DeviceRepo struct{ s *Store }

func (r *DeviceRepo) List(context.Context) ([]domain.Device, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	out := make([]domain.Device, 0, len(r.s.devices))
	for _, d := range r.s.devices {
		out = append(out, d)
	}
	return out, nil
}

func (r *DeviceRepo) Get(_ context.Context, id string) (*domain.Device, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	d, ok := r.s.devices[id]
	if !ok {
		return nil, domain.NewError(domain.KindNotFound, "unknown device "+id, nil)
	}
	return &d, nil
}

func (r *DeviceRepo) Save(_ context.Context, d *domain.Device) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.devices[d.ID] = *d
	return r.s.flushDevicesLocked()
}

func (r *DeviceRepo) Delete(_ context.Context, id string) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if _, ok := r.s.devices[id]; !ok {
		return domain.NewError(domain.KindNotFound, "unknown device "+id, nil)
	}
	delete(r.s.devices, id)
	return r.s.flushDevicesLocked()
}

func (s *Store) flushDevicesLocked() error {
	list := make([]domain.Device, 0, len(s.devices))
	for _, d := range s.devices {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return writeJSON(filepath.Join(s.dir, "devices.json"), list)
}

// CommandRepo implements app.CommandRepository.
type CommandRepo struct{ s *Store }

func (r *CommandRepo) Save(_ context.Context, c *domain.Command) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.commands[c.ID] = c.Clone()
	return r.s.flushCommandsLocked()
}

func (r *CommandRepo) Get(_ context.Context, id string) (*domain.Command, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	c, ok := r.s.commands[id]
	if !ok {
		return nil, domain.NewError(domain.KindNotFound, "unknown command "+id, nil)
	}
	return c.Clone(), nil
}

func (r *CommandRepo) List(_ context.Context, f domain.HistoryFilter) ([]*domain.Command, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	out := []*domain.Command{}
	for _, c := range r.s.commands {
		if f.Match(c) {
			out = append(out, c.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (r *CommandRepo) NonTerminal(context.Context) ([]*domain.Command, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []*domain.Command
	for _, c := range r.s.commands {
		if !c.State.Terminal() {
			out = append(out, c.Clone())
		}
	}
	return out, nil
}

func (s *Store) flushCommandsLocked() error {
	list := make([]*domain.Command, 0, len(s.commands))
	for _, c := range s.commands {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	if len(list) > MaxCommands {
		drop := len(list) - MaxCommands
		kept := list[:0]
		for _, c := range list {
			if drop > 0 && c.State.Terminal() {
				delete(s.commands, c.ID)
				drop--
				continue
			}
			kept = append(kept, c)
		}
		list = kept
	}
	return writeJSON(filepath.Join(s.dir, "commands.json"), list)
}
