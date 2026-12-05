package coord

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Who runs a room, and who may speak in it — Slack's channel managers and
// posting permissions.
//
//   - A channel manager is a person given charge of one room: they add people
//     and bots to it, archive it, and make it read-only. The role lives on the
//     membership row (channel_members.role), so leaving the room ends it.
//   - Managing a room is also open to the workspace's owner and admins, and to
//     the machine's operator (platform_admin, the "superadmin"): a room never
//     ends up with nobody able to manage it.
//   - A read-only room (channels.read_only) takes lines from its managers,
//     those admins and the bots; everyone else reads. It is how an
//     announcement room works, and how a room is kept quiet while it is
//     wound down without archiving it.
//
// v25. Until then every member could add anyone to a room, and nobody could
// archive one from the dashboard.

// ChannelRoleManager is the one role a membership row can carry. Empty is an
// ordinary member.
const ChannelRoleManager = "manager"

// ErrReadOnly is what a post by someone who may not speak in the room gets.
var ErrReadOnly = errors.New("coord: this room is read-only")

const channelRolesBackfilledKey = "channel_roles_backfilled"

// migrateChannelRoles adds the v25 columns and makes each room's creator its
// manager, once: whoever made a room could always add people to it, and must
// not lose that the day the right becomes the manager's.
func (db *DB) migrateChannelRoles() error {
	if err := db.ensureColumn("channel_members", "role", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := db.ensureColumn("channels", "read_only", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	var done string
	err := db.conn.QueryRow(`SELECT value FROM meta WHERE key = ?`, channelRolesBackfilledKey).Scan(&done)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := db.conn.Exec(`UPDATE channel_members SET role = ?
		WHERE member_kind = ? AND role = '' AND EXISTS (
			SELECT 1 FROM channels c WHERE c.id = channel_members.channel_id
			  AND c.kind = ? AND c.created_by = channel_members.member_id)`,
		ChannelRoleManager, MemberUser, ChannelPublic); err != nil {
		return fmt.Errorf("backfill channel managers: %w", err)
	}
	_, err = db.conn.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		channelRolesBackfilledKey, ts(time.Now()))
	return err
}

// IsPlatformAdmin reports whether an account runs the machine.
func (db *DB) IsPlatformAdmin(accountID string) (bool, error) {
	var admin int
	err := db.conn.QueryRow(`SELECT platform_admin FROM accounts WHERE id = ? AND disabled_at = ''`, accountID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return admin == 1, err
}

// ChannelRole is a member's role in a room: ChannelRoleManager or "".
func (db *DB) ChannelRole(channelID, kind, id string) (string, error) {
	var role string
	err := db.conn.QueryRow(`SELECT role FROM channel_members WHERE channel_id = ? AND member_kind = ? AND member_id = ?`,
		channelID, kind, id).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// CanManageChannel reports whether a person may add members to a room,
// archive it, make it read-only and name its managers: the operator, the
// owner or an admin of its workspace, or one of its managers.
func (db *DB) CanManageChannel(channelID, accountID string) (bool, error) {
	if accountID == "" {
		return false, nil
	}
	if admin, err := db.IsPlatformAdmin(accountID); err != nil || admin {
		return admin, err
	}
	// A DM is nobody's to manage but the operator's: a workspace admin who
	// could add themselves to one could read someone else's private room.
	var kind string
	if err := db.conn.QueryRow(`SELECT kind FROM channels WHERE id = ?`, channelID).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if kind != ChannelPublic {
		return false, nil
	}
	ws, err := db.ChannelWorkspace(channelID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	switch role, err := db.WorkspaceRole(ws, MemberUser, accountID); {
	case err != nil:
		return false, err
	case role == RoleOwner || role == RoleAdmin:
		return true, nil
	case role == "":
		return false, nil // not in the company at all
	}
	role, err := db.ChannelRole(channelID, MemberUser, accountID)
	return role == ChannelRoleManager, err
}

// SetChannelRole makes a person a manager of a room ("manager") or an
// ordinary member (""). They must already be in it.
func (db *DB) SetChannelRole(channelID, accountID, role string) error {
	if role != "" && role != ChannelRoleManager {
		return fmt.Errorf("coord: channel role must be %q or empty, got %q", ChannelRoleManager, role)
	}
	res, err := db.conn.Exec(`UPDATE channel_members SET role = ? WHERE channel_id = ? AND member_kind = ? AND member_id = ?`,
		role, channelID, MemberUser, accountID)
	if err != nil {
		return fmt.Errorf("set role in %s: %w", channelID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: %s is not a member of %s", accountID, channelID)
	}
	return nil
}

// SetChannelReadOnly opens or closes a room to lines from its ordinary members.
func (db *DB) SetChannelReadOnly(channelID string, readOnly bool) error {
	v := 0
	if readOnly {
		v = 1
	}
	res, err := db.conn.Exec(`UPDATE channels SET read_only = ? WHERE id = ? AND kind = ?`, v, channelID, ChannelPublic)
	if err != nil {
		return fmt.Errorf("read-only %s: %w", channelID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: %s is not a room (a DM cannot be read-only)", channelID)
	}
	return nil
}

// UnarchiveChannel brings an archived room back.
func (db *DB) UnarchiveChannel(channelID string) error {
	res, err := db.conn.Exec(`UPDATE channels SET archived_at = '' WHERE id = ? AND archived_at != ''`, channelID)
	if err != nil {
		return fmt.Errorf("unarchive %s: %w", channelID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("coord: %s is not archived", channelID)
	}
	return nil
}

// IsChannelReadOnly reports whether a room is read-only.
func (db *DB) IsChannelReadOnly(channelID string) (bool, error) {
	var v int
	err := db.conn.QueryRow(`SELECT read_only FROM channels WHERE id = ?`, channelID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == 1, err
}

// CanPost reports whether a member may post in a room. Bots always may: a
// read-only room still gets their answers and progress. A person may unless
// the room is read-only and they cannot manage it.
func (db *DB) CanPost(channelID, kind, id string) (bool, error) {
	// The system's own lines are written as the first account — an approval's
	// verdict, a follow-up, the Direct mirror — and must land whatever the
	// room's settings, including on an install where that account has no row.
	if kind != MemberUser || id == OwnerUserID {
		return true, nil
	}
	ro, err := db.IsChannelReadOnly(channelID)
	if err != nil || !ro {
		return !ro, err
	}
	return db.CanManageChannel(channelID, id)
}

// fillChannelFlags sets ReadOnly on rooms read through the shared scanners,
// which predate the column.
func (db *DB) fillChannelFlags(chs []Channel) error {
	if len(chs) == 0 {
		return nil
	}
	ids := make([]any, 0, len(chs))
	for _, c := range chs {
		ids = append(ids, c.ID)
	}
	rows, err := db.conn.Query(`SELECT id, read_only, ai_mode FROM channels WHERE (read_only = 1 OR ai_mode != '') AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, ids...)
	if err != nil {
		return fmt.Errorf("room flags: %w", err)
	}
	defer rows.Close()
	ro := map[string]bool{}
	mode := map[string]string{}
	for rows.Next() {
		var id, m string
		var r int
		if err := rows.Scan(&id, &r, &m); err != nil {
			return err
		}
		ro[id], mode[id] = r == 1, m
	}
	for i := range chs {
		chs[i].ReadOnly = ro[chs[i].ID]
		chs[i].AIMode = mode[chs[i].ID]
	}
	return rows.Err()
}

// SetAccountDisabled turns an account off (or back on). Turning it off also
// ends every session it has: a disabled person must not stay signed in until
// their cookie expires.
func (db *DB) SetAccountDisabled(accountID string, disabled bool) error {
	if accountID == OwnerUserID && disabled {
		return fmt.Errorf("coord: the first account (%s) cannot be disabled", OwnerUserID)
	}
	at := ""
	if disabled {
		at = ts(time.Now())
	}
	res, err := db.conn.Exec(`UPDATE accounts SET disabled_at = ? WHERE id = ?`, at, accountID)
	if err != nil {
		return fmt.Errorf("disable %s: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if disabled {
		return db.DeleteAccountSessions(accountID)
	}
	return nil
}

// AllChannels is every room on the machine, archived ones included, with
// members and flags: the superadmin's view.
func (db *DB) AllChannels() ([]Channel, error) {
	rows, err := db.conn.Query(`SELECT id, name, kind, purpose, created_by, created_at, archived_at, workspace, workspace_id
		FROM channels ORDER BY archived_at != '', kind, name`)
	if err != nil {
		return nil, fmt.Errorf("all channels: %w", err)
	}
	out := []Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, *c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Members, err = db.channelMembers(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, db.fillChannelFlags(out)
}

// DeleteAccount removes a person from the machine: the account, its places
// in workspaces and rooms, its unread mentions, sessions, reset links and the
// invites it created. What it said and did stays — messages, tasks, wiki
// pages keep its id as their author, the record of work that was done.
//
// Refused for the first account, for a superadmin (take that away first, so
// deleting the machine's operator is two deliberate steps), and for the last
// owner of a workspace, which would leave the company with nobody to run it.
func (db *DB) DeleteAccount(accountID string) error {
	if accountID == OwnerUserID {
		return fmt.Errorf("coord: the first account (%s) cannot be deleted", OwnerUserID)
	}
	a, err := db.AccountByID(accountID)
	if err != nil {
		return ErrNotFound
	}
	if a.PlatformAdmin {
		return fmt.Errorf("coord: %s is a superadmin — remove superadmin before deleting the account", a.Username)
	}
	wss, err := db.WorkspacesFor(MemberUser, accountID)
	if err != nil {
		return err
	}
	for _, w := range wss {
		role, err := db.WorkspaceRole(w.ID, MemberUser, accountID)
		if err != nil {
			return err
		}
		if role != RoleOwner {
			continue
		}
		var owners int
		if err := db.conn.QueryRow(`SELECT count(*) FROM workspace_members WHERE workspace_id = ? AND member_kind = ? AND role = ?`,
			w.ID, MemberUser, RoleOwner).Scan(&owners); err != nil {
			return err
		}
		if owners <= 1 {
			return fmt.Errorf("%w: %s is the only owner of %s", ErrLastOwner, a.Username, w.Name)
		}
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM workspace_members WHERE member_kind = ? AND member_id = ?`, []any{MemberUser, accountID}},
		{`DELETE FROM channel_members WHERE member_kind = ? AND member_id = ?`, []any{MemberUser, accountID}},
		{`DELETE FROM channel_mentions WHERE member_kind = ? AND member_id = ?`, []any{MemberUser, accountID}},
		{`DELETE FROM auth_sessions WHERE account_id = ?`, []any{accountID}},
		{`DELETE FROM password_resets WHERE account_id = ?`, []any{accountID}},
		{`DELETE FROM workspace_invites WHERE created_by = ?`, []any{accountID}},
		{`DELETE FROM accounts WHERE id = ?`, []any{accountID}},
	} {
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			return fmt.Errorf("delete account %s: %w", accountID, err)
		}
	}
	return tx.Commit()
}
