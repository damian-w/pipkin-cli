package pipkin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/mattn/go-isatty"
)

var errSignedOut = errors.New("no existing sign-in found")

// signedOutError is a sign-out with a user-facing message.
type signedOutError string

func (e signedOutError) Error() string { return string(e) }

func (e signedOutError) Is(target error) bool { return target == errSignedOut }

type timeoutError struct{ message string }

func (e timeoutError) Error() string { return e.message }

type providerResult struct {
	provider   string
	reading    *Reading
	err        error
	generation uint64
}

func collectProvider(parent context.Context, provider, salt string) providerResult {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	var reading *Reading
	var err error
	if provider == "claude" {
		reading, err = fetchClaudeUsage(ctx, salt)
		if errors.Is(err, errSignedOut) {
			syncResetCache(nil, false, time.Now())
		}
	} else {
		reading, err = fetchCodexUsage(ctx, salt)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		err = timeoutError{"Timed out waiting for " + provider + ". Check your connection and CLI installation."}
	case errors.Is(err, exec.ErrNotFound):
		err = fmt.Errorf("Install the %s CLI and make it available to Pipkin.", provider)
	case err == errSignedOut:
		login := "codex login"
		if provider == "claude" {
			login = "claude auth login"
		}
		err = signedOutError("Sign in with a subscription using " + login + ".")
	}
	if reading == nil {
		reading = &Reading{Account: provider}
	}
	return providerResult{provider: provider, reading: reading, err: err}
}

func providerState(err error) string {
	if err == nil {
		return "available"
	}
	if errors.Is(err, errSignedOut) {
		return "signed_out"
	}
	return "unavailable"
}

func providerMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s Status) providerError(provider string) string {
	if provider == "codex" {
		return s.CodexError
	}
	if provider == "claude" {
		return s.ClaudeError
	}
	return ""
}

type usageDependencies struct {
	now              func() time.Time
	config           func() (Config, error)
	collect          func(context.Context, string, string) providerResult
	progressTerminal bool
}

func runUsage(ctx context.Context, jsonOutput bool, out, progress io.Writer, deps usageDependencies) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := deps.now()
	config, err := deps.config()
	if err != nil {
		return err
	}
	if !jsonOutput && deps.progressTerminal {
		if _, err := fmt.Fprintln(progress, "Checking Codex and Claude..."); err != nil {
			return err
		}
	}
	results := make(chan providerResult, len(providers))
	for _, provider := range providers {
		go func() { results <- deps.collect(ctx, provider, config.Salt) }()
	}
	status := Status{SchemaVersion: 1, States: map[string]string{}, Version: version, Readings: map[string]*Reading{}, Updated: now.Unix()}
	messages := map[string]string{}
	for range providers {
		select {
		case result := <-results:
			status.Readings[result.provider] = result.reading
			status.States[result.provider] = providerState(result.err)
			messages[result.provider] = providerMessage(result.err)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	status.CodexError, status.ClaudeError = messages["codex"], messages["claude"]
	if jsonOutput {
		return printJSONTo(out, status)
	}
	return writeProviders(out, status, deps.now().Unix(), true)
}

func usageCommandTo(args []string, out, progress io.Writer) error {
	return runUsage(context.Background(), len(args) == 1, out, progress, usageDependencies{
		now: time.Now, config: initializedConfig, collect: collectProvider,
		progressTerminal: isatty.IsTerminal(os.Stderr.Fd()) || isatty.IsCygwinTerminal(os.Stderr.Fd()),
	})
}

func printJSONTo(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
