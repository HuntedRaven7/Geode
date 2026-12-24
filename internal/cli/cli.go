// Package cli implements Geode's command-line entry point and install orchestration.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/installer"
	"github.com/HuntedRaven7/Geode/internal/plan"
	"github.com/HuntedRaven7/Geode/internal/runner"
	"github.com/HuntedRaven7/Geode/internal/safety"
)

// Version is the installed Geode release version.
const Version = "0.4.0"

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// Options allows tests and embedders to inject host dependencies.
type Options struct {
	IsRoot       func() bool
	RequireBlock func(string) error
	UEFI         *bool
	TUI          func(config.Config, runner.Runner, *installer.Installer, bool, bool) error
}

func uefiAvailable(opts Options) bool {
	if opts.UEFI != nil {
		return *opts.UEFI
	}
	st, err := os.Stat("/sys/firmware/efi")
	return err == nil && st.IsDir()
}

func isRoot(opts Options) bool {
	if opts.IsRoot != nil {
		return opts.IsRoot()
	}
	return os.Geteuid() == 0
}

func requireBlock(opts Options) func(string) error {
	if opts.RequireBlock != nil {
		return opts.RequireBlock
	}
	return safety.RequireBlockDevice
}

func waitForNetwork(ctx context.Context, r runner.Runner, attempts int) bool {
	for i := 0; i < attempts; i++ {
		res, err := r.Run(ctx, []string{"nmcli", "-t", "-f", "STATE", "general", "status"},
			runner.Options{AllowFailure: true})
		if err == nil && res.ExitCode == 0 && strings.Contains(strings.ToLower(res.Stdout), "connected") {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return false
}

// Run parses args and executes the CLI, returning a process exit code.
func Run(
	ctx context.Context, args []string, stdout, stderr io.Writer, opts Options,
) int {
	fs := flag.NewFlagSet("geode", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var configs stringList
	fs.Var(&configs, "config", "Config file (repeatable); overrides /etc and /live geode config.toml")
	imageRef := fs.String("image", "", "Override the configured image reference")
	disk := fs.String("disk", "", "Override the target disk")
	unattended := fs.Bool("unattended", false, "Install without the TUI")
	dryRun := fs.Bool("dry-run", false, "Log commands without executing them")
	printPlan := fs.Bool("print-plan", false, "Print the install command plan and exit")
	noProbe := fs.Bool("no-probe", false, "Skip probing the image for bootc markers")
	offline := fs.Bool("offline", false, "Install from a locally cached image or OCI store")
	ack := fs.Bool("acknowledge-destructive", false,
		"Confirm disk wipe in unattended mode (never bypasses booted-media guard)")
	logFile := fs.String("log-file", "", "Also write logs to PATH")
	showVersion := fs.Bool("version", false, "Print version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "geode %s\n", Version)
		return 0
	}

	logOutput := stderr
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintf(stderr, "configuration error: cannot open log file: %v\n", err)
			return 2
		}
		defer f.Close()
		logOutput = io.MultiWriter(stderr, f)
	}
	logger := log.New(logOutput, "", log.LstdFlags)

	overrides := map[string]any{}
	if *imageRef != "" {
		overrides["image"] = *imageRef
	}
	if *disk != "" {
		overrides["disk"] = *disk
	}
	if *ack {
		overrides["acknowledge_destructive"] = true
	}
	if *offline {
		overrides["offline"] = true
	}
	paths := configs
	if len(paths) == 0 {
		paths = config.DefaultConfigPaths
	}
	cfg, err := config.Load(paths, overrides)
	if err != nil {
		logger.Printf("configuration error: %s", err)
		return 2
	}

	dry := *dryRun || *printPlan
	r := runner.Runner(&runner.Subprocess{Secrets: cfg.Secrets(), Log: logger.Writer()})
	if dry {
		r = &runner.DryRun{Log: logger.Writer()}
	}
	inst := &installer.Installer{Runner: r, Log: logger, RequireBlock: requireBlock(opts)}
	secrets := cfg.Secrets()

	if !dry && !isRoot(opts) {
		logger.Print("geode must be run as root (from the Debian live ISO)")
		return 1
	}
	if !dry && !cfg.Offline && os.Getenv("GEODE_SKIP_NETWORK_WAIT") != "1" {
		if !waitForNetwork(ctx, r, 10) {
			logger.Print("network may not be connected yet; registry access could fail")
		}
	}
	if cfg.Disk != "" {
		if issues := safety.CheckTargetDisk(ctx, r, cfg.Disk, nil); len(issues) > 0 {
			logger.Printf("unsafe target: %s", runner.Redact(strings.Join(issues, "; "), secrets))
			return 1
		}
	}

	uefi := uefiAvailable(opts)
	if *printPlan {
		realRunner := &runner.Subprocess{Secrets: secrets, Log: logger.Writer()}
		realInst := &installer.Installer{Runner: realRunner}
		inspection, err := realInst.CheckImage(ctx, cfg, false)
		if err != nil {
			logger.Printf("cannot build plan: %s", runner.Redact(err.Error(), secrets))
			return 1
		}
		p, err := plan.BuildPlan(cfg, &inspection, plan.Options{UEFI: uefi})
		if err != nil {
			logger.Printf("cannot build plan: %s", runner.Redact(err.Error(), secrets))
			return 1
		}
		for _, line := range p.SummaryLines() {
			fmt.Fprintln(stdout, runner.Redact(line, secrets))
		}
		return 0
	}

	if *unattended || cfg.AutoInstall {
		missing := cfg.Ready()
		errs := cfg.Validate()
		if len(missing) > 0 || len(errs) > 0 {
			parts := append([]string{}, errs...)
			for _, m := range missing {
				parts = append(parts, "missing "+m)
			}
			logger.Printf("incomplete config: %s", runner.Redact(strings.Join(parts, "; "), secrets))
			return 2
		}
		if !cfg.AcknowledgeDestructive && !dry {
			logger.Print(
				"unattended disk wipe requires acknowledge_destructive = true in config " +
					"or --acknowledge-destructive",
			)
			return 2
		}
		if err := inst.Run(ctx, cfg, nil, !*noProbe, uefi); err != nil {
			logger.Printf("install failed: %s", runner.Redact(err.Error(), secrets))
			return 1
		}
		logger.Print("install complete; remove installation media and reboot")
		if cfg.Reboot && !dry {
			if err := exec.CommandContext(ctx, "systemctl", "reboot").Run(); err != nil {
				logger.Printf("reboot failed: %v", err)
				return 1
			}
		}
		return 0
	}

	if *dryRun {
		p, err := plan.BuildPlan(cfg, nil, plan.Options{UEFI: uefi})
		if err != nil {
			logger.Printf("dry-run failed: %s", runner.Redact(err.Error(), secrets))
			return 1
		}
		if err := inst.Execute(ctx, p, cfg); err != nil {
			logger.Printf("dry-run failed: %s", runner.Redact(err.Error(), secrets))
			return 1
		}
		return 0
	}

	if opts.TUI == nil {
		logger.Print("interactive TUI not linked in this build; use --unattended or --dry-run")
		return 2
	}
	imagePinned := cfg.Image != ""
	if err := opts.TUI(cfg, r, inst, imagePinned, uefi); err != nil {
		logger.Printf("TUI failed: %s", runner.Redact(err.Error(), secrets))
		return 1
	}
	return 0
}
