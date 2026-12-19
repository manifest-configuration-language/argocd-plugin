package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"go.yaml.in/yaml/v3"
)

func generateFrom(ctx context.Context, root, encodedParameters string, output io.Writer) error {
	return generateFromWithOutputLimit(ctx, root, encodedParameters, "", defaultMaxOutputBytes, output)
}

func TestGenerateRendersLifecycleAndOrdinaryResources(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "hook"
let createOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 2
  wait: true
  cleanup:
    - "on-success"
let hook = lifecycle.attach(resource, createOptions)
let regular =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "regular"
emit hook
emit regular
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatal(err)
	}
	manifest := output.String()
	if !strings.Contains(manifest, "argocd.argoproj.io/hook: PreSync") || !strings.Contains(manifest, "argocd.argoproj.io/hook-delete-policy: HookSucceeded") {
		t.Fatalf("lifecycle annotations missing from output:\n%s", manifest)
	}
	if strings.Contains(manifest, "argocd.argoproj.io/sync-wave: \"0\"") {
		t.Fatalf("ordinary resource received an unnecessary Sync Wave:\n%s", manifest)
	}
}

func TestGenerateRendersGeneratedNameHook(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let hookResource =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "migration-"
  spec:
    template:
      spec:
        restartPolicy: "Never"
        containers:
          - name: "migration"
            image: "busybox:1.37.0"
            command:
              - "sh"
              - "-c"
              - "echo migration"
let hookResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
    - "before.update"
  priority: 0
  wait: true
  cleanup:
    - "on-success"
let hook = lifecycle.withIdentity(lifecycle.attach(hookResource, hookResourceOptions), "migration-hook")
emit hook
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatalf("generateFrom() rejected a Hook with metadata.generateName: %v", err)
	}
	if !strings.Contains(output.String(), "generateName: migration-") ||
		!strings.Contains(output.String(), "argocd.argoproj.io/hook: PreSync") ||
		!strings.Contains(output.String(), "argocd.argoproj.io/hook-delete-policy: HookSucceeded") {
		t.Fatalf("generated-name Hook was not rendered with its lifecycle:\n%s", output.String())
	}
	if strings.Contains(output.String(), "name: migration-") {
		t.Fatalf("plugin replaced metadata.generateName with metadata.name:\n%s", output.String())
	}
	if got := strings.Count(output.String(), "generateName: migration-"); got != 1 {
		t.Fatalf("the same generated-name Artifact from Create and Update rendered %d times, want one merged Hook:\n%s", got, output.String())
	}
}

func TestGenerateRejectsGeneratedNameHookWithoutCrossOperationIdentity(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let hookResource =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "migration-"
let hookResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
    - "before.update"
  priority: 0
  wait: true
  cleanup: []
let hook = lifecycle.attach(hookResource, hookResourceOptions)
emit hook
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "requires lifecycle.withIdentity") {
		t.Fatalf("generateFrom() error = %v, want explicit generated-name identity diagnostic", err)
	}
}

func TestGenerateRejectsBeforeHookCreationForGeneratedNameHook(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let hookResource =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "migration-"
let hookResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup:
    - "before-next-run"
let hook = lifecycle.withIdentity(lifecycle.attach(hookResource, hookResourceOptions), "migration-hook")
emit hook
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), `before-next-run" cannot be used with metadata.generateName`) {
		t.Fatalf("generateFrom() error = %v, want generated-name cleanup diagnostic", err)
	}
}

