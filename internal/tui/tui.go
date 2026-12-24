// Package tui implements Geode's interactive Bubble Tea interface.
package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/disks"
	"github.com/HuntedRaven7/Geode/internal/image"
	"github.com/HuntedRaven7/Geode/internal/installer"
	"github.com/HuntedRaven7/Geode/internal/runner"
	"github.com/HuntedRaven7/Geode/internal/safety"
)

type screen int

const (
	screenMenu screen = iota
	screenNetwork
	screenDisk
	screenFilesystem
	screenImage
	screenLocalization
	screenUser
	screenKargs
	screenSummary
	screenConfirmWipe
	screenInstalling
)

var menuItems = []string{
	"Network", "Disk", "Filesystem", "Image", "Localization",
	"User & keys", "Kernel args", "Summary", "Recovery shell", "Quit",
}

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("27"))
	focusStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("37"))
	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	errorStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	okStyle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("46"))
)

type field struct {
	key   string
	label string
	value string
	mask  bool
}

// Model is the Bubble Tea state machine for all Geode screens.
type Model struct {
	Cfg         config.Config
	Runner      runner.Runner
	Installer   *installer.Installer
	ImagePinned bool
	UEFI        bool

	screen      screen
	menuIndex   int
	fields      []field
	cursor      int
	disks       []disks.DiskInfo
	wifi        []string
	inspection  *image.ImageInspection
	message     string
	errMsg      string
	logs        []string
	width       int
	height      int
	logCh       chan tea.Msg
	confirmDisk string
	quitting    bool
}

// NewModel constructs a Model ready to run.
func NewModel(
	cfg config.Config, r runner.Runner, inst *installer.Installer, imagePinned, uefi bool,
) Model {
	return Model{
		Cfg: cfg, Runner: r, Installer: inst,
		ImagePinned: imagePinned, UEFI: uefi,
		screen: screenMenu,
	}
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd { return nil }

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case installLogMsg:
		if m.screen != screenInstalling {
			return m, nil
		}
		m.appendLog(string(msg))
		return m, m.waitLogCmd()
	case installDoneMsg:
		m.logCh = nil
		if msg.err != nil {
			m.errMsg = runner.Redact(msg.err.Error(), m.Cfg.Secrets())
			m.screen = screenMenu
			return m, nil
		}
		m.inspection = msg.inspection
		m.message = fmt.Sprintf(
			"Install complete for %s. Remove installation media and reboot.", msg.image,
		)
		m.appendLog(m.message)
		m.appendLog("Press Esc to return to the main menu.")
		return m, nil
	case shellDoneMsg:
		return m, nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) appendLog(line string) {
	for _, part := range strings.Split(strings.TrimRight(line, "\n"), "\n") {
		m.logs = append(m.logs, part)
	}
	if len(m.logs) > 400 {
		m.logs = m.logs[len(m.logs)-400:]
	}
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		m.quitting = true
		return m, tea.Quit
	}
	if m.screen == screenInstalling {
		if msg.Type == tea.KeyEsc && m.logCh == nil {
			m.openMenu()
		} else if msg.String() == "q" && m.logCh == nil {
			m.quitting = true
			return m, tea.Quit
		}
		return m, nil
	}
	if msg.Type == tea.KeyEsc {
		if m.screen == screenMenu {
			m.quitting = true
			return m, tea.Quit
		}
		m.openMenu()
		return m, nil
	}
	switch m.screen {
	case screenMenu:
		return m.handleMenuKey(msg)
	case screenSummary:
		if msg.String() == "q" {
			m.quitting = true
			return m, tea.Quit
		}
		if msg.Type == tea.KeyEnter {
			return m, m.confirmInstall()
		}
		return m, nil
	default:
		return m.handleFormKey(msg)
	}
}

func (m *Model) handleMenuKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "Q":
		m.quitting = true
		return m, tea.Quit
	case "up", "k":
		m.menuIndex = (m.menuIndex - 1 + len(menuItems)) % len(menuItems)
	case "down", "j":
		m.menuIndex = (m.menuIndex + 1) % len(menuItems)
	case "i", "I":
		return m, m.confirmInstall()
	case "enter":
		return m, m.selectMenu()
	}
	return m, nil
}

