package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

const (
	authCacheDirPrefix = "mcl-argocd-auth-cache-"
	staleAuthCacheAge  = time.Hour
)

func newEvaluationOptions(options pluginOptions) (mcl.EvaluationOptions, func(), error) {
	cleanupStaleAuthCaches(os.TempDir(), staleAuthCacheAge, time.Now())

	cacheDirectory := os.Getenv("MCL_CACHE_DIRECTORY")
	cleanup := func() {}
	if gitCredentialProviderEnabled() {
		directory, err := os.MkdirTemp("", authCacheDirPrefix)
		if err != nil {
			return mcl.EvaluationOptions{}, cleanup, err
		}
		cacheDirectory = directory
		cleanup = func() {
			_ = os.RemoveAll(directory)
		}
	}

	return mcl.EvaluationOptions{
		KubernetesVersion:        options.kubernetesVersion,
		CacheDirectory:           cacheDirectory,
		ParameterSources:         options.parameterSources,
		DisableHelmSourceMapping: true,
	}, cleanup, nil
}

func cleanupStaleAuthCaches(baseDir string, maxAge time.Duration, now time.Time) {
	if baseDir == "" || maxAge < 0 {
		return
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, authCacheDirPrefix) || !entry.IsDir() || !filepath.IsLocal(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if now.Sub(info.ModTime()) > maxAge {
			_ = os.RemoveAll(filepath.Join(baseDir, name))
		}
	}
}
