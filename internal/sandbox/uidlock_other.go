//go:build !unix

package sandbox

// lockFile: only Unix switches users (sandbox.uid_base), so there is nothing
// to share a lock with.
func lockFile(string) (func(), error) { return func() {}, nil }
