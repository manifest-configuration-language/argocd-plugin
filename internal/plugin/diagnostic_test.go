package plugin

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatErrorIncludesRepositoryRelativeSourceLocation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `let greeting = "雪"
let message: String = 1
emit message
`)
	err := generateFrom(t.Context(), root, "[]", &strings.Builder{})
	if err == nil {
		t.Fatal("generateFrom() succeeded with an invalid type")
	}
	formatted := displayError(root, err)
	if !strings.Contains(formatted, "main.mcl:2:") {
		t.Fatalf("formatted diagnostic has no source position: %s", formatted)
	}
	if strings.Contains(formatted, root) {
		t.Fatalf("formatted diagnostic exposes the absolute source directory: %s", formatted)
	}
}

func TestFormatErrorPreservesMonorepoModulePathAndPosition(t *testing.T) {
	t.Parallel()

	project := t.TempDir()
	app := filepath.Join(project, "apps", "worker")
	writeProjectFile(t, project, "mcl.toml", "")
	writeProjectFile(t, project, "shared/base.mcl", `export let prefix = "worker-"
export let invalid: String = 1
`)
	writeProjectFile(t, project, "apps/worker/main.mcl", `import "../../shared/base.mcl" as base
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: base.prefix
emit resource
`)

	err := generateFrom(t.Context(), app, "[]", &strings.Builder{})
	if err == nil {
		t.Fatal("generateFrom() succeeded with an invalid monorepo shared module")
	}
	formatted := displayError(app, err)
	if !strings.Contains(formatted, "shared/base.mcl:2:") {
		t.Fatalf("formatted diagnostic lost monorepo directory or line/column: %s", formatted)
	}
	if strings.Contains(formatted, project) {
		t.Fatalf("formatted diagnostic exposes the absolute project directory: %s", formatted)
	}
}

func TestFormatErrorReportsNestedParameterFileLocationsWithoutLeakingValues(t *testing.T) {
	t.Parallel()

	const secretValue = "super-secret-token-value" // #nosec G101 -- Test fixture verifies parameter values are omitted from diagnostics.

	t.Run("nested invalid value in parameter file", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `type Settings = { replicas: Int, token: String }
param settings: Settings
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "sample"
emit resource
`)
		writeProjectFile(t, root, "config/params.json", `{
  "settings": {
    "replicas": "three",
    "token": "`+secretValue+`"
  }
}
`)
		encoded := `[{"name":"parameter-files","array":["config/params.json"]}]`
		for _, run := range []func() error{
			func() error { return generateFrom(t.Context(), root, encoded, &bytes.Buffer{}) },
			func() error { return listInputFilesFrom(t.Context(), root, encoded, ".", &bytes.Buffer{}) },
		} {
			err := run()
			if err == nil {
				t.Fatal("expected parameter type validation error")
			}
			formatted := displayError(root, err)
			if !strings.Contains(formatted, "config/params.json:3:") {
				t.Fatalf("formatted diagnostic missing nested file line:column: %s", formatted)
			}
			if !strings.Contains(formatted, "source: config/params.json") || !strings.Contains(formatted, "related main.mcl:2:") {
				t.Fatalf("formatted diagnostic missing parameter source or declaration context: %s", formatted)
			}
			if strings.Contains(formatted, secretValue) || strings.Contains(formatted, root) {
				t.Fatalf("formatted diagnostic leaked secret or root path: %s", formatted)
			}
		}
	})

	t.Run("unknown nested key in parameter file", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `type Settings = { replicas: Int }
param settings: Settings
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "sample"
emit resource
`)
		writeProjectFile(t, root, "config/params.json", `{
  "settings": {
    "replicas": 3,
    "unknownKey": "`+secretValue+`"
  }
}
`)
		encoded := `[{"name":"parameter-files","array":["config/params.json"]}]`
		err := generateFrom(t.Context(), root, encoded, &bytes.Buffer{})
		if err == nil {
			t.Fatal("expected unknown nested field error")
		}
		formatted := displayError(root, err)
		if !strings.Contains(formatted, "config/params.json:4:") || !strings.Contains(formatted, "source: config/params.json") {
			t.Fatalf("formatted diagnostic missing unknown nested key location: %s", formatted)
		}
		if strings.Contains(formatted, secretValue) {
			t.Fatalf("formatted diagnostic leaked secret value: %s", formatted)
		}
	})

	t.Run("inline JSON and unknown top-level parameter", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		writeProjectFile(t, root, "main.mcl", `param replicas: Int
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "sample"
emit resource
`)
		err := generateFrom(t.Context(), root, `[{"name":"parameters","string":"{\"replicas\":\"`+secretValue+`\"}"}]`, &bytes.Buffer{})
		if err == nil {
			t.Fatal("expected inline JSON type error")
		}
		formatted := displayError(root, err)
		if !strings.Contains(formatted, "main.mcl:1:") || !strings.Contains(formatted, `source: plugin parameter "parameters"`) {
			t.Fatalf("inline JSON diagnostic missing main.mcl location or logical source: %s", formatted)
		}
		if strings.Contains(formatted, secretValue) || strings.Contains(formatted, ".json") {
			t.Fatalf("inline JSON diagnostic leaked value or fabricated a file path: %s", formatted)
		}

		unknownErr := generateFrom(t.Context(), root, `[{"name":"parameters","string":"{\"replicas\":1,\"extra\":2}"}]`, &bytes.Buffer{})
		if unknownErr == nil || !strings.Contains(unknownErr.Error(), `unknown parameter "extra"`) {
			t.Fatalf("expected unknown parameter rejection, got %v", unknownErr)
		}
	})
}

func TestFormatErrorReportsEnvironmentParameterWithoutLeakingSecret(t *testing.T) {
	const secretValue = "super-secret-env-token" // #nosec G101 -- Test fixture verifies secret env values are omitted from diagnostics.
	t.Setenv("ARGOCD_ENV_count", secretValue)

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `param count: Int
let resource =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "sample"
emit resource
`)
	err := generateFrom(t.Context(), root, "[]", &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected environment parameter type error")
	}
	formatted := displayError(root, err)
	if !strings.Contains(formatted, "main.mcl:1:") || !strings.Contains(formatted, "source: environment variable ARGOCD_ENV_count") {
		t.Fatalf("environment parameter diagnostic missing declaration location or env label: %s", formatted)
	}
	if strings.Contains(formatted, secretValue) || strings.Contains(formatted, ".json") {
		t.Fatalf("environment parameter diagnostic leaked secret or fabricated a file path: %s", formatted)
	}
}
