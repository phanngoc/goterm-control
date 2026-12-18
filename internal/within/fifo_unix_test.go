//go:build unix

package within

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO in a plugin folder must not hang whoever reads the folder: no
// writer ever comes.
func TestFIFOIsRefusedWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "p.md"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := ReadFile(dir, "p.md", 0)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotFile) {
			t.Errorf("FIFO: %v, want ErrNotFile", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}
}

// A file the reader may not open is unreadable, not outside: the error says
// so, and names the file as asked for.
func TestUnreadableIsNotOutside(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.md"), []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	_, _, err := ReadFile(dir, "p.md", 0)
	if err == nil || errors.Is(err, ErrOutside) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("unreadable: %v, want a permission error", err)
	}
}
