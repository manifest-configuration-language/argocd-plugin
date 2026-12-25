package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"github.com/shopspring/decimal"
	"go.yaml.in/yaml/v3"
)

const defaultMaxOutputBytes int64 = 64 << 20

var errOutputLimitExceeded = errors.New("rendered output exceeds byte limit")

type limitedOutputBuffer struct {
	buf      bytes.Buffer
	limit    int64
	limitErr error
}

func (buffer *limitedOutputBuffer) Write(data []byte) (int, error) {
	if int64(len(data)) > buffer.limit-int64(buffer.buf.Len()) {
		buffer.limitErr = fmt.Errorf("%w: exceeds the %d-byte limit", errOutputLimitExceeded, buffer.limit)

		return 0, buffer.limitErr
	}

	return buffer.buf.Write(data)
}

type renderedResource struct {
	object               map[string]any
	hooks                []string
	cleanup              []string
	cleanupPhase         string
	wave                 int32
	waveSet              bool
	regular              bool
	mainOnCreate         bool
	mainOnUpdate         bool
	bootstrap            bool
	bootstrapPriority    int64
	bootstrapPrioritySet bool
	generatedID          string
	scope                resourceScope
	display              string
}

type operationSpec struct {
	operation mcl.Operation
	phases    []string
}

type lifecycleIdentityRegistry struct {
	resourcesByIdentity  map[string]registeredLifecycleResource
	identitiesByResource map[string]string
}

type registeredLifecycleResource struct {
	key           string
	display       string
	generatedName bool
}

func (registry *lifecycleIdentityRegistry) register(identity string, resource resourceIdentityValue) error {
	if identity == "" {
		return nil
	}
	current := registeredLifecycleResource{key: resource.key, display: resource.display, generatedName: resource.generatedName}
	if previousResource, exists := registry.resourcesByIdentity[identity]; exists &&
		(previousResource.key != current.key || previousResource.generatedName != current.generatedName) {
		return fmt.Errorf("MCL lifecycle identity %q resolves to inconsistent Kubernetes resources %s and %s", identity, previousResource.display, current.display)
	}
	registry.resourcesByIdentity[identity] = current
	if resource.generatedName {
		return nil
	}
	if previousIdentity, exists := registry.identitiesByResource[resource.key]; exists && previousIdentity != identity {
		return fmt.Errorf("MCL lifecycle identities %q and %q resolve to the same Kubernetes resource %s", previousIdentity, identity, resource.display)
	}
	registry.identitiesByResource[resource.key] = identity

	return nil
}

const (
	beforeCreate   = "before.create"
	beforeUpdate   = "before.update"
	beforeDelete   = "before.delete"
	beforeRollback = "before.rollback"
	verifyPhase    = "verify"
	afterCreate    = "after.create"
	afterUpdate    = "after.update"
	afterDelete    = "after.delete"
	afterRollback  = "after.rollback"
)

// Generate evaluates the selected MCL project and writes a complete Argo CD manifest stream.
func Generate(ctx context.Context, encodedParameters, sourcePath string, output io.Writer) error {
	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get source directory: %w", err)
	}

	return generateFromWithOutputLimit(ctx, root, encodedParameters, sourcePath, defaultMaxOutputBytes, output)
}

func prepareEvaluation(root, encodedParameters, sourcePath string) (string, map[string]jsontext.Value, pluginOptions, mcl.EvaluationOptions, func(), error) {
	parameters, options, err := readParameters(encodedParameters, root)
	if err != nil {
		return "", nil, pluginOptions{}, mcl.EvaluationOptions{}, func() {}, err
	}
	entry, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, pluginOptions{}, mcl.EvaluationOptions{}, func() {}, fmt.Errorf("resolve source directory: %w", err)
	}
	options.destinationNamespace = os.Getenv("ARGOCD_APP_NAMESPACE")
	if err := selectProjectEntry(root, entry, sourcePath, parameters, &options); err != nil {
		return "", nil, pluginOptions{}, mcl.EvaluationOptions{}, func() {}, err
	}
	evaluationOptions, cleanupCache, err := newEvaluationOptions(options)
	if err != nil {
		return "", nil, pluginOptions{}, mcl.EvaluationOptions{}, func() {}, fmt.Errorf("create authenticated dependency cache: %w", err)
	}
	configureGitCredentialProvider(&evaluationOptions)

	return entry, parameters, options, evaluationOptions, cleanupCache, nil
}

