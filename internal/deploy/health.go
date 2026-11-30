package deploy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The health gate: a publish is not "done" when the provider accepts the
// upload, it is done when the live URL answers. Until this existed a deploy
// that built fine and served a blank page was announced as a success.

// HealthClient makes the checks; a var for tests.
var HealthClient = &http.Client{
	Timeout: 10 * time.Second,
	// A redirect is an answer; following it to a login page on another host
	// would judge the wrong site.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// HealthInterval is the pause between attempts; a var for tests.
var HealthInterval = 3 * time.Second

// Probe asks the live URL once. Nil means healthy.
func Probe(ctx context.Context, base string, h *Health) error {
	if h == nil {
		h = &Health{}
	}
	path := h.Path
	if path == "" {
		path = "/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "bomclaw-health/1")
	// Ask past any cache: the question is what the origin serves now.
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := HealthClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if h.Status != 0 {
		if resp.StatusCode != h.Status {
			return fmt.Errorf("answered %d, want %d", resp.StatusCode, h.Status)
		}
	} else if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	if h.Contains != "" {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if !strings.Contains(string(b), h.Contains) {
			return fmt.Errorf("answered %d, but the page does not contain %q", resp.StatusCode, h.Contains)
		}
	}
	return nil
}

// WaitHealthy probes until the URL is healthy or its time is up, logging the
// wait. The returned string is one line for the ledger.
func WaitHealthy(ctx context.Context, base string, h *Health, log io.Writer) (string, error) {
	if h == nil {
		return "", nil
	}
	limit := time.Duration(h.Timeout) * time.Second
	if limit <= 0 {
		limit = 60 * time.Second
	}
	path := h.Path
	if path == "" {
		path = "/"
	}
	fmt.Fprintf(log, "▸ health: GET %s%s (up to %s)\n", strings.TrimRight(base, "/"), path, limit)
	start := time.Now()
	var last error
	for n := 1; ; n++ {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		last = Probe(pctx, base, h)
		cancel()
		if last == nil {
			took := time.Since(start).Round(100 * time.Millisecond)
			fmt.Fprintf(log, "▸ health: ok after %s (%d attempt(s))\n", took, n)
			return fmt.Sprintf("ok · %s", took), nil
		}
		if time.Since(start)+HealthInterval > limit {
			break
		}
		select {
		case <-ctx.Done():
			return "cancelled", ctx.Err()
		case <-time.After(HealthInterval):
		}
	}
	fmt.Fprintf(log, "✗ health: %v\n", last)
	return "failed · " + last.Error(), fmt.Errorf("health check failed: %w", last)
}
