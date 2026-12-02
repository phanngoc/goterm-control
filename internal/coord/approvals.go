package coord

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Approvals: a person's yes before a command that cannot be taken back.
//
// The agents run with the CLI's permission checks off, and the only thing
// between one of them and `git push origin main` was a sentence in a prompt
// asking it to stop first. A sentence steers; it does not restrict. This is
// the restriction, for the commands an operator chooses to put behind it
// (security.approvals.rules): the hook that runs before every shell command
// refuses a matching one until a person has approved that exact command.
//
// An approval is for one command by one agent, is good for a short while, and
// is spent by the run it allows. It is not a mode and not a session grant:
// "yes, push this" must not turn into "yes, push".

// Approval states.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalDenied   = "denied"
	ApprovalUsed     = "used"
)

// DefaultApprovalTTL is how long a yes is good for, and how long a pending
// request or a no is remembered before the same command starts a new request.
const DefaultApprovalTTL = 30 * time.Minute

// Approval is one request to run one command.
type Approval struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Rule      string    `json:"rule"`
	Command   string    `json:"command"`
	TaskID    string    `json:"task_id,omitempty"`
	// Thread is the room line the asking turn was answering, when it was a
	// room turn: where the answer has to go back to.
	Thread string `json:"thread,omitempty"`
	State  string `json:"state"`
	Reason    string    `json:"reason,omitempty"` // the person's words, when they gave any
	DecidedBy string    `json:"decided_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	DecidedAt time.Time `json:"decided_at,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

const approvalsSchema = `CREATE TABLE IF NOT EXISTS approvals (
		id           TEXT PRIMARY KEY,           -- 'ap_' || short uuid
		agent_id     TEXT NOT NULL,
		rule         TEXT NOT NULL,              -- the rule's name, as configured
		command      TEXT NOT NULL,
		command_hash TEXT NOT NULL,              -- what "the same command" means
		task_id      TEXT NOT NULL DEFAULT '',
		thread       TEXT NOT NULL DEFAULT '',   -- the room line the asking turn was answering
		state        TEXT NOT NULL DEFAULT 'pending',
		reason       TEXT NOT NULL DEFAULT '',
		decided_by   TEXT NOT NULL DEFAULT '',
		notified_at  TEXT NOT NULL DEFAULT '',   -- when the person was told
		created_at   TEXT NOT NULL,
		decided_at   TEXT NOT NULL DEFAULT '',
		expires_at   TEXT NOT NULL DEFAULT ''
	) STRICT`

const approvalCols = `id, agent_id, rule, command, task_id, thread, state, reason, decided_by, created_at, decided_at, expires_at`

func scanApproval(s scanner) (*Approval, error) {
	var a Approval
	var created, decided, expires string
	if err := s.Scan(&a.ID, &a.AgentID, &a.Rule, &a.Command, &a.TaskID, &a.Thread, &a.State, &a.Reason,
		&a.DecidedBy, &created, &decided, &expires); err != nil {
		return nil, err
	}
	a.CreatedAt, a.DecidedAt, a.ExpiresAt = parseTS(created), parseTS(decided), parseTS(expires)
	return &a, nil
}

// NormalizeCommand is a shell command as the gate reads it: line
// continuations joined and runs of whitespace collapsed, so that
// "git push \<newline> origin main" is the command it is and not two lines
// a pattern cannot see across.
func NormalizeCommand(command string) string {
	command = strings.ReplaceAll(command, "\\\r\n", " ")
	command = strings.ReplaceAll(command, "\\\n", " ")
	return strings.Join(strings.Fields(command), " ")
}

// commandHash is what makes two commands "the same": the normalized text.
// Anything else that differs is a different command and needs its own yes.
func commandHash(command string) string {
	sum := sha256.Sum256([]byte(NormalizeCommand(command)))
	return hex.EncodeToString(sum[:])
}

// yesWords are the answers that approve. Everything else refuses: a gate
// should need a clear yes, and "hmm, wait" must not open it.
var yesWords = map[string]bool{
	"ok": true, "oke": true, "okay": true, "yes": true, "y": true, "duyệt": true, "duyet": true,
	"đồng ý": true, "dong y": true, "chạy đi": true, "chay di": true, "👍": true, "approve": true, "approved": true,
}

// IsYes reports whether a person's answer is a plain yes.
func IsYes(answer string) bool {
	return yesWords[strings.ToLower(strings.Trim(strings.TrimSpace(answer), " .!"))]
}

// ErrNoApproval means there is no such request.
var ErrNoApproval = errors.New("coord: no such approval")

