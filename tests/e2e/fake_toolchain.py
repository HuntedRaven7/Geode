#!/usr/bin/env python3
"""Executable shims for external tools used by debknife (no real disk touched).

Copy or symlink this file under names like ``skopeo``, ``podman``, ``sfdisk``, etc.,
into a temporary bin directory prepended to PATH. Each call is appended as JSON
to ``$FAKE_TOOLCHAIN_LOG``; captured deployment contents go to ``$FAKE_CAPTURE_DIR``.
"""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import sys
from pathlib import Path

LOG = Path(os.environ.get("FAKE_TOOLCHAIN_LOG", "/tmp/opencode/debknife-tools.jsonl"))
CAPTURE = os.environ.get("FAKE_CAPTURE_DIR")


def uuid_for(value: str) -> str:
    digest = hashlib.sha256(value.encode()).hexdigest()
    return f"{digest[:8]}-{digest[8:12]}-{digest[12:16]}-{digest[16:20]}-{digest[20:32]}"


def main() -> int:
    tool = Path(sys.argv[0]).name
    argv = sys.argv[1:]
    stdin = sys.stdin.read() if not sys.stdin.isatty() else ""
    with LOG.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps({"tool": tool, "argv": argv, "stdin": stdin}) + "\n")

    if os.environ.get(f"FAKE_FAIL_{tool.upper().replace('-', '_').replace('.', '_')}"):
        print(f"simulated {tool} failure", file=sys.stderr)
        return 1

    if tool == "podman" and argv[:2] == ["image", "inspect"]:
        arch = os.environ.get("FAKE_LOCAL_ARCH", "amd64")
        print(
            json.dumps(
                [
                    {
                        "Architecture": arch,
                        "Os": "linux",
                        "Id": "sha256:" + "c" * 64,
                        "Config": {"Labels": {"org.opencontainers.image.title": "cached-bootc"}},
                    }
                ]
            )
        )
        return 0

    if tool == "skopeo" and argv[:1] == ["copy"]:
        return 0

    if tool == "skopeo":
        arch = os.environ.get("FAKE_SKOPEO_ARCH", "amd64")
        digest = os.environ.get("FAKE_SKOPEO_DIGEST", "sha256:" + "a" * 64)
        print(
            json.dumps(
                {
                    "Architecture": arch,
                    "Os": os.environ.get("FAKE_SKOPEO_OS", "linux"),
                    "Digest": digest,
                    "Created": "2026-01-01T00:00:00Z",
                    "Labels": {},
                }
            )
        )
        return 0

    if tool == "podman" and argv[:1] == ["run"]:
        script = " ".join(argv)
        if "for p in /usr/lib/composefs" in script:
            markers = os.environ.get(
                "FAKE_IMAGE_MARKERS", "/usr/bin/bootc\n/usr/lib/composefs/setup-root-conf.toml"
            )
            print(markers)
        return 0

    if tool == "lsblk":
        if "-J" in argv and any("PARTTYPE" in a for a in argv):
            root_part = os.environ.get("FAKE_ROOT_PART", "/dev/sda3")
            print(
                json.dumps(
                    [
                        {
                            "name": "sda",
                            "type": "disk",
                            "children": [
                                {
                                    "name": "sda1",
                                    "type": "part",
                                    "parttype": "C12A7328-F81F-11D2-BA4B-00A0C93EC93B",
                                    "path": "/dev/sda1",
                                },
                                {
                                    "name": "sda3",
                                    "type": "part",
                                    "parttype": "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709",
                                    "path": root_part,
                                },
                            ],
                        }
                    ]
                )
            )
            return 0
        size = int(os.environ.get("FAKE_DISK_SIZE", str(40 * 1024**3)))
        print(
            json.dumps(
                {
                    "blockdevices": [
                        {
                            "name": "sda",
                            "path": "/dev/sda",
                            "type": "disk",
                            "size": size,
                            "model": "Fake SSD",
                            "tran": "sata",
                        }
                    ]
                }
            )
        )
        return 0

    if tool == "blkid":
        device = argv[-1]
        print(os.environ.get("FAKE_BLKID_UUID") or uuid_for(device))
        return 0

    if tool == "bootc" and argv[:2] == ["install", "mount"]:
        # Simulate mounting the installed deployment's /etc for machine config injection.
        deploy = Path(argv[-1])
        etc = deploy / "etc"
        etc.mkdir(parents=True, exist_ok=True)
        (etc / "passwd").write_text(
            os.environ.get("FAKE_SEED_PASSWD", "root:x:0:0:root:/root:/bin/bash\n"),
            encoding="utf-8",
        )
        (etc / "group").write_text(
            os.environ.get("FAKE_SEED_GROUP", "root:x:0:\nsudo:x:27:\nwheel:x:10:\n"),
            encoding="utf-8",
        )
        return 0

    if tool == "umount" and CAPTURE and len(argv) >= 2:
        # Capture the deployment after debknife has injected machine config.
        mounted = Path(argv[-1])
        if mounted.is_dir() and (mounted / "etc/passwd").exists():
            dest = Path(CAPTURE) / "deployment"
            if dest.exists():
                shutil.rmtree(dest)
            shutil.copytree(mounted, dest, symlinks=True)
        return 0

    if tool == "openssl" and argv[:3] == ["passwd", "-6", "-stdin"]:
        pw = stdin.strip().encode()
        digest = hashlib.sha512(pw).hexdigest()
        salt = "abcdefghijklmnop"
        body = (digest * 2)[:86]
        print(f"$6${salt}${body}")
        return 0

    if tool == "nmcli":
        if "general" in argv:
            print("connected")
        elif "wifi" in argv and "list" in argv:
            print("MyWifi:80:WPA2")
            print("OpenNet:55:")
        return 0

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