func generateFromWithOutputLimit(ctx context.Context, root, encodedParameters, sourcePath string, maxOutputBytes int64, output io.Writer) error {
	if maxOutputBytes < 0 {
		maxOutputBytes = defaultMaxOutputBytes
	}
	entry, parameters, options, evaluationOptions, cleanupCache, err := prepareEvaluation(root, encodedParameters, sourcePath)
	if err != nil {
		return err
	}
	defer cleanupCache()

	destinationNamespace := options.destinationNamespace
	resources := make(map[string]*renderedResource)
	resourceScopes := make(map[string]resourceScope)
	unknownScopeNamespaces := make(map[string]string)
	lifecycleIdentities := lifecycleIdentityRegistry{
		resourcesByIdentity:  make(map[string]registeredLifecycleResource),
		identitiesByResource: make(map[string]string),
	}
	evaluator := newOperationEvaluator(entry, parameters, evaluationOptions)
	operations := operationsFor(options)
	for _, operation := range operations {
		result, err := evaluator.evaluate(ctx, operation.operation)
		if err != nil {
			return fmt.Errorf("evaluate MCL %s operation: %w", operation.operation, err)
		}
		bundle := result.Bundle
		identityResolver, err := newResourceIdentityResolver(bundle)
		if err != nil {
			return fmt.Errorf("prepare MCL %s resource identity resolver: %w", operation.operation, err)
		}
		outputPlan := mcl.NewBundleOutputPlanForNamespace(bundle, destinationNamespace).WithOutputLimit(maxOutputBytes)
		for _, phase := range operation.phases {
			artifacts, err := outputPlan.RenderPhaseArtifacts(phase)
			if err != nil {
				return fmt.Errorf("render MCL %s phase: %w", phase, err)
			}
			for _, artifact := range artifacts {
				if strings.Contains(phase, "rollback") {
					if options.ignoreRollbackHooks {
						continue
					}

					return fmt.Errorf("MCL lifecycle event %q has no Argo CD equivalent", phase)
				}
				if operation.operation == mcl.OperationDelete && phase == "main" {
					continue
				}
				object, err := decodeResource(artifact.Resource)
				if err != nil {
					return fmt.Errorf("decode MCL resource in phase %q: %w", phase, err)
				}
				resourceID, err := identityResolver(object, destinationNamespace, lifecycleSupportsGeneratedName(artifact.Lifecycle))
				if err != nil {
					return err
				}
				if resourceID.generatedName && artifact.ArtifactID == "" {
					return errors.New("a generated-name lifecycle resource requires lifecycle.withIdentity with a stable key")
				}
				if err := lifecycleIdentities.register(artifact.ArtifactID, resourceID); err != nil {
					return fmt.Errorf("MCL %s phase %s: %w", operation.operation, phase, err)
				}
				if resourceID.generatedName {
					if slices.Contains(artifact.Lifecycle.Cleanup, "before-next-run") {
						return errors.New("MCL cleanup policy \"before-next-run\" cannot be used with metadata.generateName; use \"on-success\" or \"on-failure\"")
					}
					resourceID.key += "\x00generated\x00" + artifact.ArtifactID
				}
				applyDestinationNamespace(object, resourceID.scope, resourceID.namespace)
				identity := resourceID.key
				if previousScope, exists := resourceScopes[resourceID.groupKindName]; exists && previousScope != resourceID.scope {
					return fmt.Errorf("MCL operations resolve inconsistent resource scope for %s", resourceID.groupKindName)
				}
				resourceScopes[resourceID.groupKindName] = resourceID.scope
				if resourceID.scope == resourceScopeUnknown {
					unknownIdentity := resourceID.groupKindName + "\x00" + resourceID.name
					if previousNamespace, exists := unknownScopeNamespaces[unknownIdentity]; exists && previousNamespace != resourceID.namespace && (previousNamespace == "" || resourceID.namespace == "") {
						return fmt.Errorf("cannot determine whether MCL resource %s has namespace scope; its namespace is omitted in one operation and explicit in another", resourceID.groupKindName)
					}
					unknownScopeNamespaces[unknownIdentity] = resourceID.namespace
				}
				item := resources[identity]
				if item == nil {
					item = &renderedResource{object: object, scope: resourceID.scope, display: resourceID.display}
					if resourceID.generatedName {
						item.generatedID = artifact.ArtifactID
					}
					resources[identity] = item
				} else if item.scope != resourceID.scope {
					return fmt.Errorf("MCL operations resolve inconsistent resource scope for %s", resourceID.display)
				} else if !equalResourceValues(item.object, object) {
					return fmt.Errorf("MCL operations render conflicting contents for %s", resourceID.display)
				}
				if phase == "main" {
					item.mainOnCreate = item.mainOnCreate || operation.operation == mcl.OperationCreate
					item.mainOnUpdate = item.mainOnUpdate || operation.operation == mcl.OperationUpdate
				}
				if err := assignLifecycle(item, phase, artifact.Lifecycle); err != nil {
					return fmt.Errorf("resource %s: %w", resourceID.display, err)
				}
			}
		}
	}
	if err := lifecycleIdentities.validateMergedResources(resources); err != nil {
		return err
	}
	if err := assignBootstrapWaves(resources); err != nil {
		return err
	}
	if len(resources) == 0 && !options.allowEmpty {
		return errors.New("MCL produced no Kubernetes resources")
	}
	rendered, err := encodeRenderedResources(resources, maxOutputBytes)
	if err != nil {
		return err
	}
	if len(rendered) == 0 && !options.allowEmpty {
		return errors.New("MCL produced an empty manifest stream")
	}
	_, err = output.Write(rendered)

	return err
}

