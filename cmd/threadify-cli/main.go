// threadify manages an existing Threadify Engine over its public APIs.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/ThreadifyDev/cli/internal/cli"
)

var version = "dev"
var commit = "unknown"

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	var (
		sigMu     sync.Mutex
		caughtSig os.Signal
	)
	go func() {
		for {
			select {
			case sig := <-sigCh:
				if sig == syscall.SIGINT && cli.HandleInterrupt() {
					continue
				}
				sigMu.Lock()
				caughtSig = sig
				sigMu.Unlock()
				// Restore default signal behavior immediately so a second Ctrl+C
				// force-exits even if graceful cleanup is still in flight.
				signal.Stop(sigCh)
				cancel()
				return
			case <-ctx.Done():
				signal.Stop(sigCh)
				return
			}
		}
	}()

	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	signal.Stop(sigCh)
	if err != nil {
		sigMu.Lock()
		sig := caughtSig
		sigMu.Unlock()
		if sig != nil && errors.Is(err, context.Canceled) {
			if sig == syscall.SIGTERM {
				os.Exit(143)
			}
			os.Exit(130)
		}
		fmt.Fprintln(os.Stderr, cli.DescribeError(err))
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		_, err := fmt.Fprintf(out, "threadify %s (%s)\n", version, commit)
		return err
	}
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		args = []string{"help"}
	}
	return cli.Run(ctx, args, in, out, stderr)
}
