package disks

import (
	"strings"
	"testing"
)

func TestBuildLayout(t *testing.T) {
	layout, err := BuildLayout("/dev/nvme0n1", LayoutOptions{
		UEFI: true, SeparateBoot: true, ESPSize: "2G", Arch: "arm64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.Partitions) != 3 {
		t.Fatalf("expected 3 partitions, got %d", len(layout.Partitions))
	}
	if layout.Partitions[0].TypeGUID != ESPGUID || layout.Partitions[2].TypeGUID != RootGUIDARM64 {
		t.Fatalf("unexpected DPS GUIDs: %+v", layout.Partitions)
	}
	root, err := layout.DeviceFor("root", "geode-root")
	if err != nil || root != "/dev/mapper/geode-root" {
		t.Fatalf("unexpected LUKS root device: %q %v", root, err)
	}
	esp, err := layout.RawDeviceFor("esp")
	if err != nil || esp != "/dev/nvme0n1p1" {
		t.Fatalf("unexpected ESP device: %q %v", esp, err)
	}
	if !strings.Contains(layout.SfdiskScript, "label: gpt") {
		t.Fatal("missing GPT label")
	}
	if _, err := BuildLayout("/tmp/evil", LayoutOptions{}); err == nil {
		t.Fatal("expected invalid device error")
	}
	if _, err := BuildLayout("/dev/sda", LayoutOptions{ESPSize: "bad"}); err == nil {
		t.Fatal("expected invalid ESP size error")
	}
}

func TestRootFromLsblkJSON(t *testing.T) {
	out := `[{"name":"sda","children":[
		{"type":"part","parttype":"` + ESPGUID + `","path":"/dev/sda1"},
		{"type":"part","parttype":"` + RootGUIDX8664 + `","path":"/dev/sda3"}
	]}]`
	root, err := RootFromLsblkJSON(out)
	if err != nil || root != "/dev/sda3" {
		t.Fatalf("unexpected root %q %v", root, err)
	}
	if _, err := RootFromLsblkJSON("not json"); err == nil {
		t.Fatal("expected JSON error")
	}
	if _, err := RootFromLsblkJSON("[]"); err == nil {
		t.Fatal("expected no-root error")
	}
}

func TestPartitionDevice(t *testing.T) {
	dev, err := PartitionDevice("/dev/mmcblk0", 2)
	if err != nil || dev != "/dev/mmcblk0p2" {
		t.Fatalf("unexpected partition device %q %v", dev, err)
	}
	dev, err = PartitionDevice("/dev/sda", 1)
	if err != nil || dev != "/dev/sda1" {
		t.Fatalf("unexpected partition device %q %v", dev, err)
	}
}
