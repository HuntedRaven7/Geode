#!/usr/bin/env bash
# Optional real-VM end-to-end install test (requires root, QEMU/KVM, and a built ISO).
# Never invoked by pytest/CI automatically; run manually after building an ISO with
# DEBKNIFE_CONFIG=/path/to/preseed.toml ./iso/build.sh
set -euo pipefail

ISO="${1:?usage: vm_test.sh /path/to/debknife.iso}"
DISK_DIR="$(mktemp -d)"
DISK="$DISK_DIR/disk.qcow2"
PASS="debknife-e2e-$(date +%s)"

cleanup() {
  rm -rf "$DISK_DIR"
}
trap cleanup EXIT

echo "=== Example unattended preseed (bake with DEBKNIFE_CONFIG) ==="
echo "root password for e2e user: $PASS"
HASH="$(openssl passwd -6 -stdin <<< "$PASS")"
cat <<EOF
image = "ghcr.io/projectbluefin/dakota:stable"
disk = "/dev/vda"
auto_install = true
hostname = "debknife-vm"
username = "e2e"
user_password_hash = "$HASH"
root_ssh_keys = ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIE2ETESTKEY00000000000000000000000000 e2e@vm"]
EOF
echo "=============================================================="

qemu-img create -f qcow2 "$DISK" 20G

exec qemu-system-x86_64 \
  -enable-kvm -m 4096 -smp 2 \
  -cdrom "$ISO" -drive "file=$DISK,if=virtio" \
  -netdev user,id=net0 -device virtio-net-pci,netdev=net0 \
  -boot d -serial stdio
