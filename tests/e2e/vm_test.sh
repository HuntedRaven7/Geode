#!/usr/bin/env bash
# Real QEMU/KVM end-to-end install test for a built geode live ISO.
# Boots the ISO, runs an unattended install onto a scratch disk, reboots into
# the installed system, and verifies it over SSH via tests/e2e/vm_verify.sh.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
IMAGE="ghcr.io/projectbluefin/dakota:stable"
ISO=""
SSH_PORT=2222
BUILD_ISO=0
DISK_SIZE=20G

usage() {
  echo "usage: vm_test.sh [--build] [--image REF] [--iso PATH] [--ssh-port PORT] [--disk-size SIZE]" >&2
  exit 2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --build) BUILD_ISO=1 ;;
    --image) IMAGE="${2:?}"; shift ;;
    --iso) ISO="${2:?}"; shift ;;
    --ssh-port) SSH_PORT="${2:?}"; shift ;;
    --disk-size) DISK_SIZE="${2:?}"; shift ;;
    -h|--help) usage ;;
    *) usage ;;
  esac
  shift
done

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "missing required tool: $1" >&2; exit 1; }
}

for tool in qemu-system-x86_64 qemu-img ssh ssh-keygen openssl timeout; do
  need "$tool"
done

TMP="$(mktemp -d)"
cleanup() {
  if [[ -f "$TMP/qemu.pid" ]]; then
    kill "$(cat "$TMP/qemu.pid")" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

ssh-keygen -t ed25519 -N "" -f "$TMP/id_ed25519" -q
PUBKEY="$(cat "$TMP/id_ed25519.pub")"
HASH="$(openssl passwd -6 -stdin <<< "geode-e2e")"

cat > "$TMP/preseed.toml" <<EOF
image = "$IMAGE"
disk = "/dev/vda"
auto_install = true
acknowledge_destructive = true
reboot = true
hostname = "geode-vm"
username = "e2e"
user_password_hash = "$HASH"
root_ssh_keys = ["$PUBKEY"]
user_ssh_keys = ["$PUBKEY"]
user_groups = ["sudo", "wheel"]
EOF

if [[ "$BUILD_ISO" == "1" || -z "$ISO" ]]; then
  echo "==> Building live ISO with preseed (image: $IMAGE)"
  sudo env GEODE_LOCAL_DEB=1 GEODE_CONFIG="$TMP/preseed.toml" "$ROOT/iso/build.sh"
  ISO="$(find "$ROOT/iso/build" -maxdepth 1 -name 'geode-*.iso' \
    -printf '%T@ %p\n' | sort -nr | head -1 | cut -d' ' -f2-)"
fi
[[ -f "$ISO" ]] || { echo "ISO not found: $ISO" >&2; exit 1; }

qemu-img create -f qcow2 "$TMP/disk.qcow2" "$DISK_SIZE"

ACCEL=(-enable-kvm)
if [[ ! -e /dev/kvm ]]; then
  echo "WARNING: /dev/kvm not available; falling back to TCG (slow)" >&2
  ACCEL=(-accel tcg)
fi

echo "==> Booting $ISO (disk $DISK_SIZE, SSH localhost:$SSH_PORT)"
qemu-system-x86_64 \
  "${ACCEL[@]}" -m 4096 -smp 2 \
  -cdrom "$ISO" -drive "file=$TMP/disk.qcow2,if=virtio" \
  -netdev "user,id=net0,hostfwd=tcp::${SSH_PORT}-:22" \
  -device virtio-net-pci,netdev=net0 \
  -boot once=d -display none -serial "file:$TMP/serial.log" \
  -daemonize -pidfile "$TMP/qemu.pid"

SSH_OPTS=(
  -i "$TMP/id_ed25519"
  -o StrictHostKeyChecking=no
  -o UserKnownHostsFile=/dev/null
  -o ConnectTimeout=5
  -o BatchMode=yes
  -p "$SSH_PORT"
)

echo "==> Waiting for installed system SSH (up to 20 minutes)..."
if ! timeout 1200 bash -c '
  until ssh "$@" e2e@127.0.0.1 true >/dev/null 2>&1; do sleep 10; done
' _ "${SSH_OPTS[@]}"; then
  echo "=== Serial console log ===" >&2
  tail -80 "$TMP/serial.log" >&2 || true
  echo "ERROR: installed system did not become reachable over SSH" >&2
  exit 1
fi

echo "==> Verifying installed system"
# shellcheck disable=SC2029  # expand EXPECTED_IMAGE on the client, not remote host
ssh "${SSH_OPTS[@]}" e2e@127.0.0.1 \
  "EXPECTED_IMAGE='$IMAGE' bash -s" < "$ROOT/tests/e2e/vm_verify.sh"

echo "==> VM e2e passed"
