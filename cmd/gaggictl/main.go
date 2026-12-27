// Command gaggictl controls a GaggiMate-equipped espresso machine.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"gaggictl/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tty := false
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		tty = true
	}
	os.Exit(cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Stdin, tty))
}
