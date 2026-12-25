package pipkin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConfigUpdatesPreserveOtherFields(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	original := []byte(`{"salt":"existing-identity","port":"manual","last_port":"old","future":{"large":9007199254740993}}`)
	if err := os.MkdirAll(appDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath(), original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := updateConfig(func(config *Config) error {
		config.Port = "new manual"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := updateConfig(func(config *Config) error {
		config.LastPort = "new detected"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := readJSON(configPath(), &fields); err != nil {
		t.Fatal(err)
	}
	var future struct{ Large json.Number }
	if err := json.Unmarshal(fields["future"], &future); err != nil || future.Large != "9007199254740993" {
		t.Fatal("unknown configuration fields must be preserved without rounding")
	}
	config, err := initializedConfig()
	if err != nil || config.Salt != "existing-identity" || config.Port != "new manual" || config.LastPort != "new detected" {
		t.Fatal("individual updates must retain the existing identity and unrelated settings")
	}
}

func TestConfigCallbackFailureLeavesFileUnchanged(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	if _, err := initializedConfig(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("update failed")
	if _, err := updateConfig(func(config *Config) error {
		config.Salt = "replacement"
		return failure
	}); !errors.Is(err, failure) {
		t.Fatal("failed callback must propagate its error")
	}
	if data, _ := os.ReadFile(configPath()); !bytes.Equal(data, original) {
		t.Fatal("failed callback must leave the configuration unchanged")
	}
}

func TestConfigProcess(t *testing.T) {
	if os.Getenv("PIPKIN_CONFIG_TEST_PROCESS") == "1" {
		config, err := initializedConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if field := os.Getenv("PIPKIN_CONFIG_TEST_UPDATE"); field != "" {
			config, err = updateConfig(func(current *Config) error {
				switch field {
				case "port":
					current.Port = "manual"
				case "last_port":
					current.LastPort = "detected"
				}
				return nil
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		fmt.Println(config.Salt)
		os.Exit(0)
	}
	t.Setenv("PIPKIN_HOME", t.TempDir())
	const count = 8
	var results [count]string
	var failures [count]error
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range count {
		group.Go(func() {
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConfigProcess$")
			command.Env = append(os.Environ(), "PIPKIN_CONFIG_TEST_PROCESS=1")
			out, err := command.CombinedOutput()
			results[i], failures[i] = strings.TrimSpace(string(out)), err
		})
	}
	close(start)
	group.Wait()
	for i := range count {
		if failures[i] != nil {
			t.Fatalf("configuration process failed: %v: %s", failures[i], results[i])
		}
		if len(results[i]) != 32 || results[i] != results[0] {
			t.Fatal("concurrent first runs must share one installation identity")
		}
	}
	config, err := initializedConfig()
	if err != nil || config.Salt != results[0] {
		t.Fatal("concurrent initialization must return the persisted identity")
	}
}

func TestConfigConcurrentUpdates(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	var group sync.WaitGroup
	var failures [2]error
	for i, field := range []string{"port", "last_port"} {
		group.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConfigProcess$")
			command.Env = append(os.Environ(), "PIPKIN_CONFIG_TEST_PROCESS=1", "PIPKIN_CONFIG_TEST_UPDATE="+field)
			out, err := command.CombinedOutput()
			if err != nil {
				failures[i] = fmt.Errorf("%w: %s", err, out)
			}
		})
	}
	group.Wait()
	for _, err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	config, err := initializedConfig()
	if err != nil || config.Port != "manual" || config.LastPort != "detected" {
		t.Fatal("concurrent processes must retain both field updates")
	}
}

func TestConfigLockContentionAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.lock")
	lock, err := acquireFileLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if other, err := acquireFileLock(path); !errors.Is(err, errLockBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("contended lock must report contention: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := waitFileLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for a lock must honor cancellation: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	other, err := acquireFileLock(path)
	if err != nil {
		t.Fatal("closing a lock must release it:", err)
	}
	other.Close()
}

func TestRelativeAppDirectoryIsResolved(t *testing.T) {
	t.Setenv("PIPKIN_HOME", filepath.Join("relative", "Pipkin Home"))
	dir, err := resolvedAppDir()
	if err != nil || !filepath.IsAbs(dir) || dir != appDir() {
		t.Fatal("the helper needs an absolute app directory for detached startup")
	}
	wd, err := os.Getwd()
	if err != nil || dir != filepath.Join(wd, "relative", "Pipkin Home") {
		t.Fatal("relative overrides must resolve against the current directory")
	}
}

func TestInstallRepairsMalformedConfigWithPrivateUniqueBackup(t *testing.T) {
	for _, raw := range []string{"null", "[]", "{broken", `{"salt":23}`, `{"salt":"partial","port":23}`} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("PIPKIN_HOME", t.TempDir())
			if err := os.WriteFile(configPath(), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := initializedConfig(); err == nil {
				t.Fatal("normal reads repaired malformed settings")
			}
			if data, _ := os.ReadFile(configPath()); string(data) != raw {
				t.Fatal("invalid configuration must be left unchanged")
			}
			config, backup, err := initializedInstallConfig()
			if err != nil || config.Salt == "" || config.Salt == "partial" || backup == "" {
				t.Fatalf("repair did not initialize settings and retain a backup: %v", err)
			}
			data, err := os.ReadFile(backup)
			if err != nil || string(data) != raw {
				t.Fatal("backup did not retain the exact original bytes")
			}
			info, err := os.Stat(backup)
			if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
				t.Fatal("backup was not private")
			}
			if read, err := initializedConfig(); err != nil || read != config {
				t.Fatal("repaired settings cannot be read normally")
			}
			if err := os.WriteFile(configPath(), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			_, second, err := initializedInstallConfig()
			if err != nil || second == backup {
				t.Fatal("a later repair overwrote an older backup")
			}
			if data, err := os.ReadFile(backup); err != nil || string(data) != raw {
				t.Fatal("a later repair changed the earlier backup")
			}
		})
	}
}

func TestInstallPreservesValidConfigAndUnknownFields(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	raw := []byte(`{"salt":"existing","port":"manual","future":{"large":9007199254740993}}`)
	if err := os.WriteFile(configPath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := initializedConfig(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(configPath()); !bytes.Equal(data, raw) {
		t.Fatal("reading an initialized configuration must leave its bytes unchanged")
	}
	config, backup, err := initializedInstallConfig()
	if err != nil || backup != "" || config.Salt != "existing" || config.Port != "manual" {
		t.Fatalf("valid configuration was repaired: %v", err)
	}
	data, err := os.ReadFile(configPath())
	if err != nil || !bytes.Equal(data, raw) {
		t.Fatal("install rewrote valid configuration")
	}
	backups, _ := filepath.Glob(filepath.Join(appDir(), "config.json.backup-*"))
	if len(backups) != 0 {
		t.Fatal("valid configuration acquired unnecessary backups")
	}
}

func TestInstallDoesNotQuarantineUnreadableConfig(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	if err := os.Mkdir(configPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, backup, err := initializedInstallConfig(); err == nil || backup != "" {
		t.Fatal("an unreadable path was treated as malformed settings")
	}
	if info, err := os.Stat(configPath()); err != nil || !info.IsDir() {
		t.Fatal("unreadable configuration was replaced")
	}
}

func TestInstallInitializationFailureLeavesOriginalConfigUnchanged(t *testing.T) {
	t.Setenv("PIPKIN_HOME", t.TempDir())
	raw := []byte("{broken")
	if err := os.WriteFile(configPath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	// A failing update after the backup must not replace the original settings.
	want := errors.New("synthetic initialization failure")
	_, backup, err := updateConfigWithRepair(func(*Config) error { return want }, true)
	if !errors.Is(err, want) || backup == "" {
		t.Fatal("repair lost the original callback failure or its backup")
	}
	if data, err := os.ReadFile(configPath()); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("failed initialization replaced the original settings")
	}
}

func TestLogPrivacy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	t.Setenv("PIPKIN_HOME", t.TempDir())
	path := logPath()
	if err := os.WriteFile(path, make([]byte, maxLogBytes+1), 0644); err != nil {
		t.Fatal(err)
	}
	logf("rotated")
	for _, name := range []string{path, path + ".1"} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatal("log must be private")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".1", path); err != nil {
		t.Fatal(err)
	}
	logf("no link writes")
	if info, err := os.Stat(path + ".1"); err != nil || info.Size() != maxLogBytes+1 {
		t.Fatal("wrote through a link")
	}
}
