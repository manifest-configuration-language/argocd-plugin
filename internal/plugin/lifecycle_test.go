package plugin

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

const (
	annotationsKey       = "annotations"
	cleanupBeforeNextRun = "before-next-run"
	cleanupOnSuccess     = "on-success"
	metadataKey          = "metadata"
)

func TestApplyLifecycle(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		item     renderedResource
		wantHook string
		wantWave string
		wantErr  string
	}{
		{
			name: "sync hook and cleanup",
			item: renderedResource{
				object:  map[string]any{metadataKey: map[string]any{"name": "job"}},
				hooks:   []string{preSyncHook},
				cleanup: []string{cleanupBeforeNextRun, cleanupOnSuccess},
				wave:    -2,
				waveSet: true,
			},
			wantHook: preSyncHook,
			wantWave: "-2",
		},
		{
			name: "equivalent existing annotations",
			item: renderedResource{
				object: map[string]any{metadataKey: map[string]any{
					"name": "job",
					annotationsKey: map[string]any{
						"argocd.argoproj.io/hook":               preSyncHook,
						"argocd.argoproj.io/hook-delete-policy": "HookSucceeded,BeforeHookCreation",
					},
				}},
				hooks:   []string{preSyncHook},
				cleanup: []string{cleanupBeforeNextRun, cleanupOnSuccess},
			},
			wantHook: preSyncHook,
		},
		{
			name:     "multiple hook phases",
			item:     renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "job"}}, hooks: []string{"PostSync", preSyncHook}},
			wantHook: "PostSync,PreSync",
		},
		{
			name: "annotation conflict",
			item: renderedResource{
				object: map[string]any{metadataKey: map[string]any{
					"name":         "job",
					annotationsKey: map[string]any{"argocd.argoproj.io/hook": "Sync"},
				}},
				hooks: []string{preSyncHook},
			},
			wantErr: "conflicts",
		},
		{
			name:    "regular resource cannot be hook",
			item:    renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "job"}}, hooks: []string{preSyncHook}, regular: true},
			wantErr: "both a regular resource",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := applyLifecycle(&test.item)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("applyLifecycle() error = %v, want substring %q", err, test.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatal(err)
			}
			metadata := test.item.object["metadata"].(map[string]any)
			annotations, _ := metadata["annotations"].(map[string]any)
			if got := annotations["argocd.argoproj.io/hook"]; got != test.wantHook {
				t.Errorf("hook annotation = %v, want %q", got, test.wantHook)
			}
			if test.wantWave != "" {
				if got := annotations["argocd.argoproj.io/sync-wave"]; got != test.wantWave {
					t.Errorf("wave annotation = %v, want %q", got, test.wantWave)
				}
			}
		})
	}
}

func TestAssignLifecycleRejectsConflictingPriorityForSharedArgoHookPhase(t *testing.T) {
	t.Parallel()

	item := &renderedResource{}
	if err := assignLifecycle(item, beforeCreate, mcl.Lifecycle{Events: []string{beforeCreate}, Priority: 1, Wait: true}); err != nil {
		t.Fatal(err)
	}
	err := assignLifecycle(item, beforeUpdate, mcl.Lifecycle{Events: []string{beforeUpdate}, Priority: 2, Wait: true})
	if err == nil || !strings.Contains(err.Error(), "conflicting sync waves") {
		t.Fatalf("assignLifecycle() error = %v, want conflicting sync waves", err)
	}
}

func TestAssignLifecycleRequiresMatchingCleanupPolicies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		first   []string
		second  []string
		wantErr bool
	}{
		{name: "same set in different order", first: []string{cleanupOnSuccess, cleanupBeforeNextRun}, second: []string{cleanupBeforeNextRun, cleanupOnSuccess}},
		{name: "different policy", first: []string{cleanupOnSuccess}, second: []string{"on-failure"}, wantErr: true},
		{name: "empty and nonempty", first: []string{}, second: []string{cleanupOnSuccess}, wantErr: true},
		{name: "before next run and another policy", first: []string{cleanupBeforeNextRun}, second: []string{cleanupOnSuccess}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			item := &renderedResource{}
			if err := assignLifecycle(item, beforeCreate, mcl.Lifecycle{Events: []string{beforeCreate}, Cleanup: test.first, Wait: true}); err != nil {
				t.Fatal(err)
			}
			err := assignLifecycle(item, beforeUpdate, mcl.Lifecycle{Events: []string{beforeUpdate}, Cleanup: test.second, Wait: true})
			if test.wantErr {
				if err == nil || !strings.Contains(err.Error(), `phases "before.create" and "before.update"`) || !strings.Contains(err.Error(), "Cleanup") {
					t.Fatalf("assignLifecycle() error = %v, want phase-specific Cleanup conflict", err)
				}

				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(item.cleanup, []string{cleanupBeforeNextRun, cleanupOnSuccess}) {
				t.Fatalf("validated Cleanup = %v, want normalized set", item.cleanup)
			}
		})
	}
}

