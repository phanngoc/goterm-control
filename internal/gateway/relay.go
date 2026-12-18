package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ngocp/goterm-control/internal/auth"
)

// The dashboard in a process of its own.
//
// It used to be served by agent 1's gateway, so every restart of agent 1 — a
// deploy, a model change, the restart button — took the dashboard down with
// it, including the page that was asking for the restart. Most of what the
// dashboard shows does not live in any agent: traces, tasks, rooms, notes,
// schedules and skills are rows in the shared database, which any process can
// read. Those are answered here, and keep working while every agent is down.
//
// What does live in an agent — a chat turn, its sessions and transcripts, its
// status, its credential pool — is relayed to one agent over loopback. The
// relay is per browser socket and passes frames through untouched, so request
// ids, stream events and the agent's broadcasts reach the browser exactly as
// they did when the browser was connected to the agent directly.

// Relay configures a Server that answers some methods itself and forwards the
// rest to an agent's gateway.
type Relay struct {
	// Local answers the methods in DetachedMethods.
	Local MethodHandler

	// Upstream returns the WebSocket address of the agent that answers
	// everything else. Asked on every (re)connect, so an agent that came back
	// on a different port is found again.
	Upstream func() (string, error)

	// Retry is how long to wait between attempts to reach the agent. Zero
	// means two seconds.
	Retry time.Duration
}

// DetachedMethods are answered by the dashboard process from the shared
// database. Anything not listed is forwarded — a method added to the agent
// later reaches the agent without this list having to know about it.
var DetachedMethods = map[string]bool{
	"admin.overview":  true,
	"admin.settings":  true,
	"admin.set_model": true,
	"admin.restart":   true,

	"economics.get":   true,
	"economics.judge": true,

	"traces.list":     true,
	"traces.get":      true,
	"traces.io":       true,
	"traces.session":  true,
	"traces.stats":    true,
	"traces.insights": true,
	"traces.bookmark": true,

	"inbox.list":       true,
	"approvals.list":   true,
	"approvals.decide": true,
	"tasks.list":       true,
	"tasks.get":        true,
	"tasks.create":     true,
	"tasks.cancel":     true,
	"tasks.start":      true,
	"tasks.project":    true,
	"tasks.resume":     true,
	"tasks.restart":    true,
	"tasks.pause":      true,
	"tasks.paused":     true,
	"tasks.unblock":    true,
	"tasks.log":        true,
	"tasks.followup":   true,
	"threads.log":      true,
	"threads.stop":     true,
	"channels.edit":    true,
	"channels.resend":  true,

	"messages.list": true,
	"messages.send": true,

	"channels.list":     true,
	"channels.messages": true,
	"channels.post":     true,
	"channels.files":    true,
	"channels.brief":    true,
	"channels.wiki":     true,
	"channels.create":   true,
	"channels.read":     true,
	"channels.gateways": true,
	"channels.bind":     true,
	"channels.unbind":   true,

	"channels.join":       true,
	"channels.leave":      true,
	"channels.members":    true,
	"channels.add_member": true,
	// Running rooms and the superadmin's pages (channelmanage.go).
	"channels.set_role":      true,
	"channels.set_read_only": true,
	"channels.archive":       true,
	"channels.set_ai_mode":   true,
	"connections.list":       true,
	"connections.create":     true,
	"connections.share":      true,
	"connections.verify":     true,
	"connections.delete":     true,
	"connections.rotate":     true,
	"connections.update":     true,
	"connections.bind":       true,
	"connections.requests":   true,
	"connections.events":     true,
	"email.domain_add":       true,
	"email.domain_check":     true,
	"email.domain_delete":    true,
	"workspace.credits":      true,
	"admin.grant_credits":    true,
	"admin.accounts":         true,
	"admin.account_update":   true,
	"admin.channels":         true,
	"admin.add_to_workspace": true,
	"workspace.plan":         true,
	"admin.workspaces":       true,
	"admin.set_plan":         true,
	"admin.workspace_delete": true,
	"admin.account_delete":   true,
	"burn.get":               true,
	"channels.dm":            true,

	"workspace.get":           true,
	"workspace.members":       true,
	"workspace.update":        true,
	"workspace.invite":        true,
	"workspace.invites":       true,
	"workspace.revoke_invite": true,
	"workspace.set_role":      true,
	"workspace.remove_member": true,
	"workspace.add_agent":     true,
	"workspace.remove_agent":  true,
	"workspaces.list":         true,

	// A workspace's internet policy (network.go), from the shared database.
	"workspace.network":         true,
	"workspace.set_network":     true,
	"workspace.network_dismiss": true,

	"channels.repos":        true,
	"channels.repo_add":     true,
	"channels.repo_primary": true,
	"channels.repo_remove":  true,

	"skills.list":    true,
	"skills.get":     true,
	"skills.install": true,
	"skills.remove":  true,
	"skills.copy":    true,

	"plugins.list": true,
	// The library page; operator only, like plugins.list: it names every
	// agent's workspace and every workspace's projects.
	"plugins.library": true,

	"tokens.list":       true,
	"tokens.usage":      true,
	"tokens.save":       true,
	"tokens.delete":     true,
	"tokens.settings":   true,
	"tokens.verify":     true,
	"tokens.audit":      true,
	"tokens.import_env": true,

	"plugins.files":     true,
	"plugins.set":       true,
	"plugins.config":    true,
	"plugins.install":   true,
	"plugins.update":    true,
	"plugins.uninstall": true,
	"plugins.copy":      true,

	"artifacts.list": true,
	"artifacts.get":  true,

	"notes.list": true,
	"notes.add":  true,

	"schedules.list":   true,
	"schedules.query":  true,
	"schedules.get":    true,
	"schedules.runs":   true,
	"schedules.create": true,
	"schedules.toggle": true,
	"schedules.delete": true,
	"schedules.run":    true,

	"preview.status": true,
	"preview.start":  true,
	"preview.stop":   true,
	"preview.logs":   true,

	"env.status":         true,
	"env.deploy":         true,
	"env.logs":           true,
	"env.history":        true,
	"env.rollback":       true,
	"env.cancel":         true,
	"env.vars":           true,
	"env.setvar":         true,
	"env.unsetvar":       true,
	"env.backups":        true,
	"env.backup":         true,
	"env.github":         true,
	"env.requestvar":     true,
	"env.generatevar":    true,
	"env.decideproposal": true,
	"env.applyvars":      true,
	"env.policy":         true,

	"cloud.status": true,

	"secrets.list":   true,
	"secrets.set":    true,
	"secrets.unset":  true,
	"secrets.verify": true,

	// The machine itself, answered here so it keeps working while the agents
	// it restarts are down.
	"infra.snapshot": true,
	"infra.action":   true,
	"infra.logs":     true,
	// Alerts and every workspace's credit, the Infra page's overview.
	"infra.alerts":    true,
	"infra.alert_ack": true,
	"infra.credits":   true,
}

