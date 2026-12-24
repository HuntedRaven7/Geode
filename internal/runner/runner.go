// Package runner executes external commands with redacted logging and dry-run support.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Options controls a single command invocation.
type Options struct {
	Stdin        string
	AllowFailure bool
	Sensitive    bool
	Env          map[string]string
}

// Result is the captured outcome of a command.
type Result struct {
	Argv     []string
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner is the command-execution boundary used by every package.
type Runner interface {
	Run(ctx context.Context, argv []string, opts Options) (Result, error)
}

// Redact replaces every non-empty secret in s with "***".
func Redact(s string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

// FormatArgv renders argv for logs, redacting secrets when the step is sensitive.
func FormatArgv(argv []string, secrets []string) string {
	parts := make([]string, 0, len(argv))
	for _, arg := range argv {
		if len(secrets) > 0 {
			arg = Redact(arg, secrets)
		}
		parts = append(parts, quoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func quoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || r == '=' || r == '@' ||
			r == '+' || r == ',') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Subprocess runs commands directly on the host.
type Subprocess struct {
	Secrets []string
	History [][]string
	Log     io.Writer
}

// Run executes argv and returns its captured output. Unless AllowFailure is set,
// a non-zero exit status is returned as an error with redacted stderr.
func (s *Subprocess) Run(ctx context.Context, argv []string, opts Options) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("empty command")
	}
	secrets := s.Secrets
	if len(secrets) == 0 {
		secrets = []string{}
	}
	logLine := "$ " + FormatArgv(argv, secrets)
	if opts.Sensitive && len(secrets) == 0 {
		// Sensitive steps must never echo raw argv when no secret list is available.
		logLine = "$ [redacted sensitive command]"
	}
	s.logf("%s", Redact(logLine, secrets))
	s.History = append(s.History, append([]string(nil), argv...))

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if opts.Stdin != "" {
		cmd.Stdin = strings.NewReader(opts.Stdin)
	}
	if len(opts.Env) > 0 {
		cmd.Env = os.Environ()
		for k, v := range opts.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := Result{
		Argv:   append([]string(nil), argv...),
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
	}
	if result.Stderr != "" {
		s.logf("stderr: %s", Redact(strings.TrimSpace(result.Stderr), secrets))
	}
	if err != nil && !opts.AllowFailure {
		return result, fmt.Errorf(
			"command failed (exit %d): %s\n%s",
			result.ExitCode,
			FormatArgv(argv, secrets),
			Redact(strings.TrimSpace(result.Stderr), secrets),
		)
	}
	return result, nil
}

func (s *Subprocess) logf(format string, args ...any) {
	if s.Log != nil {
		fmt.Fprintf(s.Log, format+"\n", args...)
	}
}

// DryRun records commands without executing anything. It synthesizes just enough
// lsblk output for guided dry-runs to resolve the discovered DPS root device.
type DryRun struct {
	History      [][]string
	StdinHistory []string
	Log          io.Writer
}

// Run implements Runner without touching the system.
func (d *DryRun) Run(_ context.Context, argv []string, opts Options) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("empty command")
	}
	d.logf("[dry-run] $ %s", FormatArgv(argv, nil))
	d.History = append(d.History, append([]string(nil), argv...))
	d.StdinHistory = append(d.StdinHistory, opts.Stdin)
	var stdout string
	if argv[0] == "lsblk" && hasArg(argv, "PARTTYPE") && len(argv) > 1 {
		disk := argv[len(argv)-1]
		suffix := ""
		if n := len(disk); n > 0 && disk[n-1] >= '0' && disk[n-1] <= '9' {
			suffix = "p"
		}
		stdout = fmt.Sprintf(
			`[{"name":"disk","children":[{"type":"part","parttype":"%s","path":"%s%s3"}]}]`,
			"4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709", disk, suffix,
		)
	}
	return Result{Argv: append([]string(nil), argv...), Stdout: stdout}, nil
}

func (d *DryRun) logf(format string, args ...any) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, format+"\n", args...)
	}
}

func hasArg(argv []string, needle string) bool {
	for _, arg := range argv {
		if strings.Contains(arg, needle) {
			return true
		}
	}
	return false
}

// RequireCommands returns the commands missing from PATH (skipped for DryRun).
func RequireCommands(r Runner, commands []string) []string {
	if _, ok := r.(*DryRun); ok {
		return nil
	}
	var missing []string
	for _, cmd := range commands {
		if _, err := exec.LookPath(cmd); err != nil {
			missing = append(missing, cmd)
		}
	}
	return missing
}
