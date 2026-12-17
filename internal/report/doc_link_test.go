package report

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/redhat-openshift-ecosystem/opct/internal/opct/archive"
	"github.com/redhat-openshift-ecosystem/opct/internal/opct/metrics"
	"github.com/redhat-openshift-ecosystem/opct/internal/opct/plugin"
	"github.com/redhat-openshift-ecosystem/opct/internal/opct/summary"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmware-tanzu/sonobuoy/pkg/discovery"
)

// TestReportGenerationWithDocFetchFailures verifies that losing optional
// documentation links does not change pass/fail or prevent opct-report.json emission.
func TestReportGenerationWithDocFetchFailures(t *testing.T) {
	// Helper to build a minimal CS with one failed test per workflow plugin.
	buildCS := func(override func(pluginName string) (string, string, bool)) *summary.ConsolidatedSummary {
		cs := summary.NewConsolidatedSummary(&summary.ConsolidatedSummaryInput{
			Archive: "test.tar.gz",
			Timers:  metrics.NewTimers(),
		})
		cs.Provider.OpenShift.Infrastructure = &configv1.Infrastructure{
			Status: configv1.InfrastructureStatus{
				PlatformStatus: &configv1.PlatformStatus{Type: configv1.AWSPlatformType},
			},
		}
		cs.Provider.OpenShift.ClusterVersion = &configv1.ClusterVersion{
			Status: configv1.ClusterVersionStatus{
				Desired:          configv1.Release{Version: "4.22.0"},
				AvailableUpdates: []configv1.Release{{Version: "4.22.1"}},
			},
		}
		cs.Provider.OpenShift.ClusterOperators = &configv1.ClusterOperatorList{}
		cs.Provider.Sonobuoy.Cluster = &discovery.ClusterSummary{
			APIVersion: "v1.32.0",
			NodeHealth: discovery.HealthInfo{Total: 1, Healthy: 1},
			PodHealth:  discovery.HealthInfo{Total: 1, Healthy: 1},
		}
		cs.Provider.Sonobuoy.OpctConfig = []*archive.RuntimeInfoItem{}

		const failedK8s = "[sig-api] k8s test [Suite:k8s]"
		const failedOCP = "[sig-api] ocp test [Suite:openshift/conformance/parallel]"

		cs.Provider.OpenShift.PluginResultK8sConformance = &plugin.OPCTPluginSummary{
			Name:           plugin.PluginNameKubernetesConformance,
			Status:         "failed",
			FailedList:     []string{failedK8s},
			FailedFilter1:  []string{failedK8s},
			FailedFilter2:  []string{failedK8s},
			FailedFilter3:  []string{failedK8s},
			FailedFilter4:  []string{failedK8s},
			FailedFiltered: []string{failedK8s},
			Tests: plugin.Tests{
				failedK8s: {Name: failedK8s, Status: "failed", ID: "10-0"},
			},
		}
		cs.Provider.OpenShift.PluginResultOCPValidated = &plugin.OPCTPluginSummary{
			Name:           plugin.PluginNameOpenShiftConformance,
			Status:         "failed",
			FailedList:     []string{failedOCP},
			FailedFilter1:  []string{failedOCP},
			FailedFilter2:  []string{failedOCP},
			FailedFilter3:  []string{failedOCP},
			FailedFilter4:  []string{failedOCP},
			FailedFiltered: []string{failedOCP},
			Tests: plugin.Tests{
				failedOCP: {Name: failedOCP, Status: "failed", ID: "20-0"},
			},
		}
		cs.Provider.OpenShift.PluginResultArtifactsCollector = &plugin.OPCTPluginSummary{
			Name: plugin.PluginNameArtifactsCollector, Status: "passed", Total: 1, Passed: 1,
		}
		cs.Provider.OpenShift.ClusterNetwork = &configv1.Network{}
		cs.SetDocSourceOverride(override)
		return cs
	}

	// Case 1: docs available
	docContent := "## [sig-api] k8s test\nx\ny\n- Defined in code as: [sig-api] k8s test [Suite:k8s]\n## [sig-api] ocp test\nx\ny\n- Defined in code as: [sig-api] ocp test [Suite:openshift/conformance/parallel]\n"
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(docContent))
	}))
	defer srvOK.Close()

	csOK := buildCS(func(pluginName string) (string, string, bool) {
		return srvOK.URL + "/user.md", srvOK.URL, true
	})
	require.NoError(t, csOK.BuildDocumentationPublic())

	// Case 2: docs unavailable (500)
	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srvFail.Close()

	csFail := buildCS(func(pluginName string) (string, string, bool) {
		return srvFail.URL + "/user.md", srvFail.URL, true
	})
	require.NoError(t, csFail.BuildDocumentationPublic())

	// Both must have same FailedList/FailedFiltered
	assert.Equal(t, csOK.Provider.OpenShift.PluginResultK8sConformance.FailedList, csFail.Provider.OpenShift.PluginResultK8sConformance.FailedList)
	assert.Equal(t, csOK.Provider.OpenShift.PluginResultK8sConformance.FailedFiltered, csFail.Provider.OpenShift.PluginResultK8sConformance.FailedFiltered)
	assert.Equal(t, csOK.Provider.OpenShift.PluginResultOCPValidated.FailedList, csFail.Provider.OpenShift.PluginResultOCPValidated.FailedList)

	// With docs, tests should have links; without docs, empty but not panic
	assert.NotEmpty(t, csOK.Provider.OpenShift.PluginResultK8sConformance.Tests["[sig-api] k8s test [Suite:k8s]"].Documentation)
	assert.Empty(t, csFail.Provider.OpenShift.PluginResultK8sConformance.Tests["[sig-api] k8s test [Suite:k8s]"].Documentation)

	// Verify report generation populates, preserves pass/fail, and serializes
	// to JSON (the opct-report.json payload) without error.
	for _, cs := range []*summary.ConsolidatedSummary{csOK, csFail} {
		rd := NewReportData(false)
		require.NoError(t, rd.Populate(cs))
		assert.Equal(t, 1, len(cs.Provider.OpenShift.PluginResultK8sConformance.FailedFiltered))

		data, err := json.MarshalIndent(rd, "", " ")
		require.NoError(t, err, "report JSON serialization must not fail")
		assert.Greater(t, len(data), 0, "report JSON must be non-empty")
	}
}
