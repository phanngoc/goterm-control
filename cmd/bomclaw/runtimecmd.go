package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ngocp/goterm-control/internal/daemon"
	"github.com/ngocp/goterm-control/internal/supervisor"
)

const runtimeUsage = `Usage: bomclaw runtime <command>

  serve        run the supervisor in the foreground (what the service runs)
  install      install it as a service (macOS LaunchAgent com.bomclaw.runtime)
  uninstall    remove the service; the apps it runs keep running, unsupervised
  restart      restart the supervisor; the apps keep running and are adopted
  status       the service, and every app it runs

The runtime supervisor runs project servers in place of pm2: one per machine,
apps defined in ~/.goterm-shared/runtime/apps/<name>.json (bomclaw infra run
writes them), logs in ~/.goterm-shared/runtime/logs. On Linux run serve under
deploy/linux/bomclaw-runtime.service.`

func runRuntime(args []string) {
	sub := "status"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("runtime "+sub, flag.ExitOnError)
	dir := fs.String("dir", supervisor.DefaultDir(), "The supervisor's folder")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, runtimeUsage) }
	fs.Parse(args)

	switch sub {
	case "serve":
		s := supervisor.New(*dir)
		ctx, cancel := context.WithCancel(context.Background())
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		go func() { <-sig; log.Println("runtime: shutting down (apps keep running)"); cancel() }()
		errc := make(chan error, 1)
		go func() {
			err := s.Serve(ctx)
			if err != nil {
				// Without the socket nothing can ask or tell the supervisor
				// anything; better to exit and be restarted than run deaf.
				log.Printf("runtime: socket: %v", err)
				cancel()
			}
			errc <- err
		}()
		log.Printf("runtime: supervising %s", *dir)
		if err := s.Run(ctx); err != nil {
			log.Fatalf("runtime: %v", err)
		}
		cancel()
		<-errc
	case "install":
		svc, err := daemon.ResolveRuntime()
		runtimeExit(err)
		bin, err := resolveBinaryPath()
		runtimeExit(err)
		// The small binary when it is there (cmd/bomclaw-runtime, 7 MB RSS
		// against this one's ~40); `bomclaw runtime serve` otherwise.
		command := "runtime serve"
		if small := filepath.Join(filepath.Dir(bin), "bomclaw-runtime"); fileIsExec(small) {
			bin, command = small, ""
		}
		env := map[string]string{}
		if home, err := os.UserHomeDir(); err == nil {
			env["HOME"] = home
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		runtimeExit(svc.Install(ctx, daemon.InstallArgs{BinaryPath: bin, Command: command, NoCommand: command == "",
			Environment: env, Description: "BomClaw runtime supervisor", Force: true, AbandonProcessGroup: true}))
		fmt.Printf("Runtime supervisor installed (%s)\n", svc.UnitPath())
	case "uninstall", "restart":
		svc, err := daemon.ResolveRuntime()
		runtimeExit(err)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if sub == "uninstall" {
			runtimeExit(svc.Uninstall(ctx))
		} else {
			runtimeExit(svc.Restart(ctx))
		}
		fmt.Printf("runtime: %s done\n", sub)
	case "status":
		if svc, err := daemon.ResolveRuntime(); err == nil {
			if rt, err := svc.ReadRuntime(); err == nil {
				fmt.Printf("service %s: %s", svc.UnitPath(), rt.Status)
				if rt.PID > 0 {
					fmt.Printf(", pid %d", rt.PID)
				}
				fmt.Println()
			}
		}
		apps, err := supervisor.Client{Dir: *dir}.List()
		if err != nil {
			fmt.Println("!", err)
		}
		for _, a := range apps {
			fmt.Printf("  %-28s %-12s pid %-7d %5.0fM  ↺%d  %s\n", a.Name, a.State, a.PID, float64(a.RSS)/(1<<20), a.Restarts, a.LastExit)
		}
	default:
		fs.Usage()
		os.Exit(1)
	}
}

func fileIsExec(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func runtimeExit(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "runtime: %v\n", err)
		os.Exit(1)
	}
}
