//go:build !darwin && !linux

package plugins

import "os"

// statID is unknown here, so fileHash reads every file every time.
func statID(os.FileInfo) string { return "" }
