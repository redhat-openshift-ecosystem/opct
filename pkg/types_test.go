package pkg

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetControllerImage(t *testing.T) {
	tests := []struct {
		name     string
		registry string
		want     string
	}{
		{
			name: "empty registry falls back to the default tools repository",
			want: fmt.Sprintf("%s/%s", DefaultToolsRepository, ControllerImage),
		},
		{
			name:     "custom registry is used as the image repository",
			registry: "registry.example.io:5000",
			want:     fmt.Sprintf("registry.example.io:5000/%s", ControllerImage),
		},
		{
			name:     "custom registry with a path keeps the path",
			registry: "registry.example.io:5000/mirror/opct",
			want:     fmt.Sprintf("registry.example.io:5000/mirror/opct/%s", ControllerImage),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, GetControllerImage(tc.registry))
		})
	}
}

// TestControllerImageConstIsRelative guards the OPCT-512 change that made
// ControllerImage a repository-relative reference: GetControllerImage
// prefixes it with a registry, so a fully qualified constant would produce
// an invalid reference such as "mirror.example.io/quay.io/opct/opct:latest".
func TestControllerImageConstIsRelative(t *testing.T) {
	assert.False(t, strings.Contains(ControllerImage, "/"),
		"ControllerImage must be repository-relative (no slash): got %q", ControllerImage)
	assert.True(t, strings.HasPrefix(ControllerImage, "opct:"),
		"ControllerImage must start with 'opct:': got %q", ControllerImage)
}

func TestGetImageHelpers(t *testing.T) {
	tests := []struct {
		name  string
		got   string
		image string
	}{
		{name: "sonobuoy", got: GetSonobuoyImage(), image: SonobuoyImage},
		{name: "plugins", got: GetPluginsImage(), image: PluginsImage},
		{name: "collector", got: GetCollectorImage(), image: CollectorImage},
		{name: "must-gather-monitoring", got: GetMustGatherMonitoring(), image: MustGatherMonitoringImage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, fmt.Sprintf("%s/%s", DefaultToolsRepository, tc.image), tc.got)
		})
	}
}