// CheckApproval is the gate's one question: may agentID run command now?
//
// It returns the request that answers it. An approved one comes back already
// spent (state used) with allowed true — the yes covers this run and no
// other. Otherwise allowed is false and the request says why: pending (just
// filed, or still waiting) or denied. fresh reports a request filed by this
// call, which is the moment somebody has to be told.
//
// A request belongs to the work it was made in: the same command from the
// same agent in another task is another request. Otherwise a yes given for
// one piece of work could be spent, inside its half hour, by any other.
func (db *DB) CheckApproval(agentID, rule, command, taskID string, now time.Time, ttl time.Duration) (a *Approval, allowed, fresh bool, err error) {
	return db.CheckApprovalIn(agentID, rule, command, taskID, "", now, ttl)
}

// CheckApprovalIn is CheckApproval for a turn answering a room line: thread
// is that line, recorded so the answer can be carried back to it.
func (db *DB) CheckApprovalIn(agentID, rule, command, taskID, thread string, now time.Time, ttl time.Duration) (a *Approval, allowed, fresh bool, err error) {
	if ttl <= 0 {
		ttl = DefaultApprovalTTL
	}
	hash := commandHash(command)
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, false, false, fmt.Errorf("check approval: %w", err)
	}
	defer tx.Rollback()

	// The latest request for this command that still counts.
	row := tx.QueryRow(`SELECT `+approvalCols+` FROM approvals
		WHERE agent_id = ? AND command_hash = ? AND task_id = ? AND state IN (?, ?, ?)
		ORDER BY created_at DESC LIMIT 1`, agentID, hash, taskID, ApprovalPending, ApprovalApproved, ApprovalDenied)
	a, err = scanApproval(row)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a = nil
	case err != nil:
		return nil, false, false, fmt.Errorf("check approval: %w", err)
	}

	if a != nil {
		switch a.State {
		case ApprovalApproved:
			if now.Before(a.ExpiresAt) {
				if _, err := tx.Exec(`UPDATE approvals SET state = ? WHERE id = ? AND state = ?`,
					ApprovalUsed, a.ID, ApprovalApproved); err != nil {
					return nil, false, false, fmt.Errorf("spend approval %s: %w", a.ID, err)
				}
				a.State = ApprovalUsed
				return a, true, false, tx.Commit()
			}
			a = nil // a yes that ran out: ask again
		case ApprovalDenied:
			if now.Before(a.DecidedAt.Add(ttl)) {
				return a, false, false, tx.Commit()
			}
			a = nil // an old no does not forbid forever
		case ApprovalPending:
			if now.Before(a.CreatedAt.Add(24 * time.Hour)) {
				return a, false, false, tx.Commit()
			}
			a = nil
		}
	}

	a = &Approval{
		ID: "ap_" + uuid.NewString()[:8], AgentID: agentID, Rule: rule, Command: command,
		TaskID: taskID, Thread: thread, State: ApprovalPending, CreatedAt: now,
	}
	if _, err := tx.Exec(`INSERT INTO approvals (id, agent_id, rule, command, command_hash, task_id, thread, state, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, a.AgentID, a.Rule, a.Command, hash, a.TaskID, a.Thread, a.State, ts(now)); err != nil {
		return nil, false, false, fmt.Errorf("file approval: %w", err)
	}
	return a, false, true, tx.Commit()
}

// GetApproval reads one request.
func (db *DB) GetApproval(id string) (*Approval, error) {
	a, err := scanApproval(db.conn.QueryRow(`SELECT `+approvalCols+` FROM approvals WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoApproval
	}
	return a, err
}

