package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var fakeTools = []string{
	"skopeo", "podman", "sfdisk", "mkfs.fat", "mkfs.ext4", "mkfs.xfs", "mkfs.btrfs",
	"cryptsetup", "blkid", "mount", "umount", "mkdir", "udevadm", "bootc", "lsblk",
	"nmcli", "openssl", "systemctl",
}

var (
	validKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + strings.Repeat("A", 40) + " test@example"
	testHash = "$6$" + strings.Repeat("a", 16) + "$" + strings.Repeat("b", 86)
)

func setupFakeToolchain(t *testing.T) (string, string) {
	t.Helper()
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tools.jsonl")
	capture := t.TempDir()
	nmDir := t.TempDir()
	toolBin := filepath.Join(bin, "faketool")
	build := exec.Command("go", "build", "-o", toolBin, "../../tests/e2e/faketool")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake toolchain: %v\n%s", err, out)
	}
	for _, tool := range fakeTools {
		if err := os.Symlink(toolBin, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TOOLCHAIN_LOG", logPath)
	t.Setenv("FAKE_CAPTURE_DIR", capture)
	t.Setenv("GEODE_MOUNTINFO", "26 20 8:1 / / rw,relatime - ext4 /dev/vdb2 rw,relatime\n")
	t.Setenv("GEODE_CMDLINE", "BOOT_IMAGE=/vmlinuz root=/dev/vdb2 quiet")
	t.Setenv("GEODE_SKIP_NETWORK_WAIT", "1")
	t.Setenv("GEODE_NM_CONNECTIONS", nmDir)
	return logPath, capture
}

type toolCall struct {
	Tool  string   `json:"tool"`
	Argv  []string `json:"argv"`
	Stdin string   `json:"stdin"`
}

func readCalls(t *testing.T, logPath string) []toolCall {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		return nil
	}
	var calls []toolCall
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var call toolCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatalf("invalid tool log line: %v", err)
		}
		calls = append(calls, call)
	}
	return calls
}

func writePreseed(t *testing.T, extra ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "preseed.toml")
	lines := []string{
		`image = "ghcr.io/projectbluefin/dakota:stable"`,
		"acknowledge_destructive = true",
		`disk = "/dev/sda"`,
		`root_ssh_keys = ["` + validKey + `"]`,
		`hostname = "dakota-box"`,
		`username = "alice"`,
		`user_password_hash = "` + testHash + `"`,
		`user_ssh_keys = ["` + validKey + `"]`,
	}
	for _, override := range extra {
		key := strings.SplitN(override, " ", 2)[0]
		lines = slices.DeleteFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, key+" ")
		})
		lines = append(lines, override)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testOptions() Options {
	uefi := true
	return Options{
		IsRoot:       func() bool { return true },
		RequireBlock: func(string) error { return nil },
		UEFI:         &uefi,
	}
}