// SetRelay turns this server into a dashboard server. Call before Start.
func (s *Server) SetRelay(r *Relay) { s.relay = r }

// serveRelay is handleWS's read loop for a dashboard server.
func (s *Server) serveRelay(conn *websocket.Conn, r *http.Request, writeMu *sync.Mutex, who *auth.Identity) {
	ctx, cancel := context.WithCancel(auth.WithIdentity(context.Background(), who))
	defer cancel()

	writeRaw := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(websocket.TextMessage, b)
	}
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteJSON(v)
	}

	// The browser's login cookie is carried upstream. Both processes read the
	// same user store, so the agent accepts the session the dashboard already
	// checked, and no second credential exists.
	hdr := http.Header{}
	if c := r.Header.Get("Cookie"); c != "" {
		hdr.Set("Cookie", c)
	}
	// Only the operator's browser is linked to an agent. A workspace member's
	// calls are all answered here (Authorize refuses the rest), and the agent's
	// broadcasts — the owner's own Telegram turns — are not theirs to see.
	operator := who == nil || who.PlatformAdmin
	up := &upstreamLink{relay: s.relay, header: hdr, pending: map[string]bool{}}
	if operator {
		go up.run(ctx, writeRaw, writeJSON)
	}

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var req Request
		if err := json.Unmarshal(msg, &req); err != nil {
			continue
		}
		now, ok := s.currentIdentity(r)
		if !ok {
			_ = writeJSON(Response{ID: req.ID, Error: &RPCError{Code: 401, Message: "unauthorized: sign in again"}})
			return
		}
		// A socket opened by the operator stays the operator's; one opened by a
		// member must not become an operator's by a later role change without
		// a reconnect (the upstream link was decided at the handshake).
		if now != nil && !operator && now.PlatformAdmin {
			now.PlatformAdmin = false
		}
		if err := Authorize(s.deps(), now, req.Method, req.Params); err != nil {
			_ = writeJSON(Response{ID: req.ID, Error: &RPCError{Code: 403, Message: err.Error()}})
			continue
		}
		if DetachedMethods[req.Method] {
			reqCtx := auth.WithIdentity(ctx, now)
			go func(req Request) {
				result, err := s.relay.Local(reqCtx, req.Method, req.Params)
				resp := Response{ID: req.ID, Result: result}
				if err != nil {
					resp = Response{ID: req.ID, Error: &RPCError{Code: -1, Message: err.Error()}}
				}
				if err := writeJSON(resp); err != nil {
					log.Printf("dashboard: write error: %v", err)
				}
			}(req)
			continue
		}
		if err := up.send(req.ID, msg); err != nil {
			_ = writeJSON(Response{ID: req.ID, Error: &RPCError{Code: -1, Message: err.Error()}})
		}
	}
}

