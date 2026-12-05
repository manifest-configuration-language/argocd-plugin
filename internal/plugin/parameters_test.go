package plugin

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadParametersMergesJSONInputsAndRejectsDuplicateKeys(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "params.json"), []byte(`{"replicas":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	values, _, err := readParameters(`[ {"name":"parameter-files","array":["params.json"]}, {"name":"parameters","string":"{\"region\":\"west\"}"} ]`, root)
	if err != nil {
		t.Fatal(err)
	}
	if string(values["replicas"]) != "3" || string(values["region"]) != `"west"` {
		t.Fatalf("unexpected decoded parameters: values=%v", values)
	}
	_, _, err = readParameters(`[ {"name":"parameters","string":"{\"replicas\":2}"}, {"name":"parameter-files","array":["params.json"]} ]`, root)
	if err == nil {
		t.Fatal("readParameters() accepted a duplicate parameter key")
	}
}

func TestReadParametersEnforcesExactAggregateSizeBoundary(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 5)
	for index := range names {
		name := filepath.Join(root, fmt.Sprintf("%c.json", 'a'+index))
		names[index] = filepath.Base(name)
		data := append([]byte("{}"), bytes.Repeat([]byte(" "), maxParameterFileSize-2)...)
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	encode := func(files []string) string {
		encoded, err := json.Marshal([]announcedParameter{{Name: "parameter-files", Array: &files}})
		if err != nil {
			t.Fatal(err)
		}

		return string(encoded)
	}
	if _, _, err := readParameters(encode(names[:4]), root); err != nil {
		t.Fatalf("readParameters() rejected exact aggregate limit: %v", err)
	}
	if _, _, err := readParameters(encode(names), root); err == nil || !strings.Contains(err.Error(), "total limit") {
		t.Fatalf("readParameters() error = %v, want aggregate-limit error", err)
	}
}

func TestReadParametersReadsSymlinkedFileWithinSource(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "params.json"), []byte(`{"region":"west"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config", filepath.Join(root, "settings")); err != nil {
		t.Fatal(err)
	}

	values, _, err := readParameters(`[{"name":"parameter-files","array":["settings/params.json"]}]`, root)
	if err != nil {
		t.Fatal(err)
	}
	if string(values["region"]) != `"west"` {
		t.Fatalf("decoded region = %s, want %q", values["region"], `"west"`)
	}
}

func TestReadParametersRejectsNonRegularAndDuplicateFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "params.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"link-a", "link-b"} {
		if err := os.Symlink("params.json", filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []string{
		`[{"name":"parameter-files","array":["directory"]}]`,
		`[{"name":"parameter-files","array":["./missing.json","missing.json"]}]`,
		`[{"name":"parameter-files","array":["link-a","link-b"]}]`,
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			if _, _, err := readParameters(input, root); err == nil {
				t.Fatalf("readParameters() accepted %s", input)
			}
		})
	}
}

func TestReadParametersTracksIntermediateParameterSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "target"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "target", "params.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(root, "settings")); err != nil {
		t.Fatal(err)
	}

	_, options, err := readParameters(`[{"name":"parameter-files","array":["settings/params.json"]}]`, root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"settings", "settings/params.json", "target/params.json"}; !slices.Equal(options.parameterInputs, want) {
		t.Fatalf("parameter inputs = %v, want %v", options.parameterInputs, want)
	}
}

func TestReadParametersMapsArgoEnvironmentToStringParameters(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	values, _, err := readParametersWithEnvironment("", root, []string{
		"ARGOCD_ENV_cluster=west",
		"ARGOCD_ENV_empty=",
		"ARGOCD_ENV_password=secret=value",
		"ARGOCD_APP_NAME=application",
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(values["cluster"]) != `"west"` || string(values["empty"]) != `""` || string(values["password"]) != `"secret=value"` {
		t.Fatalf("Argo CD environment parameters = %v", values)
	}
	if _, exists := values["ARGOCD_APP_NAME"]; exists {
		t.Fatal("readParametersWithEnvironment() exposed a non-user Argo CD variable")
	}

	_, _, err = readParametersWithEnvironment(`[{"name":"parameters","string":"{\"cluster\":\"east\"}"}]`, root, []string{"ARGOCD_ENV_cluster=west"})
	if err == nil {
		t.Fatal("readParametersWithEnvironment() accepted a duplicate environment parameter")
	}
}

func TestProjectFileRejectsTraversalAndSymlinkEscape(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if _, err := projectFile(root, "../outside"); err == nil {
		t.Fatal("projectFile() accepted path traversal")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.json"), filepath.Join(root, "linked.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := projectFile(root, "linked.json"); err == nil {
		t.Fatal("projectFile() accepted a symlink outside the project")
	}
}

func TestReadParametersRejectsMalformedArgoParameterShapes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`[null]`,
		`[{"name":"parameter-files","string":"params.json"}]`,
		`[{"name":"allow-empty","array":["true"]}]`,
		`[{"name":"entrypoint","string":"custom.mcl"}]`,
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			if _, _, err := readParameters(input, root); err == nil {
				t.Fatalf("readParameters() accepted malformed input %s", input)
			}
		})
	}
}

func TestReadParametersAcceptsNoParameters(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.mcl"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"", "null", "  null  "} {
		values, options, err := readParameters(input, root)
		if err != nil {
			t.Fatalf("readParameters(%q) error = %v", input, err)
		}
		if len(values) != 0 || options.allowEmpty || options.includeVerify || options.kubernetesVersion != "" || len(options.parameterInputs) != 0 {
			t.Fatalf("readParameters(%q) = %v, %+v; want defaults", input, values, options)
		}
	}
}
