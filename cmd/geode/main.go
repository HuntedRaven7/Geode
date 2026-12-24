package main

import (
	"context"
	"os"

	"github.com/HuntedRaven7/Geode/internal/cli"
)

func main() {
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, cli.Options{}))
}
