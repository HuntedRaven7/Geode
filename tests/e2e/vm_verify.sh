#!/usr/bin/env bash
# Run inside the installed bootc system over SSH by vm_test.sh.
set -euo pipefail

echo "--- hostnamectl ---"
hostnamectl --static || true

echo "--- bootc status ---"
bootc status

echo "--- root filesystem ---"
findmnt -no TARGET,SOURCE,FSTYPE,OPTIONS / || true

echo "--- kernel command line ---"
cat /proc/cmdline

echo "--- user & groups ---"
id e2e

echo "--- checks ---"
[[ "$(cat /etc/hostname)" == "debknife-vm" ]] || { echo "FAIL: hostname" >&2; exit 1; }
grep -q sudo <<< "$(id e2e)" || { echo "FAIL: e2e not in sudo group" >&2; exit 1; }
grep -qF "${EXPECTED_IMAGE:-ghcr.io/projectbluefin/dakota:stable}" <<< "$(bootc status)" || {
  echo "FAIL: bootc status does not report expected image" >&2; exit 1;
}
if [[ -f /sysroot/.bootc-aleph.json ]]; then
  echo "bootc provenance: /sysroot/.bootc-aleph.json present"
else
  echo "NOTE: /sysroot/.bootc-aleph.json not present"
fi
echo "ALL VM CHECKS PASSED"
