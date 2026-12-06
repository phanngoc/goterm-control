//go:build windows

package vault

// lockFile is the in-process mutex alone on Windows, where the gateways do
// not share a machine-wide store the way they do on the operator's Mac.
func lockFile(string) (func(), error) { return func() {}, nil }
