package plugin

import (
	"strings"
	"testing"
)

const (
	generatedJobKey   = "batch\x00Job\x00default\x00migration-"
	migrationIdentity = "migration"
)

func TestLifecycleIdentityRegistry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		identity     string
		nextIdentity string
		first        resourceIdentityValue
		second       resourceIdentityValue
		wantError    string
	}{
		{
			name:     "same identity and generated prefix",
			identity: migrationIdentity,
			first:    resourceIdentityValue{key: generatedJobKey, generatedName: true},
			second:   resourceIdentityValue{key: generatedJobKey, generatedName: true},
		},
		{
			name:      "identity changes generated prefix",
			identity:  migrationIdentity,
			first:     resourceIdentityValue{key: generatedJobKey, generatedName: true},
			second:    resourceIdentityValue{key: "batch\x00Job\x00default\x00upgrade-", generatedName: true},
			wantError: "inconsistent Kubernetes resources",
		},
		{
			name:      "identity changes between name and generateName",
			identity:  migrationIdentity,
			first:     resourceIdentityValue{key: generatedJobKey, display: "batch/Job/default/migration-", generatedName: true},
			second:    resourceIdentityValue{key: generatedJobKey, display: "batch/Job/default/migration"},
			wantError: "inconsistent Kubernetes resources",
		},
		{
			name:      "identity changes named resource kind",
			identity:  migrationIdentity,
			first:     resourceIdentityValue{key: "batch\x00Job\x00default\x00migration", display: "batch/Job/default/migration"},
			second:    resourceIdentityValue{key: "apps\x00Deployment\x00default\x00migration", display: "apps/Deployment/default/migration"},
			wantError: "inconsistent Kubernetes resources",
		},
		{
			name:         "different identities share named resource",
			identity:     "first",
			nextIdentity: "second",
			first:        resourceIdentityValue{key: "v1\x00ConfigMap\x00default\x00migration", display: "v1/ConfigMap/default/migration"},
			second:       resourceIdentityValue{key: "v1\x00ConfigMap\x00default\x00migration", display: "v1/ConfigMap/default/migration"},
			wantError:    "resolve to the same Kubernetes resource",
		},
		{
			name:         "different identities share generated prefix",
			first:        resourceIdentityValue{key: generatedJobKey, generatedName: true},
			second:       resourceIdentityValue{key: generatedJobKey, generatedName: true},
			identity:     "first",
			nextIdentity: "second",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			registry := lifecycleIdentityRegistry{
				resourcesByIdentity:  make(map[string]registeredLifecycleResource),
				identitiesByResource: make(map[string]string),
			}
			if err := registry.register(test.identity, test.first); err != nil {
				t.Fatalf("register(first) error = %v", err)
			}
			nextIdentity := test.identity
			if test.nextIdentity != "" {
				nextIdentity = test.nextIdentity
			}
			err := registry.register(nextIdentity, test.second)
			if test.wantError == "" {
				if err != nil {
					t.Fatalf("register(second) error = %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("register(second) error = %v, want substring %q", err, test.wantError)
			}
		})
	}
}
