// Package disks discovers block devices and generates DPS-compliant GPT layouts.
package disks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

const (
	ESPGUID       = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
	BIOSBootGUID  = "21686148-6449-6E6F-744E-656564454649"
	RootGUIDX8664 = "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709"
	RootGUIDARM64 = "B928921B-C57F-5BEE-AA60-A16B4A10F6C8"
	RootGUIDPPC64 = "9E1A2D38-C612-4316-AA26-8B49521E5A8B"
	HomeGUID      = "933AC7E1-2EB4-4F13-B844-0E14E2AEF915"
	LinuxGUID     = "0FC63DAF-8483-4772-8E79-3D69D8477DE4"
)

var rootGUIDs = []string{RootGUIDX8664, RootGUIDARM64, RootGUIDPPC64}

var (
	deviceRE = regexp.MustCompile(`^/dev/[a-zA-Z0-9_./-]+$`)
	sizeRE   = regexp.MustCompile(`^[0-9]+[KMGT]?$`)
)

// DiskError indicates an invalid disk or layout parameter.
type DiskError string

func (e DiskError) Error() string { return string(e) }

// ValidateDevice rejects paths outside /dev and parent traversal.
func ValidateDevice(device string) (string, error) {
	if !deviceRE.MatchString(device) || strings.Contains(device, "..") {
		return "", DiskError(fmt.Sprintf("invalid device path: %q", device))
	}
	return device, nil
}

// PartitionDevice returns the kernel device name for a partition on disk.
func PartitionDevice(disk string, number int) (string, error) {
	d, err := ValidateDevice(disk)
	if err != nil {
		return "", err
	}
	suffix := ""
	if n := len(d); n > 0 && d[n-1] >= '0' && d[n-1] <= '9' {
		suffix = "p"
	}
	return fmt.Sprintf("%s%s%d", d, suffix, number), nil
}

// Partition is one GPT partition in the generated layout.
type Partition struct {
	Number     int
	Name       string
	Size       string
	TypeGUID   string
	Label      string
	Mountpoint string
}

// DiskLayout is a DPS-compliant GPT partition table plus its sfdisk script.
type DiskLayout struct {
	Disk         string
	UEFI         bool
	Partitions   []Partition
	SfdiskScript string
}

// DeviceFor returns the device path for a named partition, or its LUKS mapper.
func (l DiskLayout) DeviceFor(name, luksMapper string) (string, error) {
	for _, part := range l.Partitions {
		if part.Name == name {
			if name == "root" && luksMapper != "" {
				return "/dev/mapper/" + luksMapper, nil
			}
			return PartitionDevice(l.Disk, part.Number)
		}
	}
	return "", DiskError(fmt.Sprintf("no partition named %q in layout", name))
}

// RawDeviceFor returns the underlying partition device for a named partition.
func (l DiskLayout) RawDeviceFor(name string) (string, error) {
	for _, part := range l.Partitions {
		if part.Name == name {
			return PartitionDevice(l.Disk, part.Number)
		}
	}
	return "", DiskError(fmt.Sprintf("no partition named %q in layout", name))
}

// RootGUIDForArch returns the DPS root partition type GUID for an architecture.
func RootGUIDForArch(arch string) string {
	if arch == "" {
		arch = runtime.GOARCH
	}
	switch {
	case arch == "aarch64" || arch == "arm64":
		return RootGUIDARM64
	case strings.HasPrefix(arch, "ppc64"):
		return RootGUIDPPC64
	default:
		return RootGUIDX8664
	}
}

// LayoutOptions customizes BuildLayout.
type LayoutOptions struct {
	UEFI         bool
	SeparateBoot bool
	Home         bool
	RootSize     string
	ESPSize      string
	Arch         string
}