func TestAssignLifecycleCleanupIsIndependentForDistinctResources(t *testing.T) {
	t.Parallel()

	first := &renderedResource{}
	second := &renderedResource{}
	if err := assignLifecycle(first, beforeCreate, mcl.Lifecycle{Events: []string{beforeCreate}, Cleanup: []string{"on-success"}, Wait: true}); err != nil {
		t.Fatal(err)
	}
	if err := assignLifecycle(second, beforeUpdate, mcl.Lifecycle{Events: []string{beforeUpdate}, Cleanup: []string{"on-failure"}, Wait: true}); err != nil {
		t.Fatal(err)
	}
}

func TestAssignBootstrapWavesBeforeMainResources(t *testing.T) {
	t.Parallel()

	bootstrapZero := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "zero"}}, bootstrap: true, bootstrapPriority: 0, bootstrapPrioritySet: true}
	bootstrapHigh := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "high"}}, bootstrap: true, bootstrapPriority: 1001, bootstrapPrioritySet: true}
	main := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "main", "annotations": map[string]any{"argocd.argoproj.io/sync-wave": "0"}}}, regular: true, mainOnCreate: true, mainOnUpdate: true}
	resources := map[string]*renderedResource{"bootstrap-zero": bootstrapZero, "bootstrap-high": bootstrapHigh, "main": main}

	if err := assignBootstrapWaves(resources); err != nil {
		t.Fatal(err)
	}
	if bootstrapZero.wave != -2 || bootstrapHigh.wave != -1 {
		t.Fatalf("bootstrap waves = %d, %d; want -2, -1", bootstrapZero.wave, bootstrapHigh.wave)
	}
	if bootstrapZero.wave >= 0 || bootstrapHigh.wave >= 0 {
		t.Fatal("Bootstrap waves must precede a main resource at the default wave")
	}
}

func TestAssignBootstrapWavesRejectsUnrepresentableOrder(t *testing.T) {
	t.Parallel()

	bootstrap := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "bootstrap"}}, bootstrap: true, bootstrapPrioritySet: true}
	main := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "main", "annotations": map[string]any{"argocd.argoproj.io/sync-wave": strconv.FormatInt(-(1 << 31), 10)}}}, regular: true, mainOnCreate: true, mainOnUpdate: true}
	err := assignBootstrapWaves(map[string]*renderedResource{"bootstrap": bootstrap, "main": main})
	if err == nil || !strings.Contains(err.Error(), "supported sync-wave range") {
		t.Fatalf("assignBootstrapWaves() error = %v; want sync-wave range diagnostic", err)
	}
}

func TestAssignLifecycleHookWaveBounds(t *testing.T) {
	t.Parallel()

	for _, priority := range []int64{math.MinInt32, math.MaxInt32} {
		t.Run("valid_"+strconv.FormatInt(priority, 10), func(t *testing.T) {
			t.Parallel()

			item := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "job"}}}
			if err := assignLifecycle(item, beforeCreate, mcl.Lifecycle{Events: []string{beforeCreate}, Priority: priority, Wait: true}); err != nil {
				t.Fatalf("assignLifecycle(%d) unexpected error: %v", priority, err)
			}
			if err := applyLifecycle(item); err != nil {
				t.Fatalf("applyLifecycle(%d) unexpected error: %v", priority, err)
			}
			metadata := item.object["metadata"].(map[string]any)
			annotations := metadata["annotations"].(map[string]any)
			if got, want := annotations["argocd.argoproj.io/sync-wave"], strconv.FormatInt(priority, 10); got != want {
				t.Fatalf("sync-wave annotation = %v, want %q", got, want)
			}
		})
	}

	for _, priority := range []int64{int64(math.MinInt32) - 1, int64(math.MaxInt32) + 1, math.MinInt64, math.MaxInt64} {
		t.Run("invalid_"+strconv.FormatInt(priority, 10), func(t *testing.T) {
			t.Parallel()

			item := &renderedResource{}
			err := assignLifecycle(item, beforeCreate, mcl.Lifecycle{Events: []string{beforeCreate}, Priority: priority, Wait: true})
			if err == nil || !strings.Contains(err.Error(), "signed 32-bit sync-wave range") {
				t.Fatalf("assignLifecycle(%d) error = %v, want signed 32-bit sync-wave range error", priority, err)
			}
		})
	}
}

func TestAssignBootstrapWavesPreserves64BitRelativeOrdering(t *testing.T) {
	t.Parallel()

	low := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "low"}}, bootstrap: true, bootstrapPriority: math.MinInt64, bootstrapPrioritySet: true}
	mid := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "mid"}}, bootstrap: true, bootstrapPriority: 0, bootstrapPrioritySet: true}
	high := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "high"}}, bootstrap: true, bootstrapPriority: math.MaxInt64, bootstrapPrioritySet: true}
	main := &renderedResource{object: map[string]any{metadataKey: map[string]any{"name": "main"}}, regular: true, mainOnCreate: true, mainOnUpdate: true}

	if err := assignBootstrapWaves(map[string]*renderedResource{"low": low, "mid": mid, "high": high, "main": main}); err != nil {
		t.Fatalf("assignBootstrapWaves() error = %v", err)
	}
	if low.wave != -3 || mid.wave != -2 || high.wave != -1 {
		t.Fatalf("bootstrap waves = %d, %d, %d; want -3, -2, -1", low.wave, mid.wave, high.wave)
	}
}
