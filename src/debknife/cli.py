"""Command-line entry point: interactive TUI, unattended install, and plan printing."""

from __future__ import annotations

import argparse
import logging
import os
import sys
import time
from collections.abc import Sequence

from . import __version__
from .app import App
from .commands import build_plan
from .config import Config, ConfigError, load_config
from .image import ImageCheckError
from .installer import Installer, InstallError
from .runner import DryRunRunner, RunnerError, SubprocessRunner
from .safety import SafetyError, check_target_disk, require_block_device

log = logging.getLogger("debknife")


def parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="debknife",
        description="Install a bootc composefs system from any bootc-compatible OCI image.",
    )
    p.add_argument("--version", action="version", version=f"debknife {__version__}")
    p.add_argument(
        "--config",
        action="append",
        metavar="TOML",
        help="Config file (repeatable); overrides /etc and /live debknife config.toml",
    )
    p.add_argument("--image", metavar="REF", help="Override the configured image reference")
    p.add_argument("--disk", metavar="DEV", help="Override the target disk")
    p.add_argument("--unattended", action="store_true", help="Install without the TUI")
    p.add_argument("--dry-run", action="store_true", help="Log commands without executing them")
    p.add_argument(
        "--print-plan", action="store_true", help="Print the install command plan and exit"
    )
    p.add_argument(
        "--no-probe", action="store_true", help="Skip probing the image for bootc markers"
    )
    p.add_argument(
        "--offline",
        action="store_true",
        help="Install from a locally cached image or OCI store without network access",
    )
    p.add_argument(
        "--acknowledge-destructive",
        action="store_true",
        help="Confirm disk wipe in unattended mode (never bypasses booted-media guard)",
    )
    p.add_argument("--log-file", metavar="PATH", help="Also write logs to PATH")
    return p


def configure_logging(log_file: str | None = None, *, verbose: bool = False) -> None:
    level = logging.DEBUG if verbose else logging.INFO
    handlers: list[logging.Handler] = [logging.StreamHandler(sys.stderr)]
    if log_file:
        handlers.append(logging.FileHandler(log_file, encoding="utf-8"))
    logging.basicConfig(
        level=level,
        format="%(asctime)s %(levelname)s %(name)s: %(message)s",
        handlers=handlers,
        force=True,
    )


def wait_for_network(runner: SubprocessRunner, *, attempts: int = 10) -> bool:
    for _ in range(attempts):
        result = runner.run(["nmcli", "-t", "-f", "STATE", "general", "status"], check=False)
        if result.returncode == 0 and "connected" in result.stdout.lower():
            return True
        time.sleep(1)
    return False


def main(argv: Sequence[str] | None = None) -> int:
    args = parser().parse_args(argv)
    configure_logging(args.log_file)

    overrides: dict[str, object] = {}
    if args.image is not None:
        overrides["image"] = args.image
    if args.disk is not None:
        overrides["disk"] = args.disk
    if args.acknowledge_destructive:
        overrides["acknowledge_destructive"] = True
    if args.offline:
        overrides["offline"] = True
    paths: Sequence[str] = args.config or (
        "/etc/debknife/config.toml",
        "/live/debknife/config.toml",
    )
    try:
        config: Config = load_config(paths, overrides=overrides)
    except ConfigError as exc:
        log.error("configuration error: %s", exc)
        return 2

    dry = args.dry_run or args.print_plan
    runner = DryRunRunner() if dry else SubprocessRunner()
    installer = Installer(runner)
    needs_root = not dry

    if needs_root and os.geteuid() != 0:
        log.error("debknife must be run as root (from the Debian live ISO)")
        return 1

    if not dry and not config.offline and os.environ.get("DEBKNIFE_SKIP_NETWORK_WAIT") != "1":
        assert isinstance(runner, SubprocessRunner)
        if not wait_for_network(runner):
            log.warning("network may not be connected yet; registry access could fail")

    safety_issues = check_target_disk(config.disk, runner) if config.disk else []
    if safety_issues:
        log.error("unsafe target: %s", "; ".join(safety_issues))
        return 1

    if args.print_plan:
        try:
            # Inspect the real registry (read-only), then only print the plan.
            inspection = Installer(SubprocessRunner()).check_image(config, probe=False)
            plan = build_plan(config, inspection, uefi=os.path.isdir("/sys/firmware/efi"))
        except (ImageCheckError, RunnerError, ValueError) as exc:
            log.error("cannot build plan: %s", exc)
            return 1
        for line in plan.summary_lines():
            print(line)
        return 0

    if args.unattended or config.auto_install:
        missing = config.ready()
        errors = config.validate()
        if missing or errors:
            log.error(
                "incomplete config: %s", "; ".join([*errors, *[f"missing {m}" for m in missing]])
            )
            return 2
        if not config.acknowledge_destructive and not dry:
            log.error(
                "unattended disk wipe requires acknowledge_destructive = true in config "
                "or --acknowledge-destructive"
            )
            return 2
        if not dry:
            require_block_device(config.disk or "")
        try:
            installer.run(config, probe=not args.no_probe)
        except (ImageCheckError, InstallError, RunnerError, SafetyError, ValueError) as exc:
            log.error("install failed: %s", exc)
            return 1
        log.info("install complete; remove installation media and reboot")
        if config.reboot and not dry:
            os.execvp("systemctl", ["systemctl", "reboot"])  # noqa: S606
        return 0

    if args.dry_run:
        try:
            # No external commands at all: validate syntax and print the planned steps.
            plan = build_plan(config, uefi=os.path.isdir("/sys/firmware/efi"))
            installer.execute(plan, config)
        except (ImageCheckError, InstallError, RunnerError, SafetyError, ValueError) as exc:
            log.error("dry-run failed: %s", exc)
            return 1
        return 0

    app = App(config, runner=runner, installer=installer, image_pinned=config.image is not None)
    app.run()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
