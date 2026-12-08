package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ngocp/goterm-control/internal/config"
	"github.com/ngocp/goterm-control/internal/coord"
)

// `bomclaw user …` and `bomclaw workspace …`: the operator's side of accounts
// and workspaces, straight on the shared database. The dashboard does all of
// this too; these exist for the first account on a headless box, for a
// forgotten password, and for scripts.

func openAccountsDB(args []string, name string) (*coord.DB, *flag.FlagSet, []string) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "Path to config file")
	// Flags may come before or after positional args; split them.
	var pos, flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && flagTakesValue(a) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	for _, f := range []string{"email", "name", "role", "slug"} {
		fs.String(f, "", f)
	}
	fs.Int("ttl-hours", 168, "invite lifetime in hours")
	fs.Int("uses", 1, "invite uses (0 = unlimited until expiry)")
	fs.Bool("admin", false, "make the account a platform admin (operator)")
	_ = fs.Parse(flags)
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if !cfg.Coord.IsEnabled() {
		log.Fatal("coord is disabled in this config — accounts and workspaces live in the shared database")
	}
	db, err := openCoordDB(cfg)
	if err != nil {
		log.Fatalf("coord: %v", err)
	}
	return db, fs, pos
}

func flagTakesValue(a string) bool {
	switch strings.TrimLeft(a, "-") {
	case "admin":
		return false
	}
	return true
}

func strFlag(fs *flag.FlagSet, name string) string { return fs.Lookup(name).Value.String() }
func boolFlag(fs *flag.FlagSet, name string) bool  { return fs.Lookup(name).Value.String() == "true" }
func intFlag(fs *flag.FlagSet, name string) int {
	var n int
	fmt.Sscan(fs.Lookup(name).Value.String(), &n)
	return n
}

const userUsage = `usage:
  bomclaw user list
  bomclaw user create <username> [--email e] [--name "Display"] [--admin]
  bomclaw user passwd <username|email>
  bomclaw user admin <username> on|off
  bomclaw user reset-link <username|email>   one-time link (1 hour) to set a new password
  bomclaw user email <username> <email>      set the email it signs in with ("" removes it)`

