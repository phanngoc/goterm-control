//go:build unix

package within

import "syscall"

// nonblock keeps opening a FIFO from waiting for a writer that never comes.
const nonblock = syscall.O_NONBLOCK
