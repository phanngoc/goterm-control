package bot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/ngocp/goterm-control/internal/coord"
)

// A command waiting for a yes says so on Telegram, and the yes can be given
// there: reply "ok" to the notice and the command may run once; reply with
// anything else and that is the reason it may not. Same shape as a task's
// "needs you" notice (taskreply.go), for the same reason — the one natural
// move on a phone is to reply.

func approvalNoticeKey(agentID string, tgMessageID int) string {
	return "tg_approval_notice:" + agentID + ":" + strconv.Itoa(tgMessageID)
}

// approvalPoll is how often the gateway looks for requests its agent filed.
// The gate also rings the doorbell when it files one; this is the floor.
const approvalPoll = 10 * time.Second

// WatchApprovals tells the owner about approval requests this agent files,
// until ctx ends. The gate runs inside the agent's CLI and has no bot; the
// gateway that owns the agent's bot is the one that can reach a phone.
func (b *Bot) WatchApprovals(ctx context.Context) {
	if b == nil || b.handler == nil || b.handler.coord == nil || b.handler.agentID == "" {
		return
	}
	go func() {
		t := time.NewTicker(approvalPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				b.announceApprovals()
			}
		}
	}()
}

// PokeApprovals looks for new requests now rather than at the next tick.
func (b *Bot) PokeApprovals() {
	if b != nil && b.handler != nil && b.handler.coord != nil {
		go b.announceApprovals()
	}
}

func (b *Bot) announceApprovals() {
	h := b.handler
	fresh, err := h.coord.UnannouncedApprovals(h.agentID, time.Now())
	if err != nil {
		log.Printf("approvals: %v", err)
		return
	}
	for _, a := range fresh {
		text := fmt.Sprintf("🔐 *%s xin duyệt* — %s\n`%s`\n\n↩️ *Reply* `ok` để cho chạy một lần. Reply bất kỳ nội dung nào khác là từ chối, và đó là lý do agent được báo.",
			a.AgentID, a.Rule, strings.ReplaceAll(a.Command, "`", "'"))
		for _, id := range b.cfg.Security.AllowedUserIDs {
			sent, err := h.sendTextErr(id, text)
			if err != nil {
				log.Printf("approvals: tell the owner about %s: %v", a.ID, err)
				continue
			}
			if err := h.coord.SetMeta(approvalNoticeKey(h.agentID, sent), a.ID); err != nil {
				log.Printf("approvals: remember notice of %s: %v", a.ID, err)
			}
		}
	}
}

// yesWords are the replies that approve. Everything else refuses: a gate
// should need a clear yes, and "hmm, wait" must not open it.
var yesWords = map[string]bool{
	"ok": true, "oke": true, "okay": true, "yes": true, "y": true, "duyệt": true, "duyet": true,
	"đồng ý": true, "dong y": true, "chạy đi": true, "chay di": true, "👍": true, "approve": true, "approved": true,
}

// approvalAnswer treats a reply to an approval notice as the decision.
// handled is false for every other message.
func (h *Handler) approvalAnswer(msg *tgbotapi.Message) (handled bool, say string) {
	if h.coord == nil || h.agentID == "" || msg.ReplyToMessage == nil {
		return false, ""
	}
	answer := strings.TrimSpace(msg.Text)
	if answer == "" {
		return false, ""
	}
	id := h.coord.Meta(approvalNoticeKey(h.agentID, msg.ReplyToMessage.MessageID))
	if id == "" {
		return false, ""
	}
	approve := yesWords[strings.ToLower(strings.Trim(answer, " .!"))]
	reason := ""
	if !approve {
		reason = answer
	}
	a, task, err := h.coord.ResolveApproval(id, approve, coord.OwnerUserID, reason, time.Now(), h.approvalTTL())
	if err != nil {
		if a != nil {
			return true, fmt.Sprintf("ℹ️ Yêu cầu này đã được trả lời rồi (`%s`).", a.State)
		}
		return true, "⚠️ " + err.Error()
	}
	if task != nil && h.onTaskAnswer != nil {
		h.onTaskAnswer(task)
	}
	switch {
	case !approve:
		return true, "⛔ Đã từ chối. Agent sẽ được báo lý do khi nó thử lại."
	case task != nil:
		return true, fmt.Sprintf("✅ Đã duyệt — *%s* chạy tiếp và được phép chạy lệnh đó một lần.", task.Title)
	default:
		// Asked from a conversation: there is no task to wake, so the yes is
		// carried into the conversation as its next line.
		h.queue.Submit(msg.Chat.ID, fmt.Sprintf("[đã duyệt %s] Chạy lại đúng lệnh này, một lần: %s", a.ID, a.Command))
		return true, "✅ Đã duyệt — đã báo agent chạy lại lệnh đó."
	}
}

func (h *Handler) approvalTTL() time.Duration {
	return time.Duration(h.cfg.Security.Approvals.TTLMinutes) * time.Minute
}
