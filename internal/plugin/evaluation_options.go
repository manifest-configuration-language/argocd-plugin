package plugin

import (
	"os"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

func newEvaluationOptions(options pluginOptions) (mcl.EvaluationOptions, func(), error) {
	cacheDirectory := os.Getenv("MCL_CACHE_DIRECTORY")
	cleanup := func() {}
	if gitCredentialProviderEnabled() {
		directory, err := os.MkdirTemp("", "mcl-argocd-auth-cache-")
		if err != nil {
			return mcl.EvaluationOptions{}, cleanup, err
		}
		cacheDirectory = directory
		cleanup = func() {
			_ = os.RemoveAll(directory)
		}
	}

	return mcl.EvaluationOptions{
		KubernetesVersion: options.kubernetesVersion,
		CacheDirectory:    cacheDirectory,
	}, cleanup, nil
}
