package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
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

func TestEvaluationOptionsPropagatesParameterSources(t *testing.T) {
	t.Parallel()

	const sourceName = "deployment-params.json"
	sources := map[string]mcl.ParameterSource{
		"replicas": {Label: sourceName, SourcePath: sourceName},
	}
	options, cleanup, err := newEvaluationOptions(pluginOptions{parameterSources: sources})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	if options.ParameterSources["replicas"].Label != sourceName {
		t.Fatalf("ParameterSources = %+v, want replicas source", options.ParameterSources)
	}
}

func TestCleanupStaleAuthCachesRemovesOnlyExpiredDirectories(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	now := time.Now()
	staleDir := filepath.Join(baseDir, authCacheDirPrefix+"stale")
	freshDir := filepath.Join(baseDir, authCacheDirPrefix+"fresh")
	unrelatedDir := filepath.Join(baseDir, "unrelated-cache-dir")
	targetDir := filepath.Join(baseDir, "symlink-target")
	symlinkPath := filepath.Join(baseDir, authCacheDirPrefix+"link")

	for _, dir := range []string{staleDir, freshDir, unrelatedDir, targetDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(staleDir, "secret"), []byte("credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, symlinkPath); err != nil {
		t.Fatal(err)
	}

	staleTime := now.Add(-2 * time.Hour)
	for _, path := range []string{staleDir, unrelatedDir} {
		if err := os.Chtimes(path, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}
	}

	cleanupStaleAuthCaches(baseDir, staleAuthCacheAge, now)

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("stale auth cache directory still exists: %v", err)
	}
	for _, preserved := range []string{freshDir, unrelatedDir, targetDir, symlinkPath} {
		if _, err := os.Lstat(preserved); err != nil {
			t.Fatalf("preserved path %q was removed: %v", preserved, err)
		}
	}
}