func TestGenerateKeepsGeneratedNameHooksWithSamePrefixDistinct(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let beforeResource =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "migration-"
    labels:
      step: "before"
  spec:
    template:
      spec:
        restartPolicy: "Never"
        containers:
          - name: "migration"
            image: "busybox:1.37.0"
let afterResource =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "migration-"
    labels:
      step: "after"
  spec:
    template:
      spec:
        restartPolicy: "Never"
        containers:
          - name: "migration"
            image: "busybox:1.37.0"
let beforeResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup: []
let before = lifecycle.withIdentity(lifecycle.attach(beforeResource, beforeResourceOptions), "before-hook")
let afterResourceOptions: lifecycle.AttachOptions =
  events:
    - "after.create"
  priority: 0
  wait: true
  cleanup: []
let after = lifecycle.withIdentity(lifecycle.attach(afterResource, afterResourceOptions), "after-hook")
emit before
emit after
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatalf("generateFrom() rejected distinct generated-name Hooks: %v", err)
	}
	hooks := make(map[string]int)
	decoder := yaml.NewDecoder(&output)
	for {
		var document map[string]any
		if err := decoder.Decode(&document); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode generated manifest: %v", err)
		}
		metadata := document["metadata"].(map[string]any)
		annotations := metadata["annotations"].(map[string]any)
		hooks[annotations["argocd.argoproj.io/hook"].(string)]++
	}
	if len(hooks) != 2 || hooks["PostSync"] != 1 || hooks["PreSync"] != 1 {
		t.Fatalf("generated-name Hooks = %v, want distinct PostSync and PreSync resources", hooks)
	}
}

func TestGenerateKeepsBootstrapAsRegularResource(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let bootstrapResource =
  apiVersion: "apiextensions.k8s.io/v1"
  kind: "CustomResourceDefinition"
  metadata:
    name: "widgets.example.test"
  spec:
    group: "example.test"
    scope: "Namespaced"
    names:
      plural: "widgets"
      singular: "widget"
      kind: "Widget"
      listKind: "WidgetList"
    versions:
      - name: "v1"
        served: true
        storage: true
        schema:
          openAPIV3Schema:
            type: "object"
let bootstrapResourceOptions: lifecycle.AttachOptions =
  events:
    - "bootstrap"
  priority: 0
  wait: true
  cleanup: []
let bootstrap = lifecycle.attach(bootstrapResource, bootstrapResourceOptions)
emit bootstrap
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatalf("generateFrom() error = %v", err)
	}
	if !strings.Contains(output.String(), "kind: CustomResourceDefinition") || strings.Contains(output.String(), "namespace: default") || !strings.Contains(output.String(), "argocd.argoproj.io/sync-wave: \"-1\"") || strings.Contains(output.String(), "argocd.argoproj.io/hook:") {
		t.Fatalf("bootstrap CRD was not kept as a regular resource:\n%s", output.String())
	}
}

func TestGenerateDeduplicatesResourcesUsingArgoDestinationNamespace(t *testing.T) {
	t.Setenv("ARGOCD_APP_NAMESPACE", "default")
	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let createResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "shared"
let updateResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    namespace: "default"
    name: "shared"
let createResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup: []
let create = lifecycle.attach(createResource, createResourceOptions)
let updateResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.update"
  priority: 0
  wait: true
  cleanup: []
let update = lifecycle.attach(updateResource, updateResourceOptions)
emit create
emit update
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatal(err)
	}
	if strings.Count(output.String(), "kind: ConfigMap") != 1 {
		t.Fatalf("resources with omitted and explicit destination namespaces were not deduplicated:\n%s", output.String())
	}
}

func TestGenerateRejectsConflictingCleanupPoliciesForJoinedHook(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "shared-hook"
let createOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup:
    - "on-success"
let create = lifecycle.attach(resource, createOptions)
let updateOptions: lifecycle.AttachOptions =
  events:
    - "before.update"
  priority: 0
  wait: true
  cleanup:
    - "on-failure"
let update = lifecycle.attach(resource, updateOptions)
emit create
emit update
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "/ConfigMap/default/shared-hook") ||
		!strings.Contains(err.Error(), `phases "before.create" and "before.update"`) ||
		!strings.Contains(err.Error(), "Cleanup") {
		t.Fatalf("generateFrom() error = %v, want resource-specific Cleanup conflict", err)
	}
}

func TestGenerateRejectsBootstrapAndPreSyncInOneApplication(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let bootstrapResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "bootstrap"
let bootstrapResourceOptions: lifecycle.AttachOptions =
  events:
    - "bootstrap"
  priority: 0
  wait: true
  cleanup: []
let bootstrap = lifecycle.attach(bootstrapResource, bootstrapResourceOptions)
let hookResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "pre-sync"
let hookResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup: []
let hook = lifecycle.attach(hookResource, hookResourceOptions)
emit bootstrap
emit hook
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "cannot run before PreSync hooks") {
		t.Fatalf("generateFrom() error = %v, want Bootstrap and PreSync ordering diagnostic", err)
	}
}

