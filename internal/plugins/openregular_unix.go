//go:build unix

package plugins

import "syscall"

// openFlags keeps opening a FIFO from waiting for a writer that never comes.
const openFlags = syscall.O_NONBLOCK
