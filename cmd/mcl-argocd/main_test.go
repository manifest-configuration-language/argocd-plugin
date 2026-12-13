package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

func TestParseExecutionTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "empty", raw: "", want: defaultExecutionTimeout},
		{name: "whitespace", raw: "   \t\n ", want: defaultExecutionTimeout},
		{name: "invalid", raw: "not-a-duration", want: defaultExecutionTimeout},
		{name: "zero", raw: "0s", want: defaultExecutionTimeout},
		{name: "negative", raw: "-5s", want: defaultExecutionTimeout},
		{name: "ninety seconds", raw: "90s", want: 85 * time.Second},
		{name: "two minutes", raw: "2m", want: 115 * time.Second},
		{name: "ten minutes", raw: "10m", want: 9*time.Minute + 55*time.Second},
		{name: "sub-second", raw: "500ms", want: 450 * time.Millisecond},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := parseExecutionTimeout(test.raw); got != test.want {
				t.Fatalf("parseExecutionTimeout(%q) = %v, want %v", test.raw, got, test.want)
			}
		})
	}
}

func TestExecuteCommandHonorsContextCancellationAndCleansAuthCache(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.mcl"), []byte("let x = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("GIT_ASKPASS", "argocd")
	t.Setenv("ARGOCD_BINARY_NAME", "argocd-git-ask-pass")
	t.Setenv("ARGOCD_GIT_ASKPASS_NONCE", "test-nonce")

	before, err := filepath.Glob(filepath.Join(os.TempDir(), "mcl-argocd-auth-cache-*"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var output bytes.Buffer
	if err := executeCommand(ctx, "generate", "[]", ".", &output); err == nil {
		t.Fatal("executeCommand() succeeded with canceled context")
	}
	if output.Len() != 0 {
		t.Fatalf("executeCommand() wrote partial output after cancellation: %q", output.String())
	}

	after, err := filepath.Glob(filepath.Join(os.TempDir(), "mcl-argocd-auth-cache-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > len(before) {
		t.Fatalf("executeCommand() leaked auth cache directories: before=%v after=%v", before, after)
	}
	if strings.Contains(output.String(), "nonce") {
		t.Fatalf("executeCommand() exposed nonce in output: %q", output.String())
	}
}

func TestVersionReportsEmbeddedSDKAndLock(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	if err := writeVersion(&output, true); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"sdkVersion":%q,"lockFormat":%d}`, mcl.ToolchainVersion, mcl.LockFormatVersion)
	if output.String() != want {
		t.Fatalf("version --json = %q, want %q", output.String(), want)
	}
}