func TestGenerateRejectsUnsupportedLifecycleWaitSemantics(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "pre-sync"
let createOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: false
  cleanup: []
let hook = lifecycle.attach(resource, createOptions)
emit hook
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "wait=false") {
		t.Fatalf("generateFrom() error = %v, want unsupported wait semantics diagnostic", err)
	}
}

func TestGenerateResolvesMonorepoImportsFromProjectRoot(t *testing.T) {
	t.Parallel()

	project := t.TempDir()
	app := filepath.Join(project, "apps", "worker")
	writeProjectFile(t, project, ".git/HEAD", "ref: refs/heads/main")
	writeProjectFile(t, project, "mcl.toml", "")
	writeProjectFile(t, project, "cluster.mcl", `export let clusterName = "monorepo-worker"
`)
	writeProjectFile(t, project, "apps/worker/main.mcl", `import "../../cluster.mcl" as cluster
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: cluster.clusterName
emit resource
`)

	var output bytes.Buffer
	if err := generateFrom(t.Context(), app, "[]", &output); err != nil {
		t.Fatalf("generateFrom() error = %v", err)
	}
	if !strings.Contains(output.String(), "name: monorepo-worker") {
		t.Fatalf("generated manifests do not include the project-root import:\n%s", output.String())
	}
}

func TestGenerateMapsHelmHooksToArgoCDHooks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:helm" as helm

let options =
  kubeVersion: "1.36.0"
  apiVersions:
    - "apps/v1"
  releaseName: "sample"
  namespace: "default"
let resources = helm.render("chart", options)
emit resources
`)
	writeProjectFile(t, root, "chart/Chart.yaml", "apiVersion: v2\nname: sample\nversion: 0.1.0\n")
	writeProjectFile(t, root, "chart/templates/migration.yaml", `apiVersion: batch/v1
kind: Job
metadata:
  name: {{ .Release.Name }}-migration
  annotations:
    helm.sh/hook: pre-install,pre-upgrade
    helm.sh/hook-weight: "-2"
    helm.sh/hook-delete-policy: before-hook-creation,hook-succeeded
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migration
          image: busybox:1.37.0
          command: ["sh", "-c", "echo migrate"]
`)
	writeProjectFile(t, root, "chart/templates/configmap.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
`)

	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatalf("generateFrom() error = %v", err)
	}
	manifest := output.String()
	for _, expected := range []string{
		"argocd.argoproj.io/hook: PreSync",
		"argocd.argoproj.io/hook-delete-policy: BeforeHookCreation,HookSucceeded",
		"argocd.argoproj.io/sync-wave: \"-2\"",
		"name: sample-migration",
		"name: sample",
	} {
		if !strings.Contains(manifest, expected) {
			t.Errorf("generated manifests do not contain %q:\n%s", expected, manifest)
		}
	}
	if strings.Contains(manifest, "helm.sh/hook:") {
		t.Fatalf("generated manifests retain Helm hook annotations:\n%s", manifest)
	}
}

