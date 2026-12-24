package safety

import (
	"context"
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

func TestParseMountinfoAndCmdline(t *testing.T) {
	mountinfo := "26 20 8:1 / / rw,relatime - ext4 /dev/vdb2 rw,relatime\n" +
		"30 20 8:1 / /live rw,relatime - ext4 /dev/sr0 rw,relatime\n"
	devs := ParseMountinfo(mountinfo)
	if !devs["/dev/vdb2"] || !devs["/dev/sr0"] {
		t.Fatalf("unexpected mountinfo devices: %v", devs)
	}
	cmd := ParseCmdline("BOOT_IMAGE=/vmlinuz root=/dev/vdb2 live-media=/dev/sr0 quiet")
	if !cmd["/dev/vdb2"] || !cmd["/dev/sr0"] {
		t.Fatalf("unexpected cmdline devices: %v", cmd)
	}
}

func TestCheckTargetDisk(t *testing.T) {
	t.Setenv("GEODE_MOUNTINFO", "26 20 8:1 / / rw,relatime - ext4 /dev/vdb2 rw,relatime\n")
	t.Setenv("GEODE_CMDLINE", "BOOT_IMAGE=/vmlinuz root=/dev/vdb2 quiet")
	ctx := context.Background()
	if issues := CheckTargetDisk(ctx, nil, "/dev/vdb2", nil); len(issues) == 0 {
		t.Fatal("booted disk must be refused")
	}
	if issues := CheckTargetDisk(ctx, nil, "/dev/vdb3", nil); len(issues) == 0 {
		t.Fatal("partition of booted disk must be refused")
	}
	if issues := CheckTargetDisk(ctx, nil, "/dev/sda", []string{"/dev/sda1"}); len(issues) == 0 {
		t.Fatal("extra booted disk must be refused")
	}
	if issues := CheckTargetDisk(ctx, nil, "/dev/sda", nil); len(issues) != 0 {
		t.Fatalf("unexpected issues for /dev/sda: %v", issues)
	}
	if issues := CheckTargetDisk(ctx, nil, "/tmp/evil", nil); len(issues) == 0 {
		t.Fatal("non-dev target must be refused")
	}
}

func TestNormalizeAndConfirm(t *testing.T) {
	if got := NormalizeDevice("/dev/nvme0n1p2"); got != "/dev/nvme0n1" {
		t.Fatalf("unexpected normalized device: %s", got)
	}
	if got := NormalizeDevice("/dev/sda3"); got != "/dev/sda" {
		t.Fatalf("unexpected normalized device: %s", got)
	}
	if err := ConfirmDiskWipe("/dev/sda", "/dev/sda"); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmDiskWipe("/dev/sda", "/dev/sdb"); err == nil ||
		!strings.Contains(err.Error(), "type '/dev/sda'") {
		t.Fatalf("expected typed confirmation error, got %v", err)
	}
	if err := RequireBlockDevice("/definitely/not/a/device"); err == nil {
		t.Fatal("expected error for missing block device")
	}
}

type pkRunner struct{}

func (pkRunner) Run(_ context.Context, argv []string, _ runner.Options) (runner.Result, error) {
	return runner.Result{Argv: argv, Stdout: "/dev/sda\n"}, nil
}

func TestDiskForDeviceMapper(t *testing.T) {
	if got := DiskForDevice(context.Background(), pkRunner{}, "/dev/mapper/geode-root"); got != "/dev/sda" {
		t.Fatalf("unexpected parent disk: %s", got)
	}
}
