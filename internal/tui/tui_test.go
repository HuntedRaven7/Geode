package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/installer"
	"github.com/HuntedRaven7/Geode/internal/runner"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + strings.Repeat("A", 40) + " test@example"

func setSafeEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GEODE_MOUNTINFO", "26 20 8:1 / / rw,relatime - ext4 /dev/vdb2 rw,relatime\n")
	t.Setenv("GEODE_CMDLINE", "BOOT_IMAGE=/vmlinuz root=/dev/vdb2 quiet")
}

func newTestModel() *Model {
	cfg := config.Default()
	cfg.Image = "ghcr.io/projectbluefin/dakota:stable"
	cfg.Disk = "/dev/sda"
	cfg.RootSSHKeys = []string{testKey}
	dry := &runner.DryRun{}
	inst := &installer.Installer{Runner: dry}
	m := NewModel(cfg, dry, inst, true, true)
	return &m
}

func sendKey(m *Model, key tea.KeyMsg) {
	_, _ = m.Update(key)
}

func TestMenuNavigationAndPinnedImage(t *testing.T) {
	setSafeEnv(t)
	m := newTestModel()
	if !strings.Contains(m.View(), "insert container") || !strings.Contains(m.View(), "Main Menu") {
		t.Fatalf("unexpected menu view: %s", m.View())
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter}) // Network
	if m.screen != screenNetwork {
		t.Fatalf("expected network screen, got %d", m.screen)
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenMenu {
		t.Fatal("Esc should return to menu")
	}
	// Select Image (index 3) while pinned: must stay on menu with a message.
	for i := 0; i < 3; i++ {
		sendKey(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenMenu || !strings.Contains(m.message, "pinned") {
		t.Fatalf("pinned image should skip prompt: screen=%d message=%q", m.screen, m.message)
	}
}

func TestFormEntryAndValidation(t *testing.T) {
	setSafeEnv(t)
	m := newTestModel()
	m.menuIndex = 4 // Localization
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenLocalization {
		t.Fatalf("expected localization screen, got %d", m.screen)
	}
	// Replace hostname field.
	for range "geode" {
		sendKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("my-host")})
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.Cfg.Hostname != "my-host" || m.screen != screenMenu {
		t.Fatalf("unexpected hostname/screen: %q %d", m.Cfg.Hostname, m.screen)
	}
	// Disk screen with invalid encryption should report validation error.
	m.menuIndex = 1
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	for i := 0; i < 2; i++ {
		sendKey(m, tea.KeyMsg{Type: tea.KeyTab})
	}
	for range "guided" {
		sendKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("luks")})
	sendKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.errMsg == "" || m.screen != screenDisk {
		t.Fatalf("expected LUKS validation error on disk screen: err=%q screen=%d", m.errMsg, m.screen)
	}
}

func TestConfirmWipeAndLogRedaction(t *testing.T) {
	setSafeEnv(t)
	m := newTestModel()
	m.Cfg.UserPassword = "SUPERSECRET"
	_, cmd := m.confirmInstall()
	if cmd == nil || m.screen != screenConfirmWipe {
		t.Fatalf("expected confirm wipe screen, got %d", m.screen)
	}
	// Wrong confirmation must keep us on the confirm screen.
	sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/dev/sdb")})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenConfirmWipe || m.errMsg == "" {
		t.Fatal("wrong confirmation should show an error")
	}
	for range "/dev/sdb" {
		sendKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/dev/sda")})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenInstalling {
		t.Fatalf("expected installing screen, got %d", m.screen)
	}
	_, _ = m.Update(installLogMsg("openssl passwd -6 -stdin SUPERSECRET"))
	if strings.Contains(m.View(), "SUPERSECRET") {
		t.Fatalf("TUI log leaked secret: %s", m.View())
	}
	_, _ = m.Update(installDoneMsg{image: "ghcr.io/example/bootc:latest"})
	if m.logCh != nil || len(m.logs) == 0 {
		t.Fatal("expected install completion with logs")
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenMenu {
		t.Fatal("Esc after install should return to menu")
	}
}

func TestSummaryRedactsSecrets(t *testing.T) {
	setSafeEnv(t)
	m := newTestModel()
	m.Cfg.LUKSPassphrase = "LUKSSECRET123"
	m.screen = screenSummary
	if strings.Contains(m.View(), "LUKSSECRET123") {
		t.Fatalf("summary leaked secret: %s", m.View())
	}
}
