package installer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/config"
	"github.com/HuntedRaven7/Geode/internal/runner"
)

var testHash = "$6$" + "a" + strings.Repeat("a", 15) + "$" + strings.Repeat("b", 86)

func TestBuildAndApplyMachineFiles(t *testing.T) {
	cfg := config.Default()
	cfg.Hostname = "dakota-box"
	cfg.Username = "alice"
	cfg.UserSSHKeys = []string{"ssh-ed25519 AAAA" + strings.Repeat("A", 40) + " alice@host"}
	cfg.UserGroups = []string{"sudo", "wheel", "docker"}
	cfg.ExtraEtcFiles = map[string]string{"motd": "welcome\n"}
	files, err := BuildMachineFiles(cfg, testHash,
		"root:x:0:0:root:/root:/bin/bash\nbob:x:1000:1000::/home/bob:/bin/bash\n",
		"root:x:0:\nsudo:x:27:\nwheel:x:10:\n")
	if err != nil {
		t.Fatal(err)
	}
	if files.AppendLines["etc/passwd"] != "alice:x:1001:1001:: /home/alice:/bin/bash" {
		t.Fatalf("unexpected passwd line: %s", files.AppendLines["etc/passwd"])
	}
	if !strings.Contains(files.Files["etc/group"], "docker:x:1000:alice") {
		t.Fatalf("unexpected group content: %s", files.Files["etc/group"])
	}
	root := t.TempDir()
	if err := ApplyMachineFiles(root, files); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "etc/hostname"))
	if err != nil || string(data) != "dakota-box\n" {
		t.Fatalf("unexpected hostname: %q %v", data, err)
	}
	link, err := os.Readlink(filepath.Join(root, "etc/localtime"))
	if err != nil || link != "/usr/share/zoneinfo/UTC" {
		t.Fatalf("unexpected localtime symlink: %q %v", link, err)
	}
	info, err := os.Stat(filepath.Join(root, "home/alice/.ssh/authorized_keys"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unauthorized_keys mode: %v %v", info, err)
	}
	// Idempotence: applying twice must not duplicate passwd entries.
	if err := ApplyMachineFiles(root, files); err != nil {
		t.Fatal(err)
	}
	passwd, _ := os.ReadFile(filepath.Join(root, "etc/passwd"))
	aliceEntries := 0
	for _, line := range strings.Split(string(passwd), "\n") {
		if strings.HasPrefix(line, "alice:") {
			aliceEntries++
		}
	}
	if aliceEntries != 1 {
		t.Fatalf("duplicate passwd entry: %s", passwd)
	}
	cfg.ExtraEtcFiles = map[string]string{"../escape": "bad"}
	if _, err := BuildMachineFiles(cfg, "", "", ""); err == nil {
		t.Fatal("expected unsafe path error")
	}
}

func TestMergeGroupContentIdempotent(t *testing.T) {
	seed := "root:x:0:\nsudo:x:27:\nwheel:x:10:\n"
	once := MergeGroupContent(seed, "alice", []string{"sudo", "docker", "sudo"})
	if MergeGroupContent(once, "alice", []string{"sudo", "docker"}) != once {
		t.Fatal("merge is not idempotent")
	}
	if !strings.Contains(once, "sudo:x:27:alice") || !strings.Contains(once, "docker:x:1000:alice") {
		t.Fatalf("unexpected group content: %s", once)
	}
}

func TestResolveArgvAndCopyNetworkProfiles(t *testing.T) {
	argv, err := ResolveArgv([]string{"mount", "${ROOT_DEV}", "/mnt"}, map[string]string{
		"ROOT_DEV": "/dev/sda3",
	})
	if err != nil || argv[1] != "/dev/sda3" {
		t.Fatalf("unexpected resolved argv: %v %v", argv, err)
	}
	if _, err := ResolveArgv([]string{"${MISSING}"}, map[string]string{}); err == nil {
		t.Fatal("expected unresolved placeholder error")
	}
	src := t.TempDir()
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "wifi.nmconnection"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err := CopyNetworkProfiles(dest, src)
	if err != nil || len(copied) != 1 {
		t.Fatalf("unexpected copy result: %v %v", copied, err)
	}
	info, err := os.Stat(filepath.Join(dest, "etc/NetworkManager/system-connections/wifi.nmconnection"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected profile mode: %v %v", info, err)
	}
}

type scriptedRunner struct {
	responses map[string]runner.Result
}

func (s scriptedRunner) Run(_ context.Context, argv []string, _ runner.Options) (runner.Result, error) {
	key := strings.Join(argv[:min(3, len(argv))], " ")
	if res, ok := s.responses[key]; ok {
		return res, nil
	}
	return runner.Result{Argv: argv}, nil
}

func TestHashPassword(t *testing.T) {
	r := scriptedRunner{responses: map[string]runner.Result{
		"openssl passwd -6": {Stdout: testHash + "\n"},
	}}
	got, err := HashPassword(context.Background(), r, "hunter2")
	if err != nil || got != testHash {
		t.Fatalf("unexpected hash: %q %v", got, err)
	}
}