// upstreamLink is one browser socket's connection to the agent.
type upstreamLink struct {
	relay  *Relay
	header http.Header

	mu      sync.Mutex
	conn    *websocket.Conn
	lastErr error
	// pending holds ids forwarded and not yet answered, so a request caught
	// by the agent going away is answered with that, instead of leaving a
	// spinner waiting for a reply that died with the process.
	pending map[string]bool
}

func (u *upstreamLink) send(id string, msg []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn == nil {
		if u.lastErr != nil {
			return fmt.Errorf("agent not reachable: %v", u.lastErr)
		}
		return fmt.Errorf("agent not reachable yet")
	}
	if id != "" {
		u.pending[id] = true
	}
	if err := u.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
		delete(u.pending, id)
		return fmt.Errorf("agent not reachable: %v", err)
	}
	return nil
}

// run keeps the link up for as long as the browser socket lives, relaying
// every frame the agent sends. A restart of the agent is a gap, not an end.
func (u *upstreamLink) run(ctx context.Context, writeRaw func([]byte) error, writeJSON func(any) error) {
	retry := u.relay.Retry
	if retry <= 0 {
		retry = 2 * time.Second
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	for ctx.Err() == nil {
		c, err := u.dial(ctx, &dialer)
		if err != nil {
			u.mu.Lock()
			u.lastErr = err
			u.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
			continue
		}

		u.mu.Lock()
		u.conn, u.lastErr = c, nil
		u.mu.Unlock()

		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				c.Close()
			case <-done:
			}
		}()
		err = u.pump(c, writeRaw)
		close(done)
		c.Close()

		u.mu.Lock()
		u.conn, u.lastErr = nil, err
		lost := u.pending
		u.pending = map[string]bool{}
		u.mu.Unlock()
		for id := range lost {
			_ = writeJSON(Response{ID: id, Error: &RPCError{Code: -1, Message: fmt.Sprintf("agent connection dropped: %v", err)}})
		}
	}
}

func (u *upstreamLink) dial(ctx context.Context, d *websocket.Dialer) (*websocket.Conn, error) {
	addr, err := u.relay.Upstream()
	if err != nil {
		return nil, err
	}
	c, resp, err := d.DialContext(ctx, addr, u.header)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("%s: HTTP %d", addr, resp.StatusCode)
		}
		return nil, err
	}
	return c, nil
}

// pump copies frames from the agent to the browser until the agent goes away.
func (u *upstreamLink) pump(c *websocket.Conn, writeRaw func([]byte) error) error {
	for {
		_, msg, err := c.ReadMessage()
		if err != nil {
			return err
		}
		// A final answer carries the id and no type; stream events carry both.
		var head struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if json.Unmarshal(msg, &head) == nil && head.ID != "" && head.Type == "" {
			u.mu.Lock()
			delete(u.pending, head.ID)
			u.mu.Unlock()
		}
		if err := writeRaw(msg); err != nil {
			return err
		}
	}
}
