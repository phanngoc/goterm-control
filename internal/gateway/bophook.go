package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/ngocp/goterm-control/internal/bop"
)

// BOPHookPrefix is where inbound business webhooks are received:
// POST /bop/hooks/<hook id> with the hook's secret. No login — the secret is
// the credential, exactly like GitHub's or Stripe's webhooks. Served by the
// dashboard process, which holds bop.db.
const BOPHookPrefix = "/bop/hooks/"

const maxHookBody = 64 << 10

// BOPHookHandler turns a POST (JSON, or a plain HTML form) into a record.
func BOPHookHandler(deps Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reply := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			reply(http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
			return
		}
		if deps.BOP == nil {
			reply(http.StatusServiceUnavailable, map[string]string{"error": "business platform not available"})
			return
		}
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, BOPHookPrefix), "/")
		secret := r.Header.Get("X-Bop-Secret")
		if secret == "" {
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				secret = strings.TrimPrefix(h, "Bearer ")
			}
		}
		if secret == "" {
			secret = r.URL.Query().Get("secret")
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody+1))
		if err != nil || len(body) > maxHookBody {
			reply(http.StatusRequestEntityTooLarge, map[string]string{"error": "body larger than 64 KB"})
			return
		}
		payload := map[string]any{}
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			if err := r.ParseMultipartForm(maxHookBody); err != nil && !errors.Is(err, http.ErrNotMultipart) {
				reply(http.StatusBadRequest, map[string]string{"error": "bad form: " + err.Error()})
				return
			}
			for k, v := range r.PostForm {
				if k == "secret" {
					if secret == "" && len(v) > 0 {
						secret = v[0]
					}
					continue
				}
				if len(v) > 0 {
					payload[k] = strings.Join(v, ";")
				}
			}
		} else if err := json.Unmarshal(body, &payload); err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": "body must be a JSON object"})
			return
		}
		res, err := deps.BOP.ReceiveHook(id, secret, payload)
		switch {
		case errors.Is(err, bop.ErrNotFound):
			reply(http.StatusNotFound, map[string]string{"error": "not found"})
		case errors.Is(err, bop.ErrForbidden):
			reply(http.StatusForbidden, map[string]string{"error": err.Error()})
		case errors.Is(err, bop.ErrInvalid), errors.Is(err, bop.ErrConflict):
			reply(http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		case err != nil:
			reply(http.StatusInternalServerError, map[string]string{"error": "internal error"})
		case res.Created:
			reply(http.StatusCreated, res)
		default:
			reply(http.StatusOK, res)
		}
	}
}