func TestGenerateRejectsLifecycleIdentityChangingBetweenOperations(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle
import "std:helm" as helm

let options =
  kubeVersion: "1.36.0"
  apiVersions:
    - "batch/v1"
  releaseName: "sample"
  namespace: "default"
let resources = helm.render("chart", options)
let resource = resources[0]
let identified = lifecycle.withIdentity(resource, "migration")
emit identified
`)
	writeProjectFile(t, root, "chart/Chart.yaml", "apiVersion: v2\nname: sample\nversion: 0.1.0\n")
	writeProjectFile(t, root, "chart/templates/migration.yaml", `apiVersion: batch/v1
kind: Job
metadata:
  name: {{ if .Release.IsInstall }}sample-migration{{ else }}sample-upgrade{{ end }}
  annotations:
    helm.sh/hook: pre-install,pre-upgrade
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migration
          image: busybox:1.37.0
`)

	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil ||
		!strings.Contains(err.Error(), "MCL update phase before.update") ||
		!strings.Contains(err.Error(), "MCL lifecycle identity") ||
		!strings.Contains(err.Error(), "sample-migration") ||
		!strings.Contains(err.Error(), "sample-upgrade") {
		t.Fatalf("generateFrom() error = %v, want operation-specific lifecycle identity conflict", err)
	}
}

func TestListInputFilesIncludesMCLAndParameterInputs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "mcl.toml", "")
	writeProjectFile(t, root, "apps/worker/main.mcl", `import "../../cluster.mcl" as cluster
import "./cluster-link.mcl" as linked
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: cluster.name
  data:
    value: linked.name
emit resource
`)
	writeProjectFile(t, root, "cluster.mcl", `export let name = "worker"
`)
	if err := os.Symlink("../../cluster.mcl", filepath.Join(root, "apps/worker/cluster-link.mcl")); err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, root, "apps/worker/params-data.json", `{}`)
	if err := os.Symlink("params-data.json", filepath.Join(root, "apps/worker/params.json")); err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, root, "apps/worker/config/params.json", `{}`)
	if err := os.Symlink("config", filepath.Join(root, "apps/worker/settings")); err != nil {
		t.Fatal(err)
	}
	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{Input: mcl.FileInput{Path: filepath.Join(root, "apps/worker/main.mcl")}}); err != nil {
		t.Fatalf("create MCL lockfile fixture: %v", err)
	}
	var output bytes.Buffer
	parameters := `[{"name":"parameter-files","array":["params.json","settings/params.json"]}]`
	if err := listInputFilesFrom(t.Context(), filepath.Join(root, "apps/worker"), parameters, "apps/worker", &output); err != nil {
		t.Fatalf("listInputFilesFrom() error = %v", err)
	}
	const want = "../../cluster.mcl;../../mcl.lock;../../mcl.toml;cluster-link.mcl;config/params.json;main.mcl;params-data.json;params.json;settings;settings/params.json\n"
	if output.String() != want {
		t.Fatalf("inputs = %q, want %q", output.String(), want)
	}
}

func TestListInputFilesIncludesSymlinkedSchemaAndTarget(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	source := filepath.Join(root, "apps", "worker")
	writeProjectFile(t, root, "mcl.toml", "")
	writeProjectFile(t, root, "apps/worker/main.mcl", `type Resource = schema("./schema.json")
let resource: Resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "worker"
emit resource
`)
	writeProjectFile(t, root, "apps/worker/schemas/resource.json", `{"type":"object"}`)
	if err := os.Symlink("schemas/resource.json", filepath.Join(source, "schema.json")); err != nil {
		t.Fatal(err)
	}
	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{Input: mcl.FileInput{Path: filepath.Join(source, "main.mcl")}}); err != nil {
		t.Fatalf("create MCL lockfile fixture: %v", err)
	}

	var output bytes.Buffer
	if err := listInputFilesFrom(t.Context(), source, "[]", "apps/worker", &output); err != nil {
		t.Fatalf("listInputFilesFrom() error = %v", err)
	}
	const want = "../../mcl.lock;../../mcl.toml;main.mcl;schema.json;schemas/resource.json\n"
	if output.String() != want {
		t.Fatalf("inputs = %q, want %q", output.String(), want)
	}
}

func TestListInputFilesNormalizesParameterPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", "let resource =\n  apiVersion: \"v1\"\n  kind: \"ConfigMap\"\n  metadata:\n    name: \"worker\"\nemit resource\n")
	writeProjectFile(t, root, "params.json", "{}")
	var output bytes.Buffer
	parameters := `[{"name":"parameter-files","array":["./params.json"]}]`
	if err := listInputFilesFrom(t.Context(), root, parameters, ".", &output); err != nil {
		t.Fatalf("listInputFilesFrom() error = %v", err)
	}
	inputs := strings.Split(strings.TrimSpace(output.String()), ";")
	if slices.Contains(inputs, "./params.json") || !slices.Contains(inputs, "params.json") {
		t.Fatalf("input paths = %q, want canonical params.json", inputs)
	}
}

func TestListInputFilesRejectsPathsContainingSeparator(t *testing.T) {
	t.Parallel()

	t.Run("MCL input", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `import "./module;data.mcl" as data
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: data.name
emit resource
`)
		writeProjectFile(t, root, "module;data.mcl", `export let name = "worker"
`)
		assertInputPathSeparatorRejected(t, root, "[]")
	})

	t.Run("parameter file", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "worker"
emit resource
`)
		writeProjectFile(t, root, "params;data.json", `{}
`)
		assertInputPathSeparatorRejected(t, root, `[{"name":"parameter-files","array":["params;data.json"]}]`)
	})

	t.Run("parameter symlink target", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "worker"
emit resource
`)
		writeProjectFile(t, root, "params;data.json", `{}
`)
		if err := os.Symlink("params;data.json", filepath.Join(root, "params.json")); err != nil {
			t.Fatal(err)
		}
		assertInputPathSeparatorRejected(t, root, `[{"name":"parameter-files","array":["params.json"]}]`)
	})
}

func assertInputPathSeparatorRejected(t *testing.T, root, parameters string) {
	t.Helper()

	var output bytes.Buffer
	err := listInputFilesFrom(t.Context(), root, parameters, ".", &output)
	if err == nil || !strings.Contains(err.Error(), "contains the reserved path separator") {
		t.Fatalf("listInputFilesFrom() error = %v, want path separator diagnostic", err)
	}
	if output.Len() != 0 {
		t.Fatalf("listInputFilesFrom() wrote an ambiguous path list before failing: %q", output.String())
	}
}

func TestGenerateRejectsCreateUpdateManifestDrift(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:helm" as helm

let options =
  kubeVersion: "1.36.0"
  apiVersions:
    - "v1"
  releaseName: "sample"
let resources = helm.render("chart", options)
emit resources
`)
	writeProjectFile(t, root, "chart/Chart.yaml", "apiVersion: v2\nname: sample\nversion: 0.1.0\n")
	writeProjectFile(t, root, "chart/templates/configmap.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: sample
data:
  operation: {{ if .Release.IsInstall }}create{{ else }}update{{ end }}
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "render conflicting contents") {
		t.Fatalf("generateFrom() error = %v, want operation drift error", err)
	}
}

