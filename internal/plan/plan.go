// Package plan generates deterministic, shell-free bootc install command plans.
package plan

import (
	"fmt"
	"strings"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/disks"
	"github.com/HuntedRaven7/Geode/internal/image"
)

const (
	StagingPlaceholder = "${STAGING_DIR}"
	ContainerKeysPath  = "/run/geode/authorized_keys"
	OfflineTag         = "localhost/geode/offline:latest"
)

var bootcContainerArgs = []string{
	"podman", "run", "--rm", "--privileged", "--pid=host", "--ipc=host",
	"--security-opt", "label=type:unconfined_t",
	"-v", "/var/lib/containers:/var/lib/containers",
	"-v", "/dev:/dev",
}

// Step is one executable step of an install plan (argv only, never a shell string).
type Step struct {
	Name        string
	Argv        []string
	Description string
	Stdin       string
	StageFiles  map[string]string
	Capture     string
	Sensitive   bool
}

// InstallPlan is the full sequence of commands to perform an installation.
type InstallPlan struct {
	Steps      []Step
	Mode       string
	TargetRoot string
	StagingDir string
	Layout     *disks.DiskLayout
	Filesystem string
	ImageRef   image.ImageRef
}

// SummaryLines renders the plan for --print-plan.
func (p InstallPlan) SummaryLines() []string {
	lines := make([]string, 0, len(p.Steps))
	for _, step := range p.Steps {
		lines = append(lines, step.Name+": "+strings.Join(step.Argv, " "))
	}
	return lines
}

