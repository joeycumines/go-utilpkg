package tournament

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRestoredHarnessArchiveReconstructsExactAuthority(t *testing.T) {
	const (
		patchPath         = "revisions/candidates/0003-current-restored-benchmark-harnesses.patch"
		patchSHA256       = "53b480b1c23d888ce4e4159811f3d23f3d463c77593258f055ba5be7c1ead021"
		patchBytes        = 28863
		emptyTree         = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
		reconstructedTree = "1da3de0d68ef0a6e5d5e921f84a94bd20ab6ab50"
	)
	targets := []struct {
		path   string
		blob   string
		bytes  int64
		sha256 string
	}{
		{"eventloop/internal/promisetournament/promise_tournament_test.go", "2bb107c956267e498da9e3bf6bdb10b6ad991fef", 7866, "c377367e97a9e568c137ecc585bc7ca17267a9815e15afc4c3eb1cb9041a39f8"},
		{"eventloop/internal/tournament/bench_multiproducer_test.go", "df6f1545cd6f67b8ff2e760df52f6a8dd895e9d6", 5568, "3c217b7fab1c74a05527e1a943a73b4f5382837e4f7799b430a24462642e3f7a"},
		{"eventloop/internal/tournament/micro_batch_test.go", "d7b3ce2317828e128ceacb0bb1af56916d6c8dd1", 4924, "f5f687e5214f300eca337ed0d7c0e17ce0bafb9d4b1726c2054af9f1b8c09ab2"},
		{"eventloop/internal/tournament/micro_cas_test.go", "d3be732b79ec2b64c64eb1c52f122864a081c2fd", 3164, "e74401606cde66633566d47a7d3c8c832d6b0e090d3cadf15a2287adc78ec70e"},
		{"eventloop/internal/tournament/promise_corrected_bench_test.go", "cc514b35e00ceb5e1270fd661022d4657b46bc77", 4710, "f38711ef1bf1407d5d6816c037527aa69da03d198d30033c706d29d7cf893907"},
	}

	archivePath, err := filepath.Abs(patchPath)
	if err != nil {
		t.Fatal(err)
	}
	patch, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(patch) != patchBytes {
		t.Fatalf("restored harness archive bytes = %d, want %d", len(patch), patchBytes)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(patch)); got != patchSHA256 {
		t.Fatalf("restored harness archive SHA-256 = %s, want %s", got, patchSHA256)
	}

	temporary := t.TempDir()
	configPath := filepath.Join(temporary, "global.gitconfig")
	if err := os.WriteFile(configPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	environment := revisionGitEnvironment([]string{
		"GIT_CONFIG_GLOBAL=" + configPath,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"HOME=" + temporary,
		"XDG_CONFIG_HOME=" + temporary,
	})
	isolated := filepath.Join(temporary, "isolated.git")
	runIndexArchiveGit(t, environment, "init", "--bare", "--quiet", isolated)
	indexEnvironment := append(environment, "GIT_INDEX_FILE="+filepath.Join(temporary, "index"))
	runRevisionGit(t, isolated, indexEnvironment, "read-tree", "--empty")
	if got := revisionGitOutput(t, isolated, indexEnvironment, "write-tree"); got != emptyTree {
		t.Fatalf("empty archive tree = %s, want %s", got, emptyTree)
	}
	runRevisionGit(t, isolated, indexEnvironment, "apply", "--cached", "--binary", "--whitespace=error-all", archivePath)
	if got := revisionGitOutput(t, isolated, indexEnvironment, "write-tree"); got != reconstructedTree {
		t.Fatalf("restored harness tree = %s, want %s", got, reconstructedTree)
	}
	wantStatus := strings.Join([]string{
		"A\teventloop/internal/promisetournament/promise_tournament_test.go",
		"A\teventloop/internal/tournament/bench_multiproducer_test.go",
		"A\teventloop/internal/tournament/micro_batch_test.go",
		"A\teventloop/internal/tournament/micro_cas_test.go",
		"A\teventloop/internal/tournament/promise_corrected_bench_test.go",
	}, "\n")
	if got := revisionGitOutput(t, isolated, indexEnvironment, "diff-tree", "--no-commit-id", "--name-status", "-r", emptyTree, reconstructedTree); got != wantStatus {
		t.Fatalf("restored harness paths:\n%s\nwant:\n%s", got, wantStatus)
	}
	for _, target := range targets {
		blob := revisionGitOutput(t, isolated, indexEnvironment, "rev-parse", reconstructedTree+":"+target.path)
		if blob != target.blob {
			t.Errorf("restored harness %s blob = %s, want %s", target.path, blob, target.blob)
		}
		bytesValue, err := strconv.ParseInt(revisionGitOutput(t, isolated, indexEnvironment, "cat-file", "-s", blob), 10, 64)
		if err != nil || bytesValue != target.bytes {
			t.Errorf("restored harness %s bytes = (%d, %v), want %d", target.path, bytesValue, err, target.bytes)
		}
		payload := runIndexArchiveGitOutput(t, isolated, indexEnvironment, "cat-file", "blob", blob)
		if got := fmt.Sprintf("%x", sha256.Sum256(payload)); got != target.sha256 {
			t.Errorf("restored harness %s SHA-256 = %s, want %s", target.path, got, target.sha256)
		}
	}
	runRevisionGit(t, isolated, indexEnvironment, "fsck", "--strict", "--no-reflogs")
}

func runIndexArchiveGit(t *testing.T, environment []string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
}

func runIndexArchiveGitOutput(t *testing.T, repository string, environment []string, arguments ...string) []byte {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", repository}, arguments...)...)
	command.Env = environment
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", arguments, err)
	}
	return output
}

func runRevisionGit(t *testing.T, directory string, environment []string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, arguments...)...)
	command.Env = revisionGitEnvironment(environment)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
}

func revisionGitOutput(t *testing.T, directory string, environment []string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, arguments...)...)
	command.Env = revisionGitEnvironment(environment)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
	return strings.TrimSpace(string(output))
}

func revisionGitEnvironment(overrides []string) []string {
	environment := make([]string, 0, len(os.Environ())+len(overrides))
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "GIT_") || key == "HOME" || key == "XDG_CONFIG_HOME" {
			continue
		}
		environment = append(environment, value)
	}
	return append(environment, overrides...)
}
