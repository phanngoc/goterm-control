package credentials

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/projectvars"
	"github.com/ngocp/goterm-control/internal/providers"
	"github.com/ngocp/goterm-control/internal/secrets"
	"github.com/ngocp/goterm-control/internal/vault"
)

// Keeping the store honest: checking keys, bringing .env's keys in, and
// saying where else on the machine a credential still lives.

// VerifyStored checks one stored API key against its provider and records
// what it said. A subscription token cannot be checked this way (the CLI
// uses it, not an API); its status comes from turns.
func VerifyStored(ctx context.Context, store *TokenStore, provider, name string) (ok bool, detail string, err error) {
	t, found, err := store.Find(provider, name)
	if err != nil {
		return false, "", err
	}
	if !found {
		return false, "", fmt.Errorf("no %s credential named %q", provider, name)
	}
	detail, verr := VerifyKey(ctx, provider, t.Kind, t.Value)
	now := time.Now()
	if verr != nil {
		status := "error"
		if strings.HasPrefix(verr.Error(), "401") || strings.HasPrefix(verr.Error(), "403") {
			status = "auth_failed"
		}
		if strings.Contains(verr.Error(), "cannot be checked from here") {
			return false, verr.Error(), nil
		}
		_ = store.SetStatus(provider, name, status, verr.Error(), now)
		return false, verr.Error(), nil
	}
	_ = store.SetStatus(provider, name, "ok", detail, now)
	return true, detail, nil
}

// VerifyAll checks every stored API key, for the daily check. It returns how
// many it checked and the ones that failed ("provider/name: why").
func VerifyAll(ctx context.Context, store *TokenStore) (checked int, failed []string, err error) {
	all, err := store.Load()
	if err != nil {
		return 0, nil, err
	}
	for provider, pt := range all {
		for _, t := range pt.Tokens {
			if t.Kind != KindAPIKey || t.Value == "" {
				continue
			}
			ok, detail, err := VerifyStored(ctx, store, provider, t.Name)
			if err != nil {
				return checked, failed, err
			}
			checked++
			if !ok {
				failed = append(failed, provider+"/"+t.Name+": "+detail)
			}
		}
	}
	sort.Strings(failed)
	return checked, failed, nil
}

// ImportEnv brings the model keys of the process environment (~/.bomclaw/.env
// is loaded into it at start) into the store: ANTHROPIC_API_KEY becomes the
// claude pool's failover account "env" — a Console key bills per token, so
// it answers only when every subscription token is cooling (a setup-token
// found there is stored as one, still as the failover) — and each vendor's
// variable becomes that vendor's key "env".
//
// Once per value: a key imported and later deleted on the Accounts page
// stays deleted, and a key already stored under any name is not added again.
func ImportEnv(store *TokenStore, getenv func(string) string) ([]string, error) {
	type want struct {
		env, provider, name, role string
	}
	wants := []want{{"ANTHROPIC_API_KEY", ProviderClaude, "env", RoleFailover}}
	for _, v := range Vendors {
		wants = append(wants, want{v.Env, v.ID, "env", RolePrimary})
	}
	have, err := store.Fingerprints()
	if err != nil {
		return nil, err
	}
	var imported []string
	for _, w := range wants {
		v := strings.TrimSpace(getenv(w.env))
		if v == "" {
			continue
		}
		fp := Fingerprint(v)
		if _, stored := have[fp]; stored {
			continue
		}
		if !store.claimMeta("env_imported:" + fp) {
			continue // imported once before, and deleted since
		}
		name := w.name
		for i := 2; ; i++ {
			if _, ok, _ := store.Find(w.provider, name); !ok {
				break
			}
			name = fmt.Sprintf("%s-%d", w.name, i)
		}
		kind := KindAPIKey
		if w.provider == ProviderClaude && strings.HasPrefix(v, "sk-ant-oat") {
			// ANTHROPIC_API_KEY holding a subscription token (the sandbox
			// used to take it as one): stored as what it is.
			kind = KindSetupToken
		}
		if err := store.Save(TokenInput{Provider: w.provider, Name: name, Kind: kind, Value: v, Rotate: true,
			Role: w.role, Source: ".env", Note: "từ " + w.env + " trong .env"}); err != nil {
			return imported, fmt.Errorf("%s: %w", w.env, err)
		}
		have[fp] = w.provider + "/" + name
		imported = append(imported, w.provider+"/"+name)
	}
	return imported, nil
}