func runUser(args []string) {
	if len(args) == 0 {
		fmt.Println(userUsage)
		os.Exit(2)
	}
	db, fs, pos := openAccountsDB(args[1:], "user")
	defer db.Close()
	switch args[0] {
	case "list":
		list, err := db.ListAccounts()
		if err != nil {
			log.Fatal(err)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tUSERNAME\tEMAIL\tNAME\tOPERATOR\tWORKSPACES")
		for _, a := range list {
			ws, _ := db.WorkspacesFor(coord.MemberUser, a.ID)
			var names []string
			for _, x := range ws {
				names = append(names, x.Slug+":"+x.Role)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\t%s\n", a.ID, a.Username, a.Email, a.DisplayName, a.PlatformAdmin, strings.Join(names, ","))
		}
		w.Flush()
	case "create":
		if len(pos) != 1 {
			log.Fatal(userUsage)
		}
		n, err := db.CountAccounts()
		if err != nil {
			log.Fatal(err)
		}
		na := coord.NewAccount{Username: pos[0], Email: strFlag(fs, "email"), DisplayName: strFlag(fs, "name"),
			PasswordHash: mustReadPasswordHash(), PlatformAdmin: boolFlag(fs, "admin")}
		if n == 0 {
			// The first account is the operator, and inherits the owner's id.
			na.ID, na.PlatformAdmin = coord.OwnerUserID, true
			if err := db.ValidUsername(na.Username); err != nil {
				log.Fatal(err)
			}
		}
		a, err := db.CreateAccount(na)
		if err != nil {
			log.Fatalf("create: %v", err)
		}
		fmt.Printf("account %s created (id %s, operator=%v)\n", a.Username, a.ID, a.PlatformAdmin)
		if n > 0 {
			fmt.Println("add it to a workspace: bomclaw workspace add-user <slug> " + a.Username)
		}
	case "passwd":
		if len(pos) != 1 {
			log.Fatal(userUsage)
		}
		a, err := db.AccountByLogin(pos[0])
		if err != nil {
			log.Fatalf("%s: %v", pos[0], err)
		}
		if err := db.SetAccountPassword(a.ID, mustReadPasswordHash()); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("password updated for %s — every session of it signed out\n", a.Username)
	case "admin":
		if len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
			log.Fatal(userUsage)
		}
		a, err := db.AccountByLogin(pos[0])
		if err != nil {
			log.Fatalf("%s: %v", pos[0], err)
		}
		if err := db.SetPlatformAdmin(a.ID, pos[1] == "on"); err != nil {
			log.Fatal(err)
		}
		_ = db.DeleteAccountSessions(a.ID) // the new power applies from the next sign-in
		fmt.Printf("%s operator=%s\n", a.Username, pos[1])
	case "email":
		if len(pos) != 2 {
			log.Fatal(userUsage)
		}
		a, err := db.AccountByLogin(pos[0])
		if err != nil {
			log.Fatalf("%s: %v", pos[0], err)
		}
		if err := db.SetAccountEmail(a.ID, pos[1]); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s now signs in as %s or %s\n", a.Username, a.Username, strings.ToLower(strings.TrimSpace(pos[1])))
	case "reset-link":
		if len(pos) != 1 {
			log.Fatal(userUsage)
		}
		a, err := db.AccountByLogin(pos[0])
		if err != nil {
			log.Fatalf("%s: %v", pos[0], err)
		}
		token, err := db.CreatePasswordReset(a.ID, time.Hour)
		if err != nil {
			log.Fatal(err)
		}
		base := "<dashboard-url>"
		if cfg, err := config.Load(fs.Lookup("config").Value.String()); err == nil && cfg.Gateway.Auth.BaseURL() != "" {
			base = cfg.Gateway.Auth.BaseURL()
		}
		fmt.Printf("reset link for %s (one use, 1 hour):\n  %s/reset/%s\n", a.Username, base, token)
	default:
		log.Fatal(userUsage)
	}
}

const workspaceUsage = `usage:
  bomclaw workspace list
  bomclaw workspace create "<name>" --name <owner-username> [--slug s]
  bomclaw workspace members <slug>
  bomclaw workspace add-user <slug> <username> [--role member|admin|owner]
  bomclaw workspace remove-user <slug> <username>
  bomclaw workspace add-agent <slug> <agent-id>
  bomclaw workspace remove-agent <slug> <agent-id>
  bomclaw workspace invite <slug> [--email e] [--role member|admin] [--uses N] [--ttl-hours H]
  bomclaw workspace folders [--fix] [--json]   what of each customer workspace lives outside its folder
  bomclaw workspace erase-sessions <ws-id> [--config p] [--yes]   erase a workspace's conversations from this agent's store`

func runWorkspace(args []string) {
	if len(args) == 0 {
		fmt.Println(workspaceUsage)
		os.Exit(2)
	}
	if args[0] == "folders" {
		runWorkspaceFolders(args[1:])
		return
	}
	if args[0] == "erase-sessions" {
		runWorkspaceEraseSessions(args[1:])
		return
	}
	db, fs, pos := openAccountsDB(args[1:], "workspace")
	defer db.Close()
	ws := func(i int) *coord.WorkspaceInfo {
		if len(pos) <= i {
			log.Fatal(workspaceUsage)
		}
		w, err := db.WorkspaceBySlug(pos[i])
		if err != nil {
			log.Fatalf("workspace %s: %v", pos[i], err)
		}
		return w
	}
	acct := func(i int) *coord.Account {
		if len(pos) <= i {
			log.Fatal(workspaceUsage)
		}
		a, err := db.AccountByLogin(pos[i])
		if err != nil {
			log.Fatalf("account %s: %v", pos[i], err)
		}
		return a
	}
	must := func(err error) {
		if err != nil {
			log.Fatal(err)
		}
	}
	switch args[0] {
	case "list":
		list, err := db.ListWorkspaces()
		must(err)
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "SLUG\tNAME\tPEOPLE\tBOTS\tID")
		for _, x := range list {
			m, _ := db.WorkspaceMembers(x.ID)
			people, bots := 0, 0
			for _, mm := range m {
				if mm.Kind == coord.MemberAgent {
					bots++
				} else {
					people++
				}
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\n", x.Slug, x.Name, people, bots, x.ID)
		}
		w.Flush()
	case "create":
		if len(pos) != 1 || strFlag(fs, "name") == "" {
			log.Fatal(`usage: bomclaw workspace create "<name>" --name <owner-username> [--slug s]`)
		}
		owner, err := db.AccountByLogin(strFlag(fs, "name"))
		must(err)
		w, err := db.CreateWorkspace(pos[0], strFlag(fs, "slug"), owner.ID)
		must(err)
		fmt.Printf("workspace %s (%s) created, owner %s\n", w.Name, w.Slug, owner.Username)
	case "members":
		w := ws(0)
		m, err := db.WorkspaceMembers(w.ID)
		must(err)
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tID\tNAME\tROLE")
		for _, x := range m {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", x.Kind, x.ID, x.DisplayName, x.Role)
		}
		tw.Flush()
	case "add-user":
		w, a := ws(0), acct(1)
		role := strFlag(fs, "role")
		if role == "" {
			role = coord.RoleMember
		}
		must(db.AddWorkspaceMember(w.ID, coord.MemberUser, a.ID, role))
		fmt.Printf("%s is in %s\n", a.Username, w.Slug)
	case "remove-user":
		w, a := ws(0), acct(1)
		must(db.RemoveWorkspaceMember(w.ID, coord.MemberUser, a.ID))
		fmt.Printf("%s removed from %s\n", a.Username, w.Slug)
	case "add-agent", "remove-agent":
		w := ws(0)
		if len(pos) < 2 {
			log.Fatal(workspaceUsage)
		}
		if ok, err := db.IsAgent(pos[1]); err != nil || !ok {
			log.Fatalf("unknown agent %q", pos[1])
		}
		if args[0] == "add-agent" {
			must(db.AddWorkspaceMember(w.ID, coord.MemberAgent, pos[1], coord.RoleMember))
			fmt.Printf("bot %s added to %s\n", pos[1], w.Slug)
		} else {
			must(db.RemoveWorkspaceMember(w.ID, coord.MemberAgent, pos[1]))
			fmt.Printf("bot %s removed from %s\n", pos[1], w.Slug)
		}
	case "invite":
		w := ws(0)
		inv, token, err := db.CreateInvite(w.ID, coord.OwnerUserID, strFlag(fs, "email"), strFlag(fs, "role"),
			time.Duration(intFlag(fs, "ttl-hours"))*time.Hour, intFlag(fs, "uses"))
		must(err)
		fmt.Printf("invite to %s as %s, expires %s\n  <dashboard-url>/invite/%s\n",
			w.Slug, inv.Role, inv.ExpiresAt.Format(time.RFC3339), token)
	default:
		log.Fatal(workspaceUsage)
	}
}
