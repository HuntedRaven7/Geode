package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const validKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + "A" + strings.Repeat("A", 40) + " test@example"

func TestLoadLayersAndOverrides(t *testing.T) {
	dir := t.TempDir()
	etc := filepath.Join(dir, "etc.toml")
	live := filepath.Join(dir, "live.toml")
	if err := os.WriteFile(etc, []byte(`image = "ghcr.io/projectbluefin/dakota:stable"
hostname = "from-etc"
root_ssh_keys = ["`+validKey+`"]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte("hostname = \"from-live\"\ndisk = \"/dev/nvme0n1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]string{etc, live, filepath.Join(dir, "missing.toml")}, map[string]any{
		"hostname": "from-cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "ghcr.io/projectbluefin/dakota:stable" || cfg.Hostname != "from-cli" ||
		cfg.Disk != "/dev/nvme0n1" || !reflect.DeepEqual(cfg.RootSSHKeys, []string{validKey}) {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if len(cfg.Ready()) != 0 {
		t.Fatalf("expected ready config, missing: %v", cfg.Ready())
	}
}

func TestStrictParsing(t *testing.T) {
	if _, err := ParseMap(map[string]any{"banana": int64(1)}); err == nil ||
		!strings.Contains(err.Error(), "unknown config keys: banana") {
		t.Fatalf("expected unknown key error, got %v", err)
	}
	if _, err := ParseMap(map[string]any{"hostname": int64(5)}); err == nil ||
		!strings.Contains(err.Error(), "must be a string") {
		t.Fatalf("expected string type error, got %v", err)
	}
	if _, err := ParseMap(map[string]any{"root_ssh_keys": []any{int64(1)}}); err == nil ||
		!strings.Contains(err.Error(), "must be a list of strings") {
		t.Fatalf("expected list type error, got %v", err)
	}
	if _, err := ParseTOML([]byte("image = [unclosed")); err == nil {
		t.Fatal("expected TOML decode error")
	}
}

func TestValidateRejectsUnsafeValues(t *testing.T) {
	cases := []struct {
		key string
		val any
	}{
		{"hostname", "bad host"},
		{"hostname", strings.Repeat("a", 64)},
		{"locale", "en;rm -rf"},
		{"timezone", "../../etc"},
		{"keymap", "us\n"},
		{"username", "0bad"},
		{"filesystem", "ntfs"},
		{"bootloader", "lilo"},
		{"install_mode", "magic"},
		{"extra_etc_files", map[string]any{"../escape": "x"}},
		{"kargs", []any{"console=ttyS0\nreboot"}},
		{"root_ssh_keys", []any{"not a key"}},
	}
	for _, tc := range cases {
		if _, err := ParseMap(map[string]any{tc.key: tc.val}); err == nil {
			t.Errorf("expected validation error for %s=%v", tc.key, tc.val)
		}
	}
	cfg := Default()
	cfg.Encryption = "luks"
	cfg.LUKSPassphrase = "hunter2"
	if cfg.EffectiveInstallMode() != "manual" {
		t.Fatal("passphrase LUKS must force manual mode")
	}
}

func TestRedactionAndTOMLRoundTrip(t *testing.T) {
	cfg := Default()
	cfg.Image = "ghcr.io/projectbluefin/dakota:stable"
	cfg.LUKSPassphrase = "topsecret"
	cfg.UserPassword = "hunter2"
	if strings.Contains(cfg.ToTOML(), "topsecret") || strings.Contains(cfg.ToTOML(), "hunter2") {
		t.Fatal("ToTOML leaked secrets")
	}
	parsed, err := ParseTOML([]byte(cfg.ToTOML()))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Image != cfg.Image || parsed.Hostname != cfg.Hostname {
		t.Fatalf("round trip mismatch: %+v", parsed)
	}
}

func TestSafeEtcPathAndSSHKey(t *testing.T) {
	for _, good := range []string{"hosts", "ssh/sshd_config.d/10.conf"} {
		if !IsSafeEtcPath(good) {
			t.Errorf("expected safe path %q", good)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "../passwd", "a/../../b", "a\x00b", "a/./b"} {
		if IsSafeEtcPath(bad) {
			t.Errorf("expected unsafe path %q", bad)
		}
	}
	if !IsValidSSHKey(validKey) || IsValidSSHKey("ssh-ed25519 short\n") || IsValidSSHKey("echo hi") {
		t.Fatal("SSH key validation broken")
	}
}