// claimMeta sets a bookkeeping key once; false when it was already set.
func (s *TokenStore) claimMeta(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open() != nil {
		return false
	}
	defer s.closeDB()
	res, err := s.db.Exec(`INSERT INTO credential_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING`,
		key, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// AuditEntry is one place a credential lives.
type AuditEntry struct {
	Source string `json:"source"` // store | .env:<path> | secrets.yaml | tokens.yaml | cli
	Name   string `json:"name"`   // provider/name, an env var, or a file
	Kind   string `json:"kind,omitempty"`
	// Fingerprint ties copies of one value together, without the value.
	Fingerprint string `json:"fingerprint,omitempty"`
	Hint        string `json:"hint,omitempty"`
	Note        string `json:"note,omitempty"`
}

// AuditFinding is something to act on.
type AuditFinding struct {
	Level string `json:"level"` // warn | info
	Code  string `json:"code"`
	Text  string `json:"text"`
}

// AuditReport is tokens.audit and `bomclaw credentials audit`.
type AuditReport struct {
	KeySource string         `json:"key_source"`
	Entries   []AuditEntry   `json:"entries"`
	Findings  []AuditFinding `json:"findings"`
}

// DefaultEnvFiles are the .env files the gateways load on this machine.
func DefaultEnvFiles() []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, p := range []string{filepath.Join(home, ".bomclaw", ".env"), filepath.Join(home, ".goterm", ".env"),
		filepath.Join(home, ".goterm2", ".env"), filepath.Join(home, ".goterm3", ".env")} {
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// secretEnv says whether an .env variable is a credential worth listing.
func secretEnv(k string) bool {
	if _, ok := providers.ByEnv(k); ok {
		return true
	}
	switch k {
	case "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "BOMCLAW_VAULT_KEY":
		return true
	}
	return strings.HasSuffix(k, "_API_KEY") || strings.HasSuffix(k, "_TOKEN") || strings.HasSuffix(k, "_SECRET") ||
		strings.HasSuffix(k, "_SECRET_KEY")
}

func readEnvFile(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return out
}

// Audit lists every place on this machine a credential lives and what is
// wrong with that. It reads values only to fingerprint and mask them.
func Audit(coordPath string, envFiles []string) (*AuditReport, error) {
	rep := &AuditReport{Entries: []AuditEntry{}, Findings: []AuditFinding{}}
	warn := func(code, format string, a ...any) {
		rep.Findings = append(rep.Findings, AuditFinding{Level: "warn", Code: code, Text: fmt.Sprintf(format, a...)})
	}
	info := func(code, format string, a ...any) {
		rep.Findings = append(rep.Findings, AuditFinding{Level: "info", Code: code, Text: fmt.Sprintf(format, a...)})
	}
	store := OpenTokenStore(coordPath)
	defer store.Close()
	all, err := store.Load()
	if err != nil {
		return nil, err
	}
	rep.KeySource = vault.KeySource(coordPath) // after the store opened (and made the key, on a new machine)
	byFP := map[string][]string{}
	storedEnv := map[string]string{} // env var → fingerprint of the key that would be used
	now := time.Now()
	providersSorted := make([]string, 0, len(all))
	for p := range all {
		providersSorted = append(providersSorted, p)
	}
	sort.Strings(providersSorted)
	for _, p := range providersSorted {
		for _, t := range all[p].Tokens {
			note := t.Role
			if t.Status != "" {
				note += " · " + t.Status
			}
			rep.Entries = append(rep.Entries, AuditEntry{Source: "store", Name: p + "/" + t.Name, Kind: string(t.Kind),
				Fingerprint: t.Fingerprint, Hint: t.Hint, Note: note})
			byFP[t.Fingerprint] = append(byFP[t.Fingerprint], "store:"+p+"/"+t.Name)
			if v, ok := VendorByID(p); ok && storedEnv[v.Env] == "" && t.ServesPool() {
				storedEnv[v.Env] = t.Fingerprint
			}
			if t.Status == "auth_failed" {
				warn("auth_failed", "%s/%s không xác thực được: %s", p, t.Name, t.StatusDetail)
			}
			if !t.ExpiresAt.IsZero() {
				switch d := t.ExpiresAt.Sub(now); {
				case d <= 0:
					warn("expired", "%s/%s đã hết hạn (%s) — tạo token mới bằng `claude setup-token`", p, t.Name, t.ExpiresAt.Format("2006-01-02"))
				case d < 14*24*time.Hour:
					warn("expiring", "%s/%s hết hạn sau %d ngày (%s)", p, t.Name, int(d.Hours()/24), t.ExpiresAt.Format("2006-01-02"))
				}
			}
		}
	}
	// The legacy file still on disk holds values in the clear.
	if _, err := os.Stat(store.LegacyPath()); err == nil {
		warn("legacy_plaintext", "%s vẫn còn trên đĩa với giá trị rõ chữ — đã import vào kho; xóa bằng `bomclaw credentials purge-legacy` sau khi kiểm tra trang Accounts", store.LegacyPath())
		rep.Entries = append(rep.Entries, AuditEntry{Source: "tokens.yaml", Name: store.LegacyPath(), Note: "đã import, chờ xóa"})
	}
	if pl := filepath.Join(filepath.Dir(coordPath), projectvars.LegacyFile); fileExists(pl) {
		warn("legacy_plaintext", "%s vẫn còn trên đĩa với giá trị rõ chữ — đã import vào coord.db; xóa bằng `bomclaw credentials purge-legacy`", pl)
	}
	// .env files.
	for _, path := range envFiles {
		vals := readEnvFile(path)
		keys := make([]string, 0, len(vals))
		for k := range vals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := vals[k]
			if v == "" || !secretEnv(k) {
				continue
			}
			fp := Fingerprint(v)
			rep.Entries = append(rep.Entries, AuditEntry{Source: ".env:" + path, Name: k, Fingerprint: fp, Hint: Mask(v)})
			byFP[fp] = append(byFP[fp], ".env:"+k)
			if k == "ANTHROPIC_API_KEY" {
				if _, stored := byFPHasStore(byFP[fp]); !stored {
					kind := "key Console"
					if strings.HasPrefix(v, "sk-ant-oat") {
						kind = "setup-token"
					}
					warn("env_not_imported", "ANTHROPIC_API_KEY (%s) trong %s chưa có trong kho — nhập nó làm tài khoản dự phòng (failover): `bomclaw credentials import-env`", kind, path)
				}
				continue
			}
			if pv, ok := providers.ByEnv(k); ok && !pv.CLI {
				switch sfp := storedEnv[k]; {
				case sfp == "":
					warn("env_not_imported", "%s trong %s chưa có trong kho — `bomclaw credentials import-env` để quản lý nó trên trang Accounts", k, path)
				case sfp != fp:
					warn("env_shadow", "%s trong %s khác key trong kho; từ v29 key trong kho được dùng — xóa dòng này khỏi .env", k, path)
				default:
					info("env_duplicate", "%s trong %s trùng key trong kho — có thể xóa khỏi .env", k, path)
				}
			}
		}
	}
	// secrets.yaml: connector and infrastructure values.
	sec := secrets.New(secrets.PathBeside(coordPath))
	if n, err := sec.PlaintextCount(); err == nil && n > 0 {
		warn("secrets_plaintext", "secrets.yaml có %d giá trị rõ chữ — `bomclaw secrets seal` để mã hóa", n)
	}
	if envs, err := sec.Envs(); err == nil {
		svcs := make([]string, 0, len(envs))
		for s := range envs {
			svcs = append(svcs, s)
		}
		sort.Strings(svcs)
		for _, svc := range svcs {
			for _, env := range envs[svc] {
				v := sec.Get(env)
				fp := Fingerprint(v)
				rep.Entries = append(rep.Entries, AuditEntry{Source: "secrets.yaml", Name: svc + "/" + env, Fingerprint: fp, Hint: Mask(v)})
				byFP[fp] = append(byFP[fp], "secrets.yaml:"+svc+"/"+env)
			}
		}
	}
	// CLI logins: not used by the pool any more, still on the machine.
	home, _ := os.UserHomeDir()
	for _, f := range []string{filepath.Join(home, ".codex", "auth.json"), filepath.Join(home, ".local", "share", "opencode", "auth.json"),
		filepath.Join(home, ".claude", ".credentials.json")} {
		if fileExists(f) {
			rep.Entries = append(rep.Entries, AuditEntry{Source: "cli", Name: f, Note: "login của CLI — pool không dùng"})
		}
	}
	if runtime.GOOS == "darwin" && keychainHas("Claude Code-credentials") {
		rep.Entries = append(rep.Entries, AuditEntry{Source: "cli", Name: "Keychain: Claude Code-credentials", Note: "login của `claude` trong terminal — pool không dùng"})
	}
	// The same value in more than one place.
	fps := make([]string, 0, len(byFP))
	for fp := range byFP {
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	for _, fp := range fps {
		places := byFP[fp]
		if len(places) > 1 && fp != "" {
			info("duplicate", "cùng một giá trị (%s) ở %d chỗ: %s", fp, len(places), strings.Join(places, ", "))
		}
	}
	if meta := store.Meta("legacy_imported"); strings.Contains(meta, "dropped_logins") && !strings.Contains(meta, `"dropped_logins":null`) &&
		!strings.Contains(meta, `"dropped_logins":[]`) {
		info("logins_dropped", "login CLI trong tokens.yaml không được chuyển vào kho (pool không dùng login nữa): %s", meta)
	}
	switch rep.KeySource {
	case "file":
		info("key_file", "khóa vault nằm trong file cạnh coord.db — `bomclaw vault keychain` để chuyển vào Keychain")
	case "new":
		info("key_new", "chưa có khóa vault; lần ghi đầu tiên sẽ tạo")
	}
	return rep, nil
}

func byFPHasStore(places []string) (string, bool) {
	for _, p := range places {
		if strings.HasPrefix(p, "store:") {
			return p, true
		}
	}
	return "", false
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// keychainHas is swapped in tests.
var keychainHas = func(service string) bool {
	return osexec.Command("/usr/bin/security", "find-generic-password", "-s", service).Run() == nil
}

// PurgeLegacyProjectEnv removes project-env.json once project variables
// have been imported into coord.db.
func PurgeLegacyProjectEnv(coordPath string) (bool, error) {
	p := filepath.Join(filepath.Dir(coordPath), projectvars.LegacyFile)
	db, err := sql.Open("sqlite", "file:"+coordPath)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var done string
	_ = db.QueryRow(`SELECT value FROM project_vars_meta WHERE key = 'legacy_imported'`).Scan(&done)
	if done == "" {
		return false, errors.New("project-env.json has not been imported yet (open the Ship tab or run `bomclaw env vars` once)")
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
