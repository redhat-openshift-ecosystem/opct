package run

import (
	"reflect"
	"testing"

	"github.com/redhat-openshift-ecosystem/opct/internal/opct/plugin"
	"github.com/redhat-openshift-ecosystem/opct/pkg"
)

func TestUnsupportedSkipChecksAlias(t *testing.T) {
	cmd := NewCmdRun()
	if cmd.Flags().Lookup("unsupported-skip-checks") == nil {
		t.Fatal("unsupported-skip-checks flag is not registered")
	}
	if err := cmd.Flags().Set("unsupported-skip-checks", "true"); err != nil {
		t.Fatalf("setting unsupported-skip-checks: %v", err)
	}

	got, err := cmd.Flags().GetBool("devel-skip-checks")
	if err != nil {
		t.Fatalf("getting devel-skip-checks: %v", err)
	}
	if !got {
		t.Error("unsupported-skip-checks did not set devel-skip-checks")
	}
}

func TestModeWorkflowAlias(t *testing.T) {
	cmd := NewCmdRun()
	if cmd.Flags().Lookup("mode") == nil {
		t.Fatal("mode flag is not registered")
	}
	if err := cmd.Flags().Set("mode", plugin.WorkflowDisconnected); err != nil {
		t.Fatalf("setting mode: %v", err)
	}

	got, err := cmd.Flags().GetString("workflow")
	if err != nil {
		t.Fatalf("getting workflow: %v", err)
	}
	if got != plugin.WorkflowDisconnected {
		t.Errorf("mode did not set workflow: got %q", got)
	}
}

func TestValidateWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		mirror  string
		wantErr bool
	}{
		{name: "regular is valid", mode: plugin.WorkflowRegular},
		{name: "upgrade is valid", mode: plugin.WorkflowUpgrade},
		{
			name: "disconnected with mirror is valid",
			mode: plugin.WorkflowDisconnected,
			// resolves against the cluster; only the mirror requirement is
			// asserted here, the provider resolution warns on failure.
			mirror: "mirror.example.com/opct",
		},
		{
			name:    "disconnected without mirror is invalid",
			mode:    plugin.WorkflowDisconnected,
			wantErr: true,
		},
		{name: "unknown workflow is invalid", mode: "bogus", wantErr: true},
		{name: "empty workflow is invalid", mode: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &RunOptions{mode: tc.mode, imageRepository: tc.mirror}
			err := r.validateWorkflow()
			if (err != nil) != tc.wantErr {
				t.Errorf("validateWorkflow(mode=%q, mirror=%q) error = %v, wantErr %v",
					tc.mode, tc.mirror, err, tc.wantErr)
			}
		})
	}
}

func TestProviderJSONForPlatform(t *testing.T) {
	tests := []struct {
		name     string
		platform string
		mode     string
		want     string
	}{
		{
			name:     "external regular keeps provider",
			platform: "External",
			mode:     plugin.WorkflowRegular,
			want:     `{"type":"external"}`,
		},
		{
			name:     "external disconnected merges flag",
			platform: "External",
			mode:     plugin.WorkflowDisconnected,
			want:     `{"Disconnected":true,"type":"external"}`,
		},
		{
			name:     "none regular is auto-discovered",
			platform: "None",
			mode:     plugin.WorkflowRegular,
			want:     "",
		},
		{
			name:     "none disconnected resolves to skeleton with flag",
			platform: "None",
			mode:     plugin.WorkflowDisconnected,
			want:     `{"Disconnected":true,"type":"skeleton"}`,
		},
		{
			name:     "undetected platform disconnected resolves to skeleton with flag",
			platform: "",
			mode:     plugin.WorkflowDisconnected,
			want:     `{"Disconnected":true,"type":"skeleton"}`,
		},
		{
			name:     "aws regular emits nothing",
			platform: "AWS",
			mode:     plugin.WorkflowRegular,
			want:     "",
		},
		{
			name:     "aws disconnected emits nothing",
			platform: "AWS",
			mode:     plugin.WorkflowDisconnected,
			want:     "",
		},
		{
			name:     "vsphere disconnected emits nothing",
			platform: "VSphere",
			mode:     plugin.WorkflowDisconnected,
			want:     "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := providerJSONForPlatform(tc.platform, tc.mode)
			if got != tc.want {
				t.Errorf("providerJSONForPlatform(%q, %q) = %q, want %q",
					tc.platform, tc.mode, got, tc.want)
			}
		})
	}
}

func TestWithDisconnectedFlag(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		wantOutput string
	}{
		{
			name:       "external provider gains disconnected flag",
			provider:   `{"type":"external"}`,
			wantOutput: `{"Disconnected":true,"type":"external"}`,
		},
		{
			name:       "already disconnected config returned unchanged",
			provider:   `{"type":"external","Disconnected":true}`,
			wantOutput: `{"type":"external","Disconnected":true}`,
		},
		{
			name:       "skeleton provider gains disconnected flag",
			provider:   `{"type":"skeleton"}`,
			wantOutput: `{"Disconnected":true,"type":"skeleton"}`,
		},
		{
			name:       "invalid provider JSON left unchanged",
			provider:   "not-json{",
			wantOutput: "not-json{",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := withDisconnectedFlag(tc.provider)
			if got != tc.wantOutput {
				t.Errorf("withDisconnectedFlag(%q) = %q, want %q", tc.provider, got, tc.wantOutput)
			}
		})
	}
}

