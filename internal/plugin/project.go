package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

// An extracted CMP tree need not contain .git. Verify the source-relative
// boundary before the SDK can open a parent configuration or its inventory.
func confinedProject(root, entry, sourcePath string) (string, error) {
	source, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if sourcePath == "" {
		sourcePath, err = gitSourcePath(source)
		if err != nil {
			return "", err
		}
	}
	repoPath := path.Clean(filepath.ToSlash(sourcePath))
	if path.IsAbs(repoPath) || repoPath == ".." || strings.HasPrefix(repoPath, "../") {
		return "", errors.New("plugin source path must be repository-relative")
	}
	project := findProjectRoot(filepath.Dir(entry))
	if _, _, ok := relativeWithinBase(source, project); ok {
		return project, nil
	}
	if sourcePath == "" {
		return "", errors.New("cannot locate Git root; set the repository-relative Application path, e.g. ARGOCD_APP_SOURCE_PATH=apps/worker")
	}
	for dir := source; dir != project; dir = filepath.Dir(dir) {
		if repoPath == "." || path.Base(repoPath) != filepath.Base(dir) || filepath.Dir(dir) == dir {
			return "", errors.New("MCL project escapes the Git repository or does not match the Application source path")
		}
		repoPath = path.Dir(repoPath)
	}

	return project, nil
}

func selectProjectEntry(root, entry, sourcePath string, parameters map[string]jsontext.Value, options *pluginOptions) error {
	project, err := confinedProject(root, entry, sourcePath)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(project, "mcl.toml")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect MCL configuration: %w", err)
	}
	relativeEntry, err := filepath.Rel(project, entry)
	if err != nil {
		return err
	}
	var cluster string
	if raw, ok := parameters[clusterParameter]; ok {
		if err := json.Unmarshal(raw, &cluster); err != nil || strings.TrimSpace(cluster) == "" {
			return errors.New("cluster parameter must be a nonempty string")
		}
	}
	target, err := mcl.ProjectEntryFor(project, filepath.ToSlash(relativeEntry), cluster)
	if err != nil {
		return fmt.Errorf("read MCL project: %w", err)
	}
	if target == nil {
		return nil
	}
	if value, exists := target.Parameters[clusterParameter]; exists {
		var declared string
		if err := json.Unmarshal(value, &declared); err != nil || declared != cluster {
			return errors.New("cluster parameter differs from the MCL project variant")
		}
	}

	return applyTarget(project, root, *target, parameters, options)
}

func applyTarget(project, root string, target mcl.ProjectEntry, parameters map[string]jsontext.Value, options *pluginOptions) error {
	if target.Namespace != "" {
		if options.destinationNamespace != "" && options.destinationNamespace != target.Namespace {
			return errors.New("application destination namespace differs from the MCL project target")
		}
		options.destinationNamespace = target.Namespace
	}
	if target.KubernetesVersion != "" {
		if options.kubernetesVersion != "" && strings.TrimPrefix(options.kubernetesVersion, "v") != strings.TrimPrefix(target.KubernetesVersion, "v") {
			return errors.New("kubernetes-version differs from the MCL project target")
		}
		options.kubernetesVersion = target.KubernetesVersion
	}
	if info, err := os.Lstat(filepath.Join(project, "mcl.lock")); err != nil || !info.Mode().IsRegular() {
		return errors.New("MCL project target requires a regular mcl.lock; run mcl update --all")
	}
	if target.Inventory != "" {
		inventory, err := filepath.Rel(root, filepath.Join(project, filepath.FromSlash(target.Inventory)))
		if err != nil {
			return fmt.Errorf("resolve project inventory: %w", err)
		}
		options.parameterInputs = append(options.parameterInputs, filepath.ToSlash(inventory))
	}
	// ApplicationSet selects a variant; its other parameters cannot replace
	// inventory data or add inputs absent from the equivalent CLI target.
	for key := range parameters {
		if key != clusterParameter {
			return fmt.Errorf("parameter %q cannot override the MCL project target", key)
		}
	}
	clear(parameters)
	clear(options.parameterSources)
	for key, value := range target.Parameters {
		parameters[key] = value
		options.parameterSources[key] = mcl.ParameterSource{Label: "MCL project target"}
	}

	return nil
}
