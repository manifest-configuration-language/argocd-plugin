package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

type announcedParameter struct {
	Name   string             `json:"name"`
	String *string            `json:"string"`
	Array  *[]string          `json:"array"`
	Map    *map[string]string `json:"map"`
}

type pluginOptions struct {
	allowEmpty          bool
	includeVerify       bool
	ignoreRollbackHooks bool
	kubernetesVersion   string
	parameterInputs     []string
	parameterSources    map[string]mcl.ParameterSource
}

const (
	maxParameterFileSize    = 16 << 20
	maxParameterFilesTotal  = 64 << 20
	argocdEnvironmentPrefix = "ARGOCD_ENV_"
)

func readParameters(encoded, root string) (map[string]jsontext.Value, pluginOptions, error) {
	return readParametersWithEnvironment(encoded, root, nil)
}

func readParametersWithEnvironment(encoded, root string, environment []string) (map[string]jsontext.Value, pluginOptions, error) {
	values, options, err := readParametersWithoutEnvironment(encoded, root)
	if err != nil {
		return nil, options, err
	}
	if err := mergeArgoEnvironmentParameters(values, options.parameterSources, environment); err != nil {
		return nil, options, err
	}

	return values, options, nil
}

func readParametersWithoutEnvironment(encoded, root string) (map[string]jsontext.Value, pluginOptions, error) {
	values := make(map[string]jsontext.Value)
	sources := make(map[string]mcl.ParameterSource)
	options := pluginOptions{parameterSources: sources}
	if strings.TrimSpace(encoded) == "" || strings.TrimSpace(encoded) == "null" {
		if _, err := projectFile(root, "main.mcl"); err != nil {
			return nil, options, err
		}

		return values, options, nil
	}
	var supplied []announcedParameter
	if err := json.Unmarshal([]byte(encoded), &supplied, json.RejectUnknownMembers(true)); err != nil {
		return nil, options, fmt.Errorf("decode Argo CD parameters: %w", err)
	}
	if supplied == nil {
		return nil, options, errors.New("plugin parameters must be a JSON array")
	}
	var parameterFiles []string
	seen := make(map[string]bool, len(supplied))
	for _, parameter := range supplied {
		if seen[parameter.Name] {
			return nil, options, fmt.Errorf("parameter %q is supplied more than once", parameter.Name)
		}
		seen[parameter.Name] = true
		switch parameter.Name {
		case "parameter-files":
			if err := requireParameterShape(parameter, "array"); err != nil {
				return nil, options, err
			}
			parameterFiles = append(parameterFiles, *parameter.Array...)
		case "parameters":
			if err := requireParameterShape(parameter, "string"); err != nil {
				return nil, options, err
			}
			if len(*parameter.String) > maxParameterFileSize {
				return nil, options, fmt.Errorf("parameters JSON exceeds %d bytes", maxParameterFileSize)
			}
			if strings.TrimSpace(*parameter.String) == "" {
				continue
			}
			object, _, err := mcl.ParseParameterFile("", []byte(*parameter.String))
			if err != nil {
				return nil, options, fmt.Errorf("decode parameters JSON: %w", err)
			}
			inlineSources := make(map[string]mcl.ParameterSource, len(object))
			for name := range object {
				inlineSources[name] = mcl.ParameterSource{Label: `plugin parameter "parameters"`}
			}
			if err := mergeParameters(values, sources, object, inlineSources); err != nil {
				return nil, options, err
			}
		case "allow-empty", "include-verify", "ignore-rollback-hooks":
			if err := requireParameterShape(parameter, "string"); err != nil {
				return nil, options, err
			}
			value := strings.EqualFold(*parameter.String, "true")
			if !value && !strings.EqualFold(*parameter.String, "false") {
				return nil, options, fmt.Errorf("parameter %q must be true or false", parameter.Name)
			}
			switch parameter.Name {
			case "allow-empty":
				options.allowEmpty = value
			case "include-verify":
				options.includeVerify = value
			case "ignore-rollback-hooks":
				options.ignoreRollbackHooks = value
			}
		case "kubernetes-version":
			if err := requireParameterShape(parameter, "string"); err != nil {
				return nil, options, err
			}
			options.kubernetesVersion = strings.TrimSpace(*parameter.String)
		default:
			return nil, options, fmt.Errorf("unsupported Argo CD parameter %q", parameter.Name)
		}
	}
	parameterInputs, err := loadParameterFiles(values, sources, root, parameterFiles)
	if err != nil {
		return nil, options, err
	}
	options.parameterInputs = parameterInputs
	if _, err := projectFile(root, "main.mcl"); err != nil {
		return nil, options, err
	}

	return values, options, nil
}

func requireParameterShape(parameter announcedParameter, shape string) error {
	present := 0
	if parameter.String != nil {
		present++
	}
	if parameter.Array != nil {
		present++
	}
	if parameter.Map != nil {
		present++
	}
	valid := (shape == "string" && parameter.String != nil) || (shape == "array" && parameter.Array != nil) || (shape == "map" && parameter.Map != nil)
	if present != 1 || !valid {
		return fmt.Errorf("parameter %q must use the %s field", parameter.Name, shape)
	}

	return nil
}

func mergeParameters(
	dstValues map[string]jsontext.Value,
	dstSources map[string]mcl.ParameterSource,
	srcValues map[string]jsontext.Value,
	srcSources map[string]mcl.ParameterSource,
) error {
	names := make([]string, 0, len(srcValues))
	for name := range srcValues {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if _, exists := dstValues[name]; exists {
			if existing := dstSources[name].Label; existing != "" {
				if incoming := srcSources[name].Label; incoming != "" {
					return fmt.Errorf("parameter %q is supplied more than once (by %s and %s)", name, existing, incoming)
				}
			}

			return fmt.Errorf("parameter %q is supplied more than once", name)
		}
		dstValues[name] = srcValues[name]
		if source, exists := srcSources[name]; exists {
			dstSources[name] = source
		}
	}

	return nil
}

