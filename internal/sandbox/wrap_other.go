//go:build !linux && !darwin

package sandbox

import "errors"

func supported() error {
	return errors.New("sandbox: only Linux (bubblewrap) and macOS (sandbox-exec)")
}

func (m *Manager) wrap(t turn) (*Prepared, error) { return nil, supported() }
