package plan

import (
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/image"
	"pgregory.net/rapid"
)

func TestRapidPlanNeverLeaksSecrets(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		passphrase := "LUKSSECRET" + rapid.StringMatching(`[a-z0-9]{8,20}`).Draw(t, "passphrase")
		userPassword := "PWSECRET" + rapid.StringMatching(`[A-Za-z0-9]{8,20}`).Draw(t, "userPassword")
		cfg := config.Default()
		cfg.Image = "ghcr.io/projectbluefin/dakota:stable"
		cfg.Disk = "/dev/sda"
		cfg.InstallMode = rapid.SampledFrom([]string{"guided", "manual"}).Draw(t, "mode")
		cfg.Encryption = rapid.SampledFrom([]string{"", "luks", "tpm2-luks"}).Draw(t, "encryption")
		if cfg.Encryption == "luks" {
			cfg.LUKSPassphrase = passphrase
			cfg.InstallMode = "manual"
		}
		cfg.UserPassword = userPassword
		cfg.RootSSHKeys = []string{validKey}
		cfg.Kargs = rapid.SliceOf(rapid.SampledFrom([]string{"quiet", "nosmt"})).Draw(t, "kargs")

		p, err := BuildPlan(cfg, nil, Options{UEFI: true})
		if err != nil {
			t.Fatalf("unexpected plan error: %v", err)
		}
		if len(p.Steps) == 0 {
			t.Fatal("empty plan")
		}
		for _, step := range p.Steps {
			for _, arg := range step.Argv {
				if strings.ContainsRune(arg, 0) {
					t.Fatal("NUL in argv")
				}
				if cfg.Encryption != "luks" && strings.Contains(arg, passphrase) {
					t.Fatal("passphrase leaked into argv")
				}
				if strings.Contains(arg, userPassword) || strings.Contains(step.Stdin, userPassword) {
					t.Fatal("user password leaked")
				}
			}
		}
		for _, line := range p.SummaryLines() {
			if strings.Contains(line, userPassword) {
				t.Fatal("user password leaked into summary")
			}
		}
	})
}

func TestRapidRefParsingSafe(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.String().Draw(t, "ref")
		ref, err := image.ParseImageRef(raw)
		if err != nil {
			return
		}
		for _, field := range []string{ref.Raw, ref.Canonical(), ref.SkopeoRef(), ref.PodmanRef()} {
			if strings.ContainsAny(field, "\x00\n\r;|&$`") {
				t.Fatalf("unsafe character in %q", field)
			}
		}
		if strings.HasPrefix(ref.Canonical(), "-") {
			t.Fatal("canonical ref starts with dash")
		}
	})
}
