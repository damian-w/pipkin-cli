package pipkin

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func providerTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestProviderDiscovery(t *testing.T) {
	home := providerTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	t.Setenv("ANTHROPIC_API_KEY", "private")
	local := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(local, 0700); err != nil {
		t.Fatal(err)
	}
	binary := "claude"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	installed := filepath.Join(local, binary)
	if err := os.WriteFile(installed, nil, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := cli(t.Context(), "claude", "--version")
	if cmd.Path != installed || cmd.Dir != home || cmd.Err != nil || strings.Contains(strings.Join(cmd.Env, "\n"), "ANTHROPIC_API_KEY") {
		t.Fatal("unexpected launch settings")
	}
	if runtime.GOOS == "darwin" {
		// Our actual system may have only one of the Homebrew roots installed.
		for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
			if info, err := os.Stat(dir); err == nil && safeMode(info) && !slices.Contains(filepath.SplitList(strings.TrimPrefix(cmd.Env[0], "PATH=")), dir) {
				t.Fatal("missing fallback", dir)
			}
		}
	}
	custom := filepath.Join(home, "Explicit Path")
	if err := os.Mkdir(custom, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(custom, binary), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if exe, _ := providerPath("claude", home, custom); exe != filepath.Join(custom, binary) {
		t.Fatal("lost custom path", exe)
	}
	if exe, _ := providerPath("../claude", home, custom); exe != "" {
		t.Fatal("accepted arbitrary launcher")
	}
}

func TestProviderPathSafety(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes and symlinks")
	}
	home, project, shared, linked := providerTempDir(t), providerTempDir(t), providerTempDir(t), providerTempDir(t)
	t.Chdir(project)
	if err := os.Chmod(shared, 0777); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(local, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{project, shared, local} {
		if err := os.WriteFile(filepath.Join(dir, "codex"), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(shared, "codex"), filepath.Join(linked, "codex")); err != nil {
		t.Fatal(err)
	}
	search := strings.Join([]string{"", ".", "relative", project, shared, linked, local, local}, ":")
	exe, path := providerPath("codex", home, search)
	if exe != filepath.Join(local, "codex") {
		t.Fatal("selected unsafe executable", exe)
	}
	dirs := filepath.SplitList(path)
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || dir == project || dir == shared {
			t.Fatal("unsafe child PATH", dir)
		}
	}
	if strings.Count(path, local) != 1 {
		t.Fatal("duplicate PATH entries")
	}
	for _, mode := range []os.FileMode{0600, 0702} {
		if err := os.Chmod(exe, mode); err != nil {
			t.Fatal(err)
		}
		if got, _ := providerPath("codex", home, search); got == exe {
			t.Fatal("accepted unsafe executable mode", mode)
		}
	}
}

func TestDiscoveryNoClients(t *testing.T) {
	// Isolate the lookup from any real installations, including Homebrew.
	empty := providerTempDir(t)
	for _, name := range []string{"codex", "claude"} {
		if exe, path := findProvider(name, []string{"", ".", "relative", empty}); exe != "" || path != empty {
			t.Fatalf("no client expected for %s, got %q and PATH %q", name, exe, path)
		}
	}
}

func TestProviderSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink and parent mode checks")
	}
	bin, base := providerTempDir(t), providerTempDir(t)
	versioned := filepath.Join(base, "versions", "1.0")
	target := filepath.Join(versioned, "codex")
	if err := os.MkdirAll(versioned, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, nil, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	find := func() string { exe, _ := findProvider("codex", []string{bin}); return exe }
	if got := find(); got != target {
		t.Fatal("expected versioned executable", got)
	}
	if err := os.Chmod(filepath.Dir(versioned), 0777); err != nil {
		t.Fatal(err)
	}
	if got := find(); got != "" {
		t.Fatal("world-writable ancestor accepted", got)
	}
}
