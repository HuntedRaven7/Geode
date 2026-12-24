// Package installer executes install plans and injects machine-local configuration.
package installer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/disks"
	"github.com/HuntedRaven7/Geode/internal/image"
	"github.com/HuntedRaven7/Geode/internal/plan"
	"github.com/HuntedRaven7/Geode/internal/runner"
	"github.com/HuntedRaven7/Geode/internal/safety"
)

var (
	placeholderRe = regexp.MustCompile(`\$\{[A-Z_]+\}`)
	sha512CryptRe = regexp.MustCompile(`^\$6\$[./A-Za-z0-9]{16}\$[./A-Za-z0-9]{86}$`)
	defaultNMDir  = "/etc/NetworkManager/system-connections"
)

// InstallError indicates an installation failure.
type InstallError string

func (e InstallError) Error() string { return string(e) }

// HashPassword hashes a plaintext password with SHA-512 crypt via openssl.
func HashPassword(ctx context.Context, r runner.Runner, password string) (string, error) {
	res, err := r.Run(ctx, []string{"openssl", "passwd", "-6", "-stdin"},
		runner.Options{Stdin: password + "\n", Sensitive: true})
	if err != nil {
		return "", err
	}
	hashed := strings.TrimSpace(res.Stdout)
	if !sha512CryptRe.MatchString(hashed) {
		return "", InstallError("openssl returned an unexpected password hash")
	}
	return hashed, nil
}

// MachineFiles describes deployment-relative files to write into the target.
type MachineFiles struct {
	Files       map[string]string
	Symlinks    map[string]string
	Modes       map[string]int
	AppendLines map[string]string
}

func newMachineFiles() MachineFiles {
	return MachineFiles{
		Files: map[string]string{}, Symlinks: map[string]string{},
		Modes: map[string]int{}, AppendLines: map[string]string{},
	}
}

// NextFreeUID returns the first unused UID at or above start.
func NextFreeUID(passwdContent string, start int) int {
	used := map[int]bool{}
	for _, line := range strings.Split(passwdContent, "\n") {
		parts := strings.Split(line, ":")
		if len(parts) >= 3 {
			if uid, err := strconv.Atoi(parts[2]); err == nil {
				used[uid] = true
			}
		}
	}
	for uid := start; ; uid++ {
		if !used[uid] {
			return uid
		}
	}
}

// MergeGroupContent adds username to existing groups or creates missing groups.
func MergeGroupContent(content, username string, groups []string) string {
	var lines []string
	header := ""
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 && strings.HasPrefix(lines[0], "##") {
		header = lines[0]
		lines = lines[1:]
	}
	byName := map[string][]string{}
	var order []string
	for _, line := range lines {
		fields := strings.Split(line, ":")
		if len(fields) < 4 {
			continue
		}
		if _, exists := byName[fields[0]]; !exists {
			order = append(order, fields[0])
		}
		byName[fields[0]] = fields
	}
	maxGID := 999
	for _, fields := range byName {
		if gid, err := strconv.Atoi(fields[2]); err == nil && gid > maxGID {
			maxGID = gid
		}
	}
	seen := map[string]bool{}
	for _, group := range groups {
		if group == "" || seen[group] {
			continue
		}
		seen[group] = true
		if fields, ok := byName[group]; ok {
			var members []string
			for _, m := range strings.Split(fields[3], ",") {
				if m != "" && m != username {
					members = append(members, m)
				}
			}
			members = append(members, username)
			fields[3] = strings.Join(members, ",")
			byName[group] = fields
		} else {
			maxGID++
			order = append(order, group)
			byName[group] = []string{group, "x", strconv.Itoa(maxGID), username}
		}
	}
	var out []string
	if header != "" {
		out = append(out, header)
	}
	for _, name := range order {
		out = append(out, strings.Join(byName[name], ":"))
	}
	return strings.Join(out, "\n") + "\n"
}

