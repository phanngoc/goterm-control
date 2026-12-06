package coord

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/ngocp/goterm-control/internal/projectvars"
)

// v29: project variables live here (internal/projectvars owns the tables and
// the sealing), each deployment records which variables it went out with,
// and each workspace says whether an agent may publish to production on its
// own.

// Agent production policies (workspaces.agent_prod_approval).
const (
	// AgentProdDefault: customer workspaces need a person's yes, the
	// operator's own workspace does not.
	AgentProdDefault = ""
	// AgentProdRequired: an agent's production publish, rollback or change
	// to a production variable waits for a person.
	AgentProdRequired = "required"
	// AgentProdOff: agents publish to production on their own.
	AgentProdOff = "off"
)

func (db *DB) migrateProjectVars() error {
	if err := projectvars.EnsureSchema(db.conn); err != nil {
		return err
	}
	if err := db.ensureColumn("deployments", "env_manifest", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return db.ensureColumn("workspaces", "agent_prod_approval", "TEXT NOT NULL DEFAULT ''")
}

// AgentProdPolicy is a workspace's setting as stored ("", required, off).
func (db *DB) AgentProdPolicy(workspaceID string) (string, error) {
	if workspaceID == "" {
		workspaceID = DefaultWorkspaceID
	}
	var v string
	err := db.conn.QueryRow(`SELECT agent_prod_approval FROM workspaces WHERE id = ?`, workspaceID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentProdDefault, nil
	}
	return v, err
}

// AgentProdApprovalRequired says whether an agent's production publish in
// this workspace needs a person's yes: customer workspaces by default, the
// operator's own only when the owner turned it on.
func (db *DB) AgentProdApprovalRequired(workspaceID string) bool {
	if workspaceID == "" {
		workspaceID = DefaultWorkspaceID
	}
	v, err := db.AgentProdPolicy(workspaceID)
	if err != nil {
		return true // cannot tell: ask
	}
	switch v {
	case AgentProdRequired:
		return true
	case AgentProdOff:
		return false
	}
	return workspaceID != DefaultWorkspaceID
}

// SetAgentProdPolicy changes a workspace's setting.
func (db *DB) SetAgentProdPolicy(workspaceID, mode string) error {
	switch mode {
	case AgentProdDefault, AgentProdRequired, AgentProdOff:
	default:
		return fmt.Errorf("policy is %q, %q or empty for the default", AgentProdRequired, AgentProdOff)
	}
	if workspaceID == "" {
		workspaceID = DefaultWorkspaceID
	}
	res, err := db.conn.Exec(`UPDATE workspaces SET agent_prod_approval = ? WHERE id = ?`, mode, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no workspace %s", workspaceID)
	}
	return nil
}

// SetDeploymentManifest records the variables (names and digests, never
// values) a deployment went out with.
func (db *DB) SetDeploymentManifest(id, manifest string) error {
	_, err := db.conn.Exec(`UPDATE deployments SET env_manifest = ? WHERE id = ?`, manifest, id)
	return err
}

// DeploymentManifest reads what SetDeploymentManifest recorded ("" for a
// deployment from before v29).
func (db *DB) DeploymentManifest(id string) (string, error) {
	var v string
	err := db.conn.QueryRow(`SELECT env_manifest FROM deployments WHERE id = ?`, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}
