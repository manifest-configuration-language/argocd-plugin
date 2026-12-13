package plugin

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"go.yaml.in/yaml/v3"
)

func TestProjectClusterMatchesLockedSDKBundle(t *testing.T) {
	t.Parallel()

	project := t.TempDir()
	app := filepath.Join(project, "apps", "worker")
	// Argo CD can send only the project directory, without a Git worktree.
	const sourcePath = "k8s/apps/worker"
	writeProjectFile(t, project, "mcl.toml", `[project]
kind = "kubernetes"

[[project.entries]]
glob = "apps/*/main.mcl"
inventory = "app.json"
variants_path = "clusters"
variant_parameter = "cluster"
namespace_path = "namespace"
`)
	writeProjectFile(t, project, "apps/worker/app.json", `{"namespace":"sample","clusters":{"east":{"location":"Tokyo"},"west":{"location":"Osaka"}}}`)
	writeProjectFile(t, project, "apps/worker/main.mcl", `param cluster: String
param location: String

include "./worker.mcl" with:
  cluster: cluster
  location: location
`)
	writeProjectFile(t, project, "apps/worker/worker.mcl", `param cluster: String
param location: String

emit resource "v1/ConfigMap":
  metadata:
    name: cluster
    namespace: "sample"
  data:
    location: location
`)
	if err := mcl.UpdateProject(t.Context(), mcl.ProjectRequest{Directory: project}); err != nil {
		t.Fatal(err)
	}
	results, err := mcl.EvaluateProject(t.Context(), mcl.ProjectRequest{Directory: project, Variant: "west"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one west target, got %d", len(results))
	}
	sdk, err := mcl.Render(results[0].Bundle)
	if err != nil {
		t.Fatal(err)
	}
	// A different application and its inventory must not be evaluated or parsed.
	writeProjectFile(t, project, "apps/unrelated/main.mcl", "not valid MCL\n")
	writeProjectFile(t, project, "apps/unrelated/app.json", "not valid JSON")
	const selected = `[{"name":"cluster","string":"west"}]`
	generate := func(parameters string, output *bytes.Buffer) error {
		return generateFromWithOutputLimit(t.Context(), app, parameters, sourcePath, defaultMaxOutputBytes, output)
	}
	var rendered bytes.Buffer
	if err := generate(selected, &rendered); err != nil {
		t.Fatal(err)
	}
	var fromSDK, fromPlugin map[string]any
	if err := yaml.Unmarshal(sdk, &fromSDK); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(rendered.Bytes(), &fromPlugin); err != nil {
		t.Fatal(err)
	}
	if !equalResourceValues(fromSDK, fromPlugin) || !strings.Contains(rendered.String(), "Osaka") {
		t.Fatalf("plugin = %s, SDK = %s", rendered.String(), sdk)
	}
	var tracked bytes.Buffer
	if err := listInputFilesFrom(t.Context(), app, selected, sourcePath, &tracked); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"app.json", "../../mcl.toml", "../../mcl.lock", "main.mcl", "worker.mcl"} {
		if !slices.Contains(strings.Split(strings.TrimSpace(tracked.String()), ";"), required) {
			t.Fatalf("missing %q in inputs %s", required, tracked.String())
		}
	}
	for _, invalid := range []string{
		"[]", `[{"name":"cluster","string":"missing"}]`, `[{"name":"parameters","string":"{\"cluster\":1}"}]`,
		`[{"name":"parameters","string":"{\"cluster\":\"east\",\"location\":\"Osaka\"}"}]`,
	} {
		var output bytes.Buffer
		if err := generate(invalid, &output); err == nil || output.Len() != 0 {
			t.Fatalf("invalid cluster selection %s returned %q, %v", invalid, output.String(), err)
		}
	}

	lockPath := filepath.Join(project, "mcl.lock")
	lock, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	old := bytes.Replace(lock, fmt.Appendf(nil, `"version": %d`, mcl.LockFormatVersion), []byte(`"version": 0`), 1)
	writeProjectFile(t, project, "mcl.lock", string(old))
	rendered.Reset()
	if err := generate(selected, &rendered); err == nil || !strings.Contains(err.Error(), "mcl update --all") || rendered.Len() != 0 {
		t.Fatalf("incompatible lock rendered %s, %v", rendered.String(), err)
	}
}

func TestGenerateRejectsOutOfRepositoryProjectBeforeReadingIt(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()
	writeProjectFile(t, outside, "mcl.toml", "invalid TOML")
	writeProjectFile(t, outside, "repo/.git/HEAD", "ref: refs/heads/main")
	writeProjectFile(t, outside, "repo/app/main.mcl", "emit {}")
	var output bytes.Buffer
	err := generateFrom(t.Context(), filepath.Join(outside, "repo", "app"), "[]", &output)
	if err == nil || !strings.Contains(err.Error(), "escapes the Git repository") || output.Len() > 0 {
		t.Fatalf("outside configuration returned %q, %v", output.String(), err)
	}
}