func encodeRenderedResources(resources map[string]*renderedResource, maxOutputBytes int64) ([]byte, error) {
	rendered := limitedOutputBuffer{limit: maxOutputBytes}
	for _, key := range slices.Sorted(maps.Keys(resources)) {
		item := resources[key]
		if err := applyLifecycle(item); err != nil {
			return nil, fmt.Errorf("resource %s: %w", item.display, err)
		}
		if rendered.buf.Len() > 0 {
			if _, err := rendered.Write([]byte("---\n")); err != nil {
				return nil, fmt.Errorf("encode resource %s: %w", item.display, err)
			}
		}
		encoder := yaml.NewEncoder(&rendered)
		encodeErr := encoder.Encode(withExactNumbers(item.object))
		closeErr := encoder.Close()
		if rendered.limitErr != nil {
			return nil, fmt.Errorf("encode resource %s: %w", item.display, rendered.limitErr)
		}
		if encodeErr != nil {
			return nil, fmt.Errorf("encode resource %s: %w", item.display, encodeErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("encode resource %s: %w", item.display, closeErr)
		}
	}

	return rendered.buf.Bytes(), nil
}

func applyDestinationNamespace(object map[string]any, scope resourceScope, namespace string) {
	if scope != resourceScopeNamespaced || namespace == "" {
		return
	}
	metadata, ok := object["metadata"].(map[string]any)
	if !ok {
		return
	}
	metadata["namespace"] = namespace
}

func operationsFor(options pluginOptions) []operationSpec {
	operations := []operationSpec{
		{mcl.OperationCreate, []string{"bootstrap", beforeCreate, "main", afterCreate}},
		{mcl.OperationUpdate, []string{beforeUpdate, "main", afterUpdate}},
		{mcl.OperationDelete, []string{beforeDelete, afterDelete}},
	}
	if !options.ignoreRollbackHooks {
		operations = append(operations, operationSpec{mcl.OperationRollback, []string{beforeRollback, afterRollback}})
	}
	if options.includeVerify {
		operations = append(operations, operationSpec{mcl.OperationVerify, []string{verifyPhase}})
	}

	return operations
}

type operationEvaluator struct {
	entry           string
	parameters      map[string]jsontext.Value
	options         mcl.EvaluationOptions
	cachedByMode    map[string]mcl.EvaluationResult
	independentSeen bool
	independent     mcl.EvaluationResult
}

func newOperationEvaluator(entry string, parameters map[string]jsontext.Value, options mcl.EvaluationOptions) *operationEvaluator {
	return &operationEvaluator{
		entry:        entry,
		parameters:   parameters,
		options:      options,
		cachedByMode: make(map[string]mcl.EvaluationResult),
	}
}

func helmOperationCacheKey(operation mcl.Operation) string {
	switch operation {
	case mcl.OperationCreate:
		return "create"
	case mcl.OperationUpdate:
		return "update"
	default:
		return ""
	}
}

func (e *operationEvaluator) evaluate(ctx context.Context, operation mcl.Operation) (mcl.EvaluationResult, error) {
	if e.independentSeen {
		return e.independent, nil
	}
	mode := helmOperationCacheKey(operation)
	if cached, ok := e.cachedByMode[mode]; ok {
		return cached, nil
	}
	result, err := mcl.Evaluate(ctx, mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: e.entry},
		Operation:      operation,
		Parameters:     e.parameters,
		Options:        e.options,
		DependencyMode: mcl.DependencyModeLockedFetch,
	})
	if err != nil {
		return mcl.EvaluationResult{}, err
	}
	if !result.OperationDependent {
		e.independent = result
		e.independentSeen = true
	} else {
		e.cachedByMode[mode] = result
	}

	return result, nil
}

