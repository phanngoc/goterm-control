package claude

import (
	"context"
	"errors"
	"fmt"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// compactCommand is the CLI's own compaction, the same one it runs by itself
// when a conversation outgrows the model.
const compactCommand = "/compact"

// Compact has the CLI compact sess's conversation now; see chat.Compacter.
//
// It is launched exactly as a turn is — same system prompt, memory, plugins
// and tools. The conversation is read from the provider's cache only when the
// request begins with the same bytes, and the CLI renders the compacted
// conversation's system prompt from this launch.
func (c *Client) Compact(ctx context.Context, sess *session.Session, modelID, memoryContext string, cb StreamCallbacks) (chat.Compaction, error) {
	id := sess.GetSessionID()
	if id == "" {
		return chat.Compaction{}, errors.New("compact: the session has no conversation")
	}
	done, ok := gate.tryCompact(id)
	if !ok {
		return chat.Compaction{}, chat.ErrSessionBusy
	}
	defer done()
	acct, err := c.account(sess)
	if err != nil {
		return chat.Compaction{}, err
	}
	before := sess.Compactions()
	err = c.sendOnce(ctx, sess, modelID, compactCommand, memoryContext, cb, acct, nil, true)
	c.recordOutcome(acct, err)
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return chat.Compaction{}, err
	}
	n, last := sess.Compactions(), sess.LastCompaction()
	if n == before {
		return chat.Compaction{}, fmt.Errorf("compact: the CLI reported no compaction")
	}
	return last, nil
}