func (m *Model) selectMenu() tea.Cmd {
	switch menuItems[m.menuIndex] {
	case "Network":
		m.openNetwork()
	case "Disk":
		m.openDisk()
	case "Filesystem":
		m.openForm(screenFilesystem, []field{
			{key: "filesystem", label: "Filesystem (blank = image default, ext4/xfs/btrfs): ",
				value: m.Cfg.Filesystem},
		})
	case "Image":
		if m.ImagePinned {
			m.openMenu()
			m.message = "Image is pinned by /etc/geode/config.toml"
			return nil
		}
		m.openForm(screenImage, []field{
			{key: "image", label: "insert container: ", value: m.Cfg.Image},
		})
	case "Localization":
		m.openForm(screenLocalization, []field{
			{key: "hostname", label: "Hostname: ", value: m.Cfg.Hostname},
			{key: "locale", label: "Locale: ", value: m.Cfg.Locale},
			{key: "timezone", label: "Timezone: ", value: m.Cfg.Timezone},
			{key: "keymap", label: "Keymap: ", value: m.Cfg.Keymap},
		})
	case "User & keys":
		m.openForm(screenUser, []field{
			{key: "username", label: "Username (optional): ", value: m.Cfg.Username},
			{key: "user_password", label: "User password (optional): ", mask: true},
			{key: "root_ssh_keys", label: "Root SSH public key(s), comma-separated: ",
				value: strings.Join(m.Cfg.RootSSHKeys, ", ")},
			{key: "pull_secret", label: "Registry pull secret path (optional): ", value: m.Cfg.PullSecret},
		})
	case "Kernel args":
		m.openForm(screenKargs, []field{
			{key: "kargs", label: "Space-separated kargs: ", value: strings.Join(m.Cfg.Kargs, " ")},
		})
	case "Summary":
		m.screen = screenSummary
		m.errMsg = ""
	case "Recovery shell":
		return m.openRecoveryShell()
	case "Quit":
		m.quitting = true
		return tea.Quit
	}
	return nil
}

func (m *Model) openMenu() {
	m.screen = screenMenu
	m.errMsg = ""
}

func (m *Model) openForm(s screen, fields []field) {
	m.screen = s
	m.fields = fields
	m.cursor = 0
	m.errMsg = ""
}

func (m *Model) openDisk() {
	m.disks = disks.ListDisks(context.Background(), m.Runner)
	m.openForm(screenDisk, []field{
		{key: "disk", label: "Device (e.g. /dev/sda): ", value: m.Cfg.Disk},
		{key: "install_mode", label: "Mode (guided/manual): ", value: m.Cfg.InstallMode},
		{key: "encryption", label: "Encryption (none/luks/tpm2-luks): ",
			value: orDefault(m.Cfg.Encryption, "none")},
		{key: "luks_passphrase", label: "LUKS passphrase: ", mask: true},
	})
}

func (m *Model) openNetwork() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := m.Runner.Run(ctx,
		[]string{"nmcli", "-t", "-f", "SSID,SIGNAL,SECURITY", "dev", "wifi", "list"},
		runner.Options{AllowFailure: true})
	m.wifi = nil
	if err == nil && res.ExitCode == 0 {
		for _, line := range strings.Split(res.Stdout, "\n") {
			if parts := strings.Split(line, ":"); len(parts) > 0 && parts[0] != "" {
				m.wifi = append(m.wifi, parts[0])
			}
		}
	}
	m.openForm(screenNetwork, []field{
		{key: "wifi_ssid", label: "SSID: ", value: orDefault(m.Cfg.WifiSSID, "")},
		{key: "wifi_password", label: "Wi-Fi password: ", mask: true},
	})
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (m *Model) openRecoveryShell() tea.Cmd {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	return tea.ExecProcess(exec.Command(shell), func(error) tea.Msg {
		return shellDoneMsg{}
	})
}

func (m *Model) handleFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(m.fields) == 0 {
		return m, nil
	}
	switch msg.Type {
	case tea.KeyTab:
		m.cursor = (m.cursor + 1) % len(m.fields)
	case tea.KeyShiftTab, tea.KeyUp:
		m.cursor = (m.cursor - 1 + len(m.fields)) % len(m.fields)
	case tea.KeyDown:
		m.cursor = (m.cursor + 1) % len(m.fields)
	case tea.KeyBackspace:
		v := []rune(m.fields[m.cursor].value)
		if len(v) > 0 {
			m.fields[m.cursor].value = string(v[:len(v)-1])
		}
	case tea.KeyEnter:
		return m, m.submitForm()
	case tea.KeyRunes:
		m.fields[m.cursor].value += string(msg.Runes)
	}
	return m, nil
}

