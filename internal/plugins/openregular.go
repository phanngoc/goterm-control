package plugins

import (
	"fmt"
	"io"
	"os"
)

// openRegular opens path for reading only if it is a regular file, judged
// on the file actually opened: a stat before the open can be overtaken by
// the file turning into a FIFO, which a plain open would wait on forever.
// The open itself does not block (openFlags), so a FIFO comes back at once
// and is refused here. (#400 brings the same guard as package within for
// what Load reads; this one serves the fingerprint and the trace.)
func openRegular(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, info, fmt.Errorf("%s is not a regular file (%s)", path, info.Mode().Type())
	}
	return f, info, nil
}

// readRegular reads at most max bytes of a regular file; more says so
// (truncated), without reading the rest.
func readRegular(path string, max int64) (data []byte, truncated bool, err error) {
	f, _, err := openRegular(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > max {
		return data[:max], true, nil
	}
	return data, false, nil
}