// DedupKeys returns unique non-empty SSH public keys from the config.
func DedupKeys(cfg config.Config) []string {
	seen := map[string]bool{}
	var keys []string
	for _, k := range append(append([]string{}, cfg.RootSSHKeys...), cfg.UserSSHKeys...) {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// BootcFlags returns flags shared by to-disk and to-filesystem.
func BootcFlags(cfg config.Config, targetImgref string) []string {
	var flags []string
	if keys := DedupKeys(cfg); len(keys) > 0 {
		flags = append(flags, "--root-ssh-authorized-keys="+ContainerKeysPath)
	}
	imgref := cfg.TargetImgref
	if imgref == "" {
		imgref = targetImgref
	}
	if imgref != "" {
		flags = append(flags, "--target-imgref="+imgref)
	}
	if cfg.Bootloader != "" {
		flags = append(flags, "--bootloader="+cfg.Bootloader)
	}
	for _, karg := range cfg.Kargs {
		flags = append(flags, "--karg="+karg)
	}
	return flags
}

// BootStack infers the boot stack and external layout from the image/config.
// Returns (stack, espSize, separateBoot).
func BootStack(cfg config.Config, inspection *image.ImageInspection) (string, string, bool) {
	systemd := cfg.Bootloader == "systemd" || cfg.Bootloader == "ukiboot" ||
		(cfg.Bootloader != "grub" && inspection != nil && inspection.Backend() == "composefs")
	espSize := "512M"
	if systemd {
		espSize = "2G"
	}
	separateBoot := cfg.Bootloader == "grub" || (!systemd && cfg.Filesystem == "xfs")
	if systemd {
		return "systemd-boot", espSize, separateBoot
	}
	return "grub2", espSize, separateBoot
}

// ImageSourceSteps prepares the container image for podman; returns
// (steps, image, day2Imgref).
func ImageSourceSteps(cfg config.Config, ref image.ImageRef) ([]Step, string, string) {
	auth := image.AuthArgs(cfg.PullSecret)
	switch ref.Transport {
	case "docker":
		if cfg.Offline {
			return []Step{{
				Name:        "check-local-image",
				Argv:        []string{"podman", "image", "exists", ref.PodmanRef()},
				Description: "Verify the image is cached locally for offline install",
			}}, ref.PodmanRef(), ""
		}
		argv := append([]string{"podman", "pull"}, auth...)
		argv = append(argv, image.TLSArgs(ref)...)
		argv = append(argv, ref.PodmanRef())
		return []Step{{
			Name:        "pull",
			Argv:        argv,
			Description: "Pull the target bootc container image",
			Sensitive:   cfg.PullSecret != "",
		}}, ref.PodmanRef(), ""
	case "containers-storage":
		localName := strings.TrimPrefix(ref.Raw, "containers-storage:")
		day2 := cfg.TargetImgref
		if day2 == "" {
			day2 = ref.Canonical()
		}
		return nil, localName, day2
	default:
		// Local OCI/dir/oci-archive image baked into the live ISO: import into
		// podman storage under a local tag while keeping the registry ref for updates.
		day2 := cfg.TargetImgref
		if day2 == "" && ref.Transport == "docker" {
			day2 = ref.Canonical()
		}
		return []Step{{
			Name:        "import-local-image",
			Argv:        []string{"skopeo", "copy", ref.SkopeoRef(), "containers-storage:" + OfflineTag},
			Description: "Import the offline OCI image into podman container storage",
		}}, OfflineTag, day2
	}
}

func containerArgv(img string, staging, mountTarget bool, targetRoot string) []string {
	argv := append([]string(nil), bootcContainerArgs...)
	if staging {
		argv = append(argv, "-v", StagingPlaceholder+":/run/geode:ro")
	}
	if mountTarget && targetRoot != "" {
		argv = append(argv, "-v", targetRoot+":"+targetRoot)
	}
	return append(argv, img)
}

func mkfsArgv(filesystem, device, label string) ([]string, error) {
	switch filesystem {
	case "ext4":
		// -O verity is required for composefs strict fs-verity enforcement.
		return []string{"mkfs.ext4", "-O", "verity", "-F", "-L", label, device}, nil
	case "xfs":
		return []string{"mkfs.xfs", "-f", "-L", label, device}, nil
	case "btrfs":
		return []string{"mkfs.btrfs", "-f", "-L", label, device}, nil
	default:
		return nil, fmt.Errorf("unsupported filesystem: %s", filesystem)
	}
}

// Options customizes plan generation.
type Options struct {
	UEFI       bool
	Arch       string
	TargetRoot string
	StagingDir string
}

// BuildPlan builds a deterministic, shell-free command plan for cfg.
func BuildPlan(
	cfg config.Config, inspection *image.ImageInspection, opts Options,
) (InstallPlan, error) {
	if cfg.Image == "" {
		return InstallPlan{}, fmt.Errorf("no image configured")
	}
	ref, err := image.ParseImageRef(cfg.Image)
	if err != nil {
		return InstallPlan{}, err
	}
	disk, err := disks.ValidateDevice(cfg.Disk)
	if err != nil {
		return InstallPlan{}, err
	}
	mode := cfg.EffectiveInstallMode()
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = "/mnt/geode-target"
	}
	stagingDir := opts.StagingDir
	if stagingDir == "" {
		stagingDir = StagingPlaceholder
	}
	keys := DedupKeys(cfg)
	stageFiles := map[string]string{}
	if len(keys) > 0 {
		stageFiles["authorized_keys"] = strings.Join(keys, "\n") + "\n"
	}

	sourceSteps, img, day2Imgref := ImageSourceSteps(cfg, ref)
	flags := BootcFlags(cfg, day2Imgref)
	_, espSize, stackSeparateBoot := BootStack(cfg, inspection)
	steps := append([]Step{}, sourceSteps...)

	var layout *disks.DiskLayout
	var filesystem string

	if mode == "guided" && cfg.Encryption != "luks" {
		toDiskFlags := append([]string{}, flags...)
		if cfg.Encryption == "tpm2-luks" {
			toDiskFlags = append(toDiskFlags, "--block-setup=tpm2-luks")
		}
		if cfg.Filesystem != "" {
			toDiskFlags = append(toDiskFlags, "--filesystem="+cfg.Filesystem)
		}
		argv := append(containerArgv(img, true, false, ""), "bootc", "install", "to-disk", "--wipe")
		argv = append(argv, toDiskFlags...)
		argv = append(argv, disk)
		steps = append(steps, Step{
			Name:        "bootc-install",
			Argv:        argv,
			Description: "Install bootc image to disk using the image's own layout",
			StageFiles:  stageFiles,
			Sensitive:   len(keys) > 0 || cfg.PullSecret != "",
		})
		steps = append(steps,
			Step{Name: "udev-settle", Argv: []string{"udevadm", "settle"}, Description: "Wait for device nodes"},
			Step{
				Name: "find-root", Argv: []string{"lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", disk},
				Description: "Discover the DPS root partition", Capture: "ROOT_DEV",
			},
			Step{Name: "mkdir-target", Argv: []string{"mkdir", "-p", targetRoot}, Description: "Create target mountpoint"},
			Step{
				Name:        "mount-target",
				Argv:        []string{"mount", "-o", "rw", "${ROOT_DEV}", targetRoot},
				Description: "Mount installed root filesystem read-write for configuration",
			},
		)
	} else {
		filesystem = cfg.Filesystem
		if filesystem == "" {
			filesystem = "ext4"
		}
		luks := cfg.Encryption == "luks"
		separateBoot := luks || stackSeparateBoot
		l, err := disks.BuildLayout(disk, disks.LayoutOptions{
			UEFI: opts.UEFI, SeparateBoot: separateBoot, Home: false,
			ESPSize: espSize, Arch: opts.Arch,
		})
		if err != nil {
			return InstallPlan{}, err
		}
		layout = &l
		luksMapper := ""
		if luks {
			luksMapper = "geode-root"
		}
		rootRaw, err := l.RawDeviceFor("root")
		if err != nil {
			return InstallPlan{}, err
		}
		rootDev, err := l.DeviceFor("root", luksMapper)
		if err != nil {
			return InstallPlan{}, err
		}
		espDev, err := l.RawDeviceFor("esp")
		if err != nil {
			return InstallPlan{}, err
		}

		steps = append(steps,
			Step{
				Name: "partition", Argv: []string{"sfdisk", "--wipe", "always", disk},
				Description: "Write GPT partition table", Stdin: l.SfdiskScript,
			},
			Step{Name: "udev-settle", Argv: []string{"udevadm", "settle"}, Description: "Wait for partition device nodes"},
			Step{
				Name: "format-esp", Argv: []string{"mkfs.fat", "-F32", "-n", "EFI", espDev},
				Description: "Format EFI system partition",
			},
		)
		if separateBoot {
			bootDev, err := l.RawDeviceFor("boot")
			if err != nil {
				return InstallPlan{}, err
			}
			argv, err := mkfsArgv("ext4", bootDev, "boot")
			if err != nil {
				return InstallPlan{}, err
			}
			steps = append(steps, Step{
				Name: "format-boot", Argv: argv, Description: "Format /boot",
			})
		}
		if luks {
			if cfg.LUKSPassphrase == "" {
				return InstallPlan{}, fmt.Errorf("LUKS passphrase is required")
			}
			stageFiles["luks.key"] = cfg.LUKSPassphrase
			keyfile := StagingPlaceholder + "/luks.key"
			steps = append(steps,
				Step{
					Name: "luks-format",
					Argv: []string{
						"cryptsetup", "luksFormat", "--type", "luks2",
						"--batch-mode", "--key-file", keyfile, rootRaw,
					},
					Description: "Encrypt root partition with LUKS2",
					StageFiles:  stageFiles, Sensitive: true,
				},
				Step{
					Name:        "luks-open",
					Argv:        []string{"cryptsetup", "open", rootRaw, "geode-root", "--key-file", keyfile},
					Description: "Open encrypted root", Sensitive: true,
				},
				Step{
					Name:        "blkid-luks",
					Argv:        []string{"blkid", "-s", "UUID", "-o", "value", rootRaw},
					Description: "Read LUKS UUID", Capture: "LUKS_UUID",
				},
			)
		}
		rootMkfs, err := mkfsArgv(filesystem, rootDev, "rootfs")
		if err != nil {
			return InstallPlan{}, err
		}
		steps = append(steps,
			Step{Name: "format-root", Argv: rootMkfs, Description: "Format root filesystem as " + filesystem},
			Step{
				Name: "blkid-root", Argv: []string{"blkid", "-s", "UUID", "-o", "value", rootDev},
				Description: "Read root UUID", Capture: "ROOT_UUID",
			},
			Step{Name: "mkdir-target", Argv: []string{"mkdir", "-p", targetRoot}, Description: "Create target mountpoint"},
			Step{Name: "mount-root", Argv: []string{"mount", rootDev, targetRoot}, Description: "Mount root filesystem"},
			Step{Name: "mkdir-efi", Argv: []string{"mkdir", "-p", targetRoot + "/boot/efi"}, Description: "Create EFI mountpoint"},
			Step{
				Name: "blkid-esp", Argv: []string{"blkid", "-s", "UUID", "-o", "value", espDev},
				Description: "Read ESP UUID", Capture: "ESP_UUID",
			},
			Step{
				Name: "mount-efi", Argv: []string{"mount", espDev, targetRoot + "/boot/efi"},
				Description: "Mount EFI system partition",
			},
		)
		if separateBoot {
			bootDev, err := l.RawDeviceFor("boot")
			if err != nil {
				return InstallPlan{}, err
			}
			steps = append(steps,
				Step{
					Name: "blkid-boot", Argv: []string{"blkid", "-s", "UUID", "-o", "value", bootDev},
					Description: "Read /boot UUID", Capture: "BOOT_UUID",
				},
				Step{
					Name: "mount-boot", Argv: []string{"mount", bootDev, targetRoot + "/boot"},
					Description: "Mount /boot",
				},
			)
		}

		fsFlags := append([]string{}, flags...)
		fsFlags = append(fsFlags,
			"--root-mount-spec=UUID=${ROOT_UUID}",
			"--karg=root=UUID=${ROOT_UUID}",
		)
		if separateBoot {
			fsFlags = append(fsFlags, "--boot-mount-spec=UUID=${BOOT_UUID}")
		}
		if luks {
			fsFlags = append(fsFlags, "--karg=rd.luks.uuid=UUID=${LUKS_UUID}")
		}
		argv := append(containerArgv(img, true, true, targetRoot),
			append([]string{"bootc", "install", "to-filesystem"}, append(fsFlags, targetRoot)...)...,
		)
		steps = append(steps, Step{
			Name: "bootc-install", Argv: argv,
			Description: "Install bootc image into prepared filesystem",
			StageFiles:  stageFiles, Sensitive: len(keys) > 0 || cfg.PullSecret != "",
		})
	}

	steps = append(steps,
		Step{
			Name:        "finalize",
			Argv:        []string{"bootc", "install", "finalize", "--sysroot=" + targetRoot},
			Description: "Run bootc install final checks",
		},
		Step{
			Name: "umount-target", Argv: []string{"umount", "-R", targetRoot},
			Description: "Unmount target filesystem",
		},
	)
	if cfg.Encryption == "luks" {
		steps = append(steps, Step{
			Name: "luks-close", Argv: []string{"cryptsetup", "close", "geode-root"},
			Description: "Close encrypted root",
		})
	}

	return InstallPlan{
		Steps: steps, Mode: mode, TargetRoot: targetRoot, StagingDir: stagingDir,
		Layout: layout, Filesystem: filesystem, ImageRef: ref,
	}, nil
}