func (m *Model) formValues() map[string]string {
	values := make(map[string]string, len(m.fields))
	for _, f := range m.fields {
		values[f.key] = strings.TrimSpace(f.value)
	}
	return values
}

func (m *Model) submitForm() tea.Cmd {
	values := m.formValues()
	switch m.screen {
	case screenNetwork:
		ssid, password := values["wifi_ssid"], values["wifi_password"]
		if ssid != "" && password != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			res, err := m.Runner.Run(ctx,
				[]string{"nmcli", "dev", "wifi", "connect", ssid, "password", password},
				runner.Options{Sensitive: true, AllowFailure: true})
			if err != nil || res.ExitCode != 0 {
				m.errMsg = "Wi-Fi connect failed: " + runner.Redact(strings.TrimSpace(res.Stderr), m.Cfg.Secrets())
				return nil
			}
		}
		m.Cfg.WifiSSID = ssid
		m.message = "Network configured: " + orDefault(ssid, "wired")
	case screenDisk:
		m.Cfg.Disk = values["disk"]
		m.Cfg.InstallMode = orDefault(values["install_mode"], "guided")
		enc := values["encryption"]
		if enc == "none" {
			enc = ""
		}
		m.Cfg.Encryption = enc
		m.Cfg.LUKSPassphrase = values["luks_passphrase"]
		if errs := m.Cfg.Validate(); len(errs) > 0 {
			m.errMsg = strings.Join(errs, "; ")
			return nil
		}
		m.message = fmt.Sprintf("Disk %s (%s)", m.Cfg.Disk, m.Cfg.EffectiveInstallMode())
	case screenFilesystem:
		fs := values["filesystem"]
		if fs != "" && !contains(config.Fileystems, fs) {
			m.errMsg = "unsupported filesystem: " + fs
			return nil
		}
		m.Cfg.Filesystem = fs
		m.message = "Filesystem: " + orDefault(fs, "image default")
	case screenImage:
		raw := values["image"]
		inspection, err := image.InspectImage(context.Background(), m.Runner, raw, image.InspectOptions{
			PullSecret:   m.Cfg.PullSecret,
			Probe:        true,
			AllowUnknown: m.Cfg.AllowUnknownImage,
		})
		if err != nil {
			m.errMsg = runner.Redact(err.Error(), m.Cfg.Secrets())
			return nil
		}
		m.inspection = &inspection
		m.Cfg.Image = raw
		m.message = fmt.Sprintf("Image verified: %s (%s)", inspection.Ref.Canonical(), inspection.Backend())
	case screenLocalization:
		m.Cfg.Hostname = orDefault(values["hostname"], "geode")
		m.Cfg.Locale = orDefault(values["locale"], "en_US.UTF-8")
		m.Cfg.Timezone = orDefault(values["timezone"], "UTC")
		m.Cfg.Keymap = orDefault(values["keymap"], "us")
		if errs := m.Cfg.Validate(); len(errs) > 0 {
			m.errMsg = strings.Join(errs, "; ")
			return nil
		}
		m.message = "Hostname: " + m.Cfg.Hostname
	case screenUser:
		m.Cfg.Username = values["username"]
		m.Cfg.UserPassword = values["user_password"]
		m.Cfg.RootSSHKeys = parseSSHKeys(values["root_ssh_keys"])
		m.Cfg.PullSecret = values["pull_secret"]
		if errs := m.Cfg.Validate(); len(errs) > 0 {
			m.errMsg = strings.Join(errs, "; ")
			return nil
		}
		m.message = "User & SSH keys configured"
	case screenKargs:
		m.Cfg.Kargs = strings.Fields(values["kargs"])
		m.message = "Kernel arguments updated"
	case screenConfirmWipe:
		if err := safety.ConfirmDiskWipe(m.confirmDisk, values["confirm"]); err != nil {
			m.errMsg = fmt.Sprintf("Type %s exactly to confirm (booted media is always refused)", m.confirmDisk)
			return nil
		}
		return m.startInstall()
	}
	m.openMenu()
	return nil
}

