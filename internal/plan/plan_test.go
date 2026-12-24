package plan

import (
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/image"
)

var validKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + strings.Repeat("A", 40) + " test@example"

func baseConfig() config.Config {
	cfg := config.Default()
	cfg.Image = "ghcr.io/projectbluefin/dakota:stable"
	cfg.Disk = "/dev/sda"
	cfg.RootSSHKeys = []string{validKey}
	return cfg
}

func TestGuidedPlan(t *testing.T) {
	cfg := baseConfig()
	inspection := image.ImageInspection{Markers: image.ImageMarkers{HasBootcBinary: true}}
	inspection.Markers.HasComposefsMarker = true
	p, err := BuildPlan(cfg, &inspection, Options{UEFI: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != "guided" || len(p.Steps) < 6 {
		t.Fatalf("unexpected plan: %+v", p)
	}
	if p.Steps[0].Name != "pull" {
		t.Fatalf("expected pull first, got %s", p.Steps[0].Name)
	}
	install := findStep(p, "bootc-install")
	if install == nil || !contains(install.Argv, "to-disk") || !contains(install.Argv, "--wipe") {
		t.Fatalf("unexpected bootc-install: %+v", install)
	}
	if _, ok := install.StageFiles["authorized_keys"]; !ok {
		t.Fatal("missing staged authorized_keys")
	}
}

func TestManualLUKSPlan(t *testing.T) {
	cfg := baseConfig()
	cfg.InstallMode = "manual"
	cfg.Encryption = "luks"
	cfg.LUKSPassphrase = "topsecret-passphrase"
	p, err := BuildPlan(cfg, nil, Options{UEFI: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != "manual" || p.Layout == nil || len(p.Layout.Partitions) != 3 {
		t.Fatalf("unexpected manual layout: %+v", p.Layout)
	}
	if findStep(p, "partition") == nil || findStep(p, "luks-format") == nil ||
		findStep(p, "luks-open") == nil || findStep(p, "luks-close") == nil {
		t.Fatal("missing manual/LUKS steps")
	}
	install := findStep(p, "bootc-install")
	if install == nil || !contains(install.Argv, "to-filesystem") {
		t.Fatalf("expected to-filesystem: %+v", install)
	}
	if install.StageFiles["luks.key"] != cfg.LUKSPassphrase {
		t.Fatal("LUKS key not staged")
	}
	for _, line := range p.SummaryLines() {
		if strings.Contains(line, cfg.LUKSPassphrase) {
			t.Fatal("LUKS passphrase leaked into plan summary")
		}
	}
}

func TestOfflineOCIAndBootStack(t *testing.T) {
	cfg := baseConfig()
	cfg.Image = "oci:/opt/geode/image:latest"
	cfg.Offline = true
	p, err := BuildPlan(cfg, nil, Options{UEFI: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Name != "import-local-image" ||
		!contains(p.Steps[0].Argv, "containers-storage:"+OfflineTag) {
		t.Fatalf("unexpected offline steps: %+v", p.Steps[0])
	}
	composefs := &image.ImageInspection{Markers: image.ImageMarkers{HasComposefsMarker: true}}
	stack, esp, sep := BootStack(cfg, composefs)
	if stack != "systemd-boot" || esp != "2G" || sep {
		t.Fatalf("unexpected composefs boot stack: %s %s %v", stack, esp, sep)
	}
	stack, esp, sep = BootStack(cfg, nil)
	if stack != "grub2" || esp != "512M" || sep {
		t.Fatalf("unexpected default boot stack: %s %s %v", stack, esp, sep)
	}
}

func findStep(p InstallPlan, name string) *Step {
	for i := range p.Steps {
		if p.Steps[i].Name == name {
			return &p.Steps[i]
		}
	}
	return nil
}

func contains(list []string, needle string) bool {
	for _, s := range list {
		if s == needle {
			return true
		}
	}
	return false
}
