package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluationOptionsUseFreshAuthenticatedCache(t *testing.T) {
	t.Setenv("MCL_CACHE_DIRECTORY", t.TempDir())
	t.Setenv("GIT_ASKPASS", "argocd")
	t.Setenv("ARGOCD_BINARY_NAME", "argocd-git-ask-pass")
	t.Setenv("ARGOCD_GIT_ASKPASS_NONCE", "test-only")

	first, cleanupFirst, err := newEvaluationOptions(pluginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, cleanupSecond, err := newEvaluationOptions(pluginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.CacheDirectory == second.CacheDirectory ||
		!strings.HasPrefix(filepath.Base(first.CacheDirectory), "mcl-argocd-auth-cache-") {
		t.Fatalf("authenticated cache paths = %q and %q", first.CacheDirectory, second.CacheDirectory)
	}
	if err := os.WriteFile(filepath.Join(first.CacheDirectory, "fixture"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupFirst()
	if _, err := os.Stat(first.CacheDirectory); !os.IsNotExist(err) {
		t.Fatalf("first cache still exists after cleanup: %v", err)
	}
	if _, err := os.Stat(second.CacheDirectory); err != nil {
		t.Fatalf("second cache was affected by first cleanup: %v", err)
	}
	cleanupSecond()
}

func TestEvaluationOptionsKeepUnauthenticatedSharedCache(t *testing.T) {
	t.Setenv("MCL_CACHE_DIRECTORY", "/tmp/mcl-cache")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("ARGOCD_BINARY_NAME", "")
	t.Setenv("ARGOCD_GIT_ASKPASS_NONCE", "")

	options, cleanup, err := newEvaluationOptions(pluginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if options.CacheDirectory != "/tmp/mcl-cache" {
		t.Fatalf("cache directory = %q, want shared configured path", options.CacheDirectory)
	}
}
