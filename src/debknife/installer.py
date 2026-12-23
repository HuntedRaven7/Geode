"""Install plan execution and machine-local /etc configuration injection."""

from __future__ import annotations

import logging
import os
import re
import tempfile
from dataclasses import dataclass, field
from pathlib import Path
from typing import Protocol

from .commands import InstallPlan, Step, build_plan
from .config import Config, is_safe_etc_path
from .disks import root_from_lsblk_json
from .image import ImageInspection, inspect_image, inspect_local_image, parse_image_ref
from .runner import CommandRunner, DryRunRunner, SubprocessRunner
from .safety import SafetyError, check_target_disk, require_block_device

log = logging.getLogger("debknife.installer")

PLACEHOLDER_RE = re.compile(r"\$\{[A-Z_]+\}")
SHA512_CRYPT_RE = re.compile(r"^\$6\$[./A-Za-z0-9]{16}\$[./A-Za-z0-9]{86}$")


class InstallError(RuntimeError):
    """Installation failed."""


class PasswordHasher(Protocol):
    def __call__(self, password: str) -> str: ...


def openssl_hash(password: str) -> str:
    """Hash a password with SHA-512 crypt using openssl (Debian base)."""
    import subprocess

    result = subprocess.run(
        ["openssl", "passwd", "-6", "-stdin"],
        input=password + "\n",
        text=True,
        capture_output=True,
        check=True,
    )
    hashed = result.stdout.strip()
    if not SHA512_CRYPT_RE.fullmatch(hashed):
        raise InstallError("openssl returned an unexpected password hash")
    return hashed


def hasher_for(runner: CommandRunner) -> PasswordHasher:
    def hash_with_runner(password: str) -> str:
        result = runner.run(
            ["openssl", "passwd", "-6", "-stdin"], stdin=password + "\n", check=True
        )
        hashed = result.stdout.strip()
        if not SHA512_CRYPT_RE.fullmatch(hashed):
            raise InstallError("openssl returned an unexpected password hash")
        return hashed

    return hash_with_runner


@dataclass
class MachineFiles:
    """Files to write into the mounted bootc deployment."""

    files: dict[str, str] = field(default_factory=dict)
    symlinks: dict[str, str] = field(default_factory=dict)
    modes: dict[str, int] = field(default_factory=dict)
    append_lines: dict[str, str] = field(default_factory=dict)


def next_free_uid(passwd_content: str, start: int = 1000) -> int:
    used = set()
    for line in passwd_content.splitlines():
        parts = line.split(":")
        if len(parts) >= 3 and parts[2].isdigit():
            used.add(int(parts[2]))
    uid = start
    while uid in used:
        uid += 1
    return uid


def merge_passwd_line(content: str, username: str, uid: int, home: str) -> str:
    if any(line.split(":")[0] == username for line in content.splitlines() if ":" in line):
        return content
    line = f"{username}:x:{uid}:{uid}:: {home}:/bin/bash"
    return content.rstrip("\n") + "\n" + line + "\n" if content.strip() else line + "\n"


def merge_shadow_line(content: str, username: str, hashed: str) -> str:
    if any(line.split(":")[0] == username for line in content.splitlines() if ":" in line):
        return content
    line = f"{username}:{hashed}:19723:0:99999:7:::"
    return content.rstrip("\n") + "\n" + line + "\n" if content.strip() else line + "\n"


def merge_group_content(content: str, username: str, groups: list[str]) -> str:
    """Add ``username`` to existing groups or create new groups when absent."""
    lines = [line for line in content.splitlines() if line.strip()]
    header = ""
    if lines and lines[0].startswith("##"):
        header = lines.pop(0)
    by_name = {line.split(":")[0]: line.split(":") for line in lines if len(line.split(":")) >= 4}
    max_gid = max(
        (int(f[2]) for f in by_name.values() if f[2].isdigit()),
        default=999,
    )
    for group in dict.fromkeys(groups):
        if group in by_name:
            fields = by_name[group]
            members = [m for m in fields[3].split(",") if m]
            if username not in members:
                members.append(username)
            fields[3] = ",".join(members)
            by_name[group] = fields
        else:
            max_gid += 1
            by_name[group] = [group, "x", str(max_gid), username]
    out = ([header] if header else []) + [":".join(fields) for fields in by_name.values()]
    return "\n".join(out) + "\n"


