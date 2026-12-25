package pipkin

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	errIdentity = errors.New("could not verify CLI account and workspace")
	errSwitched = signedOutError("account or workspace changed during the check")
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type identity struct{ user, workspace string }

func (id identity) verify(other identity) error {
	if id.user == "" || id.workspace == "" || other.user == "" || other.workspace == "" {
		return errIdentity
	}
	if id != other {
		return errSwitched
	}
	return nil
}

func (id identity) digest(prefix, salt string) string {
	return accountDigest(prefix, salt, id.user+"\x00"+id.workspace)
}

// Even a no-persistence query appears in "claude agents" as an interactive
// session. Tag only our own probes so concurrent processes can ignore them.
const usageSessionPrefix = "7069706b-696e-4c61-"

func usageSessionID() string {
	var b [8]byte
	rand.Read(b[:])
	b[0] = b[0]&0x3f | 0x80
	return fmt.Sprintf("%s%x-%x", usageSessionPrefix, b[:2], b[2:])
}

// Run outside the caller's project and drop stderr. It can contain account data.
// Both CLIs accept a single JSON value per line or a bounded JSON document.
const maxRecord = 2 << 20

func cli(ctx context.Context, name string, args ...string) *exec.Cmd {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return &exec.Cmd{Err: errors.New("cannot locate home directory")}
	}
	exe, path := providerPath(name, home, os.Getenv("PATH"))
	if exe == "" {
		return &exec.Cmd{Err: exec.ErrNotFound}
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	hideProviderWindow(cmd)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + path}
	// Select the local profile without forwarding API keys from a project shell.
	for _, key := range []string{
		"HOME", "USER", "USERPROFILE", "LOGNAME", "SHELL", "LANG", "TMPDIR", "TEMP", "TMP",
		"SYSTEMROOT", "APPDATA", "LOCALAPPDATA", "PATHEXT", "CODEX_HOME", "CLAUDE_CONFIG_DIR",
		"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1")
	cmd.WaitDelay = time.Second
	return cmd
}

// Keep stdin open for the provider's control replies. Closing it requests exit.
func startClient(ctx context.Context, name string, args ...string) (*json.Encoder, *bufio.Scanner, func(), error) {
	cmd := cli(ctx, name, args...)
	if cmd.Err != nil {
		return nil, nil, nil, cmd.Err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, nil, nil, err
	}
	if cmd.Start() != nil {
		return nil, nil, nil, fmt.Errorf("could not start %s (check CLI installation and permissions)", name)
	}
	stop := context.AfterFunc(ctx, func() { out.Close() })
	closeClient := func() {
		in.Close()
		timer := time.AfterFunc(time.Second, func() { cmd.Process.Kill() })
		cmd.Wait()
		timer.Stop()
		stop()
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, maxRecord)
	return json.NewEncoder(in), lines, closeClient, nil
}

func decode(r io.Reader, dst any) error {
	data, err := readBounded(r, maxRecord)
	if err != nil || json.Unmarshal(data, dst) != nil {
		return errors.New("unreadable or oversized JSON")
	}
	return nil
}

func readCache(path string, dst any) bool {
	return readJSONCache(path, 4096, dst)
}
func readJSONCache(path string, limit int64, dst any) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return false
	}
	data, err := readFileBounded(path, limit)
	return err == nil && json.Unmarshal(data, dst) == nil
}

// Both local commands produce one bounded JSON document. The status
// command deliberately exits 1 when signed out, with a valid JSON response.
func claudeLocal(ctx context.Context, dst any, args ...string) (int, error) {
	cmd := cli(ctx, "claude", args...)
	if cmd.Err != nil {
		return -1, cmd.Err
	}
	cmd.Env = append(cmd.Env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return -1, errors.New("could not start Claude Code")
	}
	stop := context.AfterFunc(ctx, func() { out.Close() })
	defer stop()
	err = decode(out, dst)
	out.Close()
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if cmd.ProcessState == nil {
		return -1, errIdentity
	}
	return cmd.ProcessState.ExitCode(), err
}

func claudeLogin(ctx context.Context) (identity, error) {
	var status struct {
		LoggedIn                                              *bool
		AuthMethod, Email, OrgID, StoredLoginOrganizationUUID string
	}
	exit, err := claudeLocal(ctx, &status, "auth", "status", "--json")
	if err != nil {
		return identity{}, err
	}
	if status.LoggedIn == nil {
		return identity{}, errIdentity
	}
	if !*status.LoggedIn && (exit == 0 || exit == 1) {
		return identity{}, errSignedOut
	}
	if exit != 0 || status.AuthMethod == "" {
		return identity{}, errIdentity
	}
	if status.AuthMethod != "claude.ai" {
		return identity{}, errSignedOut
	}
	if !uuidPattern.MatchString(status.OrgID) || status.Email == "" {
		return identity{}, errIdentity
	}
	if status.StoredLoginOrganizationUUID != "" && status.StoredLoginOrganizationUUID != status.OrgID {
		return identity{}, errSwitched
	}
	return identity{strings.ToLower(status.Email), status.OrgID}, nil
}

type codexCall func(int, string, any, any) error

func codexLogin(call codexCall, n int) (identity, error) {
	var a struct {
		Account          json.RawMessage
		UserID           string
		WorkspaceRouting struct{ ChatGPTAccountID string }
	}
	if err := call(n, "account/read", map[string]bool{"refreshToken": false}, &a); err != nil {
		return identity{}, err
	}
	if string(a.Account) == "null" {
		return identity{}, errSignedOut
	}
	var account struct{ Type string }
	if json.Unmarshal(a.Account, &account) != nil || account.Type == "" {
		return identity{}, errIdentity
	}
	if account.Type != "chatgpt" {
		return identity{}, errSignedOut
	}
	id := identity{a.UserID, a.WorkspaceRouting.ChatGPTAccountID}
	if id.user == "" || id.workspace == "" {
		return identity{}, errIdentity
	}
	return id, nil
}
