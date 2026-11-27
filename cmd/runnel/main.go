package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Split174/runnel"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "runnel: cannot determine current directory")
		stop()
		os.Exit(3)
	}
	code := runnel.Execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, root)
	stop()
	os.Exit(code)
}
