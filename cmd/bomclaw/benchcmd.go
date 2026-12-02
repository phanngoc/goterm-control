package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngocp/goterm-control/internal/bench"
	"github.com/ngocp/goterm-control/internal/coord"
	"github.com/ngocp/goterm-control/internal/gateway"
)

func benchUsage() {
	fmt.Fprint(os.Stderr, `Usage: bomclaw bench <command>

  run      Queue a suite on the real task queue, wait, check and score it
  report   Print a saved report, optionally against a baseline
  harvest  Write a draft suite from real work that went wrong (rejected, exhausted, interrupted)

  bomclaw bench run [--suite bench/attention-suite.json] [--to <agent>] [--label "<what changed>"]
                    [--cases a,b] [--timeout 30m] [--out <file.json>] [--baseline <file.json>]
                    [--skip-drafts]
  bomclaw bench report <file.json> [--baseline <file.json>]
  bomclaw bench harvest [--since 720h] [--out <file.json>]

Each case is scored on value (did the check pass, did it ask exactly when it
should) and on what it cost a person (questions, words to read). Bench tasks
are created as "bench": nobody is paged and no result is reported.
`)
}

func runBench(args []string) {
	if len(args) == 0 {
		benchUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "run":
		runBenchRun(args[1:])
	case "report":
		runBenchReport(args[1:])
	case "harvest":
		runBenchHarvest(args[1:])
	default:
		benchUsage()
		os.Exit(1)
	}
}

func runBenchRun(args []string) {
	fs := flag.NewFlagSet("bench run", flag.ExitOnError)
	dbPath := dbFlag(fs)
	suitePath := fs.String("suite", "bench/attention-suite.json", "Suite file")
	to := fs.String("to", "", "Agent to run every case (default: whichever claims it)")
	label := fs.String("label", "", "What this run measures, e.g. \"after prompt change\"")
	cases := fs.String("cases", "", "Comma-separated case ids (default: all)")
	timeout := fs.Duration("timeout", 30*time.Minute, "How long to wait for the whole suite")
	out := fs.String("out", "", "Where to write the JSON report (default: next to the database, under bench/)")
	baseline := fs.String("baseline", "", "A previous report to compare against")
	skipDrafts := fs.Bool("skip-drafts", false, "Run only the cases that have a check; leave harvested drafts out")
	fs.Parse(args)

	var s *bench.Suite
	var err error
	if *skipDrafts {
		if s, err = bench.LoadSuiteWithDrafts(*suitePath); err == nil {
			s = s.Ready()
			err = s.Validate()
		}
	} else {
		s, err = bench.LoadSuite(*suitePath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: %v\n", err)
		os.Exit(1)
	}
	if *cases != "" {
		s = s.Filter(strings.Split(*cases, ","))
		if len(s.Cases) == 0 {
			fmt.Fprintln(os.Stderr, "bench: --cases matched nothing")
			os.Exit(1)
		}
	}
	var base *bench.Report
	if *baseline != "" {
		if base, err = bench.LoadReport(*baseline); err != nil {
			fmt.Fprintf(os.Stderr, "bench: baseline: %v\n", err)
			os.Exit(1)
		}
	}

	db := openCoord(*dbPath)
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rep, err := bench.Run(ctx, db, s, bench.Options{
		To: *to, Label: *label, Timeout: *timeout,
		OnCreated: func(t *coord.Task) { gateway.NotifyTaskCreated(db, t) },
		Log: func(f string, a ...any) {
			fmt.Fprintf(os.Stderr, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(f, a...))
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: %v\n", err)
		os.Exit(1)
	}

	path := *out
	if path == "" {
		dir := filepath.Join(filepath.Dir(*dbPath), "bench")
		_ = os.MkdirAll(dir, 0o755)
		path = filepath.Join(dir, rep.Started.Format("20060102-150405")+".json")
	}
	if err := rep.Save(path); err != nil {
		fmt.Fprintf(os.Stderr, "bench: save: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(bench.Markdown(rep, base))
	fmt.Fprintf(os.Stderr, "report: %s\n", path)
}

func runBenchReport(args []string) {
	fs := flag.NewFlagSet("bench report", flag.ExitOnError)
	baseline := fs.String("baseline", "", "A previous report to compare against")
	path, _ := parseLeading(fs, args)
	if path == "" {
		benchUsage()
		os.Exit(1)
	}
	rep, err := bench.LoadReport(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench: %v\n", err)
		os.Exit(1)
	}
	var base *bench.Report
	if *baseline != "" {
		if base, err = bench.LoadReport(*baseline); err != nil {
			fmt.Fprintf(os.Stderr, "bench: baseline: %v\n", err)
			os.Exit(1)
		}
	}
	fmt.Println(bench.Markdown(rep, base))
}

// runBenchHarvest writes a draft replay suite from the failures on record.
func runBenchHarvest(args []string) {
	fs := flag.NewFlagSet("bench harvest", flag.ExitOnError)
	dbPath := dbFlag(fs)
	since := fs.Duration("since", 30*24*time.Hour, "How far back to look")
	limit := fs.Int("limit", 100, "Most failures to read per kind")
	out := fs.String("out", "", "Where to write the suite (default: next to the database, under bench/)")
	fs.Parse(args)

	db := openCoord(*dbPath)
	defer db.Close()

	s, err := bench.Harvest(db, time.Now().Add(-*since), *limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench harvest: %v\n", err)
		os.Exit(1)
	}
	if len(s.Cases) == 0 {
		fmt.Printf("Nothing went wrong on record in the last %s.\n", *since)
		return
	}
	path := *out
	if path == "" {
		dir := filepath.Join(filepath.Dir(*dbPath), "bench")
		_ = os.MkdirAll(dir, 0o755)
		path = filepath.Join(dir, s.Name+".json")
	}
	if err := s.Save(path); err != nil {
		fmt.Fprintf(os.Stderr, "bench harvest: %v\n", err)
		os.Exit(1)
	}
	fmt.Print(bench.HarvestSummary(s))
	fmt.Fprintf(os.Stderr, "suite: %s\n", path)
}
