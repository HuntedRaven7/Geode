package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func TestShellScriptsSyntax(t *testing.T) {
	for _, rel := range []string{"iso/build.sh", "tests/e2e/vm_test.sh", "tests/e2e/vm_verify.sh"} {
		path := filepath.Join("..", "..", rel)
		out, err := exec.Command("bash", "-n", path).CombinedOutput()
		if err != nil {
			t.Fatalf("bash -n %s: %v\n%s", rel, err, out)
		}
	}
}

func TestISORecipeAndDebianPackaging(t *testing.T) {
	build := repoFile(t, "iso/build.sh")
	versions := repoFile(t, "iso/versions.env")
	gemsList := repoFile(t, "iso/templates/gems.list.chroot")
	control := repoFile(t, "debian/control")
	rules := repoFile(t, "debian/rules")

	for _, want := range []string{
		"DEBIAN_SUITE=trixie", "GEMS_SUITE=stable",
		`GEMS_REPO_URL="https://quinn.tarxz.zip/gems"`,
	} {
		if !strings.Contains(versions, want) {
			t.Errorf("versions.env missing %q", want)
		}
	}
	if !strings.Contains(gemsList, "@GEMS_REPO_URL@ @GEMS_SUITE@ main") {
		t.Error("gems.list.chroot missing repository template")
	}
	for _, want := range []string{
		"$CONFIG_DIR/archives/gems.list.chroot", "$CONFIG_DIR/archives/gems.key.chroot",
		"$CONFIG_DIR/package-lists/geode.list.chroot", "--mode debian",
		"--security false", "--firmware-chroot false", "--debootstrap-options",
		"podman run", `cd "$BUILD_DIR"`, "network-manager", "golang-go",
		"GEODE_IMAGE", "GEODE_LOCAL_DEB", "GEODE_OFFLINE_IMAGE",
		"/etc/geode/config.toml", "local packages=(\n    geode bootc",
	} {
		if !strings.Contains(build, want) {
			t.Errorf("iso/build.sh missing %q", want)
		}
	}
	if strings.Contains(build, "python3-urwid") || strings.Contains(build, "pybuild") {
		t.Error("iso/build.sh still references Python packaging")
	}
	for _, want := range []string{"Architecture: any", "golang-go", "podman", "skopeo"} {
		if !strings.Contains(control, want) {
			t.Errorf("debian/control missing %q", want)
		}
	}
	for _, unwanted := range []string{"python3-urwid", "pybuild-plugin-pyproject", "Architecture: all"} {
		if strings.Contains(control, unwanted) {
			t.Errorf("debian/control still references %q", unwanted)
		}
	}
	if !strings.Contains(rules, "CGO_ENABLED=0") || !strings.Contains(rules, "go build") {
		t.Error("debian/rules must build a static Go binary")
	}
}

func TestExampleConfigAndAutomationConfig(t *testing.T) {
	var example map[string]any
	if _, err := toml.DecodeFile(filepath.Join("..", "..", "iso/templates/config.toml.example"), &example); err != nil {
		t.Fatal(err)
	}
	if _, exists := example["image"]; exists {
		t.Fatal("example config must leave image unset so the TUI prompts")
	}
	renovate := repoFile(t, "renovate.json5")
	for _, want := range []string{"gomod", "github-actions", "regex", "iso/versions"} {
		if !strings.Contains(renovate, want) {
			t.Errorf("renovate.json5 missing %q", want)
		}
	}
	ci := repoFile(t, ".github/workflows/ci.yml")
	for _, want := range []string{"go test", "go vet", "go-integration", "vm-e2e", "debian-package"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml missing %q", want)
		}
	}
	if strings.Contains(ci, "pytest") {
		t.Error("ci.yml still runs pytest")
	}
	release := repoFile(t, ".github/workflows/release.yml")
	if !strings.Contains(release, "SHA256SUMS") || !strings.Contains(release, "tags: ['v*']") {
		t.Error("release.yml missing release checks")
	}
}
