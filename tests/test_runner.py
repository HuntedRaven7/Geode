from __future__ import annotations

import logging

import pytest

from debknife.runner import (
    DryRunRunner,
    RunnerError,
    SubprocessRunner,
    format_argv,
    require_commands,
)


def test_format_argv_redacts_secrets():
    out = format_argv(["cryptsetup", "open", "--key-file", "/tmp/key"], ["key"])
    assert "/tmp/***" in out
    assert "key" not in out.replace("***", "")


def test_subprocess_runner_success_and_history():
    runner = SubprocessRunner()
    result = runner.run(["/bin/echo", "hello"], stdin=None)
    assert result.returncode == 0
    assert result.stdout.strip() == "hello"
    assert runner.history == [("/bin/echo", "hello")]


def test_subprocess_runner_error():
    runner = SubprocessRunner()
    with pytest.raises(RunnerError) as exc:
        runner.run(["/bin/false"])
    assert exc.value.returncode == 1
    assert "exit 1" in str(exc.value)


def test_subprocess_runner_empty_argv():
    with pytest.raises(ValueError, match="empty command"):
        SubprocessRunner().run([])


def test_subprocess_runner_sensitive_logging(caplog):
    caplog.set_level(logging.INFO)
    runner = SubprocessRunner(secrets=("hunter2",))
    runner.run(["/bin/echo", "pw=hunter2"], sensitive=True)
    assert "hunter2" not in caplog.text
    assert "***" in caplog.text


def test_dry_runner_synthetic_lsblk():
    runner = DryRunRunner()
    result = runner.run(["lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", "/dev/nvme0n1"])
    assert "/dev/nvme0n1p3" in result.stdout


def test_require_commands():
    assert require_commands(DryRunRunner(), ["definitely-not-a-real-binary"]) == []
    assert require_commands(SubprocessRunner(), ["definitely-not-a-real-binary"]) == [
        "definitely-not-a-real-binary"
    ]
