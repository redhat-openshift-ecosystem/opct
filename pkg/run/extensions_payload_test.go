package run

import (
	"testing"
)

// TestRewritePullspecThroughMirrors asserts the pullspec rewriting logic
// used by the extensions payload image auto-discovery.
func TestRewritePullspecThroughMirrors(t *testing.T) {
	tests := []struct {
		name           string
		desiredImage   string
		desiredVersion string
		mappings       []mirrorMapping
		want           string
	}{
		{
			name:           "digest ref rewritten through mirror with version tag",
			desiredImage:   "quay.io/openshift-release-dev/ocp-v5.0-art-dev@sha256:abc123",
			desiredVersion: "5.1.0-0.nightly-2026-12-06-181313",
			mappings: []mirrorMapping{
				{source: "quay.io/openshift-release-dev/ocp-v5.0-art-dev", mirror: "mirror.registry.net:5000/ocp-release"},
			},
			want: "mirror.registry.net:5000/ocp-release:5.1.0-0.nightly-2026-12-06-181313",
		},
		{
			name:           "longest prefix match wins",
			desiredImage:   "quay.io/openshift-release-dev/ocp-v5.0-art-dev@sha256:abc123",
			desiredVersion: "4.19.0",
			mappings: []mirrorMapping{
				{source: "quay.io", mirror: "mirror.example.com/short"},
				{source: "quay.io/openshift-release-dev/ocp-v5.0-art-dev", mirror: "mirror.example.com:5000/ocp-release"},
			},
			want: "mirror.example.com:5000/ocp-release:4.19.0",
		},
		{
			name:           "tag ref rewritten through mirror",
			desiredImage:   "quay.io/openshift-release-dev/ocp-v5.0-art-dev:5.1.0-ec.3",
			desiredVersion: "5.1.0-ec.3",
			mappings: []mirrorMapping{
				{source: "quay.io/openshift-release-dev/ocp-v5.0-art-dev", mirror: "mirror.registry.net/release"},
			},
			want: "mirror.registry.net/release:5.1.0-ec.3",
		},
		{
			name:           "no matching source returns empty",
			desiredImage:   "registry.ci.openshift.org/ci-op-abc/release@sha256:xyz",
			desiredVersion: "5.1.0",
			mappings: []mirrorMapping{
				{source: "quay.io/openshift-release-dev", mirror: "mirror.example.com"},
			},
			want: "",
		},
		{
			name:           "empty mappings returns empty",
			desiredImage:   "quay.io/openshift-release-dev/ocp-v5.0-art-dev@sha256:abc",
			desiredVersion: "5.1.0",
			mappings:       nil,
			want:           "",
		},
		{
			name:           "port in source is not stripped as a tag",
			desiredImage:   "registry.build03.ci.openshift.org:5000/ci-op-abc/release@sha256:def",
			desiredVersion: "5.1.0-test",
			mappings: []mirrorMapping{
				{source: "registry.build03.ci.openshift.org:5000/ci-op-abc/release", mirror: "mirror.local:5000/release"},
			},
			want: "mirror.local:5000/release:5.1.0-test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rewritePullspecThroughMirrors(tt.desiredImage, tt.desiredVersion, tt.mappings)
			if got != tt.want {
				t.Errorf("rewritePullspecThroughMirrors(%q, %q, ...) = %q, want %q",
					tt.desiredImage, tt.desiredVersion, got, tt.want)
			}
		})
	}
}
