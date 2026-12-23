//go:build !unix

package coord

import "errors"

func mkfifo(string) error { return errors.New("no FIFOs on this OS") }
