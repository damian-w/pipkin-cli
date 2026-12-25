//go:build !windows

package pipkin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the subprocess boundary with no account or model access.
func TestClaudeLoginTransitions(t *testing.T) {
	home := providerTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("PATH", home)
	const script = `#!/bin/sh
set -eu
if [ "$1" = auth ]; then
  if [ -f queried ]; then
    RECHECK
  fi
  echo '{"loggedIn":true,"authMethod":"claude.ai","email":"user@example.invalid","orgId":"ORG"}'
  exit
fi
read -r line
echo '{"type":"control_response","response":{"request_id":"initialize","subtype":"success","response":{"claude_code_version":"2.1.358","stored_login_organization_uuid":"ORG","account":{"email":"user@example.invalid"}}}}'
read -r line
case "$line" in *'"skip_behaviors":true'*) ;; *) exit 3;; esac
: > queried
echo '{"type":"control_response","response":{"request_id":"get_usage","subtype":"success","response":{"subscription_type":"pro","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":15}}}}}'
`
	for _, tc := range []struct {
		action string
		want   error
	}{
		{":", nil},
		{`echo '{"loggedIn":false}';exit 1`, errSignedOut},
		{`echo '{"loggedIn":true,"authMethod":"claude.ai","email":"other@example.invalid","orgId":"ORG"}';exit 0`, errSwitched},
		{`echo '{"loggedIn":true,"authMethod":"claude.ai","email":"user@example.invalid","orgId":"11111111-2222-3333-aaaa-555555555555"}';exit 0`, errSwitched},
		{`echo '{}'; exit 1`, errIdentity},
	} {
		_ = os.Remove(filepath.Join(home, "queried"))
		body := strings.ReplaceAll(strings.Replace(script, "RECHECK", tc.action, 1), "ORG", "00000000-0000-4000-8000-000000000001")
		if err := os.WriteFile(filepath.Join(home, "claude"), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		v, err := fetchClaudeUsage(ctx, "demo")
		cancel()
		if !errors.Is(err, tc.want) || (tc.want != nil) != (v == nil) {
			t.Fatalf("unexpected login outcome %v, want %v", err, tc.want)
		}
	}
}

func TestHungCLI(t *testing.T) {
	home := providerTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	if err := os.WriteFile(filepath.Join(home, "codex"), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := fetchCodexUsage(ctx, "demo")
	if err == nil || ctx.Err() == nil || time.Since(start) > 3*time.Second {
		t.Fatal("timeout did not bound hung process")
	}
}
