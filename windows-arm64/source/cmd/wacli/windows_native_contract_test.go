//go:build windows

package main

import (
	"context"
	"encoding/json"
	"github.com/openclaw/wacli/internal/briefops"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runNativeBriefContract(t *testing.T, executable, store, input string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, append([]string{"--store", store}, args...)...)
	command.WaitDelay = 5 * time.Second
	home := t.TempDir()
	values := map[string]string{"PATH": filepath.Join(os.Getenv("SystemRoot"), "System32"), "HOME": home, "USERPROFILE": home, "APPDATA": home, "LOCALAPPDATA": home, "TEMP": home, "TMP": home}
	for _, value := range os.Environ() {
		key := strings.SplitN(value, "=", 2)[0]
		if _, replace := values[strings.ToUpper(key)]; !replace {
			command.Env = append(command.Env, value)
		}
	}
	for key, value := range values {
		command.Env = append(command.Env, key+"="+value)
	}
	command.Stdin = strings.NewReader(input)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("native helper %v: %v %s", args, err, output)
	}
	return string(output)
}

func TestWindowsNativeBriefExecutableContract(t *testing.T) {
	executable := os.Getenv("BRIEF_WACLI_CONTRACT_EXE")
	if executable == "" {
		t.Skip("explicit owned candidate executable not supplied")
	}
	if !filepath.IsAbs(executable) {
		t.Fatal("candidate must be absolute")
	}
	t.Run("version", func(t *testing.T) {
		output := runNativeBriefContract(t, executable, t.TempDir(), "", "--version")
		if !strings.Contains(output, "0.19.0-brief.5") {
			t.Fatalf("version=%q", output)
		}
	})
	commands := []struct {
		args  []string
		flags []string
	}{
		{[]string{"auth", "--help"}, []string{"--qr-format", "--idle-exit"}},
		{[]string{"auth", "status", "--help"}, nil},
		{[]string{"auth", "logout", "--help"}, nil},
		{[]string{"sync", "--help"}, []string{"--once", "--presence-mode", "--idle-exit", "--max-reconnect"}},
		{[]string{"history", "backfill", "--help"}, []string{"--chat", "--count", "--requests", "--wait", "--idle-exit"}},
		{[]string{"media", "download", "--help"}, []string{"--chat", "--id", "--output"}},
		{[]string{"media", "retry", "--help"}, []string{"--chat", "--before", "--limit", "--wait"}},
		{[]string{"brief", "recipient-check", "--help"}, nil},
		{[]string{"brief", "execute", "--help"}, nil},
		{[]string{"brief", "operation-status", "--help"}, nil},
		{[]string{"brief", "erase-message", "--help"}, nil},
	}
	for _, command := range commands {
		t.Run(strings.Join(command.args, "_"), func(t *testing.T) {
			output := runNativeBriefContract(t, executable, t.TempDir(), "", command.args...)
			if !strings.Contains(output, "Usage:") {
				t.Fatalf("missing command help: %q", output)
			}
			for _, flag := range command.flags {
				if !strings.Contains(output, flag) {
					t.Fatalf("missing flag %s", flag)
				}
			}
		})
	}
	t.Run("uncertain-operation-is-read-only", func(t *testing.T) {
		dir := t.TempDir()
		ledger, err := briefops.Open(filepath.Join(dir, "wacli.db"))
		if err != nil {
			t.Fatal(err)
		}
		req := briefAdapterRequest()
		if _, err := ledger.Begin(req, "native-pending"); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Close(); err != nil {
			t.Fatal(err)
		}
		input, _ := json.Marshal(briefLookup{ProtocolVersion: 1, OperationID: req.OperationID, AccountJID: req.AccountJID, StoreBinding: req.StoreBinding})
		output := runNativeBriefContract(t, executable, dir, string(input), "--read-only", "brief", "operation-status")
		var result briefops.Result
		if err := json.Unmarshal([]byte(output), &result); err != nil || result.State != "uncertain" {
			t.Fatalf("status=%s err=%v", output, err)
		}
		reopened, err := briefops.Open(filepath.Join(dir, "wacli.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		held, err := reopened.Status(req.OperationID)
		if err != nil || held.State != "uncertain" {
			t.Fatalf("held=%+v err=%v", held, err)
		}
	})
	t.Run("erase-held-message-and-replay", func(t *testing.T) {
		fixture := newBriefEraseStore(t)
		input := eraseRequestJSON(eraseTestMessage, eraseTestBinding)
		output := runNativeBriefContract(t, executable, fixture.dir, input, "brief", "erase-message")
		if output != "{\"erased\":true,\"remaining\":0,\"checkpoint\":\"truncated\"}\n" {
			t.Fatalf("erase=%q", output)
		}
		assertNoEraseMarker(t, fixture.dir)
		if _, err := os.Stat(fixture.media); !os.IsNotExist(err) {
			t.Fatalf("media survived: %v", err)
		}
		output = runNativeBriefContract(t, executable, fixture.dir, input, "brief", "erase-message")
		if output != "{\"erased\":false,\"remaining\":0,\"checkpoint\":\"truncated\"}\n" {
			t.Fatalf("erase replay=%q", output)
		}
	})
}
