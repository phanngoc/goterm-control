package mcpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
)

// ServeHTTP answers MCP over Streamable HTTP, the transport an agent's CLI
// uses for a server of "type": "http": one JSON-RPC message per POST,
// answered with one JSON response. Notifications get 202. No server-sent
// events — every tool here answers in one piece — and no session state, so
// GET (the optional event stream) is refused with 405.
//
// The same tools as Serve, so a server run over stdio on the operator's
// machine and one served by the gateway to a sandboxed customer turn behave
// identically. Tool calls are serialised per Server, as on stdio.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "MCP over HTTP: POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.httpMu().Lock()
	res, rerr := s.handle(r.Context(), req)
	s.httpMu().Unlock()
	writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: res, Error: rerr})
}

var serverLocks sync.Map // *Server → *sync.Mutex

func (s *Server) httpMu() *sync.Mutex {
	v, _ := serverLocks.LoadOrStore(s, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
