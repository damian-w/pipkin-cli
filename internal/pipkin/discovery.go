package pipkin

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// launchd normally has only the system PATH. Preserve explicitly configured
// installs before trying common locations, without sourcing shell profiles.
func providerPath(name, home, path string) (exe, childPath string) {
	dirs := append(filepath.SplitList(path), filepath.Join(home, ".local", "bin"))
	if runtime.GOOS == "darwin" {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return findProvider(name, dirs)
}

func findProvider(name string, dirs []string) (exe, childPath string) {
	if name != "codex" && name != "claude" {
		return "", ""
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	cwd, _ := os.Stat(".")
	validDir := func(dir string) bool {
		info, err := os.Stat(dir)
		return err == nil && info.IsDir() && !os.SameFile(cwd, info) && safeMode(info)
	}
	var safe []string
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || strings.ContainsRune(dir, os.PathListSeparator) || slices.Contains(safe, dir) || !validDir(dir) {
			continue
		}
		// Launchers may use PATH to find their own runtime.
		if runtime.GOOS != "windows" {
			resolved, err := filepath.EvalSymlinks(dir)
			if err != nil || !safeParents(resolved) {
				continue
			}
		}
		safe = append(safe, dir)
		if exe != "" {
			continue
		}
		file := dir + string(os.PathSeparator) + name
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || !safeMode(info) {
			continue
		}
		// Follow versioned installers once and execute the checked target.
		target, err := resolveProviderExecutable(file)
		if err != nil || !validDir(filepath.Dir(target)) || !safeParents(target) {
			continue
		}
		if _, err := exec.LookPath(target); err == nil {
			exe = target
		}
	}
	return exe, strings.Join(safe, string(os.PathListSeparator))
}

// Windows uses ACLs. Homebrew's bin can be writable by the admin group.
func safeMode(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0002 == 0
}

// Ignore a nested install reachable through a world-writable directory.
// Sticky temporary roots protect the user's private test directories.
func safeParents(file string) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	for dir := filepath.Dir(file); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil || !safeMode(info) && info.Mode()&os.ModeSticky == 0 {
			return false
		}
	}
	return true
}