// TestImageRepositoryPreservesExplicitFlags verifies that --image-repository
// does not overwrite image flags the user set explicitly (OPCT-521).
func TestImageRepositoryPreservesExplicitFlags(t *testing.T) {
	tests := []struct {
		name                       string
		mirror                     string
		pluginsImage               string
		pluginsImageSet            bool
		collectorImage             string
		collectorImageSet          bool
		mustGatherImage            string
		mustGatherImageSet         bool
		wantPluginsImage           string
		wantCollectorImage         string
		wantMustGatherMonitorImage string
	}{
		{
			name:                       "mirror without explicit flags overrides all images",
			mirror:                     "mirror.example.com/opct",
			wantPluginsImage:           "mirror.example.com/opct/" + pkg.PluginsImage,
			wantCollectorImage:         "mirror.example.com/opct/" + pkg.CollectorImage,
			wantMustGatherMonitorImage: "mirror.example.com/opct/" + pkg.MustGatherMonitoringImage,
		},
		{
			name:                       "explicit plugins-image preserved with mirror",
			mirror:                     "mirror.example.com/opct",
			pluginsImage:               "mirror.example.com/opct/plugin-openshift-tests:v0.0.1-custom",
			pluginsImageSet:            true,
			wantPluginsImage:           "mirror.example.com/opct/plugin-openshift-tests:v0.0.1-custom",
			wantCollectorImage:         "mirror.example.com/opct/" + pkg.CollectorImage,
			wantMustGatherMonitorImage: "mirror.example.com/opct/" + pkg.MustGatherMonitoringImage,
		},
		{
			name:                       "explicit collector-image preserved with mirror",
			mirror:                     "mirror.example.com/opct",
			collectorImage:             "mirror.example.com/opct/plugin-artifacts-collector:custom",
			collectorImageSet:          true,
			wantPluginsImage:           "mirror.example.com/opct/" + pkg.PluginsImage,
			wantCollectorImage:         "mirror.example.com/opct/plugin-artifacts-collector:custom",
			wantMustGatherMonitorImage: "mirror.example.com/opct/" + pkg.MustGatherMonitoringImage,
		},
		{
			name:                       "explicit must-gather-monitoring-image preserved with mirror",
			mirror:                     "mirror.example.com/opct",
			mustGatherImage:            "mirror.example.com/opct/must-gather-monitoring:custom",
			mustGatherImageSet:         true,
			wantPluginsImage:           "mirror.example.com/opct/" + pkg.PluginsImage,
			wantCollectorImage:         "mirror.example.com/opct/" + pkg.CollectorImage,
			wantMustGatherMonitorImage: "mirror.example.com/opct/must-gather-monitoring:custom",
		},
		{
			name:                       "all explicit images preserved with mirror",
			mirror:                     "mirror.example.com/opct",
			pluginsImage:               "custom-registry.io/plugins:v1",
			pluginsImageSet:            true,
			collectorImage:             "custom-registry.io/collector:v2",
			collectorImageSet:          true,
			mustGatherImage:            "custom-registry.io/must-gather:v3",
			mustGatherImageSet:         true,
			wantPluginsImage:           "custom-registry.io/plugins:v1",
			wantCollectorImage:         "custom-registry.io/collector:v2",
			wantMustGatherMonitorImage: "custom-registry.io/must-gather:v3",
		},
		{
			name:                       "no mirror uses defaults",
			wantPluginsImage:           pkg.GetPluginsImage(),
			wantCollectorImage:         pkg.GetCollectorImage(),
			wantMustGatherMonitorImage: pkg.GetMustGatherMonitoring(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &RunOptions{
				imageRepository:           tc.mirror,
				PluginsImage:              pkg.GetPluginsImage(),
				CollectorImage:            pkg.GetCollectorImage(),
				MustGatherMonitoringImage: pkg.GetMustGatherMonitoring(),
				changedImageFlags: map[string]bool{
					"plugins-image":                tc.pluginsImageSet,
					"collector-image":              tc.collectorImageSet,
					"must-gather-monitoring-image": tc.mustGatherImageSet,
				},
			}
			if tc.pluginsImage != "" {
				r.PluginsImage = tc.pluginsImage
			}
			if tc.collectorImage != "" {
				r.CollectorImage = tc.collectorImage
			}
			if tc.mustGatherImage != "" {
				r.MustGatherMonitoringImage = tc.mustGatherImage
			}

			r.resolveImages()

			if r.PluginsImage != tc.wantPluginsImage {
				t.Errorf("PluginsImage = %q, want %q", r.PluginsImage, tc.wantPluginsImage)
			}
			if r.CollectorImage != tc.wantCollectorImage {
				t.Errorf("CollectorImage = %q, want %q", r.CollectorImage, tc.wantCollectorImage)
			}
			if r.MustGatherMonitoringImage != tc.wantMustGatherMonitorImage {
				t.Errorf("MustGatherMonitoringImage = %q, want %q", r.MustGatherMonitoringImage, tc.wantMustGatherMonitorImage)
			}
		})
	}
}

