# Geode test suite

| Layer | Command | Notes |
| --- | --- | --- |
| Unit + property + e2e | `go test -race -count=1 ./...` | Go tests across `internal/*`; `pgregory.net/rapid` property tests; CLI/TUI e2e against Go fake toolchain shims (`tests/e2e/faketool`) |
| Integration | `go test -tags=integration -count=1 ./internal/image` | Real `skopeo` against an in-process OCI registry |
| Format & vet | `gofmt -l .` and `go vet ./...` | Enforced in CI |
| Static cross-build | `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./cmd/geode` | Verified in CI |
| Debian package | `dpkg-buildpackage -us -uc -b` | Builds the static Go binary in `debian:trixie` |
| Real VM (optional) | `sudo ./tests/e2e/vm_test.sh iso/build/geode-*.iso` | Manual QEMU run against a built ISO; needs KVM and network |

The fake toolchain in `tests/e2e/faketool` is built once per e2e test run and symlinked under tool names (`skopeo`, `podman`, `sfdisk`, `bootc`, …) on `PATH`. It logs every argv and stdin to JSONL and captures the deployment's `/etc` after injection, so e2e tests assert both command sequence and resulting machine configuration without touching real disks or registries.