// BuildMachineFiles builds the deployment-relative files for machine-local config.
func BuildMachineFiles(
	cfg config.Config, passwordHash, passwdContent, groupContent string,
) (MachineFiles, error) {
	out := newMachineFiles()
	out.Files["etc/hostname"] = cfg.Hostname + "\n"
	out.Files["etc/locale.conf"] = "LANG=" + cfg.Locale + "\n"
	out.Files["etc/vconsole.conf"] = "KEYMAP=" + cfg.Keymap + "\n"
	out.Symlinks["etc/localtime"] = "/usr/share/zoneinfo/" + cfg.Timezone

	if cfg.Username != "" {
		uid := NextFreeUID(passwdContent, 1000)
		home := "/home/" + cfg.Username
		out.AppendLines["etc/passwd"] = fmt.Sprintf(
			"%s:x:%d:%d:: %s:/bin/bash", cfg.Username, uid, uid, home,
		)
		if passwordHash != "" {
			out.AppendLines["etc/shadow"] = fmt.Sprintf(
				"%s:%s:19723:0:99999:7:::", cfg.Username, passwordHash,
			)
		}
		if len(cfg.UserGroups) > 0 {
			out.Files["etc/group"] = MergeGroupContent(groupContent, cfg.Username, cfg.UserGroups)
		}
		if len(cfg.UserSSHKeys) > 0 {
			keys := dedup(cfg.UserSSHKeys)
			keyPath := "home/" + cfg.Username + "/.ssh/authorized_keys"
			out.Files[keyPath] = strings.Join(keys, "\n") + "\n"
			out.Modes[keyPath] = 0o600
			out.Modes["home/"+cfg.Username+"/.ssh"] = 0o700
		}
	}
	for path, content := range cfg.ExtraEtcFiles {
		if !config.IsSafeEtcPath(path) {
			return MachineFiles{}, fmt.Errorf("unsafe etc path: %q", path)
		}
		out.Files["etc/"+path] = content
	}
	return out, nil
}

func dedup(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// ApplyMachineFiles applies MachineFiles to a mounted bootc deployment root.
func ApplyMachineFiles(root string, files MachineFiles) error {
	write := func(rel, content string) error {
		target, err := safeJoin(root, rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, []byte(content), 0o644)
	}
	addLine := func(rel, line string) error {
		target, err := safeJoin(root, rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		existing, err := os.ReadFile(target)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		username := strings.SplitN(line, ":", 2)[0]
		for _, entry := range strings.Split(string(existing), "\n") {
			if strings.Contains(entry, ":") && strings.SplitN(entry, ":", 2)[0] == username {
				return nil
			}
		}
		f, err := os.OpenFile(target, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		prefix := ""
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			prefix = "\n"
		}
		_, err = f.WriteString(prefix + line + "\n")
		return err
	}

	// Deterministic ordering for reproducible deployment files.
	var keys []string
	for rel := range files.Files {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		if err := write(rel, files.Files[rel]); err != nil {
			return err
		}
	}
	keys = keys[:0]
	for rel := range files.AppendLines {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		if err := addLine(rel, files.AppendLines[rel]); err != nil {
			return err
		}
	}
	keys = keys[:0]
	for rel := range files.Symlinks {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		target, err := safeJoin(root, rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Symlink(files.Symlinks[rel], target); err != nil {
			return err
		}
	}
	keys = keys[:0]
	for rel := range files.Modes {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		target, err := safeJoin(root, rel)
		if err != nil {
			return err
		}
		if _, err := os.Stat(target); err == nil {
			if err := os.Chmod(target, os.FileMode(files.Modes[rel])); err != nil {
				return err
			}
		}
	}
	return nil
}

func safeJoin(root, rel string) (string, error) {
	if !config.IsSafeEtcPath(rel) {
		return "", fmt.Errorf("unsafe deployment path: %q", rel)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absRoot, filepath.FromSlash(rel))
	relToRoot, err := filepath.Rel(absRoot, target)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes deployment root: %q", rel)
	}
	return target, nil
}

// CopyNetworkProfiles copies live-session NetworkManager profiles into the deployment.
// Profile passphrases are preserved with mode 0600; existing profiles are never overwritten.
func CopyNetworkProfiles(deployRoot, source string) ([]string, error) {
	entries, err := os.ReadDir(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	destDir := filepath.Join(deployRoot, "etc/NetworkManager/system-connections")
	var copied []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".nmconnection") || entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			continue
		}
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			return copied, err
		}
		if err := os.Chmod(destDir, 0o700); err != nil {
			return copied, err
		}
		dest := filepath.Join(destDir, entry.Name())
		if _, err := os.Stat(dest); err == nil {
			continue
		}
		if err := os.WriteFile(dest, content, 0o600); err != nil {
			return copied, err
		}
		if err := os.Chmod(dest, 0o600); err != nil {
			return copied, err
		}
		copied = append(copied, entry.Name())
	}
	return copied, nil
}

