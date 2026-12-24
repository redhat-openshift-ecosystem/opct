package pkg

import (
	"fmt"

	"github.com/vmware-tanzu/sonobuoy/pkg/buildinfo"
)

const (
	PrivilegedClusterRole          = "opct-scc-privileged"
	PrivilegedClusterRoleBinding   = "opct-scc-privileged"
	CertificationNamespace         = "opct"
	VersionInfoConfigMapName       = "opct-version"
	PluginsVarsConfigMapName       = "plugins-config"
	DedicatedNodeRoleLabel         = "node-role.kubernetes.io/tests"
	DedicatedNodeRoleLabelSelector = "node-role.kubernetes.io/tests="
	SonobuoyServiceAccountName     = "sonobuoy-serviceaccount"
	SonobuoyLabelNamespaceName     = "namespace"
	SonobuoyLabelComponentName     = "component"
	SonobuoyLabelComponentValue    = "sonobuoy"
	DefaultToolsRepository         = "quay.io/opct"
	ControllerImage                = "opct:v0.7.0-rc.2"
	PluginsImage                   = "plugin-openshift-tests:v0.7.0-rc.2"
	CollectorImage                 = "plugin-artifacts-collector:v0.7.0-rc.2"
	MustGatherMonitoringImage      = "must-gather-monitoring:v0.7.0-rc.2"
	OpenShiftTestsImage            = "image-registry.openshift-image-registry.svc:5000/openshift/tests"
	DedicatedControllerName        = "opct-dedicated-e2e-controller"
)

var (
	SonobuoyImage = fmt.Sprintf("sonobuoy:%s", buildinfo.Version)
)

var (
	SonobuoyDefaultLabels = map[string]string{
		SonobuoyLabelComponentName: SonobuoyLabelComponentValue,
		SonobuoyLabelNamespaceName: CertificationNamespace,
		// Enforcing privileged mode for PSA on Conformance/Sonobuoy environment.
		// https://issues.redhat.com/browse/OPCT-11
		// https://issues.redhat.com/browse/OPCT-31
		"pod-security.kubernetes.io/enforce": "privileged",
		"pod-security.kubernetes.io/audit":   "privileged",
		"pod-security.kubernetes.io/warn":    "privileged",
	}
)

func GetSonobuoyImage() string {
	return fmt.Sprintf("%s/%s", DefaultToolsRepository, SonobuoyImage)
}

func GetPluginsImage() string {
	return fmt.Sprintf("%s/%s", DefaultToolsRepository, PluginsImage)
}

func GetCollectorImage() string {
	return fmt.Sprintf("%s/%s", DefaultToolsRepository, CollectorImage)
}

func GetMustGatherMonitoring() string {
	return fmt.Sprintf("%s/%s", DefaultToolsRepository, MustGatherMonitoringImage)
}

// Image is an OPCT-owned image published to DefaultToolsRepository.
type Image struct {
	// Name is the repository-relative reference, e.g. "plugin-openshift-tests:latest".
	Name string
	// Flag is the `opct run` flag that overrides this image. Empty when the
	// image cannot be overridden individually.
	Flag string
}

// MirroredImages is the canonical set of OPCT-owned images that must be
// mirrored for a disconnected run. It backs both `opct get images`, which
// tells partners what to mirror, and the --image-repository rewriting in
// `opct run`, so the two cannot drift apart.
//
// Images excluded on purpose:
//   - OpenShiftTestsImage: served from the in-cluster registry, never mirrored.
//   - etcd-perf and pause: not OPCT-owned; see pkg/cmd/get/images.go.
func MirroredImages() []Image {
	return []Image{
		// Overriding these two is not supported alongside --image-repository:
		// the controller image follows the CLI and sonobuoy is pinned to the
		// embedded sonobuoy library version.
		{Name: ControllerImage},
		{Name: SonobuoyImage},
		{Name: PluginsImage, Flag: "plugins-image"},
		{Name: CollectorImage, Flag: "collector-image"},
		{Name: MustGatherMonitoringImage, Flag: "must-gather-monitoring-image"},
	}
}

func GetControllerImage(registry string) string {
	if len(registry) > 0 {
		return fmt.Sprintf("%s/%s", registry, ControllerImage)
	}
	return fmt.Sprintf("%s/%s", DefaultToolsRepository, ControllerImage)
}
