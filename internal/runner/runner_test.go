package runner

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRedactAndFormatArgv(t *testing.T) {
	secrets := []string{"hunter2", ""}
	if got := Redact("password=hunter2", secrets); got != "password=***" {
		t.Fatalf("unexpected redaction: %q", got)
	}
	if got := FormatArgv([]string{"cryptsetup", "--key-file", "/run/geode/luks.key", "pass=hunter2"}, secrets); got != "cryptsetup --key-file /run/geode/luks.key 'pass=***'" {
		t.Fatalf("unexpected formatted argv: %q", got)
	}
}

func TestSubprocessRunAndDryRun(t *testing.T) {
	ctx := context.Background()
	var log bytes.Buffer
	s := &Subprocess{Secrets: []string{"topsecret"}, Log: &log}
	res, err := s.Run(ctx, []string{"sh", "-c", "printf out; printf err >&2"},
		Options{Stdin: "input", Sensitive: true})
	if err != nil || res.Stdout != "out" || res.Stderr != "err" {
		t.Fatalf("unexpected result: %+v %v", res, err)
	}
	fail, err := s.Run(ctx, []string{"sh", "-c", "echo topsecret >&2; exit 3"}, Options{AllowFailure: true})
	if err != nil || fail.ExitCode != 3 {
		t.Fatalf("unexpected failing result: %+v %v", fail, err)
	}
	if strings.Contains(log.String(), "topsecret") {
		t.Fatal("stderr was logged unredacted")
	}
	if _, err := s.Run(ctx, nil, Options{}); err == nil {
		t.Fatal("expected error for empty command")
	}
	if _, err := s.Run(ctx, []string{"sh", "-c", "exit 7"}, Options{}); err == nil {
		t.Fatal("expected error for non-zero exit")
	}

	d := &DryRun{}
	dRes, err := d.Run(ctx, []string{"lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", "/dev/sda"}, Options{})
	if err != nil || !strings.Contains(dRes.Stdout, "/dev/sda3") {
		t.Fatalf("unexpected dry-run lsblk output: %+v %v", dRes, err)
	}
	if missing := RequireCommands(d, []string{"definitely-missing-tool"}); len(missing) != 0 {
		t.Fatal("dry-run should not require commands")
	}
}
