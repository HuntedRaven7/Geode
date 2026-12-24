// Package config defines the Geode configuration model and strict TOML loader.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultConfigPaths matches the live ISO config layering.
var DefaultConfigPaths = []string{"/etc/geode/config.toml", "/live/geode/config.toml"}

var (
	usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]*\$?$`)
	hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	localeRe   = regexp.MustCompile(`^[a-zA-Z0-9_.@-]+$`)
	keymapRe   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	timezoneRe = regexp.MustCompile(`^[a-zA-Z0-9_+/-]+$`)
)

var (
	Fileystems   = []string{"ext4", "xfs", "btrfs"}
	Bootloaders  = []string{"grub", "systemd", "ukiboot", "none"}
	InstallModes = []string{"guided", "manual"}
)

var SSHKeyPrefixes = []string{
	"ssh-ed25519 ", "ssh-rsa ", "ecdsa-sha2-", "sk-ssh-ed25519@", "sk-ecdsa-sha2-",
}

// Config holds all user selections, from TOML config, TUI, or unattended CLI.
type Config struct {
	Image                  string `toml:"image" json:"image"`
	AutoInstall            bool   `toml:"auto_install" json:"auto_install"`
	Reboot                 bool   `toml:"reboot" json:"reboot"`
	AcknowledgeDestructive bool   `toml:"acknowledge_destructive" json:"acknowledge_destructive"`
	Offline                bool   `toml:"offline" json:"offline"`
	CopyNetworkProfiles    bool   `toml:"copy_network_profiles" json:"copy_network_profiles"`

	InstallMode    string `toml:"install_mode" json:"install_mode"`
	Disk           string `toml:"disk" json:"disk"`
	Filesystem     string `toml:"filesystem" json:"filesystem"`
	Encryption     string `toml:"encryption" json:"encryption"`
	LUKSPassphrase string `toml:"luks_passphrase" json:"luks_passphrase"`
	Bootloader     string `toml:"bootloader" json:"bootloader"`

	Hostname string `toml:"hostname" json:"hostname"`
	Locale   string `toml:"locale" json:"locale"`
	Timezone string `toml:"timezone" json:"timezone"`
	Keymap   string `toml:"keymap" json:"keymap"`

	Username         string   `toml:"username" json:"username"`
	UserPassword     string   `toml:"user_password" json:"user_password"`
	UserPasswordHash string   `toml:"user_password_hash" json:"user_password_hash"`
	UserSSHKeys      []string `toml:"user_ssh_keys" json:"user_ssh_keys"`
	UserGroups       []string `toml:"user_groups" json:"user_groups"`
	RootSSHKeys      []string `toml:"root_ssh_keys" json:"root_ssh_keys"`

	PullSecret        string            `toml:"pull_secret" json:"pull_secret"`
	WifiSSID          string            `toml:"wifi_ssid" json:"wifi_ssid"`
	WifiPassword      string            `toml:"wifi_password" json:"wifi_password"`
	Kargs             []string          `toml:"kargs" json:"kargs"`
	TargetImgref      string            `toml:"target_imgref" json:"target_imgref"`
	AllowUnknownImage bool              `toml:"allow_unknown_image" json:"allow_unknown_image"`
	ExtraEtcFiles     map[string]string `toml:"extra_etc_files" json:"extra_etc_files"`
}

// Default returns a Config populated with the documented defaults.
func Default() Config {
	return Config{
		CopyNetworkProfiles: true,
		InstallMode:         "guided",
		Hostname:            "geode",
		Locale:              "en_US.UTF-8",
		Timezone:            "UTC",
		Keymap:              "us",
		UserGroups:          []string{"sudo", "wheel"},
		UserSSHKeys:         []string{},
		RootSSHKeys:         []string{},
		Kargs:               []string{},
		ExtraEtcFiles:       map[string]string{},
	}
}

// Ready returns missing requirements (empty means ready to install).
func (c Config) Ready() []string {
	var missing []string
	if strings.TrimSpace(c.Image) == "" {
		missing = append(missing, "image (container reference)")
	}
	if strings.TrimSpace(c.Disk) == "" {
		missing = append(missing, "target disk")
	}
	hasRootKey := len(c.RootSSHKeys) > 0
	hasUserKey := c.Username != "" && len(c.UserSSHKeys) > 0
	hasUserPassword := c.Username != "" && (c.UserPassword != "" || c.UserPasswordHash != "")
	if !(hasRootKey || hasUserKey || hasUserPassword) {
		missing = append(missing, "at least one SSH public key or user password")
	}
	return missing
}

// Validate returns all field validation errors (empty means valid).
func (c Config) Validate() []string {
	var errs []string
	if !slices.Contains(InstallModes, c.InstallMode) {
		errs = append(errs, "install_mode must be one of "+strings.Join(InstallModes, ", "))
	}
	if c.Filesystem != "" && !slices.Contains(Fileystems, c.Filesystem) {
		errs = append(errs, "filesystem must be one of "+strings.Join(Fileystems, ", "))
	}
	if c.Bootloader != "" && !slices.Contains(Bootloaders, c.Bootloader) {
		errs = append(errs, "bootloader must be one of "+strings.Join(Bootloaders, ", "))
	}
	if c.Encryption != "" && c.Encryption != "luks" && c.Encryption != "tpm2-luks" {
		errs = append(errs, "encryption must be 'luks', 'tpm2-luks', or unset")
	}
	if c.Encryption == "luks" && c.LUKSPassphrase == "" {
		errs = append(errs, "luks_passphrase is required for encryption='luks'")
	}
	if c.Encryption == "luks" && c.InstallMode == "guided" {
		errs = append(errs, "passphrase LUKS requires install_mode='manual'")
	}
	if !hostnameRe.MatchString(c.Hostname) {
		errs = append(errs, "hostname contains invalid characters")
	}
	if !localeRe.MatchString(c.Locale) {
		errs = append(errs, "locale contains invalid characters")
	}
	if !keymapRe.MatchString(c.Keymap) {
		errs = append(errs, "keymap contains invalid characters")
	}
	if !timezoneRe.MatchString(c.Timezone) || strings.Contains(c.Timezone, "..") {
		errs = append(errs, "timezone contains invalid characters")
	}
	if c.Username != "" && !usernameRe.MatchString(c.Username) {
		errs = append(errs, "username contains invalid characters")
	}
	for _, key := range append(append([]string{}, c.RootSSHKeys...), c.UserSSHKeys...) {
		if !IsValidSSHKey(key) {
			errs = append(errs, "invalid SSH public key")
			break
		}
	}
	for _, karg := range c.Kargs {
		if karg == "" || strings.ContainsAny(karg, " \t\n\r\x00") {
			errs = append(errs, fmt.Sprintf("invalid kernel argument: %q", karg))
			break
		}
	}
	for path := range c.ExtraEtcFiles {
		if !IsSafeEtcPath(path) {
			errs = append(errs, fmt.Sprintf("unsafe extra_etc_files path: %q", path))
			break
		}
	}
	return errs
}

// EffectiveInstallMode forces manual mode for passphrase LUKS.
func (c Config) EffectiveInstallMode() string {
	if c.Encryption == "luks" {
		return "manual"
	}
	return c.InstallMode
}

// Secrets returns all secret values that must be redacted from logs and output.
func (c Config) Secrets() []string {
	return []string{
		c.LUKSPassphrase, c.UserPassword, c.UserPasswordHash, c.WifiPassword,
	}
}

// Redacted returns a copy of the config with secret fields masked.
func (c Config) Redacted() Config {
	out := c
	mask := func(s string) string {
		if s != "" {
			return "***"
		}
		return ""
	}
	out.LUKSPassphrase = mask(c.LUKSPassphrase)
	out.UserPassword = mask(c.UserPassword)
	out.UserPasswordHash = mask(c.UserPasswordHash)
	out.WifiPassword = mask(c.WifiPassword)
	return out
}

// ToTOML serializes non-empty fields to TOML (used for persisted selections/examples).
func (c Config) ToTOML() string {
	redacted := c.Redacted()
	var lines []string
	add := func(key string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			return
		}
		lines = append(lines, fmt.Sprintf("%s = %s", key, string(encoded)))
	}
	if v := redacted.Image; v != "" {
		add("image", v)
	}
	if redacted.AutoInstall {
		add("auto_install", true)
	}
	if redacted.Reboot {
		add("reboot", true)
	}
	if redacted.AcknowledgeDestructive {
		add("acknowledge_destructive", true)
	}
	if redacted.Offline {
		add("offline", true)
	}
	if redacted.CopyNetworkProfiles {
		add("copy_network_profiles", true)
	}
	if v := redacted.InstallMode; v != "" {
		add("install_mode", v)
	}
	if v := redacted.Disk; v != "" {
		add("disk", v)
	}
	if v := redacted.Filesystem; v != "" {
		add("filesystem", v)
	}
	if v := redacted.Encryption; v != "" {
		add("encryption", v)
	}
	if v := redacted.LUKSPassphrase; v != "" {
		add("luks_passphrase", v)
	}
	if v := redacted.Bootloader; v != "" {
		add("bootloader", v)
	}
	if v := redacted.Hostname; v != "" {
		add("hostname", v)
	}
	if v := redacted.Locale; v != "" {
		add("locale", v)
	}
	if v := redacted.Timezone; v != "" {
		add("timezone", v)
	}
	if v := redacted.Keymap; v != "" {
		add("keymap", v)
	}
	if v := redacted.Username; v != "" {
		add("username", v)
	}
	if v := redacted.UserPassword; v != "" {
		add("user_password", v)
	}
	if v := redacted.UserPasswordHash; v != "" {
		add("user_password_hash", v)
	}
	if len(redacted.UserSSHKeys) > 0 {
		add("user_ssh_keys", redacted.UserSSHKeys)
	}
	if len(redacted.UserGroups) > 0 {
		add("user_groups", redacted.UserGroups)
	}
	if len(redacted.RootSSHKeys) > 0 {
		add("root_ssh_keys", redacted.RootSSHKeys)
	}
	if v := redacted.PullSecret; v != "" {
		add("pull_secret", v)
	}
	if v := redacted.WifiSSID; v != "" {
		add("wifi_ssid", v)
	}
	if v := redacted.WifiPassword; v != "" {
		add("wifi_password", v)
	}
	if len(redacted.Kargs) > 0 {
		add("kargs", redacted.Kargs)
	}
	if v := redacted.TargetImgref; v != "" {
		add("target_imgref", v)
	}
	if redacted.AllowUnknownImage {
		add("allow_unknown_image", true)
	}
	if len(redacted.ExtraEtcFiles) > 0 {
		add("extra_etc_files", redacted.ExtraEtcFiles)
	}
	if len(lines) == 0 {
		return "\n"
	}
	return strings.Join(lines, "\n") + "\n"
}

// IsValidSSHKey checks that s looks like a single-line SSH public key.
func IsValidSSHKey(s string) bool {
	if s == "" || strings.ContainsAny(s, "\n\r\x00") {
		return false
	}
	prefixed := false
	for _, p := range SSHKeyPrefixes {
		if strings.HasPrefix(s, p) {
			prefixed = true
			break
		}
	}
	if !prefixed {
		return false
	}
	parts := strings.Fields(s)
	return len(parts) >= 2 && len(parts[1]) >= 20
}

// IsSafeEtcPath rejects absolute paths, parent traversal, and NUL/control chars.
func IsSafeEtcPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\x00\n\r") {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

var boolFields = []string{
	"auto_install", "reboot", "allow_unknown_image", "acknowledge_destructive",
	"offline", "copy_network_profiles",
}

var listFields = []string{"kargs", "root_ssh_keys", "user_ssh_keys", "user_groups"}

var configKeys = func() map[string]bool {
	keys := make(map[string]bool)
	for _, k := range boolFields {
		keys[k] = true
	}
	for _, k := range listFields {
		keys[k] = true
	}
	for _, k := range []string{
		"image", "install_mode", "disk", "filesystem", "encryption", "luks_passphrase",
		"bootloader", "hostname", "locale", "timezone", "keymap", "username",
		"user_password", "user_password_hash", "pull_secret", "wifi_ssid",
		"wifi_password", "target_imgref", "extra_etc_files",
	} {
		keys[k] = true
	}
	return keys
}()

// ParseTOML decodes a TOML document and strictly validates its keys and types.
func ParseTOML(data []byte) (Config, error) {
	var raw map[string]any
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return Config{}, fmt.Errorf("cannot parse TOML: %w", err)
	}
	return ParseMap(raw)
}

// ParseMap builds a Config from a parsed TOML mapping, rejecting unknown keys and bad types.
func ParseMap(data map[string]any) (Config, error) {
	cfg := Default()
	var unknown []string
	for key := range data {
		if !configKeys[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return Config{}, fmt.Errorf("unknown config keys: %s", strings.Join(unknown, ", "))
	}

	setString := func(key string, v any) error {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", key)
		}
		switch key {
		case "image":
			cfg.Image = s
		case "install_mode":
			cfg.InstallMode = s
		case "disk":
			cfg.Disk = s
		case "filesystem":
			cfg.Filesystem = s
		case "encryption":
			cfg.Encryption = s
		case "luks_passphrase":
			cfg.LUKSPassphrase = s
		case "bootloader":
			cfg.Bootloader = s
		case "hostname":
			cfg.Hostname = s
		case "locale":
			cfg.Locale = s
		case "timezone":
			cfg.Timezone = s
		case "keymap":
			cfg.Keymap = s
		case "username":
			cfg.Username = s
		case "user_password":
			cfg.UserPassword = s
		case "user_password_hash":
			cfg.UserPasswordHash = s
		case "pull_secret":
			cfg.PullSecret = s
		case "wifi_ssid":
			cfg.WifiSSID = s
		case "wifi_password":
			cfg.WifiPassword = s
		case "target_imgref":
			cfg.TargetImgref = s
		}
		return nil
	}

	for key, value := range data {
		switch {
		case slices.Contains(boolFields, key):
			b, ok := value.(bool)
			if !ok {
				return Config{}, fmt.Errorf("%s must be a boolean", key)
			}
			switch key {
			case "auto_install":
				cfg.AutoInstall = b
			case "reboot":
				cfg.Reboot = b
			case "allow_unknown_image":
				cfg.AllowUnknownImage = b
			case "acknowledge_destructive":
				cfg.AcknowledgeDestructive = b
			case "offline":
				cfg.Offline = b
			case "copy_network_profiles":
				cfg.CopyNetworkProfiles = b
			}
		case slices.Contains(listFields, key):
			rawList, ok := value.([]any)
			if !ok {
				return Config{}, fmt.Errorf("%s must be a list of strings", key)
			}
			list := make([]string, 0, len(rawList))
			for _, item := range rawList {
				s, ok := item.(string)
				if !ok {
					return Config{}, fmt.Errorf("%s must be a list of strings", key)
				}
				list = append(list, s)
			}
			switch key {
			case "kargs":
				cfg.Kargs = list
			case "root_ssh_keys":
				cfg.RootSSHKeys = list
			case "user_ssh_keys":
				cfg.UserSSHKeys = list
			case "user_groups":
				cfg.UserGroups = list
			}
		case key == "extra_etc_files":
			rawMap, ok := value.(map[string]any)
			if !ok {
				return Config{}, errors.New("extra_etc_files must be a mapping of strings")
			}
			files := make(map[string]string, len(rawMap))
			for k, v := range rawMap {
				s, ok := v.(string)
				if !ok {
					return Config{}, errors.New("extra_etc_files must be a mapping of strings")
				}
				files[k] = s
			}
			cfg.ExtraEtcFiles = files
		default:
			if err := setString(key, value); err != nil {
				return Config{}, err
			}
		}
	}

	if errs := cfg.Validate(); len(errs) > 0 {
		return Config{}, errors.New(strings.Join(errs, "; "))
	}
	return cfg, nil
}

// Load reads TOML files in order (later files override earlier ones), then applies
// overrides. Missing files are ignored.
func Load(paths []string, overrides map[string]any) (Config, error) {
	merged := make(map[string]any)
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Config{}, fmt.Errorf("cannot read %s: %w", p, err)
		}
		var raw map[string]any
		if _, err := toml.Decode(string(data), &raw); err != nil {
			return Config{}, fmt.Errorf("cannot read %s: %w", p, err)
		}
		for k, v := range raw {
			merged[k] = v
		}
	}
	for k, v := range overrides {
		merged[k] = v
	}
	return ParseMap(merged)
}