func TestE2EUnattendedInstall(t *testing.T) {
	logPath, capture := setupFakeToolchain(t)
	preseed := writePreseed(t)
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(),
		[]string{"--config", preseed, "--unattended"}, &stdout, &stderr, testOptions())
	if code != 0 {
		t.Fatalf("expected exit 0, got %d: %s", code, stderr.String())
	}
	calls := readCalls(t, logPath)
	var sawInspect, sawPull, sawToDisk, sawMount, sawFinalize bool
	for _, call := range calls {
		joined := call.Tool + " " + strings.Join(call.Argv, " ")
		if call.Tool == "skopeo" && strings.HasPrefix(joined, "skopeo inspect") {
			sawInspect = true
		}
		if call.Tool == "podman" && strings.Contains(joined, "podman pull") {
			sawPull = true
		}
		if call.Tool == "podman" && strings.Contains(joined, "bootc install to-disk --wipe") {
			sawToDisk = true
		}
		if call.Tool == "bootc" && strings.Contains(joined, "bootc install mount") {
			sawMount = true
		}
		if call.Tool == "bootc" && strings.Contains(joined, "bootc install finalize") {
			sawFinalize = true
		}
	}
	if !sawInspect || !sawPull || !sawToDisk || !sawMount || !sawFinalize {
		t.Fatalf("missing expected command in %d calls", len(calls))
	}
	hostname, err := os.ReadFile(filepath.Join(capture, "deployment/etc/hostname"))
	if err != nil || string(hostname) != "dakota-box\n" {
		t.Fatalf("unexpected deployed hostname: %q %v", hostname, err)
	}
	passwd, err := os.ReadFile(filepath.Join(capture, "deployment/etc/passwd"))
	if err != nil || !strings.Contains(string(passwd), "alice:x:1000:1000:") {
		t.Fatalf("unexpected passwd: %q %v", passwd, err)
	}
	keys, err := os.ReadFile(filepath.Join(capture, "deployment/home/alice/.ssh/authorized_keys"))
	if err != nil || !strings.Contains(string(keys), "ssh-ed25519") {
		t.Fatalf("unexpected authorized_keys: %q %v", keys, err)
	}
}

func TestE2EBootedDiskRefused(t *testing.T) {
	_, _ = setupFakeToolchain(t)
	preseed := writePreseed(t, `disk = "/dev/vdb2"`)
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(),
		[]string{"--config", preseed, "--unattended"}, &stdout, &stderr, testOptions())
	if code != 1 || !strings.Contains(stderr.String(), "refusing to overwrite") {
		t.Fatalf("expected booted disk refusal, got code=%d stderr=%s", code, stderr.String())
	}
}

func TestE2EDryRunAndPrintPlan(t *testing.T) {
	logPath, _ := setupFakeToolchain(t)
	preseed := writePreseed(t)
	var stdout, stderr bytes.Buffer
	if code := Run(context.Background(),
		[]string{"--config", preseed, "--dry-run"}, &stdout, &stderr, testOptions()); code != 0 {
		t.Fatalf("dry-run failed (%d): %s", code, stderr.String())
	}
	if len(readCalls(t, logPath)) != 0 {
		t.Fatal("dry-run executed external commands")
	}
	stdout.Reset()
	if code := Run(context.Background(),
		[]string{"--config", preseed, "--print-plan"}, &stdout, &stderr, testOptions()); code != 0 {
		t.Fatalf("print-plan failed (%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "bootc-install:") || !strings.Contains(stdout.String(), "to-disk") {
		t.Fatalf("unexpected plan output: %s", stdout.String())
	}
	if len(readCalls(t, logPath)) == 0 {
		t.Fatal("print-plan should inspect the real registry")
	}
}

func TestE2EManualLUKSRedaction(t *testing.T) {
	logPath, _ := setupFakeToolchain(t)
	passphrase := "ULTRASECRET-LUKS-PASSPHRASE"
	preseed := writePreseed(t,
		`install_mode = "manual"`,
		`encryption = "luks"`,
		`luks_passphrase = "`+passphrase+`"`)
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(),
		[]string{"--config", preseed, "--unattended"}, &stdout, &stderr, testOptions())
	if code != 0 {
		t.Fatalf("LUKS install failed (%d): %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), passphrase) || strings.Contains(stdout.String(), passphrase) {
		t.Fatal("LUKS passphrase leaked into output")
	}
	calls := readCalls(t, logPath)
	var sawFormat, sawToFilesystem bool
	for _, call := range calls {
		joined := call.Tool + " " + strings.Join(call.Argv, " ")
		if call.Tool == "cryptsetup" && strings.Contains(joined, "luksFormat") {
			sawFormat = true
		}
		if call.Tool == "podman" && strings.Contains(joined, "bootc install to-filesystem") {
			sawToFilesystem = true
		}
	}
	if !sawFormat || !sawToFilesystem {
		t.Fatal("missing LUKS/to-filesystem steps")
	}
}
