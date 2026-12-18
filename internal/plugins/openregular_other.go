//go:build !unix

package plugins

// openFlags: no FIFOs to wait on through a path here.
const openFlags = 0