// ListInputFiles writes semicolon-separated Application-source-relative paths read by MCL evaluation.
func ListInputFiles(ctx context.Context, encodedParameters, sourcePath string, output io.Writer) error {
	root, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get source directory: %w", err)
	}

	return listInputFilesFrom(ctx, root, encodedParameters, sourcePath, output)
}

func listInputFilesFrom(ctx context.Context, root, encodedParameters, sourcePath string, output io.Writer) error {
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve source directory: %w", err)
	}
	root = canonicalRoot
	entry, parameters, options, evaluationOptions, cleanupCache, err := prepareEvaluation(root, encodedParameters, sourcePath)
	if err != nil {
		return err
	}
	defer cleanupCache()

	if sourcePath == "" {
		sourcePath, err = gitSourcePath(root)
		if err != nil {
			return err
		}
	}
	repoSourcePath := path.Clean(filepath.ToSlash(sourcePath))
	if path.IsAbs(repoSourcePath) || repoSourcePath == ".." || strings.HasPrefix(repoSourcePath, "../") {
		return errors.New("plugin source path must be repository-relative")
	}
	inputs := make(map[string]struct{})
	for _, parameterInput := range options.parameterInputs {
		if strings.Contains(parameterInput, ";") {
			return fmt.Errorf("input path %q contains the reserved path separator ';'", parameterInput)
		}
		inputs[parameterInput] = struct{}{}
	}
	evaluator := newOperationEvaluator(entry, parameters, evaluationOptions)
	for _, operation := range operationsFor(options) {
		result, err := evaluator.evaluate(ctx, operation.operation)
		if err != nil {
			return fmt.Errorf("evaluate MCL %s operation: %w", operation.operation, err)
		}
		for _, readFile := range result.ReadFiles {
			input, err := filepath.Rel(root, filepath.Join(result.ProjectRoot, filepath.FromSlash(readFile)))
			if err != nil {
				return fmt.Errorf("resolve MCL input path %q: %w", readFile, err)
			}
			inputFromSource := filepath.ToSlash(input)
			repoPath := path.Clean(path.Join(repoSourcePath, inputFromSource))
			if repoPath == ".." || strings.HasPrefix(repoPath, "../") || path.IsAbs(repoPath) {
				if sourcePath == "" {
					return fmt.Errorf("cannot locate Git root for input %q; set the repository-relative Application path, e.g. ARGOCD_APP_SOURCE_PATH=apps/worker mcl-argocd inputs", inputFromSource)
				}

				return fmt.Errorf("MCL input path %q escapes the Git repository", readFile)
			}
			if strings.Contains(inputFromSource, ";") {
				return fmt.Errorf("MCL input path %q contains the reserved path separator ';'", readFile)
			}
			inputs[inputFromSource] = struct{}{}
		}
	}
	paths := slices.Sorted(maps.Keys(inputs))
	_, err = io.WriteString(output, strings.Join(paths, ";")+"\n")

	return err
}

