//go:build !linux

package sandbox

func upLoopback() error { return nil }
