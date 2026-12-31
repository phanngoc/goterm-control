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
	"github.com/ngocp/goterm-control/internal/selfinfo"
)

// Server is a WebSocket JSON-RPC server for remote control of the agent.
// StreamSendHandler handles streaming "send" requests, emitting partial events.
type StreamSendHandler func(ctx context.Context, req Request, emit func(StreamEvent))

type Server struct {
	addr          string
	dashboardDir  string
	handler       MethodHandler
	streamHandler StreamSendHandler
	auth          *auth.Manager // nil-safe; enforces dashboard auth when enabled
	upgrader      websocket.Upgrader
	httpSrv       *http.Server
	startedAt     time.Time
	extra         map[string]http.HandlerFunc // routes added with Handle before Start
	wrap          func(http.Handler) http.Handler
	relay         *Relay // set on a dashboard server; see relay.go
	authzDeps     Deps   // what Authorize reads room membership from
	mu            sync.Mutex
	// clients maps each open dashboard socket to its write mutex — gorilla
	// forbids concurrent writes, and Broadcast writes from outside the
	// connection's own goroutine.
	clients map[*websocket.Conn]*sync.Mutex
}

// MethodHandler processes RPC method calls.
type MethodHandler func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)

func NewServer(addr string, handler MethodHandler, streamHandler StreamSendHandler, dashboardDir string, authMgr *auth.Manager) *Server {
	return &Server{
		addr:          addr,
		dashboardDir:  dashboardDir,
		handler:       handler,
		streamHandler: streamHandler,
		auth:          authMgr,
		upgrader: websocket.Upgrader{
			// Same-host, localhost, and the configured public host only —
			// blocks cross-site WebSocket hijacking from arbitrary origins.
			CheckOrigin: authMgr.CheckOrigin,
		},
		clients: make(map[*websocket.Conn]*sync.Mutex),
	}
}

// SetAuthzDeps gives the server the shared database Authorize checks a
// signed-in member's calls against. Without it a member is refused every call
// that needs a room check — the safe failure.
func (s *Server) SetAuthzDeps(d Deps) { s.authzDeps = d }

func (s *Server) deps() Deps { return s.authzDeps }

// currentIdentity re-reads the session behind a socket. ok is false when auth
// is on and the session no longer resolves.
func (s *Server) currentIdentity(r *http.Request) (*auth.Identity, bool) {
	if !s.auth.Enabled() {
		return nil, true
	}
	id := s.auth.IdentityFromRequest(r)
	return id, id != nil
}

// Broadcast sends one frame to every connected dashboard client.
//
// A conversation can move on a channel the browser is not part of — a Telegram
// turn, a task an agent claimed — and nothing else would tell an open dashboard
// showing that session to refresh. A client whose write fails is left to its
// own read loop to notice and drop; a slow or dead socket must not stall the
// others, so each write holds only that client's mutex.
func (s *Server) Broadcast(v any) {
	s.mu.Lock()
	targets := make(map[*websocket.Conn]*sync.Mutex, len(s.clients))
	for c, mu := range s.clients {
		targets[c] = mu
	}
	s.mu.Unlock()

	for c, mu := range targets {
		mu.Lock()
		_ = c.WriteJSON(v)
		mu.Unlock()
	}
}

// Wrap puts a handler in front of every route. Call it before Start.
func (s *Server) Wrap(f func(http.Handler) http.Handler) { s.wrap = f }

// Handle registers an additional HTTP route. It must be called before Start;
// the pattern follows http.ServeMux rules and wins over the dashboard's "/"
// catch-all by being longer.
func (s *Server) Handle(pattern string, h http.HandlerFunc) {
	if s.extra == nil {
		s.extra = make(map[string]http.HandlerFunc)
	}
	s.extra[pattern] = h
}