func gitSourcePath(root string) (string, error) {
	for current := root; ; current = filepath.Dir(current) {
		git := filepath.Join(current, ".git")
		info, err := os.Lstat(git)
		if err == nil && info.IsDir() {
			info, err = os.Lstat(filepath.Join(git, "HEAD"))
		}
		if err == nil && info.Mode().IsRegular() {
			return filepath.Rel(current, root)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("locate Git root: %w", err)
		}
		if current == filepath.Dir(current) {
			return "", nil
		}
	}
}

func findProjectRoot(directory string) string {
	for current := filepath.Clean(directory); ; current = filepath.Dir(current) {
		info, err := os.Lstat(filepath.Join(current, "mcl.toml"))
		if err == nil && info.Mode().IsRegular() {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return directory
		}
	}
}

func decodeResource(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("MCL artifact must contain a Kubernetes resource object")
	}
	var extra map[string]any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("MCL artifact contains multiple JSON values")
	}

	return object, nil
}

type resourceScope string

const (
	resourceScopeUnknown    resourceScope = "Unknown"
	resourceScopeNamespaced resourceScope = "Namespaced"
	resourceScopeCluster    resourceScope = "Cluster"
)

type resourceIdentityValue struct {
	key           string
	groupKindName string
	display       string
	name          string
	namespace     string
	scope         resourceScope
	generatedName bool
}

func assignLifecycle(item *renderedResource, phase string, lifecycle mcl.Lifecycle) error {
	for _, event := range lifecycle.Events {
		if event == phase && event != "main" && !lifecycle.Wait {
			return fmt.Errorf("MCL lifecycle event %q sets wait=false, but Argo CD always waits for lifecycle Hooks and Sync Waves", event)
		}
		if phase == "main" && event == "main" {
			item.regular = true
		}
		if phase == "bootstrap" && event == "bootstrap" {
			item.regular = true
			item.bootstrap = true
			if item.bootstrapPrioritySet && lifecycle.Priority != item.bootstrapPriority {
				return fmt.Errorf("MCL lifecycle events assign conflicting bootstrap priorities %d and %d", item.bootstrapPriority, lifecycle.Priority)
			}
			item.bootstrapPriority = lifecycle.Priority
			item.bootstrapPrioritySet = true
		}
		var hook string
		switch {
		case (phase == beforeCreate || phase == beforeUpdate) && (event == beforeCreate || event == beforeUpdate):
			hook = preSyncHook
		case (phase == afterCreate || phase == afterUpdate) && (event == afterCreate || event == afterUpdate):
			hook = "PostSync"
		case phase == beforeDelete && event == beforeDelete:
			hook = "PreDelete"
		case phase == afterDelete && event == afterDelete:
			hook = "PostDelete"
		case phase == verifyPhase && event == verifyPhase:
			hook = "PostSync"
		}
		if hook != "" {
			if lifecycle.Priority < math.MinInt32 || lifecycle.Priority > math.MaxInt32 {
				return fmt.Errorf("MCL lifecycle priority %d for hook phase %q exceeds Argo CD's signed 32-bit sync-wave range (%d..%d)", lifecycle.Priority, phase, math.MinInt32, math.MaxInt32)
			}
			wave := int32(lifecycle.Priority)
			if item.waveSet && item.wave != wave {
				return fmt.Errorf("MCL lifecycle events assign conflicting sync waves %d and %d", item.wave, wave)
			}
			if !slices.Contains(item.hooks, hook) {
				item.hooks = append(item.hooks, hook)
			}
			item.wave = wave
			item.waveSet = true
		}
	}
	if strings.HasPrefix(phase, "before.") || strings.HasPrefix(phase, "after.") || phase == verifyPhase {
		cleanup := slices.Clone(lifecycle.Cleanup)
		slices.Sort(cleanup)
		cleanup = slices.Compact(cleanup)
		if item.cleanupPhase != "" && !slices.Equal(item.cleanup, cleanup) {
			return fmt.Errorf("MCL lifecycle phases %q and %q assign conflicting Cleanup policies %v and %v", item.cleanupPhase, phase, item.cleanup, cleanup)
		}
		if item.cleanupPhase == "" {
			item.cleanup = cleanup
			item.cleanupPhase = phase
		}
	}

	return nil
}

