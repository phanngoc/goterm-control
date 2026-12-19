//go:build !unix

package within

// nonblock is nothing where there are no FIFOs to block on.
const nonblock = 0