func mergeArgoEnvironmentParameters(values map[string]jsontext.Value, sources map[string]mcl.ParameterSource, environment []string) error {
	var variables []string
	for _, variable := range environment {
		if strings.HasPrefix(variable, argocdEnvironmentPrefix) {
			variables = append(variables, variable)
		}
	}
	slices.Sort(variables)
	for _, variable := range variables {
		name, value, found := strings.Cut(variable, "=")
		if !found {
			return errors.New("invalid Argo CD environment variable")
		}
		parameterName := strings.TrimPrefix(name, argocdEnvironmentPrefix)
		if parameterName == "" {
			return errors.New("argo cd environment variable name must not be empty")
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode Argo CD environment parameter %q: %w", parameterName, err)
		}
		envSources := map[string]mcl.ParameterSource{
			parameterName: {Label: "environment variable " + name},
		}
		if err := mergeParameters(values, sources, map[string]jsontext.Value{parameterName: encoded}, envSources); err != nil {
			return err
		}
	}

	return nil
}

func projectFile(root, name string) (string, error) {
	if name == "" || filepath.IsAbs(name) {
		return "", errors.New("project path must be relative")
	}
	clean := filepath.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("project path %q escapes the source directory", name)
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve source directory: %w", err)
	}
	path, err := filepath.EvalSymlinks(filepath.Join(base, clean))
	if err != nil {
		return "", fmt.Errorf("resolve project path %q: %w", name, err)
	}
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("project path %q escapes the source directory", name)
	}

	return path, nil
}

func loadParameterFiles(values map[string]jsontext.Value, sources map[string]mcl.ParameterSource, root string, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve source directory: %w", err)
	}
	rootDir, err := os.OpenRoot(canonicalRoot)
	if err != nil {
		return nil, fmt.Errorf("open source directory: %w", err)
	}
	defer rootDir.Close()

	var totalSize int64
	seenNames := make(map[string]bool, len(names))
	seenResolved := make(map[string]bool, len(names))
	inputs := make(map[string]struct{})
	for _, name := range names {
		clean := filepath.Clean(name)
		if seenNames[clean] {
			return nil, fmt.Errorf("parameter file %q is supplied more than once", name)
		}
		seenNames[clean] = true
		resolved, err := projectFile(root, name)
		if err != nil {
			return nil, err
		}
		relativeResolved, err := filepath.Rel(canonicalRoot, resolved)
		if err != nil {
			return nil, fmt.Errorf("resolve parameter file %q: %w", name, err)
		}
		relativeResolved = filepath.Clean(relativeResolved)
		if seenResolved[relativeResolved] {
			return nil, fmt.Errorf("parameter file %q resolves to a file supplied more than once", name)
		}
		seenResolved[relativeResolved] = true
		if info, err := rootDir.Stat(clean); err == nil && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("parameter file %q must be a regular file", name)
		} else if err != nil {
			return nil, fmt.Errorf("inspect parameter file %q: %w", name, err)
		}
		file, err := rootDir.Open(clean)
		if err != nil {
			return nil, fmt.Errorf("read parameter file %q: %w", name, err)
		}
		info, statErr := file.Stat()
		if statErr != nil {
			file.Close()

			return nil, fmt.Errorf("inspect parameter file %q: %w", name, statErr)
		}
		if !info.Mode().IsRegular() {
			file.Close()

			return nil, fmt.Errorf("parameter file %q must be a regular file", name)
		}
		remaining := maxParameterFilesTotal - totalSize
		readLimit := min(int64(maxParameterFileSize), remaining) + 1
		data, readErr := io.ReadAll(io.LimitReader(file, readLimit))
		closeErr := file.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read parameter file %q: %w", name, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close parameter file %q: %w", name, closeErr)
		}
		if len(data) > maxParameterFileSize {
			return nil, fmt.Errorf("parameter file %q exceeds %d bytes", name, maxParameterFileSize)
		}
		if int64(len(data)) > remaining {
			return nil, fmt.Errorf("parameter files exceed the %d-byte total limit", maxParameterFilesTotal)
		}
		totalSize += int64(len(data))
		filePath := filepath.ToSlash(clean)
		object, fileSources, err := mcl.ParseParameterFile(filePath, data)
		if err != nil {
			return nil, fmt.Errorf("decode parameter file %q: %w", name, err)
		}
		if err := mergeParameters(values, sources, object, fileSources); err != nil {
			return nil, err
		}
		fileInputs, err := parameterFileInputPaths(rootDir, clean, relativeResolved)
		if err != nil {
			return nil, fmt.Errorf("track parameter file %q: %w", name, err)
		}
		for _, input := range fileInputs {
			inputs[input] = struct{}{}
		}
	}
	result := make([]string, 0, len(inputs))
	for input := range inputs {
		result = append(result, input)
	}
	slices.Sort(result)

	return result, nil
}

// parameterFileInputPaths returns dependency metadata; root.Open performs the confined read because the filesystem can change between path inspection and opening.
func parameterFileInputPaths(root *os.Root, name, resolved string) ([]string, error) {
	paths := map[string]struct{}{filepath.ToSlash(name): {}, filepath.ToSlash(resolved): {}}
	current := ""
	for component := range strings.SplitSeq(name, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := root.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			paths[filepath.ToSlash(current)] = struct{}{}
		}
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	slices.Sort(result)

	return result, nil
}