func TestGenerateRequiresExplicitEmptyOutputOptIn(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", "let unused = 1\n")
	if err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{}); err == nil {
		t.Fatal("generateFrom() accepted empty output without opt-in")
	}
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, `[{"name":"allow-empty","string":"true"}]`, &output); err != nil {
		t.Fatalf("generateFrom() rejected explicitly allowed empty output: %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("allowed empty output contains %q", output.String())
	}
}

func TestGenerateIsDeterministic(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `let first =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "first"
  data:
    value: "stable"
let second =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "second"
  data:
    value: "stable"
emit second
emit first
`)

	var first, second bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &first); err != nil {
		t.Fatalf("first generateFrom() error = %v", err)
	}
	if err := generateFrom(t.Context(), root, "[]", &second); err != nil {
		t.Fatalf("second generateFrom() error = %v", err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatalf("generateFrom() output changed for identical input:\nfirst:\n%s\nsecond:\n%s", first.String(), second.String())
	}
}

func TestGenerateConcurrentProjectsShareCache(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "mcl-cache")
	t.Setenv("MCL_CACHE_DIRECTORY", cache)

	const projectCount = 8
	roots := make([]string, projectCount)
	for index := range roots {
		roots[index] = t.TempDir()
		writeProjectFile(t, roots[index], "main.mcl", `let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "concurrent"
emit resource
`)
	}

	errors := make(chan error, projectCount)
	var workers sync.WaitGroup
	for _, root := range roots {
		workers.Go(func() {
			var output bytes.Buffer
			if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
				errors <- err

				return
			}
			if !strings.Contains(output.String(), "name: concurrent") {
				errors <- fmt.Errorf("generateFrom() output is missing the ConfigMap: %s", output.String())
			}
		})
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
}

