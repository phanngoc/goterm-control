package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/memory"
)

const memoryUsage = `Usage:
  bomclaw memory search <words> [--limit 6]     entries that match, best first
  bomclaw memory get <file>[:line] [--lines 60] read a memory file, e.g. MEMORY.md:12
  bomclaw memory add <fact>                     append to today's note

This agent's own memory: MEMORY.md and memory/<day>.md under $BOMCLAW_MEMORY_DIR.
What every agent should know goes to ` + "`bomclaw note`" + ` instead.`

// memoryClip is how much of one entry a search prints; get reads the rest.
const memoryClip = 900

// `bomclaw memory` is how a turn looks up what its prompt only names
// (memory/index.go). Not in remoteCommands: the memory is the operator's.
func runMemory(args []string) {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, memoryUsage)
		os.Exit(2)
	}
	if inSandbox() {
		fmt.Fprintln(os.Stderr, "bomclaw memory: not available inside this workspace's sandbox")
		os.Exit(1)
	}
	sub := args[0]
	fs := flag.NewFlagSet("memory "+sub, flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("BOMCLAW_MEMORY_DIR"), "Memory root")
	limit := fs.Int("limit", 6, "search: how many entries")
	lines := fs.Int("lines", 60, "get: how many lines")
	// Words first, flags after, as the usage shows; or the other way round.
	var said []string
	rest := args[1:]
	for len(rest) > 0 {
		if !strings.HasPrefix(rest[0], "-") {
			said, rest = append(said, rest[0]), rest[1:]
			continue
		}
		_ = fs.Parse(rest)
		rest = fs.Args()
	}
	text := strings.Join(said, " ")
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "memory %s: %v\n", sub, err)
		os.Exit(1)
	}
	if *dir == "" {
		fail(fmt.Errorf("which agent's? set --dir (a gateway sets $BOMCLAW_MEMORY_DIR for its turns)"))
	}
	m := memory.NewManager(memory.Config{Enabled: true, Dir: *dir})
	switch sub {
	case "search":
		hits, err := m.Search(text, *limit, time.Now())
		if err != nil {
			fail(err)
		}
		if len(hits) == 0 {
			fmt.Println("nothing in memory about that; try other words, or `bomclaw note search`")
			return
		}
		for _, h := range hits {
			fmt.Printf("%s:%d", h.File, h.Line)
			if h.Of != "" {
				fmt.Printf("  (under: %s)", h.Of)
			}
			body := h.Text
			if r := []rune(body); len(r) > memoryClip {
				body = string(r[:memoryClip]) + fmt.Sprintf("… [%d more characters]", len(r)-memoryClip)
			}
			fmt.Printf("\n%s\n\n", body)
		}
	case "get":
		out, err := m.Read(text, 1, *lines)
		if err != nil {
			fail(err)
		}
		fmt.Println(out)
	case "add":
		if err := m.AppendNote(time.Now(), text); err != nil {
			fail(err)
		}
		fmt.Println("noted in " + m.TodayNotePath(time.Now()))
	default:
		fmt.Fprintln(os.Stderr, memoryUsage)
		os.Exit(2)
	}
}