// ResolveArgv substitutes context placeholders and rejects any unresolved ones.
func ResolveArgv(argv []string, context map[string]string) ([]string, error) {
	out := make([]string, 0, len(argv))
	for _, arg := range argv {
		for key, value := range context {
			arg = strings.ReplaceAll(arg, "${"+key+"}", value)
		}
		if placeholderRe.MatchString(arg) {
			return nil, InstallError(fmt.Sprintf("unresolved placeholder in command: %q", arg))
		}
		out = append(out, arg)
	}
	return out, nil
}

// Installer executes an InstallPlan against a runner.
type Installer struct {
	Runner       runner.Runner
	Hasher       func(context.Context, runner.Runner, string) (string, error)
	Booted       []string
	RequireBlock func(string) error
	Log          *log.Logger
}

func (in *Installer) runner() runner.Runner {
	if in.Runner == nil {
		return &runner.Subprocess{}
	}
	return in.Runner
}

func (in *Installer) logf(format string, args ...any) {
	if in.Log != nil {
		in.Log.Printf(format, args...)
	}
}

// CheckImage inspects the configured image (locally when offline).
func (in *Installer) CheckImage(
	ctx context.Context, cfg config.Config, probe bool,
) (image.ImageInspection, error) {
	if cfg.Image == "" {
		return image.ImageInspection{}, errors.New("no image configured")
	}
	ref, err := image.ParseImageRef(cfg.Image)
	if err != nil {
		return image.ImageInspection{}, err
	}
	if cfg.Offline && ref.Transport == "docker" {
		return image.InspectLocalImage(ctx, in.runner(), cfg.Image, "")
	}
	return image.InspectImage(ctx, in.runner(), cfg.Image, image.InspectOptions{
		PullSecret:   cfg.PullSecret,
		Probe:        probe,
		AllowUnknown: cfg.AllowUnknownImage,
	})
}

// Run checks the image, builds the plan, and executes it.
func (in *Installer) Run(
	ctx context.Context, cfg config.Config,
	p *plan.InstallPlan, probe bool, uefi bool,
) error {
	inspection, err := in.CheckImage(ctx, cfg, probe)
	if err != nil {
		return err
	}
	if p == nil {
		built, err := plan.BuildPlan(cfg, &inspection, plan.Options{UEFI: uefi})
		if err != nil {
			return err
		}
		p = &built
	}
	return in.Execute(ctx, *p, cfg)
}