// BuildLayout generates a DPS-compliant GPT layout. ESP size should be 2G for
// systemd-boot/UKI (composefs), 512M for GRUB2 setups.
func BuildLayout(disk string, opts LayoutOptions) (DiskLayout, error) {
	if _, err := ValidateDevice(disk); err != nil {
		return DiskLayout{}, err
	}
	for label, size := range map[string]string{"root size": opts.RootSize, "ESP size": opts.ESPSize} {
		if size != "" && !sizeRE.MatchString(size) {
			return DiskLayout{}, DiskError(fmt.Sprintf("invalid %s: %q", label, size))
		}
	}
	var parts []Partition
	number := 1
	if !opts.UEFI {
		parts = append(parts, Partition{Number: number, Name: "bios", Size: "1M", TypeGUID: BIOSBootGUID})
		number++
	}
	parts = append(parts, Partition{
		Number: number, Name: "esp", Size: opts.ESPSize, TypeGUID: ESPGUID,
		Label: "EFI", Mountpoint: "/boot/efi",
	})
	number++
	if opts.SeparateBoot {
		parts = append(parts, Partition{
			Number: number, Name: "boot", Size: "1G", TypeGUID: LinuxGUID,
			Label: "boot", Mountpoint: "/boot",
		})
		number++
	}
	parts = append(parts, Partition{
		Number: number, Name: "root", Size: opts.RootSize,
		TypeGUID: RootGUIDForArch(opts.Arch), Label: "rootfs", Mountpoint: "/",
	})
	number++
	if opts.Home {
		parts = append(parts, Partition{
			Number: number, Name: "home", TypeGUID: HomeGUID, Label: "home", Mountpoint: "/home",
		})
	}
	lines := []string{"label: gpt"}
	for _, part := range parts {
		lines = append(lines, ","+part.Size+","+part.TypeGUID)
	}
	return DiskLayout{
		Disk: disk, UEFI: opts.UEFI, Partitions: parts,
		SfdiskScript: strings.Join(lines, "\n") + "\n",
	}, nil
}

// DiskInfo describes a block device reported by lsblk.
type DiskInfo struct {
	Name      string
	Path      string
	Size      int64
	Model     string
	Transport string
}

// ListDisks queries block devices via lsblk JSON output.
func ListDisks(ctx context.Context, r runner.Runner) []DiskInfo {
	res, err := r.Run(ctx, []string{"lsblk", "-J", "-b", "-o", "NAME,SIZE,TYPE,MODEL,TRAN,PATH"},
		runner.Options{AllowFailure: true})
	if err != nil || res.ExitCode != 0 {
		return nil
	}
	var data struct {
		BlockDevices []struct {
			Name  string `json:"name"`
			Size  any    `json:"size"`
			Type  string `json:"type"`
			Model any    `json:"model"`
			Tran  any    `json:"tran"`
			Path  any    `json:"path"`
		} `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &data); err != nil {
		return nil
	}
	var devices []DiskInfo
	for _, entry := range data.BlockDevices {
		if entry.Type != "disk" {
			continue
		}
		var size int64
		switch v := entry.Size.(type) {
		case float64:
			size = int64(v)
		case string:
			size, _ = strconv.ParseInt(v, 10, 64)
		}
		if size <= 0 {
			continue
		}
		model, _ := entry.Model.(string)
		tran, _ := entry.Tran.(string)
		path, _ := entry.Path.(string)
		if path == "" {
			path = "/dev/" + entry.Name
		}
		devices = append(devices, DiskInfo{
			Name: entry.Name, Path: path, Size: size,
			Model: strings.TrimSpace(model), Transport: tran,
		})
	}
	return devices
}

// RootFromLsblkJSON extracts the DPS root partition path from lsblk -J output.
func RootFromLsblkJSON(output string) (string, error) {
	var data []map[string]any
	if err := json.Unmarshal([]byte(output), &data); err != nil {
		return "", DiskError("invalid lsblk output")
	}
	var walk func(node map[string]any) []map[string]any
	walk = func(node map[string]any) []map[string]any {
		var out []map[string]any
		children, _ := node["children"].([]any)
		for _, child := range children {
			part, ok := child.(map[string]any)
			if !ok {
				continue
			}
			if part["type"] == "part" {
				out = append(out, part)
			}
			out = append(out, walk(part)...)
		}
		return out
	}
	var parts []map[string]any
	for _, entry := range data {
		parts = append(parts, walk(entry)...)
	}
	for _, part := range parts {
		partType, _ := part["parttype"].(string)
		path, _ := part["path"].(string)
		for _, guid := range rootGUIDs {
			if strings.EqualFold(partType, guid) && path != "" {
				return path, nil
			}
		}
	}
	return "", DiskError("no DPS root partition found")
}

// FindRootPartition locates the DPS root partition on disk after a guided install.
func FindRootPartition(ctx context.Context, r runner.Runner, disk string) (string, error) {
	if _, err := ValidateDevice(disk); err != nil {
		return "", err
	}
	res, err := r.Run(ctx, []string{"lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", disk},
		runner.Options{AllowFailure: true})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", DiskError(fmt.Sprintf("cannot inspect partitions on %s", disk))
	}
	return RootFromLsblkJSON(res.Stdout)
}

// ErrNoRoot is returned when no DPS root partition is found.
var ErrNoRoot = errors.New("no DPS root partition found")