func TestGenerateCanceledContextDoesNotWritePartialManifest(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "canceled"
emit resource
`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var output bytes.Buffer
	if err := generateFrom(ctx, root, "[]", &output); err == nil {
		t.Fatal("generateFrom() accepted a canceled Context")
	}
	if output.Len() != 0 {
		t.Fatalf("generateFrom() wrote partial output after cancellation: %s", output.String())
	}
}

func TestGenerateMapsDeleteHooksAndOptionalVerification(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let beforeDeleteResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "before-delete"
let afterDeleteResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "after-delete"
let verifyResource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "verify"
let beforeDeleteResourceOptions: lifecycle.AttachOptions =
  events:
    - "before.delete"
  priority: 1
  wait: true
  cleanup: []
let beforeDelete = lifecycle.attach(beforeDeleteResource, beforeDeleteResourceOptions)
let afterDeleteResourceOptions: lifecycle.AttachOptions =
  events:
    - "after.delete"
  priority: 2
  wait: true
  cleanup: []
let afterDelete = lifecycle.attach(afterDeleteResource, afterDeleteResourceOptions)
let verifyResourceOptions: lifecycle.AttachOptions =
  events:
    - "verify"
  priority: 3
  wait: true
  cleanup: []
let verify = lifecycle.attach(verifyResource, verifyResourceOptions)
emit beforeDelete
emit afterDelete
emit verify
`)
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, "[]", &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "argocd.argoproj.io/hook: PreDelete") || !strings.Contains(output.String(), "argocd.argoproj.io/hook: PostDelete") || strings.Contains(output.String(), "name: verify") {
		t.Fatalf("default delete/verify lifecycle output is incorrect:\n%s", output.String())
	}
	output.Reset()
	if err := generateFrom(t.Context(), root, `[{"name":"include-verify","string":"true"}]`, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "argocd.argoproj.io/hook: PostSync") || !strings.Contains(output.String(), "name: verify") {
		t.Fatalf("enabled verify lifecycle output is incorrect:\n%s", output.String())
	}
}

func TestDecodeResourcePreservesLargeIntegers(t *testing.T) {
	t.Parallel()

	const value = "9223372036854775807"
	resource, err := decodeResource([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"integer"},"data":{"value":` + value + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), value) {
		t.Fatalf("encoded resource lost integer precision: %s", encoded)
	}
}

func TestDecodeResourcePreservesDecimalPrecision(t *testing.T) {
	t.Parallel()

	const value = "0.1234567890123456789"
	resource, err := decodeResource([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"decimal"},"data":{"value":` + value + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(withExactNumbers(resource))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), value) {
		t.Fatalf("encoded resource lost decimal precision: %s", encoded)
	}
	different, err := decodeResource([]byte(`{"value":0.1234567890123456788}`))
	if err != nil {
		t.Fatal(err)
	}
	original, err := decodeResource([]byte(`{"value":0.1234567890123456789}`))
	if err != nil {
		t.Fatal(err)
	}
	if equalResourceValues(original, different) {
		t.Fatal("distinct decimals compare equal")
	}
}

