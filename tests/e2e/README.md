# debknife test suite

| Layer | Command | Notes |
| --- | --- | --- |
| Unit | `pytest -m "not e2e and not property"` | Config, refs, DPS layouts, command plans, `/etc` injection, runner |
| Property-based | `pytest -m property` | Hypothesis: injection safety, secret redaction, path traversal, idempotence |
| End-to-end | `pytest -m e2e` | Full CLI + urwid TUI flows against fake `skopeo`/`podman`/`sfdisk`/`bootc`/… on PATH; ISO recipe & Debian packaging checks |
| Coverage | `pytest --cov=debknife` | Enforces ≥85% branch coverage |
| Lint | `ruff check src tests && ruff format --check src tests` | Enforced in CI |
| Real VM (optional) | `sudo ./tests/e2e/vm_test.sh iso/build/debknife-*.iso` | Manual QEMU run against a built ISO; needs KVM and network |

The fake toolchain in `fake_toolchain.py` logs every argv and stdin to JSONL and captures
the deployment's `/etc` after injection, so the e2e tests assert both command sequence
and resulting machine configuration without touching real disks or registries.
