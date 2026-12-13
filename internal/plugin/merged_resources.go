package plugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	argoHookAnnotation = "argocd.argoproj.io/hook"
	helmHookAnnotation = "helm.sh/hook"
	preSyncHook        = "PreSync"
)

func (registry lifecycleIdentityRegistry) validateMergedResources(resources map[string]*renderedResource) error {
	type hookName struct{ resource, phase string }
	generated := make(map[hookName]string)
	var createOnly, updateOnly []string
	var bootstrap, preSync, annotation string

	for _, key := range slices.Sorted(maps.Keys(resources)) {
		item := resources[key]
		hook, beforeSync := item.hookAnnotation()
		if hook == "" && item.mainOnCreate != item.mainOnUpdate {
			if item.mainOnCreate {
				createOnly = append(createOnly, item.display)
			} else {
				updateOnly = append(updateOnly, item.display)
			}
		}

		// Within one sync Argo CD appends the same suffix to every prefix in a phase.
		if id := item.generatedID; id != "" {
			for _, phase := range item.hooks {
				name := hookName{registry.resourcesByIdentity[id].key, phase}
				if previous, ok := generated[name]; ok && previous != id {
					return fmt.Errorf("MCL lifecycle identities %q and %q share metadata.generateName for %s in Argo CD phase %s", previous, id, item.display, phase)
				}
				generated[name] = id
			}
		}

		if item.bootstrap {
			if hook != "" {
				return fmt.Errorf("MCL bootstrap resource %s cannot be a hook (annotation %s)", item.display, hook)
			}
			bootstrap = item.display
		}
		if beforeSync {
			preSync, annotation = item.display, hook
		}
	}
	if len(createOnly)+len(updateOnly) != 0 {
		return fmt.Errorf("MCL main resources differ: create only %v; update only %v", createOnly, updateOnly)
	}
	if bootstrap != "" && preSync != "" {
		return fmt.Errorf("MCL bootstrap resources cannot run before PreSync hooks in one Argo CD Application because phases precede waves; put bootstrap resource %s in a separate Application from %s (annotation %s)", bootstrap, preSync, annotation)
	}

	return nil
}

// Argo CD falls back to Helm only if it found no recognized Argo sync hook type.
func (item *renderedResource) hookAnnotation() (key string, beforeSync bool) {
	metadata, _ := item.object["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	argo, hasArgo := annotations[argoHookAnnotation].(string)
	if len(item.hooks) > 0 {
		argo, hasArgo = strings.Join(item.hooks, ","), true
	}
	var recognized bool
	for phase := range strings.SplitSeq(argo, ",") {
		switch strings.TrimSpace(phase) {
		case preSyncHook:
			return argoHookAnnotation, true
		case "Sync", "PostSync", "SyncFail", "Skip":
			recognized = true
		}
	}
	if recognized {
		return argoHookAnnotation, false
	}
	if helm, ok := annotations[helmHookAnnotation].(string); ok && helm != "crd-install" {
		for event := range strings.SplitSeq(helm, ",") {
			switch strings.TrimSpace(event) {
			case "pre-install", "pre-upgrade":
				return helmHookAnnotation, true
			}
		}

		return helmHookAnnotation, false
	}
	if hasArgo {
		return argoHookAnnotation, false
	}

	return "", false
}
