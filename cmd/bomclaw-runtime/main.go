// bomclaw-runtime is the runtime supervisor alone: `bomclaw runtime serve`
// without the rest of bomclaw. The full binary carries every package bomclaw
// has, and their init work and pages cost the supervisor ~37-41 MB RSS
// (22 MB footprint) for a job that needs a fraction of that — more than the
// pm2 daemon it replaced (15 MB). This one is what the service runs.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/ngocp/goterm-control/internal/supervisor"
)

func main() {
	dir := flag.String("dir", supervisor.DefaultDir(), "The supervisor's folder")
	flag.Parse()
	s := supervisor.New(*dir)
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; log.Println("runtime: shutting down (apps keep running)"); cancel() }()
	errc := make(chan error, 1)
	go func() {
		err := s.Serve(ctx)
		if err != nil {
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
}
