"""Subprocess execution with redacted logging and dry-run support."""

from __future__ import annotations

import logging
import os
import shlex
import subprocess
from collections.abc import Iterable, Mapping, Sequence
from typing import Protocol

log = logging.getLogger("debknife.runner")


class RunnerError(RuntimeError):
    """Raised when an external command fails."""

    def __init__(self, argv: Sequence[str], returncode: int, stderr: str = "") -> None:
        self.argv = tuple(argv)
        self.returncode = returncode
        self.stderr = stderr
        super().__init__(
            f"command failed (exit {returncode}): {format_argv(argv)}\n{stderr.strip()}"
        )


class CommandRunner(Protocol):
    def run(
        self,
        argv: Sequence[str],
        *,
        stdin: str | None = None,
        check: bool = True,
        env: Mapping[str, str] | None = None,
        sensitive: bool = False,
    ) -> subprocess.CompletedProcess[str]: ...


def format_argv(argv: Iterable[str], secrets: Iterable[str] = ()) -> str:
    """Format argv for logs, replacing any secret substrings with ``***``."""
    redacted = [shlex.quote(str(arg)) for arg in argv]
    secret_list = [s for s in secrets if s]
    for idx, part in enumerate(redacted):
        for secret in secret_list:
            if secret in part:
                redacted[idx] = part.replace(secret, "***")
    return " ".join(redacted)


class SubprocessRunner:
    """Run commands directly, logging every invocation with secrets redacted."""

    def __init__(self, secrets: Iterable[str] = ()) -> None:
        self.secrets = tuple(s for s in secrets if s)
        self.history: list[tuple[str, ...]] = []

    def run(
        self,
        argv: Sequence[str],
        *,
        stdin: str | None = None,
        check: bool = True,
        env: Mapping[str, str] | None = None,
        sensitive: bool = False,
    ) -> subprocess.CompletedProcess[str]:
        argv = tuple(str(a) for a in argv)
        if not argv:
            raise ValueError("empty command")
        log.info("$ %s", format_argv(argv, self.secrets if sensitive else ()))
        self.history.append(argv)
        merged_env = None if env is None else {**os.environ, **env}
        result = subprocess.run(
            argv,
            input=stdin,
            stdin=None if stdin is not None else subprocess.DEVNULL,
            text=True,
            capture_output=True,
            check=False,
            env=merged_env,
        )
        if result.stderr:
            log.debug("stderr: %s", result.stderr.strip())
        if check and result.returncode != 0:
            raise RunnerError(argv, result.returncode, result.stderr)
        return result


class DryRunRunner:
    """Record commands without executing anything (used by --dry-run and tests)."""

    def __init__(self) -> None:
        self.history: list[tuple[str, ...]] = []
        self.stdin_history: list[str | None] = []

    def run(
        self,
        argv: Sequence[str],
        *,
        stdin: str | None = None,
        check: bool = True,
        env: Mapping[str, str] | None = None,
        sensitive: bool = False,
    ) -> subprocess.CompletedProcess[str]:
        argv = tuple(str(a) for a in argv)
        log.info("[dry-run] $ %s", format_argv(argv))
        self.history.append(argv)
        self.stdin_history.append(stdin)
        stdout = ""
        if argv[:1] == ("lsblk",) and any("PARTTYPE" in a for a in argv):
            # Synthetic DPS root partition so guided dry-runs resolve placeholders.
            import json
            import re

            disk = argv[-1]
            suffix = "p" if re.search(r"\d$", disk) else ""
            stdout = json.dumps(
                [
                    {
                        "name": "disk",
                        "children": [
                            {
                                "type": "part",
                                "parttype": "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709",
                                "path": f"{disk}{suffix}3",
                            }
                        ],
                    }
                ]
            )
        return subprocess.CompletedProcess(argv, 0, stdout, "")


def require_commands(runner: CommandRunner, commands: Iterable[str]) -> list[str]:
    """Return the list of commands missing on PATH (skipped for DryRunRunner)."""
    if isinstance(runner, DryRunRunner):
        return []
    return [cmd for cmd in commands if shutil_which(cmd) is None]


def shutil_which(cmd: str) -> str | None:
    import shutil

    return shutil.which(cmd)