// Start begins listening for WebSocket + HTTP connections.
func (s *Server) Start(ctx context.Context) error {
	s.startedAt = time.Now()

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	for pattern, h := range s.extra {
		mux.HandleFunc(pattern, h)
	}
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"status":"ok","uptime":"%s"}`, time.Since(s.startedAt).Round(time.Second))
	})
	// What this process runs, for others on this machine (internal/selfinfo).
	mux.HandleFunc(selfinfo.Path, selfinfo.Handler(auth.IsLocalDirect))
	// Dashboard auth endpoints (username/password → session cookie).
	// Accounts: login, signup, invites, workspace switch — see internal/auth.
	if s.auth != nil {
		s.auth.Routes(mux)
	}

	// Plain HTTP mirror of the "status" RPC method — lets simple pollers
	// (menu bar tray) avoid the WebSocket handshake. Requires a login
	// session when auth is enabled, except for direct loopback clients
	// (the tray); tunnel traffic always carries forwarding headers.
	// A dashboard server is no agent and has no status of its own to report.
	if s.relay == nil {
		mux.HandleFunc("/api/status", s.auth.RequireAuthExceptLocal(func(w http.ResponseWriter, r *http.Request) {
			res, err := s.handler(r.Context(), "status", nil)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(res)
		}))
	}

	// The price list is public: the landing page and anyone deciding read it.
	mux.HandleFunc("/api/plans", HandlePlans)

	if s.dashboardDir != "" {
		// Landing at /, the dashboard under /app, old addresses redirected
		// (site.go).
		mux.Handle("/", SiteHandler(s.dashboardDir))
		log.Printf("gateway: serving the site and the dashboard (%s) under %s", s.dashboardDir, AppPrefix)
	}

	var root http.Handler = mux
	if s.wrap != nil {
		root = s.wrap(mux)
	}
	s.httpSrv = &http.Server{Addr: s.addr, Handler: root}

	log.Printf("gateway: listening on %s", s.addr)

	go func() {
		<-ctx.Done()
		s.httpSrv.Close()
	}()

	err := s.httpSrv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (s *Server) Uptime() time.Duration {
	return time.Since(s.startedAt)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// Resolve the login session BEFORE upgrading; browsers send cookies on
	// the WS handshake.
	var who *auth.Identity
	if s.auth.Enabled() {
		if who = s.auth.IdentityFromRequest(r); who == nil {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("gateway: ws upgrade failed: %v", err)
		return
	}

	// Write mutex — gorilla websocket doesn't allow concurrent writes. Shared
	// with Broadcast through the clients map.
	writeMu := &sync.Mutex{}

	s.mu.Lock()
	s.clients[conn] = writeMu
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.clients, conn)
		s.mu.Unlock()
		conn.Close()
	}()

	log.Printf("gateway: client connected from %s", r.RemoteAddr)

	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteJSON(v)
	}

	// Keep-alive: send ping every 30s so connection doesn't drop
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			writeMu.Lock()
			err := conn.WriteMessage(websocket.PingMessage, nil)
			writeMu.Unlock()
			if err != nil {
				return
			}
		}
	}()

	if s.relay != nil {
		s.serveRelay(conn, r, writeMu, who)
		log.Printf("gateway: client disconnected")
		return
	}

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			break
		}

		var req Request
		if err := json.Unmarshal(msg, &req); err != nil {
			continue
		}
		// Who is asking is read again for every call, not fixed at the
		// handshake: a logout, a password change or a removal from the
		// workspace must end access on an open socket too.
		who, ok := s.currentIdentity(r)
		if !ok {
			writeJSON(Response{ID: req.ID, Error: &RPCError{Code: 401, Message: "unauthorized: sign in again"}})
			break
		}

		// Handle requests async so long-running sends don't block the read loop
		go func(req Request, who *auth.Identity) {
			ctx := auth.WithIdentity(context.Background(), who)
			if err := Authorize(s.deps(), who, req.Method, req.Params); err != nil {
				writeJSON(Response{ID: req.ID, Error: &RPCError{Code: 403, Message: err.Error()}})
				return
			}

			// For "send", use streaming handler that sends partial events
			if req.Method == "send" && s.streamHandler != nil {
				s.streamHandler(ctx, req, func(ev StreamEvent) {
					ev.ID = req.ID
					if ev.Type == "response" {
						// Final response — send as proper Response
						writeJSON(Response{
							ID:     req.ID,
							Result: json.RawMessage(ev.Data),
						})
					} else {
						writeJSON(ev)
					}
				})
				return
			}

			result, err := s.handler(ctx, req.Method, req.Params)

			var resp Response
			resp.ID = req.ID
			if err != nil {
				resp.Error = &RPCError{Code: -1, Message: err.Error()}
			} else {
				resp.Result = result
			}

			if err := writeJSON(resp); err != nil {
				log.Printf("gateway: write error: %v", err)
			}
		}(req, who)
	}

	log.Printf("gateway: client disconnected")
}
