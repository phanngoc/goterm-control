package bot

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/ngocp/goterm-control/internal/coord"
)

// A task that stops for a person says so on Telegram. Until now the notice
// ended with a terminal command — `bomclaw task unblock --id … --note …` — sent
// to a phone, at whatever hour the task stopped. The one natural move there,
// replying to the notice, started an ordinary chat turn with an agent that had
// no idea a task was waiting on exactly those words.
//
// So the notice is remembered by its Telegram message id, and a reply to it IS
// the answer: the task is unblocked with the reply as its note and goes back
// in the queue, the same as typing into the task's box on the dashboard.

// taskNoticeKey is where a notice's task is kept: per bot, because a Telegram
// message id only means something to the bot that sent it.
func taskNoticeKey(agentID string, tgMessageID int) string {
	return "tg_task_notice:" + agentID + ":" + strconv.Itoa(tgMessageID)
}

// NotifyTask is Notify for a line about one task that a reply can answer.
func (b *Bot) NotifyTask(taskID, text string) error {
	if b == nil || b.handler == nil {
		return fmt.Errorf("bot: no telegram bot to deliver through")
	}
	ids := b.cfg.Security.AllowedUserIDs
	if len(ids) == 0 {
		return fmt.Errorf("bot: no allowed_user_ids to deliver to")
	}
	var firstErr error
	for _, id := range ids {
		sent, err := b.handler.sendTextErr(id, text)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		b.handler.rememberTaskNotice(sent, taskID)
	}
	return firstErr
}

func (h *Handler) rememberTaskNotice(tgMessageID int, taskID string) {
	if h.coord == nil || h.agentID == "" || tgMessageID == 0 {
		return
	}
	if err := h.coord.SetMeta(taskNoticeKey(h.agentID, tgMessageID), taskID); err != nil {
		log.Printf("task notice: remember %d → %s: %v", tgMessageID, taskID, err)
	}
}

// SetTaskAnswerListener registers who to tell when a reply put a task back in
// the queue, so its agent picks it up now rather than at its next poll.
func (h *Handler) SetTaskAnswerListener(fn func(task *coord.Task)) { h.onTaskAnswer = fn }

// taskAnswer treats a reply to a task's notice as the answer it was waiting
// for. handled is false for every other message, and must stay cheap: every
// message the owner sends passes through here.
func (h *Handler) taskAnswer(msg *tgbotapi.Message) (handled bool, say string) {
	if h.coord == nil || h.agentID == "" || msg.ReplyToMessage == nil {
		return false, ""
	}
	answer := strings.TrimSpace(msg.Text)
	if answer == "" {
		return false, ""
	}
	taskID := h.coord.Meta(taskNoticeKey(h.agentID, msg.ReplyToMessage.MessageID))
	if taskID == "" {
		return false, ""
	}
	task, err := h.coord.GetTask(taskID)
	if err != nil {
		return true, "⚠️ Không tìm thấy task `" + taskID + "`: " + err.Error()
	}
	if task.State != coord.TaskBlocked || task.BlockedOn != coord.BlockedOnHuman {
		// Answered elsewhere, canceled, or already running again. Said rather
		// than run as a prompt: the reply was meant for the task.
		return true, fmt.Sprintf("ℹ️ *%s* không còn chờ trả lời nữa (đang `%s`). "+
			"Nếu muốn nhắn thêm, gửi tin thường cho bot.", task.Title, task.State)
	}
	// A task parked on an approval asks the same thing the approval notice
	// does. Answering this one answers that one too.
	if _, err := h.coord.AnswerApprovalsOf(task.ID, coord.OwnerUserID, answer, time.Now(), h.approvalTTL()); err != nil {
		log.Printf("task answer: approvals of %s: %v", task.ID, err)
	}
	if err := h.coord.UnblockTask(task.ID, coord.OwnerUserID, answer); err != nil {
		return true, "⚠️ Không chuyển được câu trả lời cho `" + task.ID + "`: " + err.Error()
	}
	log.Printf("task answer: %s unblocked by a Telegram reply", task.ID)
	if h.onTaskAnswer != nil {
		h.onTaskAnswer(task)
	}
	return true, fmt.Sprintf("▶️ Đã chuyển câu trả lời — *%s* chạy tiếp từ chỗ đang dừng.", task.Title)
}

// showWaiting lists every task that cannot go on until a person answers —
// across all agents — one message each, so replying to any of them answers
// that task (the same reply a "needs you" notice takes).
//
// The notices were the only place a question showed up on the phone, and each
// arrived once, at whatever hour the task stopped. This is the same questions
// on demand: "what is waiting for me?".
func (h *Handler) showWaiting(chatID int64) {
	if h.coord == nil {
		h.sendText(chatID, "ℹ️ Coordination is off on this agent — there are no tasks to wait on.")
		return
	}
	list, err := h.coord.WaitingOnPerson(20)
	if err != nil {
		h.sendText(chatID, "⚠️ "+err.Error())
		return
	}
	if len(list) == 0 {
		h.sendText(chatID, "✅ Không có task nào đang chờ bạn.")
		return
	}
	h.sendText(chatID, fmt.Sprintf("⏸ *%d task đang chờ bạn* — reply vào từng tin dưới đây để trả lời.", len(list)))
	for _, w := range list {
		where := ""
		if w.ChannelName != "" {
			where = " · #" + w.ChannelName
		}
		text := fmt.Sprintf("⏸ *%s*\n_%s%s · chờ từ %s_\n\n%s",
			w.Task.Title, w.Agent, where, w.Since.Local().Format("15:04 02/01"), w.Question)
		sent, err := h.sendTextErr(chatID, text)
		if err != nil {
			log.Printf("waiting: send %s: %v", w.Task.ID, err)
			continue
		}
		h.rememberTaskNotice(sent, w.Task.ID)
	}
}
