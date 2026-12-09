//go:build !darwin && !linux

package coord

func memTotal() uint64 { return 0 }
