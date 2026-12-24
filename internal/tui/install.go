package tui

import (
	"context"
	"log"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/image"
	"github.com/HuntedRaven7/Geode/internal/installer"
	"github.com/HuntedRaven7/Geode/internal/plan"
	"github.com/HuntedRaven7/Geode/internal/runner"
)

type installLogMsg string

type installDoneMsg struct {
	err        error
	inspection *image.ImageInspection
	image      string
}

type shellDoneMsg struct{}

// logRunner wraps the real runner and streams redacted command lines into the TUI.
type logRunner struct {
	inner   runner.Runner
	ch      chan tea.Msg
	secrets []string
}

func (l *logRunner) Run(
	ctx context.Context, argv []string, opts runner.Options,
) (runner.Result, error) {
	l.send("$ " + runner.Redact(runner.FormatArgv(argv, l.secrets), l.secrets))
	res, err := l.inner.Run(ctx, argv, opts)
	if res.Stderr != "" {
		for _, line := range strings.Split(strings.TrimRight(runner.Redact(res.Stderr, l.secrets), "\n"), "\n") {
			l.send("stderr: " + line)
		}
	}
	return res, err
}

func (l *logRunner) send(s string) {
	if l.ch == nil {
		return
	}
	for _, line := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		select {
		case l.ch <- installLogMsg(line):
		default:
		}
	}
}

type chanWriter struct {
	ch chan tea.Msg
}

func (c *chanWriter) Write(p []byte) (int, error) {
	if c.ch != nil {
		select {
		case c.ch <- installLogMsg(strings.TrimRight(string(p), "\n")):
		default:
		}
	}
	return len(p), nil
}

// Run launches the interactive Bubble Tea application.
func Run(
	cfg config.Config, r runner.Runner, inst *installer.Installer,
	imagePinned, uefi bool,
) error {
	m := NewModel(cfg, r, inst, imagePinned, uefi)
	p := tea.NewProgram(&m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

// startInstall transitions to the live log screen and returns the installation command.
func (m *Model) startInstall() tea.Cmd {
	m.screen = screenInstalling
	m.logs = []string{"Checking image and preparing install plan..."}
	m.logCh = make(chan tea.Msg, 256)
	wrapped := &logRunner{inner: m.Runner, ch: m.logCh, secrets: m.Cfg.Secrets()}
	inst := *m.Installer
	inst.Runner = wrapped
	inst.Log = newChanLogger(m.logCh)
	cfg := m.Cfg
	uefi := m.UEFI

	ch := m.logCh
	installCmd := func() tea.Msg {
		defer close(ch)
		ctx := context.Background()
		inspection, err := inst.CheckImage(ctx, cfg, true)
		if err != nil {
			return installDoneMsg{err: err}
		}
		p, err := plan.BuildPlan(cfg, &inspection, plan.Options{UEFI: uefi})
		if err != nil {
			return installDoneMsg{err: err}
		}
		if err := inst.Execute(ctx, p, cfg); err != nil {
			return installDoneMsg{err: err}
		}
		return installDoneMsg{inspection: &inspection, image: inspection.Ref.Canonical()}
	}
	return tea.Batch(m.waitLogCmd(), installCmd)
}

func (m *Model) waitLogCmd() tea.Cmd {
	ch := m.logCh
	if ch == nil {
		return nil
	}
	return func() tea.Msg { return <-ch }
}

func newChanLogger(ch chan tea.Msg) *log.Logger {
	return log.New(&chanWriter{ch: ch}, "", 0)
}
