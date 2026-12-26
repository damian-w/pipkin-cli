package pipkin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func spawnDetached(binary string, args ...string) error {
	command := exec.Command(binary, args...)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.DETACHED_PROCESS |
		windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
	return command.Start()
}

func terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}

func hideProviderWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// Codex can install its launcher behind nested directory junctions, which
// filepath.EvalSymlinks cannot traverse. Let Windows resolve the open file.
func resolveProviderExecutable(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n >= uint32(len(buf)) {
			if n >= 32768 {
				return "", windows.ERROR_FILENAME_EXCED_RANGE
			}
			buf = make([]uint16, n+1)
			continue
		}
		target := windows.UTF16ToString(buf[:n])
		if share, ok := strings.CutPrefix(target, "\\\\?\\UNC\\"); ok {
			return "\\\\" + share, nil
		}
		if drive, ok := strings.CutPrefix(target, "\\\\?\\"); ok && len(filepath.VolumeName(drive)) == 2 && filepath.IsAbs(drive) {
			return drive, nil
		}
		return "", os.ErrInvalid
	}
}
