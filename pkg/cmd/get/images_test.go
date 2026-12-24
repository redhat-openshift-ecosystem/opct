package get

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/redhat-openshift-ecosystem/opct/pkg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureStdout redirects os.Stdout for the duration of fn and returns
// everything written to it. runGetImages prints directly to stdout, so there
// is no writer to inject.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	fn()

	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

// withToRepository sets the package-level options for a single test case and
// restores the previous value when the test ends.
func withToRepository(t *testing.T, repo string) {
	t.Helper()
	orig := options
	t.Cleanup(func() { options = orig })
	options = &imageOptions{ToRepository: repo}
}

func TestGenerateImage(t *testing.T) {
	tests := []struct {
		name         string
		toRepository string
		repo         string
		image        string
		want         string
	}{
		{
			name:  "no mirror returns the source image only",
			repo:  "quay.io/opct",
			image: "opct:latest",
			want:  "quay.io/opct/opct:latest",
		},
		{
			name:         "mirror returns source and destination pair",
			toRepository: "registry.example.io:5000",
			repo:         "quay.io/opct",
			image:        "opct:latest",
			want:         "quay.io/opct/opct:latest registry.example.io:5000/opct:latest",
		},
		{
			name:         "mirror keeps the image name and tag unchanged",
			toRepository: "registry.example.io:5000/mirror/path",
			repo:         "quay.io/opct",
			image:        "plugin-openshift-tests:v0.7.0",
			want: "quay.io/opct/plugin-openshift-tests:v0.7.0 " +
				"registry.example.io:5000/mirror/path/plugin-openshift-tests:v0.7.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withToRepository(t, tc.toRepository)
			assert.Equal(t, tc.want, generateImage(tc.repo, tc.image))
		})
	}
}

func TestRunGetImages(t *testing.T) {
	const (
		etcdfio  = "quay.io/openshift-scale/etcd-perf:latest"
		e2epause = "registry.k8s.io/pause:3.8"
		// Name the e2e test image is expected to carry in the mirror, derived
		// from the upstream test framework naming convention.
		e2epauseMirrored = "opct:e2e-28-registry-k8s-io-pause-3-8-aP7uYsw5XCmoDy5W"
	)
	mirror := "registry.example.io:5000"

	// Source images are built from the pkg constants so a version bump of the
	// constants does not require updating this test.
	sources := []string{
		fmt.Sprintf("%s/%s", pkg.DefaultToolsRepository, pkg.ControllerImage),
		fmt.Sprintf("%s/%s", pkg.DefaultToolsRepository, pkg.SonobuoyImage),
		fmt.Sprintf("%s/%s", pkg.DefaultToolsRepository, pkg.PluginsImage),
		fmt.Sprintf("%s/%s", pkg.DefaultToolsRepository, pkg.CollectorImage),
		fmt.Sprintf("%s/%s", pkg.DefaultToolsRepository, pkg.MustGatherMonitoringImage),
		etcdfio,
		e2epause,
	}

	mirrored := []string{
		fmt.Sprintf("%s %s/%s", sources[0], mirror, pkg.ControllerImage),
		fmt.Sprintf("%s %s/%s", sources[1], mirror, pkg.SonobuoyImage),
		fmt.Sprintf("%s %s/%s", sources[2], mirror, pkg.PluginsImage),
		fmt.Sprintf("%s %s/%s", sources[3], mirror, pkg.CollectorImage),
		fmt.Sprintf("%s %s/%s", sources[4], mirror, pkg.MustGatherMonitoringImage),
		fmt.Sprintf("%s %s/%s", etcdfio, mirror, "etcd-perf:latest"),
		fmt.Sprintf("%s %s/%s", e2epause, mirror, e2epauseMirrored),
	}

	tests := []struct {
		name         string
		toRepository string
		want         []string
	}{
		{
			name: "default prints one image per line",
			want: sources,
		},
		{
			name:         "to-repository prints source and mirror destination pairs",
			toRepository: mirror,
			want:         mirrored,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withToRepository(t, tc.toRepository)

			out := captureStdout(t, func() { runGetImages(imagesCmd, nil) })

			got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRunGetImagesOutputIsMirrorReady(t *testing.T) {
	tests := []struct {
		name         string
		toRepository string
		wantFields   int
	}{
		{name: "default lists a single reference per line", wantFields: 1},
		{
			name:         "to-repository lists a source/destination pair per line",
			toRepository: "registry.example.io:5000",
			wantFields:   2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withToRepository(t, tc.toRepository)

			out := captureStdout(t, func() { runGetImages(imagesCmd, nil) })

			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			require.NotEmpty(t, lines)
			for _, line := range lines {
				fields := strings.Fields(line)
				assert.Len(t, fields, tc.wantFields, "line %q", line)
				for _, field := range fields {
					// `oc image mirror` requires a tagged or digested
					// reference on both sides of the pair.
					assert.True(t, strings.Contains(field, ":") || strings.Contains(field, "@"),
						"image %q has no tag or digest", field)
				}
			}
		})
	}
}

func TestImagesCmdFlags(t *testing.T) {
	flag := imagesCmd.Flags().Lookup("to-repository")
	require.NotNil(t, flag, "to-repository flag is not registered")
	assert.Equal(t, "", flag.DefValue)
}
