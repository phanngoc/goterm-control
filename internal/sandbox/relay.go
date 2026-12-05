package sandbox

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// Relay runs inside a Linux sandbox: it accepts on a loopback address in the
// sandbox's empty network namespace and forwards each connection to the
// turn's proxy socket, then runs argv and exits with its status. The CLI and
// the tools it starts reach the network only through this.
func Relay(listen, to string, argv []string) int {
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "sandbox-relay: no command")
		return 2
	}
	if err := upLoopback(); err != nil {
		fmt.Fprintf(os.Stderr, "sandbox-relay: loopback: %v\n", err)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandbox-relay: %v\n", err)
		return 1
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				u, err := net.Dial("unix", to)
				if err != nil {
					c.Close()
					return
				}
				go func() { _, _ = io.Copy(u, c); u.Close() }()
				_, _ = io.Copy(c, u)
				c.Close()
			}(c)
		}
	}()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "sandbox-relay: %v\n", err)
		return 127
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err = cmd.Wait()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	if err != nil {
		return 1
	}
	return 0
}
