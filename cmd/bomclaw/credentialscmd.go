package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/credentials"
	"github.com/ngocp/goterm-control/internal/secrets"
	"github.com/ngocp/goterm-control/internal/vault"
)

// bomclaw credentials: the one credential store, from a shell.
func runCredentials(args []string) {
	if len(args) == 0 {
		credentialsUsage()
		os.Exit(1)
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("credentials "+cmd, flag.ExitOnError)
	dbPath := dbFlag(fs)
	asJSON := fs.Bool("json", false, "audit: print JSON")
	envFile := fs.String("env", "", "import-env: read this .env file (default: the process environment, which loads ~/.bomclaw/.env)")
	pos, _ := parseAll(fs, rest)
	path := *dbPath
	if path == "" {
		path = coord.DefaultPath()
	}
	store := credentials.OpenTokenStore(path)
	defer store.Close()
	switch cmd {
	case "audit":
		rep, err := credentials.Audit(path, credentials.DefaultEnvFiles())
		if err != nil {
			credFail("credentials audit: %v", err)
		}
		if *asJSON {
			b, _ := json.MarshalIndent(rep, "", "  ")
			fmt.Println(string(b))
			return
		}
		fmt.Printf("vault key: %s\n\n", rep.KeySource)
		for _, e := range rep.Entries {
			fp := ""
			if e.Fingerprint != "" {
				fp = "  #" + e.Fingerprint
			}
			fmt.Printf("%-14s %-40s %-12s %-24s%s  %s\n", trimSource(e.Source), e.Name, e.Kind, e.Hint, fp, e.Note)
		}
		if len(rep.Findings) > 0 {
			fmt.Println()
		}
		for _, f := range rep.Findings {
			mark := "·"
			if f.Level == "warn" {
				mark = "!"
			}
			fmt.Printf("%s %s\n", mark, f.Text)
		}
	case "import-env":
		get := os.Getenv
		if *envFile != "" {
			loadEnv(*envFile)
		}
		names, err := credentials.ImportEnv(store, get)
		if err != nil {
			credFail("credentials import-env: %v", err)
		}
		if len(names) == 0 {
			fmt.Println("nothing new: every model key in the environment is already in the store (or was deleted there)")
			return
		}
		fmt.Printf("imported %s\n", strings.Join(names, ", "))
	case "verify":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if len(pos) == 2 {
			ok, detail, err := credentials.VerifyStored(ctx, store, pos[0], pos[1])
			if err != nil {
				credFail("credentials verify: %v", err)
			}
			fmt.Printf("%v — %s\n", map[bool]string{true: "ok", false: "FAILED"}[ok], detail)
			return
		}
		n, failed, err := credentials.VerifyAll(ctx, store)
		if err != nil {
			credFail("credentials verify: %v", err)
		}
		fmt.Printf("checked %d API key(s), %d failed\n", n, len(failed))
		for _, f := range failed {
			fmt.Println("  " + f)
		}
	case "purge-legacy":
		if ok, err := store.PurgeLegacy(); err != nil {
			credFail("credentials purge-legacy: %v", err)
		} else if ok {
			fmt.Printf("removed %s\n", store.LegacyPath())
		}
		if ok, err := credentials.PurgeLegacyProjectEnv(path); err != nil {
			fmt.Fprintf(os.Stderr, "project-env.json: %v\n", err)
		} else if ok {
			fmt.Println("removed project-env.json")
		}
	default:
		credentialsUsage()
		os.Exit(1)
	}
}

func trimSource(s string) string {
	if strings.HasPrefix(s, ".env:") {
		return ".env"
	}
	return s
}

func credFail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

func credentialsUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bomclaw credentials <command>

Every model credential — the claude pool's setup-tokens and Console keys,
codex's accounts, the other providers' API keys — lives in one store: its
description in coord.db (table credentials), its value sealed under the
vault key. The Accounts page edits it; values are never printed.

  audit [--json]            Every place a credential lives on this machine
                            (store, .env, secrets.yaml, tokens.yaml, CLI
                            logins) and what to do about it
  import-env [--env FILE]   Bring .env's model keys into the store:
                            ANTHROPIC_API_KEY becomes the claude failover
                            account "env", vendor keys their "env" key
  verify [provider name]    Check stored API keys against their providers
  purge-legacy              Delete tokens.yaml and project-env.json (values in
                            the clear) once their import has been checked

See also: bomclaw vault keychain, bomclaw secrets seal.`)
}

// bomclaw vault: where the master key lives.
func runVault(args []string) {
	fs := flag.NewFlagSet("vault", flag.ExitOnError)
	dbPath := dbFlag(fs)
	remove := fs.Bool("remove-file", false, "keychain: delete the key file after the Keychain gave the key back")
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: bomclaw vault status | keychain [--remove-file]")
		os.Exit(1)
	}
	cmd := args[0]
	_, _ = parseAll(fs, args[1:])
	path := *dbPath
	if path == "" {
		path = coord.DefaultPath()
	}
	switch cmd {
	case "status":
		fmt.Printf("master key: %s\n", vault.KeySource(path))
	case "keychain":
		if err := vault.MoveKeyToKeychain(path, *remove); err != nil {
			credFail("vault keychain: %v", err)
		}
		fmt.Println("the vault key is in the macOS Keychain (bomclaw-vault-key); it is read from there first")
		if !*remove {
			fmt.Println("the key file is kept as a fallback — rerun with --remove-file once the gateways run fine after a restart")
		}
	default:
		fmt.Fprintln(os.Stderr, "Usage: bomclaw vault status | keychain [--remove-file]")
		os.Exit(1)
	}
}

// sealSecretsFile is `bomclaw secrets seal`.
func sealSecretsFile(store *secrets.Store) {
	n, err := store.SealAll()
	if err != nil {
		credFail("secrets seal: %v", err)
	}
	fmt.Printf("sealed %d value(s) in %s\n", n, store.Path())
}

// credentialUpkeep runs in the dashboard, the one process per machine that
// is always up: it brings .env's model keys into the store once, seals any
// value secrets.yaml still holds in the clear, and checks every stored API
// key once a day so a revoked one shows on the Accounts page before a turn
// trips over it.
func credentialUpkeep(ctx context.Context, coordPath string) {
	store := credentials.OpenTokenStore(coordPath)
	defer store.Close()
	if names, err := credentials.ImportEnv(store, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "credentials: import from .env: %v\n", err)
	} else if len(names) > 0 {
		fmt.Fprintf(os.Stderr, "credentials: brought %s in from .env\n", strings.Join(names, ", "))
	}
	if n, err := secrets.New(secrets.PathBeside(coordPath)).SealAll(); err != nil {
		fmt.Fprintf(os.Stderr, "credentials: sealing secrets.yaml: %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "credentials: sealed %d value(s) in secrets.yaml\n", n)
	}
	verify := func() {
		vctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		n, failed, err := credentials.VerifyAll(vctx, store)
		if err != nil {
			fmt.Fprintf(os.Stderr, "credentials: daily check: %v\n", err)
			return
		}
		if len(failed) > 0 {
			fmt.Fprintf(os.Stderr, "credentials: daily check: %d of %d API keys failed: %s\n", len(failed), n, strings.Join(failed, "; "))
		}
	}
	// First check a little after start, so a restart storm does not hammer
	// the providers; then daily.
	select {
	case <-ctx.Done():
		return
	case <-time.After(2 * time.Minute):
	}
	verify()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			verify()
		}
	}
}
