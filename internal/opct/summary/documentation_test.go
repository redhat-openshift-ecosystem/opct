package summary

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/redhat-openshift-ecosystem/opct/internal/opct/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmware-tanzu/sonobuoy/pkg/discovery"
)

// TestBuildDocumentation_GracefulDegradationOnLoadFailure verifies that
// losing optional documentation links does not change test results.
// When documentation fetch fails (retryable 500 exhausted or non-retryable),
// buildDocumentation must still succeed, leaving FailedList/FailedFiltered
// unchanged and skipping Documentation enrichment for that plugin.
func TestBuildDocumentation_GracefulDegradationOnLoadFailure(t *testing.T) {
	// Server always returns 500 (retryable) to exhaust retries.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cs := NewConsolidatedSummary(&ConsolidatedSummaryInput{})
	// Override doc URLs for all plugins to failing server.
	cs.testDocSourceOverride = func(pluginName string) (string, string, bool) {
		return srv.URL + "/user.md", srv.URL, true
	}

	// Minimal provider with one failed test per plugin.
	const failedK8s = "[sig-api-machinery] test k8s [Suite:k8s]"
	const failedOCP = "[sig-api-machinery] test ocp [Suite:openshift/conformance/parallel]"

	cs.Provider.OpenShift.PluginResultK8sConformance = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameKubernetesConformance,
		FailedList: []string{failedK8s},
		Tests: plugin.Tests{
			failedK8s: {Name: failedK8s, Status: "failed"},
		},
	}
	cs.Provider.OpenShift.PluginResultOCPValidated = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameOpenShiftConformance,
		FailedList: []string{failedOCP},
		Tests: plugin.Tests{
			failedOCP: {Name: failedOCP, Status: "failed"},
		},
	}
	cs.Provider.OpenShift.ClusterVersion = nil // not needed when override active for k8s version path; but K8s path uses APIVersion
	// Provide APIVersion so k8s version extraction succeeds (or override handles it).
	cs.Provider.Sonobuoy.Cluster = &discovery.ClusterSummary{
		APIVersion: "v1.32.13",
	}

	// Snapshot expected results before doc phase.
	expectedK8sFailed := append([]string(nil), cs.Provider.OpenShift.PluginResultK8sConformance.FailedList...)
	expectedOCPFailed := append([]string(nil), cs.Provider.OpenShift.PluginResultOCPValidated.FailedList...)

	err := cs.buildDocumentation()
	require.NoError(t, err, "buildDocumentation must not fail when doc fetch fails")

	// Results must be unchanged.
	assert.Equal(t, expectedK8sFailed, cs.Provider.OpenShift.PluginResultK8sConformance.FailedList)
	assert.Equal(t, expectedOCPFailed, cs.Provider.OpenShift.PluginResultOCPValidated.FailedList)
	// Documentation must be nil (skipped) for both plugins.
	assert.Nil(t, cs.Provider.OpenShift.PluginResultK8sConformance.Documentation)
	assert.Nil(t, cs.Provider.OpenShift.PluginResultOCPValidated.Documentation)
	// Tests must not have gained Documentation links.
	assert.Empty(t, cs.Provider.OpenShift.PluginResultK8sConformance.Tests[failedK8s].Documentation)
	assert.Empty(t, cs.Provider.OpenShift.PluginResultOCPValidated.Tests[failedOCP].Documentation)
}

func TestBuildDocumentation_SuccessStillLinks(t *testing.T) {
	// Server returns valid doc markdown for k8s conformance lookup.
	docContent := "## [sig-api-machinery] test k8s\nsome text\nmore\n- Defined in code as: [sig-api-machinery] test k8s [Suite:k8s]\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(docContent))
	}))
	defer srv.Close()

	cs := NewConsolidatedSummary(&ConsolidatedSummaryInput{})
	cs.testDocSourceOverride = func(pluginName string) (string, string, bool) {
		if pluginName == plugin.PluginNameKubernetesConformance {
			return srv.URL + "/user.md", srv.URL, true
		}
		// For other plugins, fail (to prove per-plugin degrade).
		return srv.URL + "/user.md", srv.URL + "/fail", true
	}

	const failedK8s = "[sig-api-machinery] test k8s [Suite:k8s]"
	cs.Provider.OpenShift.PluginResultK8sConformance = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameKubernetesConformance,
		FailedList: []string{failedK8s},
		Tests: plugin.Tests{
			failedK8s: {Name: failedK8s, Status: "failed"},
		},
	}
	cs.Provider.OpenShift.PluginResultOCPValidated = &plugin.OPCTPluginSummary{
		Name: plugin.PluginNameOpenShiftConformance,
		Tests: plugin.Tests{
			"other": {Name: "other", Status: "failed"},
		},
	}
	cs.Provider.Sonobuoy.Cluster = &discovery.ClusterSummary{APIVersion: "v1.32.0"}

	err := cs.buildDocumentationForPlugin(context.Background(), plugin.PluginNameKubernetesConformance)
	require.NoError(t, err)
	require.NotNil(t, cs.Provider.OpenShift.PluginResultK8sConformance.Documentation)
	// Lookup should have populated Documentation field for the failed test.
	assert.NotEmpty(t, cs.Provider.OpenShift.PluginResultK8sConformance.Tests[failedK8s].Documentation)
}