func assignBootstrapWaves(resources map[string]*renderedResource) error {
	priorities := make([]int64, 0)
	minMainWave := int64(0)
	for _, item := range resources {
		if item.bootstrap {
			if item.mainOnCreate || item.mainOnUpdate || len(item.hooks) > 0 {
				return fmt.Errorf("resource %s cannot be both MCL bootstrap and another lifecycle resource", item.display)
			}
			priorities = append(priorities, item.bootstrapPriority)

			continue
		}
		if !item.mainOnCreate && !item.mainOnUpdate {
			continue
		}

		wave, err := regularResourceWave(item)
		if err != nil {
			return fmt.Errorf("resource %s: %w", item.display, err)
		}
		if wave < minMainWave {
			minMainWave = wave
		}
	}
	if len(priorities) == 0 {
		return nil
	}
	slices.Sort(priorities)
	priorities = slices.Compact(priorities)
	firstWave := minMainWave - int64(len(priorities))
	if firstWave < math.MinInt32 || minMainWave-1 > math.MaxInt32 {
		return errors.New("MCL bootstrap priorities cannot be placed before all main resources within Argo CD's supported sync-wave range")
	}
	waves := make(map[int64]int32, len(priorities))
	for index, priority := range priorities {
		wave := firstWave + int64(index)
		if wave < math.MinInt32 || wave > math.MaxInt32 {
			return errors.New("MCL bootstrap priorities cannot be placed before all main resources within Argo CD's supported sync-wave range")
		}
		waves[priority] = int32(wave)
	}
	for _, item := range resources {
		if item.bootstrap {
			item.wave = waves[item.bootstrapPriority]
			item.waveSet = true
		}
	}

	return nil
}

func regularResourceWave(item *renderedResource) (int64, error) {
	metadata, _ := item.object["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	value, exists := annotations["argocd.argoproj.io/sync-wave"]
	if !exists {
		return 0, nil
	}
	text, ok := value.(string)
	if !ok {
		return 0, errors.New("argo cd sync-wave annotation must be a string")
	}
	wave, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid Argo CD sync-wave annotation %q", text)
	}

	return wave, nil
}

func lifecycleSupportsGeneratedName(lifecycle mcl.Lifecycle) bool {
	if len(lifecycle.Events) == 0 {
		return false
	}
	for _, event := range lifecycle.Events {
		switch event {
		case beforeCreate, afterCreate, beforeUpdate, afterUpdate, beforeDelete, afterDelete, beforeRollback, afterRollback, verifyPhase:
		default:
			return false
		}
	}

	return true
}