// Execute runs all plan steps and injects machine-local configuration.
func (in *Installer) Execute(ctx context.Context, p plan.InstallPlan, cfg config.Config) error {
	r := in.runner()
	issues := safety.CheckTargetDisk(ctx, r, cfg.Disk, in.Booted)
	if len(issues) > 0 {
		return safety.SafetyError(strings.Join(issues, "; "))
	}
	requireBlock := in.RequireBlock
	if requireBlock == nil {
		requireBlock = safety.RequireBlockDevice
	}
	if _, dry := r.(*runner.DryRun); !dry && cfg.Disk != "" {
		if err := requireBlock(cfg.Disk); err != nil {
			return err
		}
	}

	passwordHash := cfg.UserPasswordHash
	if cfg.UserPassword != "" && passwordHash == "" {
		hasher := in.Hasher
		if hasher == nil {
			hasher = HashPassword
		}
		var err error
		passwordHash, err = hasher(ctx, r, cfg.UserPassword)
		if err != nil {
			return err
		}
	}

	staging, err := os.MkdirTemp("", "geode-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	contextVars := map[string]string{"STAGING_DIR": staging}
	injected := false
	for _, step := range p.Steps {
		if step.Name == "finalize" {
			// Inject /etc before bootc finalize and unmounting the target.
			if err := in.InjectMachineConfig(ctx, p.TargetRoot, cfg, passwordHash); err != nil {
				return err
			}
			injected = true
		}
		if err := in.runStep(ctx, r, step, contextVars, staging); err != nil {
			return err
		}
	}
	if !injected {
		return in.InjectMachineConfig(ctx, p.TargetRoot, cfg, passwordHash)
	}
	return nil
}

func (in *Installer) runStep(
	ctx context.Context, r runner.Runner, step plan.Step,
	contextVars map[string]string, staging string,
) error {
	for rel, content := range step.StageFiles {
		if !config.IsSafeEtcPath(rel) {
			return InstallError(fmt.Sprintf("unsafe staged filename: %q", rel))
		}
		if err := os.WriteFile(filepath.Join(staging, rel), []byte(content), 0o600); err != nil {
			return err
		}
	}
	argv, err := ResolveArgv(step.Argv, contextVars)
	if err != nil {
		return err
	}
	in.logf("%s", stepDescription(step))
	res, err := r.Run(ctx, argv, runner.Options{
		Stdin: step.Stdin, Sensitive: step.Sensitive,
	})
	if err != nil {
		return err
	}
	if step.Capture != "" {
		value := strings.TrimSpace(res.Stdout)
		if step.Capture == "ROOT_DEV" {
			value, err = disks.RootFromLsblkJSON(res.Stdout)
			if err != nil {
				return err
			}
		}
		contextVars[step.Capture] = value
	}
	return nil
}

func stepDescription(step plan.Step) string {
	if step.Description != "" {
		return step.Description
	}
	return step.Name
}

// InjectMachineConfig mounts the installed deployment, writes /etc & user files,
// and unmounts it again.
func (in *Installer) InjectMachineConfig(
	ctx context.Context, targetRoot string, cfg config.Config, passwordHash string,
) error {
	r := in.runner()
	if _, dry := r.(*runner.DryRun); dry {
		in.logf("[dry-run] inject machine config into %s", targetRoot)
		return nil
	}
	deploy, err := os.MkdirTemp("", "geode-deploy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(deploy)
	if _, err := r.Run(ctx, []string{
		"bootc", "install", "mount", "--sysroot=" + targetRoot, "--latest", deploy,
	}, runner.Options{}); err != nil {
		return err
	}
	defer r.Run(ctx, []string{"umount", "-R", deploy}, runner.Options{AllowFailure: true})

	passwd, err := os.ReadFile(filepath.Join(deploy, "etc/passwd"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	group, err := os.ReadFile(filepath.Join(deploy, "etc/group"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	files, err := BuildMachineFiles(cfg, passwordHash, string(passwd), string(group))
	if err != nil {
		return err
	}
	if err := ApplyMachineFiles(deploy, files); err != nil {
		return err
	}
	if cfg.CopyNetworkProfiles {
		nmDir := os.Getenv("GEODE_NM_CONNECTIONS")
		if nmDir == "" {
			nmDir = defaultNMDir
		}
		copied, err := CopyNetworkProfiles(deploy, nmDir)
		if err != nil {
			in.logf("could not copy NetworkManager profiles: %v", err)
		} else if len(copied) > 0 {
			in.logf("copied %d NetworkManager profile(s): %s", len(copied), strings.Join(copied, ", "))
		}
	}
	return nil
}
