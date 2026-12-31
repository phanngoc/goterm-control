package coord

// DEV, and the sessions that wait for a deployment (coord v49).
//
// A project that declares environments.development has a second copy in the
// ledger, slot "dev": a commit deployed on this machine, which PROD then
// takes. And a turn that asked for a deployment does not have to sit through
// it: it leaves its name on the row and ends, and whoever serves the queue
// hands the outcome back (gateway/deploywait.go).

// DevSlot is the ledger's slot for a project's DEV.
const DevSlot = "dev"

var deployColumnsV49 = []struct{ name, decl string }{
	{"skip_dev", "INTEGER NOT NULL DEFAULT 0"},
	{"release_id", "TEXT NOT NULL DEFAULT ''"},
	{"wait_agent", "TEXT NOT NULL DEFAULT ''"}, // "": nobody waits, or already told
	{"wait_task", "TEXT NOT NULL DEFAULT ''"},
	{"wait_mention", "TEXT NOT NULL DEFAULT ''"},
}

// SetDeploymentRelease records which DEV deployment a PROD one passed as.
func (db *DB) SetDeploymentRelease(id, releaseID string) error {
	_, err := db.conn.Exec(`UPDATE deployments SET release_id = ? WHERE id = ?`, releaseID, id)
	return err
}

// DeploymentWait is a session to open again when a deployment ends.
type DeploymentWait struct {
	DeploymentID, Agent, TaskID, MentionID string
}

// WaitForDeployment leaves a session's name on a deployment. It may have
// ended a moment ago; the sweep then answers at once.
func (db *DB) WaitForDeployment(w DeploymentWait) error {
	_, err := db.conn.Exec(`UPDATE deployments SET wait_agent = ?, wait_task = ?, wait_mention = ? WHERE id = ?`,
		w.Agent, w.TaskID, w.MentionID, w.DeploymentID)
	return err
}

// TakeEndedWaits returns the waits whose deployment has ended and clears them,
// each to one caller only.
func (db *DB) TakeEndedWaits() ([]DeploymentWait, error) {
	rows, err := db.conn.Query(`SELECT id, wait_agent, wait_task, wait_mention FROM deployments
		WHERE wait_agent != '' AND status IN ('succeeded','failed','cancelled') ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var all []DeploymentWait
	for rows.Next() {
		var w DeploymentWait
		if err := rows.Scan(&w.DeploymentID, &w.Agent, &w.TaskID, &w.MentionID); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var mine []DeploymentWait
	for _, w := range all {
		res, err := db.conn.Exec(`UPDATE deployments SET wait_agent = '' WHERE id = ? AND wait_agent != ''`, w.DeploymentID)
		if err != nil {
			return mine, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			mine = append(mine, w)
		}
	}
	return mine, nil
}

// CancelQueued drops a slot's deployments that have not started: a newer
// commit has made them pointless.
func (db *DB) CancelQueued(channelID, slot, why string) error {
	_, err := db.conn.Exec(`UPDATE deployments SET status = 'cancelled', finished_at = ?, error = ?
		WHERE channel_id = ? AND slot = ? AND status = 'queued'`, deployNow(), why, channelID, slot)
	return err
}

// DevRelease is the newest successful DEV deployment of a commit, or nil.
func (db *DB) DevRelease(channelID, commit string) (*Deployment, error) {
	slot := DevSlot
	list, err := db.ListDeployments(DeploymentFilter{ChannelID: channelID, Slot: &slot, Status: DeploySucceeded, Limit: 100})
	if err != nil {
		return nil, err
	}
	for i := range list {
		if d := &list[i]; d.Commit == commit && d.Kind == DeployKindDeploy && !d.DryRun {
			return d, nil
		}
	}
	return nil, nil
}