func applyLifecycle(item *renderedResource) error {
	metadata, _ := item.object["metadata"].(map[string]any)
	if metadata == nil {
		metadata = make(map[string]any)
		item.object["metadata"] = metadata
	}
	annotations, _ := metadata["annotations"].(map[string]any)
	if annotations == nil {
		annotations = make(map[string]any)
		metadata["annotations"] = annotations
	}
	if len(item.hooks) > 0 {
		slices.Sort(item.hooks)
		if err := setAnnotation(annotations, argoHookAnnotation, strings.Join(item.hooks, ",")); err != nil {
			return err
		}
	}
	if item.regular && len(item.hooks) > 0 {
		return errors.New("resource is both a regular resource and an Argo CD hook")
	}
	if item.waveSet {
		if err := setAnnotation(annotations, "argocd.argoproj.io/sync-wave", strconv.FormatInt(int64(item.wave), 10)); err != nil {
			return err
		}
	}
	if len(item.cleanup) > 0 && len(item.hooks) == 0 {
		return errors.New("MCL cleanup policy is set on a resource without an Argo CD Hook")
	}
	var policies []string
	for _, cleanup := range item.cleanup {
		policy := map[string]string{"before-next-run": "BeforeHookCreation", "on-success": "HookSucceeded", "on-failure": "HookFailed"}[cleanup]
		if policy == "" {
			return fmt.Errorf("unsupported MCL cleanup policy %q", cleanup)
		}
		if !slices.Contains(policies, policy) {
			policies = append(policies, policy)
		}
	}
	if len(policies) > 0 {
		slices.Sort(policies)
		if err := setAnnotation(annotations, "argocd.argoproj.io/hook-delete-policy", strings.Join(policies, ",")); err != nil {
			return err
		}
	}
	if len(annotations) == 0 {
		delete(metadata, "annotations")
	}

	return nil
}

func setAnnotation(annotations map[string]any, key, value string) error {
	if raw, exists := annotations[key]; exists {
		existing, ok := raw.(string)
		if !ok || !equivalentAnnotationValue(key, existing, value) {
			return fmt.Errorf("annotation %s conflicts with MCL lifecycle value %q", key, value)
		}
	}
	annotations[key] = value

	return nil
}

func equivalentAnnotationValue(key, existing, expected string) bool {
	if key != argoHookAnnotation && key != "argocd.argoproj.io/hook-delete-policy" {
		return existing == expected
	}
	values := func(value string) []string {
		items := strings.Split(value, ",")
		for index := range items {
			items[index] = strings.TrimSpace(items[index])
		}
		slices.Sort(items)

		return slices.Compact(items)
	}

	return slices.Equal(values(existing), values(expected))
}

func equalResourceValues(left, right map[string]any) bool {
	return equalJSONValues(left, right)
}

func equalJSONValues(left, right any) bool {
	switch left := left.(type) {
	case json.Number:
		right, ok := right.(json.Number)
		if !ok {
			return false
		}
		leftIsDecimal := strings.ContainsAny(left.String(), ".eE")
		rightIsDecimal := strings.ContainsAny(right.String(), ".eE")
		if leftIsDecimal != rightIsDecimal {
			return false
		}
		if !leftIsDecimal {
			return left == right
		}
		leftDecimal, errLeft := decimal.NewFromString(left.String())
		rightDecimal, errRight := decimal.NewFromString(right.String())

		return errLeft == nil && errRight == nil && leftDecimal.Equal(rightDecimal)
	case map[string]any:
		right, ok := right.(map[string]any)
		if !ok || len(left) != len(right) {
			return false
		}
		for key, value := range left {
			other, exists := right[key]
			if !exists || !equalJSONValues(value, other) {
				return false
			}
		}

		return true
	case []any:
		right, ok := right.([]any)
		if !ok || len(left) != len(right) {
			return false
		}
		for index := range left {
			if !equalJSONValues(left[index], right[index]) {
				return false
			}
		}

		return true
	default:
		return left == right
	}
}

type exactYAMLNumber string

func (number exactYAMLNumber) MarshalYAML() (any, error) {
	text := string(number)
	tag := "!!int"
	if strings.ContainsAny(text, ".eE") {
		tag = "!!float"
	}

	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: text}, nil
}

func withExactNumbers(value any) any {
	switch value := value.(type) {
	case json.Number:
		return exactYAMLNumber(value)
	case map[string]any:
		result := make(map[string]any, len(value))
		for key, item := range value {
			result[key] = withExactNumbers(item)
		}

		return result
	case []any:
		result := make([]any, len(value))
		for index, item := range value {
			result[index] = withExactNumbers(item)
		}

		return result
	default:
		return value
	}
}