def build_machine_files(
    config: Config,
    *,
    password_hash: str | None = None,
    passwd_content: str = "",
    group_content: str = "",
) -> MachineFiles:
    """Build the deployment-relative files needed for machine-local configuration."""
    out = MachineFiles()
    out.files["etc/hostname"] = config.hostname + "\n"
    out.files["etc/locale.conf"] = f"LANG={config.locale}\n"
    out.files["etc/vconsole.conf"] = f"KEYMAP={config.keymap}\n"
    out.symlinks["etc/localtime"] = f"/usr/share/zoneinfo/{config.timezone}"

    uid = 1000
    if config.username:
        uid = next_free_uid(passwd_content)
        home = f"/home/{config.username}"
        line = f"{config.username}:x:{uid}:{uid}:: {home}:/bin/bash"
        out.append_lines["etc/passwd"] = line
        if password_hash:
            out.append_lines["etc/shadow"] = f"{config.username}:{password_hash}:19723:0:99999:7:::"
        if config.user_groups:
            out.files["etc/group"] = merge_group_content(
                group_content, config.username, config.user_groups
            )
        if config.user_ssh_keys:
            key_path = f"home/{config.username}/.ssh/authorized_keys"
            out.files[key_path] = "\n".join(dict.fromkeys(config.user_ssh_keys)) + "\n"
            out.modes[key_path] = 0o600
            out.modes[f"home/{config.username}/.ssh"] = 0o700

    for path, content in config.extra_etc_files.items():
        if not is_safe_etc_path(path):
            raise ValueError(f"unsafe etc path: {path!r}")
        out.files[f"etc/{path}"] = content
    return out


def apply_machine_files(root: Path, files: MachineFiles) -> None:
    """Apply MachineFiles to a mounted bootc deployment root."""
    for rel, content in files.files.items():
        target = root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
    for rel, line in files.append_lines.items():
        target = root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        existing = target.read_text(encoding="utf-8") if target.exists() else ""
        username = line.split(":", 1)[0]
        if not any(
            entry.split(":", 1)[0] == username for entry in existing.splitlines() if ":" in entry
        ):
            with target.open("a", encoding="utf-8") as fh:
                if existing and not existing.endswith("\n"):
                    fh.write("\n")
                fh.write(line + "\n")
    for rel, link_target in files.symlinks.items():
        target = root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        if target.is_symlink() or target.exists():
            target.unlink()
        target.symlink_to(link_target)
    for rel, mode in files.modes.items():
        target = root / rel
        if target.exists():
            os.chmod(target, mode)


def copy_network_profiles(
    deploy_root: Path,
    *,
    source: Path = Path("/etc/NetworkManager/system-connections"),
) -> list[str]:
    """Copy live-session Wi-Fi/Ethernet profiles into the installed deployment.

    Profiles contain passphrases, so destination files are mode 0600 and existing
    profiles in the target image are never overwritten.
    """
    if not source.is_dir():
        return []
    dest_dir = deploy_root / "etc/NetworkManager/system-connections"
    copied: list[str] = []
    for entry in sorted(source.iterdir()):
        if not entry.name.endswith(".nmconnection") or entry.is_symlink() or not entry.is_file():
            continue
        dest_dir.mkdir(parents=True, exist_ok=True)
        os.chmod(dest_dir, 0o700)
        dest = dest_dir / entry.name
        if dest.exists():
            continue
        try:
            content = entry.read_bytes()
        except OSError as exc:
            log.warning("skipping unreadable NetworkManager profile %s: %s", entry, exc)
            continue
        dest.write_bytes(content)
        os.chmod(dest, 0o600)
        copied.append(entry.name)
    return copied


def resolve_argv(argv: tuple[str, ...], context: dict[str, str]) -> tuple[str, ...]:
    """Substitute context placeholders and reject any unresolved ones."""
    out: list[str] = []
    for arg in argv:
        if PLACEHOLDER_RE.search(arg):
            for key, value in context.items():
                arg = arg.replace("${" + key + "}", value)
        if PLACEHOLDER_RE.search(arg):
            raise InstallError(f"unresolved placeholder in command: {arg!r}")
        out.append(arg)
    return tuple(out)


