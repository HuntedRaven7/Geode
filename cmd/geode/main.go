package main

import (
	"context"
	"os"

	"github.com/HuntedRaven7/Geode/internal/cli"
	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/installer"
	"github.com/HuntedRaven7/Geode/internal/runner"
	"github.com/HuntedRaven7/Geode/internal/tui"
)

func main() {
	opts := cli.Options{
		TUI: func(
			cfg config.Config, r runner.Runner, inst *installer.Installer,
			imagePinned, uefi bool,
		) error {
			return tui.Run(cfg, r, inst, imagePinned, uefi)
		},
	}
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, opts))
}