// TestImageRepositoryCobraChanged verifies that the flags the user set
// explicitly are captured into changedImageFlags, which is what stops
// --image-repository from overwriting them.
func TestImageRepositoryCobraChanged(t *testing.T) {
	cmd := NewCmdRun()
	if err := cmd.Flags().Set("plugins-image", "custom-registry.io/plugins:v1"); err != nil {
		t.Fatalf("setting plugins-image: %v", err)
	}

	r := &RunOptions{}
	r.captureChangedImageFlags(cmd.Flags())

	want := map[string]bool{
		"plugins-image":                true,
		"collector-image":              false,
		"must-gather-monitoring-image": false,
	}
	if !reflect.DeepEqual(r.changedImageFlags, want) {
		t.Errorf("changedImageFlags = %v, want %v", r.changedImageFlags, want)
	}
}

// TestMirroredImagesMatchFlags keeps run's image table in sync with
// pkg.MirroredImages, the list `opct get images` tells partners to mirror.
// Every overridable image there must be wired to a registered flag and a
// RunOptions field, otherwise --image-repository would silently skip it.
func TestMirroredImagesMatchFlags(t *testing.T) {
	cmd := NewCmdRun()
	r := &RunOptions{}

	want := []string{}
	for _, img := range pkg.MirroredImages() {
		if img.Flag != "" {
			want = append(want, img.Flag)
		}
	}

	got := []string{}
	for _, img := range r.mirroredImages() {
		if cmd.Flags().Lookup(img.flag) == nil {
			t.Errorf("mirroredImages references unregistered flag %q", img.flag)
		}
		if img.target == nil || img.ref == "" {
			t.Errorf("mirroredImages entry %q has empty ref or nil target", img.flag)
		}
		got = append(got, img.flag)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("mirroredImages flags = %v, want %v (wire a RunOptions field for the missing ones)", got, want)
	}

	// Images excluded by design: controller and sonobuoy are resolved
	// elsewhere and cannot be overridden alongside --image-repository, and
	// the last two are not OPCT-owned images.
	for _, flag := range []string{"sonobuoy-image", "openshift-tests-image", "extensions-payload-image"} {
		for _, img := range r.mirroredImages() {
			if img.flag == flag {
				t.Errorf("%q must not be in mirroredImages", flag)
			}
		}
	}
}

// TestValidateSonobuoyImageConflict verifies that --sonobuoy-image and
// --image-repository are rejected when used together (OPCT-522).
func TestValidateSonobuoyImageConflict(t *testing.T) {
	tests := []struct {
		name          string
		mirror        string
		sonobuoyImage string
		wantErr       bool
	}{
		{
			name:          "no mirror is always valid",
			sonobuoyImage: "custom.io/sonobuoy:dev",
		},
		{
			name:          "mirror with default sonobuoy is valid",
			mirror:        "mirror.example.com/opct",
			sonobuoyImage: pkg.GetSonobuoyImage(),
		},
		{
			name:          "mirror with custom sonobuoy is rejected",
			mirror:        "mirror.example.com/opct",
			sonobuoyImage: "custom.io/sonobuoy:dev",
			wantErr:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &RunOptions{
				imageRepository: tc.mirror,
				sonobuoyImage:   tc.sonobuoyImage,
			}
			err := r.validateSonobuoyImageConflict()
			if (err != nil) != tc.wantErr {
				t.Errorf("validateSonobuoyImageConflict() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// TestControllerImage covers the dedicated-e2e-controller image resolution.
// In a disconnected run the quay.io image is unreachable, so the image
// mirrored into --image-repository must be used instead.
func TestControllerImage(t *testing.T) {
	tests := []struct {
		name   string
		mirror string
		want   string
	}{
		{
			name: "no mirror uses the default quay.io image",
			want: "quay.io/opct/" + pkg.ControllerImage,
		},
		{
			name:   "mirror replaces the image repository",
			mirror: "registry.example.io:5000",
			want:   "registry.example.io:5000/" + pkg.ControllerImage,
		},
		{
			name:   "mirror with a path keeps the path",
			mirror: "registry.example.io:5000/mirror/opct",
			want:   "registry.example.io:5000/mirror/opct/" + pkg.ControllerImage,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &RunOptions{imageRepository: tc.mirror}
			if got := r.controllerImage(); got != tc.want {
				t.Errorf("controllerImage(mirror=%q) = %q, want %q", tc.mirror, got, tc.want)
			}
		})
	}
}
