// Command kilerstack-fnd is the supervisor of the builtin Edge Functions
// runtime. It is the entrypoint of the container image ghcr.io/kilerstack/functions
// and is not meant to run on its own. See internal/functions/runner.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kilerstack/kilerstack/internal/functions/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	s, err := runner.New(runner.LoadConfig())
	if err != nil {
		fmt.Fprintln(os.Stderr, "kilerstack-fnd:", err)
		os.Exit(1)
	}
	if err := s.Serve(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "kilerstack-fnd:", err)
		os.Exit(1)
	}
}