// PendingApprovals lists what is waiting for a yes or a no, oldest first.
func (db *DB) PendingApprovals(limit int) ([]Approval, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.conn.Query(`SELECT `+approvalCols+` FROM approvals
		WHERE state = ? AND created_at >= ? ORDER BY created_at LIMIT ?`,
		ApprovalPending, ts(time.Now().Add(-24*time.Hour)), limit)
	if err != nil {
		return nil, fmt.Errorf("pending approvals: %w", err)
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// DecideApproval records a person's answer. Approving starts the clock: the
// command may run once within ttl. It returns the request as decided, and
// errors when there was nothing left to decide — answered already, by this
// person on another screen or by somebody else.
func (db *DB) DecideApproval(id string, approve bool, by, reason string, now time.Time, ttl time.Duration) (*Approval, error) {
	if ttl <= 0 {
		ttl = DefaultApprovalTTL
	}
	state, expires := ApprovalDenied, ""
	if approve {
		state, expires = ApprovalApproved, ts(now.Add(ttl))
	}
	res, err := db.conn.Exec(`UPDATE approvals SET state = ?, decided_by = ?, reason = ?, decided_at = ?, expires_at = ?
		WHERE id = ? AND state = ?`, state, by, strings.TrimSpace(reason), ts(now), expires, id, ApprovalPending)
	if err != nil {
		return nil, fmt.Errorf("decide %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		a, err := db.GetApproval(id)
		if err != nil {
			return nil, err
		}
		return a, fmt.Errorf("coord: %s was already %s", id, a.State)
	}
	return db.GetApproval(id)
}

// UnannouncedApprovals lists agentID's pending requests nobody has been told
// about yet, and marks them told. The gate runs inside the agent's CLI and
// cannot reach a phone; the gateway that owns the agent's bot asks this.
func (db *DB) UnannouncedApprovals(agentID string, now time.Time) ([]Approval, error) {
	rows, err := db.conn.Query(`SELECT `+approvalCols+` FROM approvals
		WHERE agent_id = ? AND state = ? AND notified_at = '' ORDER BY created_at LIMIT 20`,
		agentID, ApprovalPending)
	if err != nil {
		return nil, fmt.Errorf("unannounced approvals: %w", err)
	}
	var found []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, *a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := found[:0]
	for _, a := range found {
		res, err := db.conn.Exec(`UPDATE approvals SET notified_at = ? WHERE id = ? AND notified_at = ''`, ts(now), a.ID)
		if err != nil {
			return nil, fmt.Errorf("mark %s announced: %w", a.ID, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			out = append(out, a)
		}
	}
	return out, nil
}

// ResolveApproval records a person's answer and carries it to where the
// agent is waiting, which is one of three places:
//
//   - a task that has parked itself on a person: answering the request
//     answers the task, which goes back in the queue with the decision as its
//     note — pinned to the agent that asked, because the yes is that agent's;
//   - a room thread the asking turn was answering: the decision is posted
//     there, addressed to the agent, so the conversation that asked is the
//     one that goes on — in its own folder, with its own context;
//   - neither, when the ask came from the person's own chat with the agent:
//     the caller carries it (the bot does, into that chat).
//
// It returns the task it released, if any, and the agents to ring.
func (db *DB) ResolveApproval(id string, approve bool, by, reason string, now time.Time, ttl time.Duration) (a *Approval, released *Task, wake []string, err error) {
	a, err = db.DecideApproval(id, approve, by, reason, now, ttl)
	if err != nil {
		return a, nil, nil, err
	}
	verdict := fmt.Sprintf("Approved (%s): run this exact command now — the approval covers one run and lapses at %s.\n%s",
		a.ID, a.ExpiresAt.Local().Format("15:04"), a.Command)
	if !approve {
		verdict = fmt.Sprintf("Refused (%s): do not run `%s`.", a.ID, a.Command)
		if a.Reason != "" {
			verdict += " Reason: " + a.Reason
		}
	}

	if a.TaskID != "" {
		if t, terr := db.GetTask(a.TaskID); terr == nil && t.State == TaskBlocked && t.BlockedOn == BlockedOnHuman {
			// The yes is for this agent. A task anyone may claim would go to
			// whoever is free, be refused, and ask all over again.
			if _, err := db.conn.Exec(`UPDATE tasks SET assigned_to = ? WHERE id = ? AND assigned_to = ''`,
				a.AgentID, t.ID); err != nil {
				return a, nil, nil, fmt.Errorf("pin %s to %s: %w", t.ID, a.AgentID, err)
			}
			if err := db.UnblockTask(t.ID, by, verdict); err != nil {
				return a, nil, nil, err
			}
			t.AssignedTo = a.AgentID
			return a, t, []string{a.AgentID}, nil
		}
	}
	if a.Thread != "" {
		if m, merr := db.getMessage(a.Thread); merr == nil {
			_, named, perr := db.PostMessage(NewChannelMessage{
				ChannelID: m.ChannelID, ThreadRoot: ThreadKey(*m),
				AuthorKind: MemberUser, AuthorID: OwnerUserID, Body: verdict,
				Notify: []Member{{Kind: MemberAgent, ID: a.AgentID}},
			})
			if perr != nil {
				return a, nil, nil, perr
			}
			return a, nil, named, nil
		}
	}
	return a, nil, nil, nil
}

// AnswerApprovalsOf settles the requests a task is waiting on with the
// person's answer to the task itself. The agent parks its task with the same
// question the request asks, so the person is asked twice; answering either
// must be answering both — otherwise "ok" to the task wakes an agent that is
// refused again and parks again. A plain yes approves; anything else is the
// reason for a no.
//
// For callers that speak for the operator only: a workspace member answering
// a task, or an agent unblocking its own, must not reach this.
func (db *DB) AnswerApprovalsOf(taskID, by, answer string, now time.Time, ttl time.Duration) (int, error) {
	rows, err := db.conn.Query(`SELECT id FROM approvals WHERE task_id = ? AND state = ?`, taskID, ApprovalPending)
	if err != nil {
		return 0, fmt.Errorf("approvals of %s: %w", taskID, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	yes := IsYes(answer)
	reason := ""
	if !yes {
		reason = answer
	}
	for _, id := range ids {
		if _, err := db.DecideApproval(id, yes, by, reason, now, ttl); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}
