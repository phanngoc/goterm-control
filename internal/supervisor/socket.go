package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// The socket: one JSON request per connection, one JSON answer. Only this
// user can reach it (0600 in a 0700 folder); it can start nothing that is not
// already a spec on disk, which the same user wrote.

type request struct {
	Op   string `json:"op"` // list | restart | start | stop | kick
	Name string `json:"name,omitempty"`
}

type response struct {
	OK    bool     `json:"ok"`
	Error string   `json:"error,omitempty"`
	Apps  []Status `json:"apps,omitempty"`
}

// Serve answers the socket until ctx ends. Run must be running too.
func (s *Supervisor) Serve(ctx context.Context) error {
	// The folder may not exist yet: Serve starts beside Run, which makes it.
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	path := SocketPath(s.Dir)
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	go func() { <-ctx.Done(); l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		go s.answer(c)
	}
}

func (s *Supervisor) answer(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	var req request
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&req); err != nil {
		return
	}
	var resp response
	var err error
	switch req.Op {
	case "list":
		resp.Apps = s.List()
	case "restart":
		err = s.Restart(req.Name)
	case "start":
		err = s.SetStopped(req.Name, false)
	case "stop":
		err = s.SetStopped(req.Name, true)
	case "kick":
		s.Kick()
	default:
		err = fmt.Errorf("unknown op %q", req.Op)
	}
	resp.OK = err == nil
	if err != nil {
		resp.Error = err.Error()
	}
	_ = json.NewEncoder(c).Encode(resp)
}

// ErrNotRunning: nothing answers the socket.
var ErrNotRunning = errors.New("the runtime supervisor is not running (bomclaw runtime install)")

// Client talks to the supervisor of a folder.
type Client struct{ Dir string }

func (c Client) call(req request) (response, error) {
	conn, err := net.DialTimeout("unix", SocketPath(c.Dir), 2*time.Second)
	if err != nil {
		return response{}, ErrNotRunning
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return response{}, err
	}
	var resp response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return response{}, err
	}
	if !resp.OK {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

// List asks the supervisor. When it is down, the specs on disk are listed
// with state "unsupervised", so a caller can still show what is defined.
func (c Client) List() ([]Status, error) {
	resp, err := c.call(request{Op: "list"})
	if errors.Is(err, ErrNotRunning) {
		specs, _ := ListSpecs(c.Dir)
		out := make([]Status, 0, len(specs))
		for _, sp := range specs {
			st := Status{Spec: sp, State: "unsupervised"}
			st.OutLog, st.ErrLog = LogPaths(c.Dir, sp.Name)
			st.Env = redactEnv(st.Env)
			out = append(out, st)
		}
		return out, err
	}
	return resp.Apps, err
}

func (c Client) Restart(name string) error {
	_, err := c.call(request{Op: "restart", Name: name})
	return err
}
func (c Client) Start(name string) error {
	_, err := c.call(request{Op: "start", Name: name})
	return err
}
func (c Client) Stop(name string) error {
	_, err := c.call(request{Op: "stop", Name: name})
	return err
}

// Kick asks for a reconcile now; a supervisor that is down will reconcile
// when it starts, so that is not an error worth stopping for.
func (c Client) Kick() { _, _ = c.call(request{Op: "kick"}) }

// Apply writes a spec and has it reconciled now.
func (c Client) Apply(s Spec) error {
	if err := WriteSpec(c.Dir, s); err != nil {
		return err
	}
	c.Kick()
	return nil
}

// Remove deletes a spec; the supervisor stops its process.
func (c Client) Remove(name string) error {
	if err := DeleteSpec(c.Dir, name); err != nil {
		return err
	}
	c.Kick()
	return nil
}
