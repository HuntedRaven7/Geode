// Package safety prevents wiping the booted system or live installation media.
package safety

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

var (
	devRE        = regexp.MustCompile(`/dev/[A-Za-z0-9_./-]+`)
	partitionREs = []*regexp.Regexp{
		regexp.MustCompile(`^(/dev/(?:sd|vd|xvd|hd)[a-z])\d+$`),
		regexp.MustCompile(`^(/dev/mmcblk\d+)p\d+$`),
		regexp.MustCompile(`^(/dev/nvme\d+n\d+)p\d+$`),
		regexp.MustCompile(`^(/dev/loop\d+)p\d+$`),
	}
	bootedMountpoints = map[string]bool{
		"/": true, "/boot": true, "/boot/efi": true, "/run/initramfs/live": true,
		"/lib/live/mount": true, "/live": true, "/isodevice": true, "/cdrom": true,
	}
)

// SafetyError indicates an unsafe target disk.
type SafetyError string

func (e SafetyError) Error() string { return string(e) }

// NormalizeDevice resolves symlinks and strips a partition suffix to get the parent disk.
func NormalizeDevice(device string) string {
	path, err := os.Readlink(device)
	if err != nil {
		path = device
	}
	// Resolve chained symlinks via EvalSymlinks when possible, without failing on
	// synthetic paths used in tests.
	if resolved, err := filepath.EvalSymlinks(device); err == nil {
		path = resolved
	}
	if strings.HasPrefix(path, "/dev/mapper/") || regexp.MustCompile(`/dm-\d+$`).MatchString(path) {
		return path
	}
	for _, pattern := range partitionREs {
		if m := pattern.FindStringSubmatch(path); m != nil {
			return m[1]
		}
	}
	return path
}

// DiskForDevice maps a device (or partition/LVM device) to its underlying disk.
func DiskForDevice(ctx context.Context, r runner.Runner, device string) string {
	base := NormalizeDevice(device)
	if r != nil && (strings.HasPrefix(base, "/dev/mapper/") ||
		regexp.MustCompile(`/dm-\d+$`).MatchString(base)) {
		res, err := r.Run(ctx, []string{"lsblk", "-no", "PKNAME", base}, runner.Options{AllowFailure: true})
		if err == nil && res.ExitCode == 0 {
			parent := strings.TrimSpace(res.Stdout)
			if lines := strings.Split(parent, "\n"); len(lines) > 0 && strings.HasPrefix(lines[0], "/dev/") {
				return NormalizeDevice(lines[0])
			}
		}
	}
	return base
}

// ParseMountinfo extracts device paths referenced by important mountpoints.
func ParseMountinfo(text string) map[string]bool {
	devices := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || !strings.Contains(line, " - ") {
			continue
		}
		interesting := bootedMountpoints[fields[4]]
		if !interesting {
			for mp := range bootedMountpoints {
				if strings.Contains(line, mp) {
					interesting = true
					break
				}
			}
		}
		if !interesting {
			continue
		}
		for _, token := range devRE.FindAllString(line, -1) {
			devices[strings.TrimRight(token, "),:")] = true
		}
	}
	return devices
}

// ParseCmdline extracts device paths from kernel command line boot parameters.
func ParseCmdline(text string) map[string]bool {
	devices := map[string]bool{}
	for _, token := range strings.Fields(strings.ReplaceAll(text, `"`, " ")) {
		for _, key := range []string{"root=", "live-media=", "cdrom-device=", "BOOT_IMAGE="} {
			if strings.HasPrefix(token, key) {
				for _, dev := range devRE.FindAllString(token, -1) {
					devices[dev] = true
				}
			}
		}
	}
	return devices
}

// BootedDisks returns the set of base disks backing the running/live system.
func BootedDisks(
	ctx context.Context, r runner.Runner, mountinfo, cmdline string,
) map[string]bool {
	if mountinfo == "" {
		mountinfo = os.Getenv("GEODE_MOUNTINFO")
		if mountinfo == "" {
			data, _ := os.ReadFile("/proc/self/mountinfo")
			mountinfo = string(data)
		}
	}
	if cmdline == "" {
		cmdline = os.Getenv("GEODE_CMDLINE")
		if cmdline == "" {
			data, _ := os.ReadFile("/proc/cmdline")
			cmdline = string(data)
		}
	}
	devices := ParseMountinfo(mountinfo)
	for dev := range ParseCmdline(cmdline) {
		devices[dev] = true
	}
	booted := map[string]bool{}
	for dev := range devices {
		booted[DiskForDevice(ctx, r, dev)] = true
	}
	return booted
}

// CheckTargetDisk returns reasons why disk must not be wiped, or nil if safe.
func CheckTargetDisk(
	ctx context.Context, r runner.Runner, disk string, extraBooted []string,
) []string {
	target := DiskForDevice(ctx, r, disk)
	if !strings.HasPrefix(target, "/dev/") || strings.Contains(target, "..") {
		return []string{fmt.Sprintf("invalid target device: %q", disk)}
	}
	booted := BootedDisks(ctx, r, "", "")
	for _, extra := range extraBooted {
		booted[DiskForDevice(ctx, r, extra)] = true
	}
	if booted[target] {
		return []string{fmt.Sprintf(
			"refusing to overwrite %s: it backs the running system or live media (detected booted disk %s)",
			disk, target,
		)}
	}
	return nil
}

// RequireBlockDevice ensures disk exists and is a block device (host execution only).
func RequireBlockDevice(disk string) error {
	var st syscall.Stat_t
	if err := syscall.Stat(disk, &st); err != nil {
		return SafetyError(fmt.Sprintf("target disk %s does not exist: %v", disk, err))
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return SafetyError(fmt.Sprintf("target %s is not a block device", disk))
	}
	return nil
}

// ConfirmDiskWipe requires the exact device path to be typed before a destructive install.
func ConfirmDiskWipe(disk, typed string) error {
	if typed != disk {
		return SafetyError(fmt.Sprintf("type '%s' exactly to confirm destructive installation", disk))
	}
	return nil
}