class Installer:
    """Execute an InstallPlan against a runner."""

    def __init__(
        self,
        runner: CommandRunner | None = None,
        *,
        hasher: PasswordHasher | None = None,
        booted: set[str] | None = None,
    ) -> None:
        self.runner = runner or SubprocessRunner()
        self._hasher = hasher
        self._booted = booted

    def check_image(self, config: Config, *, probe: bool = True) -> ImageInspection:
        if not config.image:
            from .image import ImageCheckError

            raise ImageCheckError("no image configured")
        ref = parse_image_ref(config.image)
        if config.offline and ref.transport == "docker":
            return inspect_local_image(self.runner, config.image)
        return inspect_image(
            self.runner,
            config.image,
            pull_secret=config.pull_secret,
            probe=probe,
            allow_unknown=config.allow_unknown_image,
        )

    def execute(self, plan: InstallPlan, config: Config) -> None:
        """Run all plan steps and inject machine-local configuration."""
        issues = check_target_disk(config.disk or "", self.runner, extra_booted=self._booted)
        if issues:
            raise SafetyError("; ".join(issues))
        if not isinstance(self.runner, DryRunRunner) and config.disk:
            require_block_device(config.disk)

        password_hash = config.user_password_hash
        if config.user_password and not password_hash:
            hasher = self._hasher or hasher_for(self.runner)
            password_hash = hasher(config.user_password)

        with tempfile.TemporaryDirectory(prefix="debknife-stage-") as tmp:
            staging = Path(tmp)
            context: dict[str, str] = {"STAGING_DIR": str(staging)}
            injected = False
            for step in plan.steps:
                if step.name == "finalize":
                    # Inject /etc before bootc finalize and unmounting the target.
                    self.inject_machine_config(plan.target_root, config, password_hash)
                    injected = True
                self._run_step(step, context, staging)
            if not injected:
                self.inject_machine_config(plan.target_root, config, password_hash)

    def _run_step(self, step: Step, context: dict[str, str], staging: Path) -> None:
        for rel, content in step.stage_files.items():
            if not is_safe_etc_path(rel):
                raise InstallError(f"unsafe staged filename: {rel!r}")
            (staging / rel).write_text(content, encoding="utf-8")
        argv = resolve_argv(step.argv, context)
        log.info("%s", step.description or step.name)
        result = self.runner.run(argv, stdin=step.stdin, sensitive=step.sensitive)
        if step.capture:
            value = result.stdout.strip()
            if step.capture == "ROOT_DEV":
                value = root_from_lsblk_json(result.stdout)
            context[step.capture] = value

    def inject_machine_config(
        self,
        target_root: str,
        config: Config,
        password_hash: str | None = None,
    ) -> None:
        """Mount the installed deployment, write /etc & user files, then unmount."""
        if isinstance(self.runner, DryRunRunner):
            log.info("[dry-run] inject machine config into %s", target_root)
            return
        with tempfile.TemporaryDirectory(prefix="debknife-deploy-") as deploy:
            deploy_path = Path(deploy)
            self.runner.run(
                [
                    "bootc",
                    "install",
                    "mount",
                    f"--sysroot={target_root}",
                    "--latest",
                    str(deploy_path),
                ],
                check=True,
            )
            try:
                passwd = deploy_path / "etc/passwd"
                group = deploy_path / "etc/group"
                files = build_machine_files(
                    config,
                    password_hash=password_hash,
                    passwd_content=passwd.read_text(encoding="utf-8") if passwd.exists() else "",
                    group_content=group.read_text(encoding="utf-8") if group.exists() else "",
                )
                apply_machine_files(deploy_path, files)
                if config.copy_network_profiles:
                    nm_dir = Path(
                        os.environ.get(
                            "DEBKNIFE_NM_CONNECTIONS", "/etc/NetworkManager/system-connections"
                        )
                    )
                    try:
                        copied = copy_network_profiles(deploy_path, source=nm_dir)
                    except OSError as exc:
                        log.warning("could not copy NetworkManager profiles: %s", exc)
                    else:
                        if copied:
                            log.info(
                                "copied %d NetworkManager profile(s): %s",
                                len(copied),
                                ", ".join(copied),
                            )
            finally:
                self.runner.run(["umount", "-R", str(deploy_path)], check=False)

    def run(self, config: Config, *, plan: InstallPlan | None = None, probe: bool = True) -> None:
        """Full install flow: check image, build plan, execute."""
        inspection = self.check_image(config, probe=probe)
        plan = plan or build_plan(config, inspection)
        self.execute(plan, config)
