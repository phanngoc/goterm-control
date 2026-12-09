//go:build !unix

package sandbox

func owner(string) int { return -1 }