func TestBuildDocumentation_404NonRetryableIsGraceful(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cs := NewConsolidatedSummary(&ConsolidatedSummaryInput{})
	cs.testDocSourceOverride = func(pluginName string) (string, string, bool) {
		return srv.URL + "/user.md", srv.URL, true
	}
	const failed = "[sig-api-machinery] test [Suite:k8s]"
	cs.Provider.OpenShift.PluginResultK8sConformance = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameKubernetesConformance,
		FailedList: []string{failed},
		Tests: plugin.Tests{
			failed: {Name: failed, Status: "failed"},
		},
	}
	cs.Provider.Sonobuoy.Cluster = &discovery.ClusterSummary{APIVersion: "v1.32.0"}

	err := cs.buildDocumentationForPlugin(context.Background(), plugin.PluginNameKubernetesConformance)
	require.NoError(t, err)
	assert.Nil(t, cs.Provider.OpenShift.PluginResultK8sConformance.Documentation)
	assert.Equal(t, []string{failed}, cs.Provider.OpenShift.PluginResultK8sConformance.FailedList)
}

func TestBuildDocumentation_PerPluginDegradeOnlyAffected(t *testing.T) {
	// k8s doc fails, OCP doc succeeds — only OCP should get links.
	docContent := "## [sig-api] ocp test\nx\ny\n- Defined in code as: [sig-api] ocp test [Suite:openshift/conformance/parallel]\n"
	var k8sHits, ocpHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/k8s":
			k8sHits++
			w.WriteHeader(http.StatusInternalServerError)
		case "/ocp":
			ocpHits++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(docContent))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cs := NewConsolidatedSummary(&ConsolidatedSummaryInput{})
	cs.testDocSourceOverride = func(pluginName string) (string, string, bool) {
		switch pluginName {
		case plugin.PluginNameKubernetesConformance:
			return srv.URL + "/user.md", srv.URL + "/k8s", true
		case plugin.PluginNameOpenShiftConformance:
			return srv.URL + "/user.md", srv.URL + "/ocp", true
		default:
			return "", "", false
		}
	}
	cs.Provider.OpenShift.PluginResultK8sConformance = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameKubernetesConformance,
		FailedList: []string{"k8s-fail"},
		Tests:      plugin.Tests{"k8s-fail": {Name: "k8s-fail", Status: "failed"}},
	}
	cs.Provider.OpenShift.PluginResultOCPValidated = &plugin.OPCTPluginSummary{
		Name:       plugin.PluginNameOpenShiftConformance,
		FailedList: []string{"[sig-api] ocp test [Suite:openshift/conformance/parallel]"},
		Tests: plugin.Tests{
			"[sig-api] ocp test [Suite:openshift/conformance/parallel]": {Name: "[sig-api] ocp test [Suite:openshift/conformance/parallel]", Status: "failed"},
		},
	}
	cs.Provider.Sonobuoy.Cluster = &discovery.ClusterSummary{APIVersion: "v1.32.0"}

	err := cs.buildDocumentation()
	require.NoError(t, err)
	assert.Nil(t, cs.Provider.OpenShift.PluginResultK8sConformance.Documentation, "k8s doc failed should be nil")
	assert.NotNil(t, cs.Provider.OpenShift.PluginResultOCPValidated.Documentation, "ocp doc should succeed")
	assert.Greater(t, k8sHits, 0)
	assert.Greater(t, ocpHits, 0)
}
