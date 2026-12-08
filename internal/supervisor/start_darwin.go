package supervisor

import "golang.org/x/sys/unix"

// startTime is when pid started, in microseconds since the epoch: with the
// pid, the identity of a process. A pid alone is reused; adopting a stranger
// that happens to hold an old app's pid would hand it to the app's restarts.
func startTime(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	tv := kp.Proc.P_starttime
	return int64(tv.Sec)*1e6 + int64(tv.Usec), nil
}
