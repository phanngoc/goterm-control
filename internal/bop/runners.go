package bop

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// Built-in runners: the ones that need nothing outside this package. The
// gateway registers the runners that reach its infrastructure (deploy, infra).

func init() {
	RegisterRunner("http", httpRunner)
	RegisterRunner("transition", transitionRunner)
}

// httpRunner is a health check: GET with.url until it answers with.expect
// (default: any 2xx/3xx), retrying with.retries times (default 5) every
// with.interval (default 3s). Outputs: status.
func httpRunner(ctx context.Context, c RunnerCall) (map[string]any, error) {
	url, _ := c.With["url"].(string)
	if url == "" {
		return nil, fmt.Errorf("http: with.url is required")
	}
	expect := 0
	if f, err := toFloat(c.With["expect"]); err == nil {
		expect = int(f)
	}
	retries := 5
	if f, err := toFloat(c.With["retries"]); err == nil && f >= 0 && f <= 60 {
		retries = int(f)
	}
	interval := 3 * time.Second
	if s, ok := c.With["interval"].(string); ok {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			interval = d
		}
	}
	client := &http.Client{Timeout: 15 * time.Second}
	var last error
	for i := 0; i <= retries; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(interval):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, fmt.Errorf("http: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			last = err
			fmt.Fprintf(c.Log, "attempt %d: %v\n", i+1, err)
			continue
		}
		resp.Body.Close()
		fmt.Fprintf(c.Log, "attempt %d: GET %s → %d\n", i+1, url, resp.StatusCode)
		ok := resp.StatusCode >= 200 && resp.StatusCode < 400
		if expect != 0 {
			ok = resp.StatusCode == expect
		}
		if ok {
			return map[string]any{"status": resp.StatusCode}, nil
		}
		last = fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil, fmt.Errorf("http: %s did not become healthy: %v", url, last)
}

// transitionRunner moves another record through its workflow:
// with.record (default: the run's record), with.transition, with.input.
func transitionRunner(ctx context.Context, c RunnerCall) (map[string]any, error) {
	id, _ := c.With["record"].(string)
	if id == "" {
		id = c.Record
	}
	key, _ := c.With["transition"].(string)
	input, _ := c.With["input"].(map[string]any)
	a := Actor{Workspace: c.Workspace, Kind: "system", ID: "pipeline:" + c.Pipeline}
	r, err := c.Store.Transition(a, TransitionRequest{Record: id, Transition: key, Input: input})
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(c.Log, "%s → %v\n", id, r.Data)
	return map[string]any{"record": r.ID}, nil
}
