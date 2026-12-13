package plugin

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestGenerateValidatesGeneratedNamesByArgoPhase(t *testing.T) {
	t.Parallel()

	const (
		before = `"before.create"`
		update = `"before.update"`
		after  = `"after.create"`
	)
	for _, test := range []struct {
		name, eventsA, eventsB, namespace, params, collision string
	}{
		{name: "same phase despite distinct waves", eventsA: before, eventsB: update, collision: preSyncHook},
		{name: "partial overlap", eventsA: before + "\n    - " + after, eventsB: update, collision: preSyncHook},
		{name: "separate namespaces", eventsA: before, eventsB: update, namespace: "other"},
		{name: "disabled verify", eventsA: after, eventsB: `"verify"`},
		{name: "verify joins PostSync", eventsA: after, eventsB: `"verify"`, params: `[{"name":"include-verify","string":"true"}]`, collision: "PostSync"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			namespace := test.namespace
			if namespace == "" {
				namespace = "default"
			}
			writeProjectFile(t, root, "main.mcl", fmt.Sprintf(`import "std:lifecycle" as lifecycle

let first =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "step-"
let second =
  apiVersion: "batch/v1"
  kind: "Job"
  metadata:
    generateName: "step-"
    namespace: %q
let firstOptions: lifecycle.AttachOptions =
  events:
    - %s
  priority: 0
  wait: true
  cleanup: []
let a = lifecycle.withIdentity(lifecycle.attach(first, firstOptions), "step-a")
let secondOptions: lifecycle.AttachOptions =
  events:
    - %s
  priority: 1
  wait: true
  cleanup: []
let b = lifecycle.withIdentity(lifecycle.attach(second, secondOptions), "step-b")
emit a
emit b
`, namespace, test.eventsA, test.eventsB))
			var output bytes.Buffer
			err := generateFrom(t.Context(), root, test.params, &output)
			if test.collision == "" {
				if err != nil || output.Len() == 0 {
					t.Fatalf("generate = %q, %v", output.String(), err)
				}

				return
			}
			assertGenerationFailure(t, err, &output, "step-a", "step-b", test.collision)
		})
	}
}

func TestGenerateChecksMainMembership(t *testing.T) {
	t.Parallel()

	const (
		onlyInstall = `{{ if .Release.IsInstall }}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: installonly
data:
  key: sensitive-value
{{ end }}
`
		common = `apiVersion: v1
kind: ConfigMap
metadata:
  name: common
`
	)
	for _, test := range []struct {
		name, template, wantError string
	}{
		{name: "create only", template: common + onlyInstall, wantError: "create only [/ConfigMap/default/installonly]; update only []"},
		{name: "update only", template: common + strings.ReplaceAll(onlyInstall, "IsInstall", "IsUpgrade"), wantError: "create only []; update only [/ConfigMap/default/installonly]"},
		{name: "empty update", template: onlyInstall, wantError: "create only [/ConfigMap/default/installonly]"},
		{name: "native hook is not a main resource", template: strings.Replace(onlyInstall, "  name: installonly", "  name: installonly\n  annotations:\n    argocd.argoproj.io/hook: PreSync", 1)},
		{name: "rename", template: `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ if .Release.IsInstall }}old{{ else }}new{{ end }}
`, wantError: "create only [/ConfigMap/default/old]; update only [/ConfigMap/default/new]"},
		{name: "normalized destination", template: `apiVersion: v1
kind: ConfigMap
metadata:
  name: example
  {{ if .Release.IsInstall }}namespace: default{{ end }}
`},
	} {
		t.Run(test.name, func(t *testing.T) {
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
			writeProjectFile(t, root, "chart/templates/test.yaml", test.template)
			var output bytes.Buffer
			err := generateFrom(t.Context(), root, `[{"name":"allow-empty","string":"true"}]`, &output)
			if test.wantError == "" {
				if err != nil || strings.Count(output.String(), "kind: ConfigMap") != 1 {
					t.Fatalf("generate = %q, %v", output.String(), err)
				}

				return
			}
			assertGenerationFailure(t, err, &output, test.wantError)
			if strings.Contains(err.Error(), "sensitive-value") {
				t.Fatal("diagnostic includes resource contents")
			}
		})
	}
}