func (m *Model) confirmInstall() tea.Cmd {
	var problems []string
	problems = append(problems, m.Cfg.Validate()...)
	for _, missing := range m.Cfg.Ready() {
		problems = append(problems, "missing "+missing)
	}
	issues := safety.CheckTargetDisk(context.Background(), m.Runner, m.Cfg.Disk, m.Installer.Booted)
	problems = append(problems, issues...)
	if len(problems) > 0 {
		m.openMenu()
		m.errMsg = strings.Join(problems, "; ")
		return nil
	}
	if m.Cfg.AcknowledgeDestructive {
		return m.startInstall()
	}
	m.confirmDisk = m.Cfg.Disk
	m.openForm(screenConfirmWipe, []field{
		{key: "confirm", label: fmt.Sprintf("Type %s to confirm: ", m.Cfg.Disk)},
	})
	return nil
}

func parseSSHKeys(text string) []string {
	var keys []string
	for _, part := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';'
	}) {
		key := strings.TrimSpace(part)
		if config.IsValidSSHKey(key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func contains(list []string, needle string) bool {
	for _, s := range list {
		if s == needle {
			return true
		}
	}
	return false
}

func (m *Model) title() string {
	switch m.screen {
	case screenMenu:
		return "Main Menu"
	case screenNetwork:
		return "Network"
	case screenDisk:
		return "Disk & Encryption"
	case screenFilesystem:
		return "Filesystem"
	case screenImage:
		return "Bootc Image"
	case screenLocalization:
		return "Localization"
	case screenUser:
		return "User & SSH keys"
	case screenKargs:
		return "Kernel args"
	case screenSummary:
		return "Summary"
	case screenConfirmWipe:
		return "Confirm disk wipe"
	case screenInstalling:
		return "Installing"
	}
	return "Geode"
}

// View implements tea.Model.
func (m *Model) View() string {
	if m.quitting {
		return ""
	}
	var b strings.Builder
	boot := "BIOS"
	if m.UEFI {
		boot = "UEFI"
	}
	b.WriteString(headerStyle.Render(fmt.Sprintf(" Geode :: %s    [%s]", m.title(), boot)) + "\n")
	switch m.screen {
	case screenMenu:
		b.WriteString(m.viewMenu())
	case screenSummary:
		b.WriteString(m.viewSummary())
	case screenInstalling:
		b.WriteString(m.viewInstalling())
	case screenConfirmWipe, screenDisk, screenNetwork, screenImage:
		b.WriteString(m.viewFormWithContext())
	default:
		b.WriteString(m.viewForm())
	}
	if m.errMsg != "" {
		b.WriteString(errorStyle.Render(" ! "+runner.Redact(m.errMsg, m.Cfg.Secrets())) + "\n")
	} else if m.message != "" && m.screen == screenMenu {
		b.WriteString(okStyle.Render(" "+m.message) + "\n")
	}
	b.WriteString(dimStyle.Render(" Arrows/Tab: move  Enter: select  Esc: back  i: install  Ctrl+C: quit"))
	return b.String()
}

func (m *Model) viewMenu() string {
	var b strings.Builder
	b.WriteString(" Choose a section to configure, then confirm in Summary:\n\n")
	imageValue := m.Cfg.Image
	if m.ImagePinned && imageValue != "" {
		imageValue = "pinned: " + imageValue
	} else if imageValue == "" {
		imageValue = "insert container: ..."
	}
	values := []string{
		"wifi: " + orDefault(m.Cfg.WifiSSID, "wired"),
		fmt.Sprintf("%s (%s)", orDefault(m.Cfg.Disk, "select"), m.Cfg.EffectiveInstallMode()),
		orDefault(m.Cfg.Filesystem, "image default"),
		imageValue,
		m.Cfg.Hostname + " / " + m.Cfg.Timezone,
		orDefault(m.Cfg.Username, "root keys"),
		orDefault(strings.Join(m.Cfg.Kargs, " "), "(none)"),
		"review & install",
		"drop to shell",
		"exit installer",
	}
	for i, item := range menuItems {
		label := fmt.Sprintf("  %-20s", item)
		value := dimStyle.Render("[" + values[i] + "]")
		if i == m.menuIndex {
			b.WriteString(focusStyle.Render(label) + value + "\n")
		} else {
			b.WriteString(label + value + "\n")
		}
	}
	return b.String()
}

func (m *Model) viewForm() string {
	var b strings.Builder
	for i, f := range m.fields {
		value := f.value
		if f.mask {
			value = strings.Repeat("*", len([]rune(value)))
		}
		line := f.label + value
		if i == m.cursor {
			b.WriteString(focusStyle.Render("> "+line) + "\n")
		} else {
			b.WriteString("  " + line + "\n")
		}
	}
	b.WriteString("\n" + dimStyle.Render(" Enter: save  Tab: next  Esc: back") + "\n")
	return b.String()
}

func (m *Model) viewFormWithContext() string {
	var b strings.Builder
	switch m.screen {
	case screenNetwork:
		if len(m.wifi) > 0 {
			b.WriteString(" Wi-Fi networks:\n")
			for i, ssid := range m.wifi {
				if i >= 12 {
					break
				}
				b.WriteString("   " + ssid + "\n")
			}
			b.WriteString("\n")
		}
	case screenDisk:
		if len(m.disks) == 0 {
			b.WriteString(errorStyle.Render(" ! No disks detected") + "\n\n")
		} else {
			b.WriteString(" Available disks:\n")
			for _, d := range m.disks {
				b.WriteString(fmt.Sprintf("   %s  (%.1f GiB)  %s\n",
					d.Path, float64(d.Size)/(1024*1024*1024), strings.TrimSpace(d.Model)))
			}
			b.WriteString("\n")
		}
	case screenImage:
		if m.inspection != nil {
			b.WriteString(okStyle.Render(fmt.Sprintf(" OK %s (%s, backend: %s)",
				m.inspection.Ref.Canonical(), m.inspection.Architecture, m.inspection.Backend())) + "\n\n")
		}
	case screenConfirmWipe:
		b.WriteString(errorStyle.Render(fmt.Sprintf(" ALL DATA ON %s WILL BE DESTROYED.", m.confirmDisk)) + "\n\n")
	}
	b.WriteString(m.viewForm())
	return b.String()
}

func (m *Model) viewSummary() string {
	var b strings.Builder
	b.WriteString(" Review selections before writing to disk:\n\n")
	redacted := m.Cfg.Redacted()
	backend := "detected at install"
	digest := "-"
	if m.inspection != nil {
		backend = m.inspection.Backend()
		if len(m.inspection.Digest) > 32 {
			digest = m.inspection.Digest[:32] + "..."
		} else {
			digest = m.inspection.Digest
		}
	}
	rows := [][2]string{
		{"Image", orDefault(redacted.Image, "(not set — insert container)")},
		{"Backend", backend},
		{"Digest", digest},
		{"Disk", orDefault(redacted.Disk, "-")},
		{"Mode", m.Cfg.EffectiveInstallMode()},
		{"Filesystem", orDefault(m.Cfg.Filesystem, "image default")},
		{"Encryption", orDefault(m.Cfg.Encryption, "none")},
		{"Hostname", redacted.Hostname},
		{"Locale / TZ / Keymap", fmt.Sprintf("%s / %s / %s", m.Cfg.Locale, m.Cfg.Timezone, m.Cfg.Keymap)},
		{"User", orDefault(m.Cfg.Username, "(none)")},
		{"Root SSH keys", strconv.Itoa(len(m.Cfg.RootSSHKeys))},
		{"Kernel args", orDefault(strings.Join(m.Cfg.Kargs, " "), "(none)")},
	}
	for _, row := range rows {
		b.WriteString(fmt.Sprintf(" %-24s %s\n", row[0], row[1]))
	}
	missing := m.Cfg.Ready()
	if len(missing) > 0 {
		b.WriteString("\n" + errorStyle.Render(" ! Missing: "+strings.Join(missing, ", ")) + "\n")
	}
	b.WriteString("\n" + focusStyle.Render(" Enter: Confirm & Install") + "   " +
		dimStyle.Render("Esc: Back   Shell: Ctrl+C then 'geode'") + "\n")
	return b.String()
}

func (m *Model) viewInstalling() string {
	var b strings.Builder
	lines := m.logs
	maxLines := m.height - 4
	if maxLines < 10 {
		maxLines = 20
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	for _, line := range lines {
		b.WriteString(" " + runner.Redact(line, m.Cfg.Secrets()) + "\n")
	}
	return b.String()
}
