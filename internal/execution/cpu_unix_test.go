//go:build unix

package execution

import (
	"testing"
	"time"
)

func TestSumGroupCPUReadsBothPSFormats(t *testing.T) {
	out := "  412   0:01.50\n  412 1:02.25\n  999   9:00.00\n 412 01:00:00\n 412 1-00:00:01\n"
	got, err := sumGroupCPU(out, 412)
	if err != nil {
		t.Fatal(err)
	}
	want := 1500*time.Millisecond + 62250*time.Millisecond + time.Hour + 24*time.Hour + time.Second
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := sumGroupCPU(out, 7); err == nil {
		t.Error("a group with no rows should be an error, not zero CPU")
	}
}