func TestGenerateChecksNativeHooksBeforeBootstrap(t *testing.T) {
	t.Parallel()

	const (
		pre  = `"argocd.argoproj.io/hook": "PreSync"`
		post = `"argocd.argoproj.io/hook": "PostSync"`
		helm = `"helm.sh/hook": "post-install, pre-upgrade"`
	)
	for _, test := range []struct {
		name, bootstrap, other, wantError string
	}{
		{name: "native PreSync", other: pre, wantError: argoHookAnnotation},
		{name: "phase list", other: `"argocd.argoproj.io/hook": "PostSync, PreSync"`, wantError: argoHookAnnotation},
		{name: "Helm before upgrade", other: helm, wantError: helmHookAnnotation},
		{name: "Helm before install", other: `"helm.sh/hook": "pre-install"`, wantError: helmHookAnnotation},
		{name: "bootstrap as native hook", bootstrap: post, other: post, wantError: argoHookAnnotation},
		{name: "bootstrap as Helm hook", bootstrap: helm, other: post, wantError: helmHookAnnotation},
		{name: "native PostSync", other: post},
		{name: "Argo hook takes precedence", other: post + "\n      " + helm},
		{name: "Helm CRD is not a hook", bootstrap: `"helm.sh/hook": "crd-install"`, other: post},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			writeProjectFile(t, root, "main.mcl", fmt.Sprintf(`import "std:lifecycle" as lifecycle

let seed =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "bootstrap"
    annotations:
      "example.com/keep": "yes"
      %s
let seedOptions: lifecycle.AttachOptions =
  events:
    - "bootstrap"
  priority: 0
  wait: true
  cleanup: []
let bootstrap = lifecycle.attach(seed, seedOptions)
let other =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "native"
    annotations:
      "argocd.argoproj.io/sync-wave": "2"
      %s
emit bootstrap
emit other
`, test.bootstrap, test.other))
			var output bytes.Buffer
			err := generateFrom(t.Context(), root, "[]", &output)
			if test.wantError != "" {
				assertGenerationFailure(t, err, &output, "bootstrap", test.wantError)

				return
			}
			if err != nil || !strings.Contains(output.String(), "example.com/keep") || !strings.Contains(output.String(), `argocd.argoproj.io/sync-wave: "2"`) {
				t.Fatalf("generate = %q, %v", output.String(), err)
			}
		})
	}
}

func assertGenerationFailure(t *testing.T, err error, output *bytes.Buffer, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if err == nil || !strings.Contains(err.Error(), fragment) || output.Len() != 0 {
			t.Fatalf("generate = %q, %v; want empty output and error containing %q", output.String(), err, fragment)
		}
	}
}

func TestGenerateKeepsNativeAndMatchingManagedHooks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProjectFile(t, root, "main.mcl", `import "std:lifecycle" as lifecycle

let native =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "native"
    annotations:
      "argocd.argoproj.io/hook": "PreSync"
let managed =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "managed"
    annotations:
      "argocd.argoproj.io/hook": "PreSync"
let options: lifecycle.AttachOptions =
  events:
    - "before.create"
    - "before.update"
  priority: 0
  wait: true
  cleanup: []
emit native
emit lifecycle.attach(managed, options)
`)
	var output bytes.Buffer
	err := generateFrom(t.Context(), root, "[]", &output)
	if err != nil || strings.Count(output.String(), "argocd.argoproj.io/hook: PreSync") != 2 {
		t.Fatalf("generate = %q, %v; want exactly one PreSync per resource", output.String(), err)
	}
}
