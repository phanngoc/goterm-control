package gateway

import (
	"fmt"
	"log"

	"github.com/ngocp/goterm-control/internal/coord"
)

// A turn that asked for a deployment does not sit through it. It leaves its
// name on the row (coord.WaitForDeployment) and ends; the process that serves
// the queue opens the same session again with the outcome, the way a finished
// CI run or a deploy of bomclaw itself does (deployresume.go).

// answerWaits hands back every deployment that ended with a session waiting.
func (m *EnvManager) answerWaits() {
	waits, err := m.coord.TakeEndedWaits()
	if err != nil {
		log.Printf("ship: waits: %v", err)
	}
	for _, w := range waits {
		d, err := m.coord.GetDeployment(w.DeploymentID)
		if err != nil {
			continue
		}
		if _, err := handBack(m.coord, DeployWaiter{Agent: w.Agent, TaskID: w.TaskID, MentionID: w.MentionID},
			"deploy", waitText(d), func(agent string) string { return waitAsk(agent, d) }); err != nil {
			log.Printf("ship: %s: %v", d.ID, err)
		}
	}
}

func envName(slot string) string {
	switch slot {
	case "":
		return "PROD"
	case coord.DevSlot:
		return "DEV"
	}
	return slot
}

func waitText(d *coord.Deployment) string {
	what := map[string]string{coord.DeployKindRollback: "Rollback"}[d.Kind]
	if what == "" {
		what = "Deploy"
	}
	ref := ""
	if d.Commit != "" {
		ref = " `" + shortSHA(d.Commit) + "`"
	}
	switch d.Status {
	case coord.DeploySucceeded:
		return fmt.Sprintf("✅ %s %s%s xong (%s): %s", what, envName(d.Slot), ref, d.ID, d.URL)
	case coord.DeployCancelled:
		return fmt.Sprintf("⏹ %s %s%s đã bị huỷ (%s).", what, envName(d.Slot), ref, d.ID)
	}
	return fmt.Sprintf("✗ %s %s%s lỗi (%s): %s", what, envName(d.Slot), ref, d.ID, truncateLine(d.Error, 300))
}

func waitAsk(agent string, d *coord.Deployment) string {
	if d.Status == coord.DeploySucceeded {
		return fmt.Sprintf("↩ @%s — lượt deploy bạn chờ đã xong: kiểm bản đang chạy (env_status, mở trang), rồi báo lại ngắn gọn.", agent)
	}
	return fmt.Sprintf("↩ @%s — lượt deploy bạn chờ không thành công: xem env_logs source=deploy, nói rõ vì sao và bản nào đang chạy; sửa được thì sửa.", agent)
}