func TestDecodeResourcePreservesJSONNumberLexemesAndStringTypes(t *testing.T) {
	t.Parallel()

	resource, err := decodeResource([]byte(`{"values":[1e+3,18446744073709551616,0.1234567890123456789,"001","true","null",null]}`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(withExactNumbers(resource))
	if err != nil {
		t.Fatal(err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	values := document.Content[0].Content[1].Content
	want := []struct {
		value string
		tag   string
	}{
		{"1e+3", "!!float"},
		{"18446744073709551616", "!!int"},
		{"0.1234567890123456789", "!!float"},
		{"001", "!!str"},
		{"true", "!!str"},
		{"null", "!!str"},
		{"null", "!!null"},
	}
	if len(values) != len(want) {
		t.Fatalf("encoded values = %d, want %d:\n%s", len(values), len(want), encoded)
	}
	for index, expected := range want {
		if values[index].Value != expected.value || values[index].Tag != expected.tag {
			t.Errorf("value %d = (%q, %q), want (%q, %q)", index, values[index].Value, values[index].Tag, expected.value, expected.tag)
		}
	}
}

func TestEqualResourceValuesUsesMCLNumericSemantics(t *testing.T) {
	t.Parallel()

	decode := func(value string) map[string]any {
		t.Helper()
		resource, err := decodeResource([]byte(`{"value":` + value + `}`))
		if err != nil {
			t.Fatal(err)
		}

		return resource
	}
	tests := []struct {
		left, right string
		equal       bool
	}{
		{"1", "1.0", false},
		{"1.0", "1.00", true},
		{"1e0", "1.0", true},
		{"0.1", "0.1001", false},
	}
	for _, test := range tests {
		if equal := equalResourceValues(decode(test.left), decode(test.right)); equal != test.equal {
			t.Errorf("equalResourceValues(%s, %s) = %t, want %t", test.left, test.right, equal, test.equal)
		}
	}
}

func TestDecodeResourceRejectsNull(t *testing.T) {
	t.Parallel()

	if _, err := decodeResource([]byte("null")); err == nil {
		t.Fatal("decodeResource accepted a null artifact")
	}
}

func TestGenerateRespectsIgnoreRollbackHooksParameter(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:helm" as helm

let options =
  kubeVersion: "1.36.0"
  apiVersions:
    - "batch/v1"
    - "v1"
  releaseName: "sample"
  namespace: "default"
let resources = helm.render("chart", options)
emit resources
`)
	writeProjectFile(t, root, "chart/Chart.yaml", "apiVersion: v2\nname: sample\nversion: 0.1.0\n")
	writeProjectFile(t, root, "chart/templates/rollback-only.yaml", `apiVersion: batch/v1
kind: Job
metadata:
  name: {{ .Release.Name }}-rollback-only
  annotations:
    helm.sh/hook: pre-rollback,post-rollback
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: rollback
          image: busybox:1.37.0
`)
	writeProjectFile(t, root, "chart/templates/shared-hook.yaml", `apiVersion: batch/v1
kind: Job
metadata:
  name: {{ .Release.Name }}-install-or-rollback
  annotations:
    helm.sh/hook: pre-install,pre-rollback
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: hook
          image: busybox:1.37.0
`)
	writeProjectFile(t, root, "chart/templates/configmap.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
`)

	if err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "before.rollback") {
		t.Fatalf("generateFrom() without ignore-rollback-hooks error = %v, want rollback rejection", err)
	}

	const params = `[{"name":"ignore-rollback-hooks","string":"true"}]`
	var output bytes.Buffer
	if err := generateFrom(t.Context(), root, params, &output); err != nil {
		t.Fatalf("generateFrom() with ignore-rollback-hooks=true error = %v", err)
	}
	manifest := output.String()
	if strings.Contains(manifest, "sample-rollback-only") {
		t.Fatalf("rollback-only hook was emitted when ignore-rollback-hooks=true:\n%s", manifest)
	}
	if !strings.Contains(manifest, "sample-install-or-rollback") || !strings.Contains(manifest, "argocd.argoproj.io/hook: PreSync") {
		t.Fatalf("pre-install,pre-rollback hook was not emitted as PreSync:\n%s", manifest)
	}
	if !strings.Contains(manifest, "name: sample") {
		t.Fatalf("regular ConfigMap missing from output:\n%s", manifest)
	}

	var inputs bytes.Buffer
	if err := listInputFilesFrom(t.Context(), root, params, ".", &inputs); err != nil {
		t.Fatalf("listInputFilesFrom() with ignore-rollback-hooks=true error = %v", err)
	}
	if !strings.Contains(inputs.String(), "main.mcl") {
		t.Fatalf("unexpected inputs output: %q", inputs.String())
	}
}

func TestGenerateEnforcesCompositeOutputBudget(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let createHook =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "create-hook"
  data:
    payload: "`+strings.Repeat("a", 120)+`"
let updateHook =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "update-hook"
  data:
    payload: "`+strings.Repeat("b", 120)+`"
let createHookOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
  priority: 0
  wait: true
  cleanup: []
let updateHookOptions: lifecycle.AttachOptions =
  events:
    - "before.update"
  priority: 0
  wait: true
  cleanup: []
emit lifecycle.attach(createHook, createHookOptions)
emit lifecycle.attach(updateHook, updateHookOptions)
`)

	var full bytes.Buffer
	if err := generateFromWithOutputLimit(t.Context(), root, "[]", "", 2048, &full); err != nil {
		t.Fatalf("generateFromWithOutputLimit(2048) error = %v", err)
	}
	exactSize := int64(full.Len())

	var exact bytes.Buffer
	if err := generateFromWithOutputLimit(t.Context(), root, "[]", "", exactSize, &exact); err != nil {
		t.Fatalf("generateFromWithOutputLimit(exact=%d) error = %v", exactSize, err)
	}
	if !bytes.Equal(exact.Bytes(), full.Bytes()) {
		t.Fatal("exact-budget output differed from full output")
	}

	var partial bytes.Buffer
	err := generateFromWithOutputLimit(t.Context(), root, "[]", "", exactSize-1, &partial)
	if !errors.Is(err, errOutputLimitExceeded) {
		t.Fatalf("generateFromWithOutputLimit(exact-1) error = %v, want errOutputLimitExceeded", err)
	}
	if partial.Len() != 0 {
		t.Fatalf("generateFromWithOutputLimit wrote %d partial bytes on error", partial.Len())
	}
}

func writeProjectFile(t *testing.T, root, name, contents string) {
	t.Helper()
	project, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := project.Close(); err != nil {
			t.Error(err)
		}
	}()

	if err := project.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := project.WriteFile(name, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestListInputFilesRespectsRepositoryBoundary(t *testing.T) {
	t.Parallel()

	const app = "apps/worker"
	for _, test := range []struct {
		name, source, marker, wantError string
	}{
		{name: "explicit", source: app},
		{name: "git directory", marker: ".git/HEAD"},
		{name: "git worktree", marker: ".git"},
		{name: "no root", wantError: "ARGOCD_APP_SOURCE_PATH=apps/worker"},
		{name: "nested repository", marker: "apps/.git/HEAD", wantError: "escapes the Git repository"},
		{name: "explicit takes precedence", source: ".", marker: ".git/HEAD", wantError: "escapes the Git repository"},
		{name: "invalid source", source: "../worker", wantError: "repository-relative"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if test.marker != "" {
				writeProjectFile(t, root, test.marker, "gitdir: ../worktrees/worker\n")
			}
			writeProjectFile(t, root, "mcl.toml", "")
			writeProjectFile(t, root, "cluster.mcl", `export let name = "worker"`)
			writeProjectFile(t, root, app+"/main.mcl", `import "../../cluster.mcl" as cluster
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: cluster.name
emit resource
`)
			var output bytes.Buffer
			err := listInputFilesFrom(t.Context(), filepath.Join(root, app), "[]", test.source, &output)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) || output.Len() != 0 {
					t.Fatalf("inputs = %q, %v; want no output and error containing %q", output.String(), err, test.wantError)
				}

				return
			}
			if err != nil || output.String() != "../../cluster.mcl;../../mcl.toml;main.mcl\n" {
				t.Fatalf("inputs = %q, %v", output.String(), err)
			}
		})
	}
}

func TestGenerateHelmOperationModesAndPlainReuse(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "mcl.toml", "")
	writeProjectFile(t, root, "plain/main.mcl", `import "std:lifecycle" as lifecycle

let hook =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "plain-hook"

let hookOptions: lifecycle.AttachOptions =
  events:
    - "before.create"
    - "after.delete"
  priority: 0
  wait: true
  cleanup: []

emit resource "v1/ConfigMap":
  metadata:
    name: "plain-cm"

emit lifecycle.attach(hook, hookOptions)
`)
	var plainOut bytes.Buffer
	if err := generateFromWithOutputLimit(t.Context(), filepath.Join(root, "plain"), "[]", "plain", defaultMaxOutputBytes, &plainOut); err != nil {
		t.Fatalf("plain generate failed: %v", err)
	}
	if !strings.Contains(plainOut.String(), "PostDelete,PreSync") {
		t.Fatalf("plain output missing expected lifecycle hooks:\n%s", plainOut.String())
	}

	writeProjectFile(t, root, "helm/chart/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 0.1.0\n")
	writeProjectFile(t, root, "helm/chart/templates/cm.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
  {{- if .Release.IsInstall }}
  annotations:
    mode: install
  {{- else if .Release.IsUpgrade }}
  annotations:
    mode: upgrade
  {{- end }}
`)
	writeProjectFile(t, root, "helm/main.mcl", `import "std:helm" as helm

emit each helm.render("./chart", {
  releaseName: "demo",
  namespace: "default",
  kubeVersion: "v1.35.10",
  apiVersions: [],
},)
`)
	var helmOut bytes.Buffer
	err := generateFromWithOutputLimit(t.Context(), filepath.Join(root, "helm"), "[]", "helm", defaultMaxOutputBytes, &helmOut)
	if err == nil || !strings.Contains(err.Error(), "conflicting contents") {
		t.Fatalf("expected conflicting contents across install/upgrade, got: %v", err)
	}
}
