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
)

type announcedParameter struct {
	Name   string             `json:"name"`
	String *string            `json:"string"`
	Array  *[]string          `json:"array"`
	Map    *map[string]string `json:"map"`
}

type pluginOptions struct {
	allowEmpty        bool
	includeVerify     bool
	kubernetesVersion string
	parameterInputs   []string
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
	if err := mergeArgoEnvironmentParameters(values, environment); err != nil {
		return nil, options, err
	}

	return values, options, nil
}

func readParametersWithoutEnvironment(encoded, root string) (map[string]jsontext.Value, pluginOptions, error) {
	values := make(map[string]jsontext.Value)
	options := pluginOptions{}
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
			var object map[string]jsontext.Value
			if err := json.Unmarshal([]byte(*parameter.String), &object); err != nil {
				return nil, options, fmt.Errorf("decode parameters JSON: %w", err)
			}
			if object == nil {
				return nil, options, errors.New("parameters must be a JSON object")
			}
			if err := mergeParameters(values, object); err != nil {
				return nil, options, err
			}
		case "allow-empty", "include-verify":
			if err := requireParameterShape(parameter, "string"); err != nil {
				return nil, options, err
			}
			value := strings.EqualFold(*parameter.String, "true")
			if !value && !strings.EqualFold(*parameter.String, "false") {
				return nil, options, fmt.Errorf("parameter %q must be true or false", parameter.Name)
			}
			if parameter.Name == "allow-empty" {
				options.allowEmpty = value
			} else {
				options.includeVerify = value
			}
		case "kubernetes-version":
			if err := requireParameterShape(parameter, "string"); err != nil {
				return nil, options, err
			}
			if *parameter.String == "" {
				return nil, options, errors.New("kubernetes-version must not be empty")
			}
			options.kubernetesVersion = *parameter.String
		default:
			return nil, options, fmt.Errorf("unsupported Argo CD parameter %q", parameter.Name)
		}
	}
	parameterInputs, err := loadParameterFiles(values, root, parameterFiles)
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

func mergeParameters(dst, src map[string]jsontext.Value) error {
	for name, value := range src {
		if _, exists := dst[name]; exists {
			return fmt.Errorf("parameter %q is supplied more than once", name)
		}
		dst[name] = value
	}

	return nil
}

func mergeArgoEnvironmentParameters(values map[string]jsontext.Value, environment []string) error {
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
		if err := mergeParameters(values, map[string]jsontext.Value{parameterName: encoded}); err != nil {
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

func loadParameterFiles(values map[string]jsontext.Value, root string, names []string) ([]string, error) {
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
		var object map[string]jsontext.Value
		if err := json.Unmarshal(data, &object); err != nil {
			return nil, fmt.Errorf("decode parameter file %q: %w", name, err)
		}
		if object == nil {
			return nil, fmt.Errorf("parameter file %q must contain a JSON object", name)
		}
		if err := mergeParameters(values, object); err != nil {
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
