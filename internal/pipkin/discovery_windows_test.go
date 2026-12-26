package pipkin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProviderWindowsJunctions(t *testing.T) {
	// The standalone Codex installer puts a junction to current\bin on
	// PATH. The current junction selects the installed release.
	root := providerTempDir(t)
	bin := filepath.Join(root, "release", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "codex.exe")
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{{"current", "release"}, {"launcher", `current\bin`}} {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link[0], link[1])
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v: %s", err, out)
		}
	}
	path := []string{filepath.Join(root, "launcher")}
	if got, _ := findProvider("codex", path); got != exe {
		t.Fatalf("expected %q, got %q", exe, got)
	}
	t.Chdir(bin)
	if got, _ := findProvider("codex", path); got != "" {
		t.Fatalf("accepted a junction into the working directory: %s", got)
	}
}
