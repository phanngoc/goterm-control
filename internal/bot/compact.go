package bot

import (
	"context"
	"fmt"
	"log"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/session"
	"github.com/ngocp/goterm-control/internal/trace"
)

// CompactSession compacts the CLI conversation sess points at, while nobody is
// using it (gateway/idlecompact.go decides when). It runs on a session of its
// own: sess may have a turn a moment from now, and that turn's usage, process
// and steering must not be mixed up with this.
//
// The trace is recorded under sess's id, so the conversation's history shows
// where its earlier turns became a summary, and what that cost.
func (h *Handler) CompactSession(ctx context.Context, sess *session.Session, modelID, channelID string) (chat.Compaction, error) {
	compacter, ok := h.llm.(chat.Compacter)
	if !ok {
		return chat.Compaction{}, fmt.Errorf("compact: %s cannot compact on request", h.llm.Name())
	}
	if h.goalRunningOn(sess.ID) {
		return chat.Compaction{}, chat.ErrSessionBusy
	}
	run := session.New(sess.ChatID)
	run.ID = "compact_" + sess.ID
	run.SetSessionID(sess.GetSessionID())
	run.SetProvider(sess.GetProvider())
	run.SetAccount(sess.GetAccount())
	run.SetWorkspace(sess.GetWorkspace())

	tag := ""
	if channelID != "" {
		tag = "channel:" + channelID
	}
	span := h.trace.StartTrace(coord.CompactRun, coord.RunTypeMemory, trace.Meta{
		SessionID: sess.ID, ChatID: sess.ChatID, Model: modelID, Provider: h.llm.Name(),
		Tags: trace.Tags("idle-compact", tag), ChannelID: channelID,
	})
	span.SetInputs("/compact")
	got, err := compacter.Compact(ctx, run, modelID, h.NewSessionContext(run), chat.StreamCallbacks{})
	in, out := run.Tokens()
	cr, cw, cost := run.Usage()
	span.SetUsage(coord.Usage{CacheRead: cr, CacheWrite: cw, CostUSD: cost, Context: got.After})
	note := ""
	if err == nil {
		note = fmt.Sprintf("%d → %d tokens", got.Before, got.After)
	}
	span.EndWithTokens(note, err, in, out)
	if err != nil {
		return got, err
	}
	// The live session, when there is one, learns its new size.
	if live := h.sessions.GetByID(sess.ID); live != nil && live.GetSessionID() == sess.GetSessionID() {
		live.SetLastContextTokens(got.After)
	}
	log.Printf("compact: %s: %d → %d tokens, $%.3f", sess.ID, got.Before, got.After, cost)
	return got, nil
}
