package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	coclient "github.com/openshift/client-go/config/clientset/versioned"
	irclient "github.com/openshift/client-go/imageregistry/clientset/versioned"
	opclient "github.com/openshift/client-go/operator/clientset/versioned"
	"github.com/redhat-openshift-ecosystem/opct/internal/opct/plugin"
	"github.com/redhat-openshift-ecosystem/opct/pkg/version"
	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/vmware-tanzu/sonobuoy/pkg/buildinfo"
	sonobuoyclient "github.com/vmware-tanzu/sonobuoy/pkg/client"
	"github.com/vmware-tanzu/sonobuoy/pkg/config"
	"github.com/vmware-tanzu/sonobuoy/pkg/plugin/loader"
	"github.com/vmware-tanzu/sonobuoy/pkg/plugin/manifest"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/redhat-openshift-ecosystem/opct/pkg"
	"github.com/redhat-openshift-ecosystem/opct/pkg/client"
	"github.com/redhat-openshift-ecosystem/opct/pkg/status"
	"github.com/redhat-openshift-ecosystem/opct/pkg/wait"
	rbacv1 "k8s.io/api/rbac/v1"
	kresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilwait "k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
)

type RunOptions struct {
	plugins *[]string

	sonobuoyImage   string
	imageRepository string

	// PluginsImage
	// defines the image containing plugins associated with the opct.
	// this variable is referenced by plugin manifest templates to dynamically reference the plugins image.
	PluginsImage              string
	CollectorImage            string
	MustGatherMonitoringImage string
	OpenshiftTestsImage       string

	// changedImageFlags records which mirrorable image flags the user set
	// explicitly, so --image-repository does not silently overwrite them
	// (OPCT-521). Keyed by flag name, populated in RunE.
	changedImageFlags map[string]bool

	timeout      int
	watch        bool
	mode         string
	upgradeImage string

	// testProvider is the openshift-tests --provider configuration resolved
	// from the cluster before any resource is created; exposed to the plugins
	// via the plugins-config ConfigMap.
	testProvider string

	// extensionsPayloadImage is a release payload image reachable from the
	// target cluster (e.g. a mirror registry on a disconnected installation).
	// openshift-tests extracts external test binaries from the payload
	// referenced by ClusterVersion, which is unreachable on disconnected
	// clusters; this override redirects that extraction. Exposed to the
	// tests containers as EXTENSIONS_PAYLOAD_OVERRIDE via the plugins-config
	// ConfigMap.
	extensionsPayloadImage string

	// Pre-run validation retry/timeout configuration
	validationTimeout       int
	validationRetryInterval int

	// devel flags
	devCount      string
	devSkipChecks bool

	// Dedicated node
	dedicated bool

	// dryRun flag - when true, only run preflight checks without creating resources
	dryRun bool

	// verbose flag - when true, print rendered plugin manifests to stdout
	verbose bool
}

const (
	defaultRunTimeoutSeconds              = 21600
	defaultRunMode                        = plugin.WorkflowRegular
	defaultUpgradeImage                   = ""
	defaultDedicatedFlag                  = true
	defaultRunWatchFlag                   = false
	defaultDryRunFlag                     = false
	defaultVerboseFlag                    = false
	defaultValidationTimeoutSeconds       = 600 // 10 minutes for all pre-run validations
	defaultValidationRetryIntervalSeconds = 10  // 10 seconds between validation retries

	// suiteNameKubernetesConformance is the Kubernetes conformance suite
	// name used by all OCP versions.
	suiteNameKubernetesConformance = "kubernetes/conformance"
)

// IsUpgradeMode returns true when the run mode is upgrade. Exported for use
// in plugin manifest Go templates where unexported fields are inaccessible.
func (r *RunOptions) IsUpgradeMode() bool {
	return r.mode == plugin.WorkflowUpgrade
}

func newRunOptions() *RunOptions {
	return &RunOptions{
		plugins: &[]string{},
	}
}

// validateWorkflow checks the workflow selection and its required inputs.
func (r *RunOptions) validateWorkflow() error {
	switch r.mode {
	case plugin.WorkflowRegular, plugin.WorkflowUpgrade, plugin.WorkflowDisconnected:
	default:
		return fmt.Errorf("invalid --workflow %q: choose one: regular, upgrade, disconnected", r.mode)
	}
	if r.mode == plugin.WorkflowDisconnected && r.imageRepository == "" {
		return fmt.Errorf("--workflow=disconnected requires --image-repository with the disconnected mirror registry, see the disconnected installation guide")
	}
	if r.mode != plugin.WorkflowDisconnected && r.extensionsPayloadImage != "" {
		return fmt.Errorf("--extensions-payload-image is only supported with --workflow=disconnected")
	}
	return nil
}

func hideOptionalFlags(cmd *cobra.Command, flag string) {
	err := cmd.Flags().MarkHidden(flag)
	if err != nil {
		log.Debugf("Unable to hide flag %s: %v", flag, err)
	}
}

func NewCmdRun() *cobra.Command {
	o := newRunOptions()
	var cli *client.Client

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the suite of tests for provider validation",
		Long:  `Launches the provider validation environment inside of an already running OpenShift cluster`,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			// Client setup
			var err error
			cli, err = client.NewClient()
			if err != nil {
				log.WithError(err).Error("pre-run failed when creating clients")
				return err
			}

			// Validate the workflow selection and its required inputs (OPCT-512).
			if err := o.validateWorkflow(); err != nil {
				return err
			}

			// Resolve the openshift-tests provider configuration before any
			// resource is created, so a failed lookup (fatal in the
			// disconnected workflow) leaves no partial state behind.
			if err := o.resolveProviderConfig(cli); err != nil {
				return err
			}

			// Resolve the extensions payload image: use the explicit flag, or
			// auto-discover it from the cluster's image content sources when
			// running disconnected without the flag. Fatal in the disconnected
			// workflow: without a reachable payload the openshift-tests
			// dry-run fails with a confusing error after the run starts.
			if err := o.resolveExtensionsPayloadImage(cli); err != nil {
				return err
			}

			// Resolve --image-repository before preflight so disconnected
			// mirrors are checked instead of unreachable quay.io defaults.
			o.captureChangedImageFlags(cmd.Flags())
			if err := o.validateSonobuoyImageConflict(); err != nil {
				return err
			}
			o.resolveImages()


			// Pre-run validations
			if errs := o.PreRunValidations(cli.KClient, cli.RestConfig); len(errs) > 0 {
				if !o.devSkipChecks {
					return fmt.Errorf("pre-run validation failed with %d errors, fix it and try again", len(errs))
				}
				log.Warn("DEVEL MODE, THIS IS NOT SUPPORTED: Skipping preflight checks")
			}

			// Pre-run setup
			if err = o.PreRunSetup(cli.KClient); err != nil {
				log.WithError(err).Error("pre-run failed when initializing the environment")
				return err
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			log.Info("Running OPCT...")
			if err := o.Run(cli); err != nil {
				log.WithError(err).Errorf("execution finished with errors.")
				return err
			}

			if o.dryRun {
				log.Info("Exiting without creating resources (use 'opct run' without --dry-run to execute tests)")
				return nil
			}

			log.Info("Jobs scheduled! Waiting for resources be created...")
			if err := wait.WaitForRequiredResources(cli.KClient); err != nil {
				log.WithError(err).Errorf("error waiting for required pods to become ready")
				return err
			}

			// Retrieve the first status and print it, finishing when --watch is not set.
			s := status.NewStatus(&status.StatusInput{
				Watch:   o.watch,
				KClient: cli.KClient,
				SClient: cli.SClient,
			})
			if err := s.WaitForStatusReport(cmd.Context()); err != nil {
				log.WithError(err).Error("error retrieving aggregator status")
				return err
			}

			if err := s.Update(); err != nil {
				log.WithError(err).Error("error retrieving update")
				return err
			}

			if err := s.Print(cmd); err != nil {
				log.WithError(err).Error("error showing status")
				return err
			}

			if !o.watch {
				log.Info("Sonobuoy pods are ready!")
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&o.mode, "workflow", defaultRunMode, "Workflow. Choose one: regular, upgrade, disconnected")
	cmd.Flags().StringVar(&o.upgradeImage, "upgrade-to-image", defaultUpgradeImage, "Target OpenShift Release Image. Example: oc adm release info 4.11.18 -o jsonpath={.image}")
	cmd.Flags().StringVar(&o.imageRepository, "image-repository", "", "Image repository containing required images test environment. Example: --mirror-repository mirror.registry.net/opct")
	cmd.Flags().StringVar(&o.extensionsPayloadImage, "extensions-payload-image", "", "Release payload image reachable from the target cluster, used by openshift-tests to extract external test binaries. Auto-discovered from the cluster's image content sources when running disconnected; set explicitly to override, e.g. --extensions-payload-image mirror.registry.net/openshift-release-dev/ocp-v5.0-art-dev:4.19.0-x86_64")

	cmd.Flags().IntVar(&o.timeout, "timeout", defaultRunTimeoutSeconds, "Execution timeout in seconds")
	cmd.Flags().BoolVarP(&o.watch, "watch", "w", defaultRunWatchFlag, "Keep watch status after running")

	// Pre-run validation retry/timeout configuration (hidden, for advanced use)
	cmd.Flags().IntVar(&o.validationTimeout, "validation-timeout", defaultValidationTimeoutSeconds, "Timeout for pre-run validation checks in seconds (applies to all validation checks)")
	cmd.Flags().IntVar(&o.validationRetryInterval, "validation-retry-interval", defaultValidationRetryIntervalSeconds, "Retry interval for pre-run validation checks in seconds")

	// Override build-int images use by plugins/steps in the standard workflow.
	cmd.Flags().StringVar(&o.sonobuoyImage, "sonobuoy-image", pkg.GetSonobuoyImage(), "Image override for the Sonobuoy worker and aggregator")
	cmd.Flags().StringVar(&o.PluginsImage, "plugins-image", pkg.GetPluginsImage(), "Image containing plugins to be executed.")
	cmd.Flags().StringVar(&o.CollectorImage, "collector-image", pkg.GetCollectorImage(), "Image containing the collector plugin.")
	cmd.Flags().StringVar(&o.MustGatherMonitoringImage, "must-gather-monitoring-image", pkg.GetMustGatherMonitoring(), "Image containing the must-gather monitoring plugin.")

	// devel can be override by quay.io/opct/openshift-tests:devel
	// opct run --devel-skip-checks=true --plugins-image=plugin-openshift-tests:v0.0.0-devel-8ff93d9 --devel-tests-image=quay.io/opct/openshift-tests:devel
	cmd.Flags().StringVar(&o.OpenshiftTestsImage, "openshift-tests-image", pkg.OpenShiftTestsImage, "Developer Mode only: openshift-tests image override")

	// Flags use for maitainance / development / CI. Those are intentionally hidden.
	cmd.Flags().StringArrayVar(o.plugins, "plugin", nil, "Override default conformance plugins to use. Can be used multiple times. (default plugins can be reviewed with assets subcommand)")
	cmd.Flags().BoolVar(&o.dedicated, "dedicated", defaultDedicatedFlag, "Setup plugins to run in dedicated test environment.")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", defaultDryRunFlag, "Run preflight checks only without creating resources")
	cmd.Flags().BoolVarP(&o.verbose, "verbose", "v", defaultVerboseFlag, "Print rendered plugin manifests to stdout")
	// unsupported-skip-checks is an alias of devel-skip-checks (both flags bind to the same variable).
	cmd.Flags().BoolVar(&o.devSkipChecks, "devel-skip-checks", false, "Developer Mode only: skip checks")
	cmd.Flags().BoolVar(&o.devSkipChecks, "unsupported-skip-checks", false, "Developer Mode only: skip checks")

	// dev-count is an alias of devel-limit-tests (both flags bind to the same variable).
	// TODO(mtulio): remove this flag in the future.
	cmd.Flags().StringVar(&o.devCount, "devel-limit-tests", "0", "Developer Mode only: run small random set of tests. Default: 0 (disabled)")
	cmd.Flags().StringVar(&o.devCount, "dev-count", "0", "Developer Mode only: run small random set of tests. Default: 0 (disabled)")

	hideOptionalFlags(cmd, "plugin")
	hideOptionalFlags(cmd, "dedicated")
	hideOptionalFlags(cmd, "validation-timeout")
	hideOptionalFlags(cmd, "validation-retry-interval")
	// hideOptionalFlags(cmd, "devel-limit-tests")
	// hideOptionalFlags(cmd, "devel-skip-checks")

	hideOptionalFlags(cmd, "sonobuoy-image")
	hideOptionalFlags(cmd, "plugins-image")
	hideOptionalFlags(cmd, "collector-image")
	hideOptionalFlags(cmd, "must-gather-monitoring-image")
	hideOptionalFlags(cmd, "openshift-tests-image")
	// Auto-resolved from the cluster's image content sources; use this flag
	// only when auto-discovery cannot find the mirrored payload.
	hideOptionalFlags(cmd, "extensions-payload-image")

	// Alias flags
	// The normalize function runs for every flag lookup, so the deprecation
	// warning is emitted at most once per invocation.
	var warnModeDeprecated sync.Once
	cmd.Flags().SetNormalizeFunc(func(f *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "mode" {
			name = "workflow"
			warnModeDeprecated.Do(func() {
				log.Warn("--mode is deprecated and will be removed soon, use --workflow instead")
			})
		}
		return pflag.NormalizedName(name)
	})

	return cmd
}

// PreRunSetup performs setup required by OPCT environment.
func (r *RunOptions) PreRunSetup(kclient kubernetes.Interface) error {

	if r.dryRun {
		log.Warnf("Dry-run mode enabled: skipping setup, resources will not be created")
		return nil
	}

	rbacClient := kclient.RbacV1()

	namespace := &v1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        pkg.CertificationNamespace,
			Labels:      pkg.SonobuoyDefaultLabels,
			Annotations: make(map[string]string),
		},
	}

	if r.dedicated {
		tolerations, err := json.Marshal([]v1.Toleration{{
			Key:      pkg.DedicatedNodeRoleLabel,
			Operator: v1.TolerationOpExists,
			Value:    "",
			Effect:   v1.TaintEffectNoSchedule,
		}})
		if err != nil {
			return fmt.Errorf("error creating namespace Tolerations: %w", err)
		}

		namespace.Annotations = map[string]string{
			"openshift.io/node-selector":                       pkg.DedicatedNodeRoleLabelSelector,
			"scheduler.alpha.kubernetes.io/defaultTolerations": string(tolerations),
		}
	}

	_, err := kclient.CoreV1().Namespaces().Create(context.TODO(), namespace, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("error creating Namespace: %w", err)
	}

	// Create Sonobuoy ServiceAccount
	// https://github.com/vmware-tanzu/sonobuoy/blob/main/pkg/client/gen.go#L611-L616
	sa := &v1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.SonobuoyServiceAccountName,
			Namespace: pkg.CertificationNamespace,
			Labels:    pkg.SonobuoyDefaultLabels,
		},
	}
	sa.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "",
		Version: "v1",
		Kind:    "ServiceAccount",
	})

	_, err = kclient.CoreV1().ServiceAccounts(pkg.CertificationNamespace).Create(context.TODO(), sa, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("error creating ServiceAccount: %w", err)
	}

	log.Info("Ensuring the tool will run in the privileged environment...")

	// Configure custom RBAC

	// Replacing Sonobuoy's default Admin RBAC not working correctly on upgrades.
	// https://github.com/vmware-tanzu/sonobuoy/blob/5b97033257d0276c7b0d1b20412667a69d79261e/pkg/client/gen.go#L445-L481
	cr := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.PrivilegedClusterRole,
			Namespace: pkg.CertificationNamespace,
			Labels:    pkg.SonobuoyDefaultLabels,
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{"*"},
				Resources: []string{"*"},
				Verbs:     []string{"*"},
			},
			{
				NonResourceURLs: []string{"/metrics", "/metrics/slis", "/logs", "/logs/*"},
				Verbs:           []string{"get"},
			},
		},
	}
	cr.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   rbacv1.GroupName,
		Version: "v1",
		Kind:    "ClusterRole",
	})

	_, err = rbacClient.ClusterRoles().Update(context.TODO(), cr, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("error creating privileged ClusterRole: %w", err)
	}
	log.Infof("Created %s ClusterRole", pkg.PrivilegedClusterRole)

	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.PrivilegedClusterRoleBinding,
			Namespace: pkg.CertificationNamespace,
			Labels:    pkg.SonobuoyDefaultLabels,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      rbacv1.ServiceAccountKind,
				Name:      pkg.SonobuoyServiceAccountName,
				Namespace: pkg.CertificationNamespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     pkg.PrivilegedClusterRole,
		},
	}
	crb.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   rbacv1.GroupName,
		Version: "v1",
		Kind:    "ClusterRoleBinding",
	})

	_, err = rbacClient.ClusterRoleBindings().Update(context.TODO(), crb, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("error creating privileged ClusterRoleBinding: %w", err)
	}
	log.Infof("Created %s ClusterRoleBinding", pkg.PrivilegedClusterRoleBinding)

	// Create the Deployment of dedicated-e2e-controller.
	// The controller watches for new pods failed to schedule, and apply
	// tolerations.
	if r.dedicated {
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      pkg.DedicatedControllerName,
				Namespace: pkg.CertificationNamespace,
				Labels:    pkg.SonobuoyDefaultLabels,
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: ptr.To[int32](1),
				Selector: &metav1.LabelSelector{
					MatchLabels: map[string]string{
						"app": pkg.DedicatedControllerName,
					},
				},
				Template: v1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							"app": pkg.DedicatedControllerName,
						},
					},
					Spec: v1.PodSpec{
						ServiceAccountName: pkg.SonobuoyServiceAccountName,
						Containers: []v1.Container{
							{
								Name:            "controller",
								Image:           r.controllerImage(),
								ImagePullPolicy: v1.PullAlways,
								Command: []string{
									"opct",
									"adm",
									"e2e-dedicated",
									"controller",
								},
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										v1.ResourceCPU:    kresource.MustParse("128m"),
										v1.ResourceMemory: kresource.MustParse("256Mi"),
									},
									Requests: v1.ResourceList{
										v1.ResourceMemory: kresource.MustParse("64Mi"),
									},
								},
							},
						},
					},
				},
			},
		}

		_, err := kclient.AppsV1().Deployments(pkg.CertificationNamespace).Create(context.TODO(), deployment, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("error creating e2e-dedicated-controller deployment: %w", err)
		}
	}

	return nil
}

// controllerImage returns the image for the dedicated-e2e-controller
// deployment. With a custom image repository (disconnected installations)
// the default quay.io image is unreachable, so the CLI image mirrored into
// the repository is used instead, tagged with the running CLI version.
func (r *RunOptions) controllerImage() string {
	return pkg.GetControllerImage(r.imageRepository)
}

// createConfigMap generic way to create the configMap on the certification namespace.
func (r *RunOptions) createConfigMap(kclient kubernetes.Interface, cm *v1.ConfigMap) error {
	_, err := kclient.CoreV1().ConfigMaps(pkg.CertificationNamespace).Create(context.TODO(), cm, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	return nil
}

// resolveProviderConfig resolves the openshift-tests provider configuration
// for the target cluster and stores it for the plugins-config ConfigMap. It
// runs in the pre-run phase, before any resource is created, so a failed
// lookup leaves no partial state behind. In the disconnected workflow the
// lookup is fatal: the disconnected flag can only be delivered through the
// provider configuration, and without it tests tagged
// [Skipped:Disconnected] would silently run and fail on an offline cluster.
// Other workflows keep the warning-only fallback, where the provider flag is
// an optimization and openshift-tests auto-discovery suffices.
func (r *RunOptions) resolveProviderConfig(cli *client.Client) error {
	testProvider, err := r.resolveTestProvider(cli)
	if err != nil {
		if r.mode == plugin.WorkflowDisconnected {
			return fmt.Errorf("resolving provider configuration for disconnected workflow: %w", err)
		}
		log.Warnf("unable to resolve the openshift-tests provider configuration: %v", err)
		return nil
	}
	r.testProvider = testProvider
	return nil
}

// resolveTestProvider returns the openshift-tests --provider configuration
// for the target cluster and workflow. See providerJSONForPlatform.
func (r *RunOptions) resolveTestProvider(cli *client.Client) (string, error) {
	oc, err := coclient.NewForConfig(cli.RestConfig)
	if err != nil {
		return "", fmt.Errorf("creating config client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	infra, err := oc.ConfigV1().Infrastructures().Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading infrastructure cluster: %w", err)
	}
	// Prefer status.platformStatus.type, falling back to spec.platformSpec.type
	// when status is not yet populated.
	platform := ""
	if infra.Status.PlatformStatus != nil {
		platform = string(infra.Status.PlatformStatus.Type)
	}
	if platform == "" {
		platform = string(infra.Spec.PlatformSpec.Type)
	}

	return providerJSONForPlatform(platform, r.mode), nil
}

// providerJSONForPlatform returns the openshift-tests --provider JSON for the
// given infrastructure platform and workflow mode.
//
// Platform External always returns an explicit provider, so tests configured
// to skip on that platform are ignored instead of scheduled as known failures
// (OPCT-357). Platform None returns the skeleton provider that auto-discovery
// resolves it to, but only in the disconnected workflow, which needs a
// provider JSON as the vehicle for the flag; connected runs keep relying on
// auto-discovery.
//
// Disconnected validation is supported on External and None only, so every
// other platform returns an empty string and is left to auto-discovery. The
// disconnected workflow still runs there, with a warning that the
// [Skipped:Disconnected] tests are not filtered.
func providerJSONForPlatform(platform, mode string) string {
	disconnected := mode == plugin.WorkflowDisconnected

	var provider string
	switch {
	case strings.EqualFold(platform, "external"):
		provider = `{"type":"external"}`
	case disconnected && (platform == "" || strings.EqualFold(platform, "none")):
		provider = `{"type":"skeleton"}`
	default:
		if disconnected {
			log.Warnf("disconnected workflow on platform %q: openshift-tests auto-discovers the provider on this platform, so tests tagged [Skipped:Disconnected] will not be filtered", platform)
		}
		return ""
	}

	if disconnected {
		provider = withDisconnectedFlag(provider)
	}
	return provider
}

// withDisconnectedFlag returns providerJSON with Disconnected set to true.
// A config that already carries the flag is returned unchanged.
func withDisconnectedFlag(providerJSON string) string {
	cfg := map[string]interface{}{}
	if err := json.Unmarshal([]byte(providerJSON), &cfg); err != nil {
		return providerJSON
	}
	if disconnected, ok := cfg["Disconnected"].(bool); ok && disconnected {
		return providerJSON
	}
	cfg["Disconnected"] = true
	out, err := json.Marshal(cfg)
	if err != nil {
		return providerJSON
	}
	return string(out)
}

// resolveExtensionsPayloadImage resolves the release payload image used by
// openshift-tests to extract external test binaries. An explicit
// --extensions-payload-image flag always wins. Without the flag, the
// disconnected workflow auto-discovers the mirrored payload by reading the
// cluster's desired release image and rewriting it through the cluster's
// image content source policies (ImageDigestMirrorSet / ImageContentSourcePolicy).
//
// Fatal in the disconnected workflow: without a reachable payload the
// openshift-tests dry-run fails with a confusing timeout error after the
// run starts. Failing here with a clear message is better UX than letting
// the run proceed and die later. Other workflows are unaffected (the flag
// is rejected by validateWorkflow outside disconnected mode).
func (r *RunOptions) resolveExtensionsPayloadImage(cli *client.Client) error {
	if len(r.extensionsPayloadImage) > 0 {
		log.Debugf("extensions payload image: using explicit flag value %s", r.extensionsPayloadImage)
		return nil
	}
	if r.mode != plugin.WorkflowDisconnected {
		return nil
	}

	oc, err := coclient.NewForConfig(cli.RestConfig)
	if err != nil {
		return fmt.Errorf("resolving extensions payload image: unable to create config client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Read the cluster's desired release image (points at the upstream
	// registry, e.g. quay.io/openshift-release-dev/ocp-v5.0-art-dev@sha256:...).
	cv, err := oc.ConfigV1().ClusterVersions().Get(ctx, "version", metav1.GetOptions{})
	if err != nil {
		log.Warnf("unable to read ClusterVersion for extensions payload image discovery: %v", err)
		return fmt.Errorf("--extensions-payload-image is required: unable to auto-discover the release payload (reading ClusterVersion: %w)", err)
	}
	desiredImage := cv.Status.Desired.Image
	desiredVersion := cv.Status.Desired.Version
	if desiredImage == "" || desiredVersion == "" {
		log.Warn("extensions payload image discovery: ClusterVersion has no desired image or version")
		return fmt.Errorf("--extensions-payload-image is required: unable to auto-discover the release payload (ClusterVersion has no desired image or version)")
	}

	// Collect all mirror mappings from ImageDigestMirrorSets (4.12+) and
	// ImageContentSourcePolicies (legacy, operator/v1alpha1).
	var mappings []mirrorMapping

	idmsList, err := oc.ConfigV1().ImageDigestMirrorSets().List(ctx, metav1.ListOptions{})
	if err != nil {
		log.Debugf("ImageDigestMirrorSets not available: %v", err)
	} else {
		for _, idms := range idmsList.Items {
			for _, m := range idms.Spec.ImageDigestMirrors {
				for _, mirror := range m.Mirrors {
					mappings = append(mappings, mirrorMapping{source: m.Source, mirror: string(mirror)})
				}
			}
		}
	}

	// ICSP lives in operator/v1alpha1, not in the config clientset.
	opClient, err := opclient.NewForConfig(cli.RestConfig)
	if err != nil {
		log.Debugf("unable to create operator client for ICSP discovery: %v", err)
	} else {
		icspList, err := opClient.OperatorV1alpha1().ImageContentSourcePolicies().List(ctx, metav1.ListOptions{})
		if err != nil {
			log.Debugf("ImageContentSourcePolicies not available: %v", err)
		} else {
			for _, icsp := range icspList.Items {
				for _, m := range icsp.Spec.RepositoryDigestMirrors {
					for _, mirror := range m.Mirrors {
						mappings = append(mappings, mirrorMapping{source: m.Source, mirror: mirror})
					}
				}
			}
		}
	}

	if len(mappings) == 0 {
		return fmt.Errorf("--extensions-payload-image is required: no image content sources (ImageDigestMirrorSet/ImageContentSourcePolicy) found on the cluster")
	}

	r.extensionsPayloadImage = rewritePullspecThroughMirrors(desiredImage, desiredVersion, mappings)

	if r.extensionsPayloadImage == "" {
		return fmt.Errorf("--extensions-payload-image is required: unable to auto-discover a mirrored payload for %s (desired release %s)", desiredImage, desiredVersion)
	}
	log.Infof("Auto-discovered extensions payload image: %s", r.extensionsPayloadImage)
	return nil
}

// mirrorMapping pairs an ICSP/IDMS source repository with one of its mirrors.
type mirrorMapping struct {
	source string
	mirror string
}

// rewritePullspecThroughMirrors rewrites a release payload pullspec through
// the cluster's image content source mappings. The desired image's repository
// is matched against the source prefixes (longest match wins), the matched
// prefix is replaced with the mirror, and the result is tagged with the
// release version (digest references are unreliable across registries,
// see openshift/oc#1331). Returns an empty string when no mapping matches.
func rewritePullspecThroughMirrors(desiredImage, desiredVersion string, mappings []mirrorMapping) string {
	// Strip the digest or tag to get the bare repository.
	repo := desiredImage
	if idx := strings.Index(repo, "@"); idx >= 0 {
		repo = repo[:idx]
	}
	if idx := strings.LastIndex(repo, ":"); idx >= 0 && !strings.Contains(repo[idx:], "/") {
		repo = repo[:idx]
	}

	rewritten := ""
	bestMatch := ""
	for _, m := range mappings {
		if strings.HasPrefix(repo, m.source) && len(m.source) > len(bestMatch) {
			bestMatch = m.source
			rewritten = m.mirror + repo[len(m.source):]
		}
	}
	if rewritten == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s", rewritten, desiredVersion)
}

// mirroredImage binds an overridable image from pkg.MirroredImages to the
// RunOptions field holding its resolved pullspec.
type mirroredImage struct {
	flag   string
	ref    string
	target *string
}

// mirroredImages are the images that --image-repository rewrites and the user
// may override individually. The set comes from pkg.MirroredImages, which is
// shared with `opct get images` so the mirror list and the rewriting cannot
// drift; this only adds the destination field for each flag.
//
// Images without a flag there (controller, sonobuoy) are resolved elsewhere and
// cannot be overridden alongside --image-repository.
func (r *RunOptions) mirroredImages() []mirroredImage {
	targets := map[string]*string{
		"plugins-image":                &r.PluginsImage,
		"collector-image":              &r.CollectorImage,
		"must-gather-monitoring-image": &r.MustGatherMonitoringImage,
	}
	images := []mirroredImage{}
	for _, img := range pkg.MirroredImages() {
		if img.Flag == "" {
			continue
		}
		target, ok := targets[img.Flag]
		if !ok {
			// Guarded by TestMirroredImagesMatchFlags.
			continue
		}
		images = append(images, mirroredImage{flag: img.Flag, ref: img.Name, target: target})
	}
	return images
}

// captureChangedImageFlags records which mirrorable image flags the user set
// explicitly, so resolveImages can leave those images alone.
func (r *RunOptions) captureChangedImageFlags(flags *pflag.FlagSet) {
	images := r.mirroredImages()
	r.changedImageFlags = make(map[string]bool, len(images))
	for _, img := range images {
		r.changedImageFlags[img.flag] = flags.Changed(img.flag)
	}
}

// validateSonobuoyImageConflict rejects the mutually exclusive combination
// of --sonobuoy-image and --image-repository.
func (r *RunOptions) validateSonobuoyImageConflict() error {
	if r.imageRepository == "" {
		return nil
	}
	defaultSonobuoyImage := pkg.GetSonobuoyImage()
	if r.sonobuoyImage != defaultSonobuoyImage {
		return fmt.Errorf("the image override --sonobuoy-image cannot be used with --image-repository")
	}
	return nil
}

// resolveImages applies --image-repository to all images that were not
// explicitly overridden via their own flag. Explicit flags take precedence
// so that a disconnected run can pin a specific image tag (OPCT-521).
func (r *RunOptions) resolveImages() {
	if r.imageRepository == "" || r.imageRepository == pkg.DefaultToolsRepository {
		return
	}
	log.Infof("Setting up images for custom image repository %s", r.imageRepository)
	r.sonobuoyImage = fmt.Sprintf("%s/%s", r.imageRepository, pkg.SonobuoyImage)
	for _, img := range r.mirroredImages() {
		if r.changedImageFlags[img.flag] {
			continue
		}
		*img.target = fmt.Sprintf("%s/%s", r.imageRepository, img.ref)
	}
}

// Run setup and provision the certification environment.
func (r *RunOptions) Run(cli *client.Client) error {
	var manifests []*manifest.Manifest

	// Image resolution (--image-repository, sonobuoy conflict check) is
	// handled in PreRunE before preflight validations.

	// Let Sonobuoy do some preflight checks before we run
	errs := cli.SClient.PreflightChecks(&sonobuoyclient.PreflightConfig{
		Namespace:           pkg.CertificationNamespace,
		DNSNamespace:        "openshift-dns",
		DNSPodLabels:        []string{"dns.operator.openshift.io/daemonset-dns=default"},
		PreflightChecksSkip: []string{"existingnamespace"}, // Skip namespace check since we create it manually
	})

	if len(errs) > 0 {
		for _, err := range errs {
			log.Error(err)
		}
		if !r.devSkipChecks {
			return fmt.Errorf("preflight checks failed")
		}
		log.Warn("DEVEL MODE, THIS IS NOT SUPPORTED: Skipping preflight checks")
	}

	// Create environment configuration ConfigMaps
	configVersion := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.VersionInfoConfigMapName,
			Namespace: pkg.CertificationNamespace,
		},
		Data: map[string]string{
			"cli-version":      version.Version.Version,
			"cli-commit":       version.Version.Commit,
			"sonobuoy-version": buildinfo.Version,
			"sonobuoy-image":   r.sonobuoyImage,
		},
	}
	configPlugins := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pkg.PluginsVarsConfigMapName,
			Namespace: pkg.CertificationNamespace,
		},
		Data: map[string]string{
			"dev-count":             r.devCount,
			"run-mode":              r.mode,
			"upgrade-target-images": r.upgradeImage,
		},
	}
	if len(r.imageRepository) > 0 {
		configPlugins.Data["mirror-registry"] = r.imageRepository
	}
	// OPCT-512: expose the openshift-tests provider configuration to the
	// plugins via the plugins-config ConfigMap. The plugins read it as the
	// TEST_PROVIDER environment variable to render the --provider flag on the
	// run command, and openshift-tests itself uses the same variable as the
	// default for --provider, which keeps the dry-run suite inventory
	// consistent with the executed command. Resolved in the pre-run phase,
	// before any resource is created.
	if len(r.testProvider) > 0 {
		configPlugins.Data["test-provider"] = r.testProvider
		log.Infof("Setting openshift-tests provider configuration: %s", r.testProvider)
	}
	// Release payload image for openshift-tests external-binary extraction. On
	// disconnected clusters the payload referenced by ClusterVersion is
	// unreachable, so the extraction must be redirected to a mirror.
	if len(r.extensionsPayloadImage) > 0 {
		configPlugins.Data["extensions-payload-image"] = r.extensionsPayloadImage
		log.Infof("Setting openshift-tests extensions payload image: %s", r.extensionsPayloadImage)
	}
	configPlugins.Data["suiteNameKubernetesConformance"] = suiteNameKubernetesConformance
	log.Debugf("Setting configMapData[suiteNameKubernetesConformance] to %s", suiteNameKubernetesConformance)

	if r.verbose {
		versionJSON, err := json.MarshalIndent(configVersion, "", "  ")
		if err != nil {
			log.Warnf("Unable to marshal ConfigMap %s for printing: %v", configVersion.Name, err)
		} else {
			fmt.Printf("\n---\n# ConfigMap: %s\n---\n%s\n", configVersion.Name, string(versionJSON))
		}

		pluginsJSON, err := json.MarshalIndent(configPlugins, "", "  ")
		if err != nil {
			log.Warnf("Unable to marshal ConfigMap %s for printing: %v", configPlugins.Name, err)
		} else {
			fmt.Printf("\n---\n# ConfigMap: %s\n---\n%s\n", configPlugins.Name, string(pluginsJSON))
		}
	}

	if r.dryRun {
		log.Debugf("Dry-run mode enabled, skipping creation of environment configuration ConfigMaps")
	} else {
		if err := r.createConfigMap(cli.KClient, configVersion); err != nil {
			return err
		}
		if err := r.createConfigMap(cli.KClient, configPlugins); err != nil {
			return err
		}
	}

	// Loading Plugins configurations / manifests
	if r.plugins == nil || len(*r.plugins) == 0 {
		log.Debugf("Loading default plugins")
		var err error
		manifests, err = loadPluginManifests(r)
		if err != nil {
			return err
		}
	} else {
		// User provided their own plugins at command line
		log.Debugf("Loading plugins specific at command line")
		for _, p := range *r.plugins {
			// Print custom plugin manifest if flag is enabled
			if r.verbose {
				pluginData, err := os.ReadFile(p)
				if err != nil {
					log.Warnf("Unable to read plugin file for printing: %s: %v", p, err)
				} else {
					fmt.Printf("\n---\n# Custom plugin manifest: %s\n---\n%s\n", p, string(pluginData))
				}
			}

			asset, err := loader.LoadDefinitionFromFile(p)
			if err != nil {
				return err
			}
			manifests = append(manifests, asset)
		}
	}

	if len(manifests) == 0 {
		return fmt.Errorf("no validation plugins to run")
	}

	// Fill out the aggregator and worker configs
	aggConfig := config.New()
	if r.timeout > 0 {
		aggConfig.Aggregation.TimeoutSeconds = r.timeout
	}
	if r.sonobuoyImage != "" {
		aggConfig.WorkerImage = r.sonobuoyImage
	}

	// Set aggregator deployment namespace
	aggConfig.Namespace = pkg.CertificationNamespace

	// Ignore Existing SA created on preflight
	aggConfig.ExistingServiceAccount = true
	aggConfig.ServiceAccountName = pkg.SonobuoyServiceAccountName
	aggConfig.SecurityContextMode = "none"

	// Fill out the Run configuration
	runConfig := &sonobuoyclient.RunConfig{
		GenConfig: sonobuoyclient.GenConfig{
			Config:             aggConfig,
			EnableRBAC:         false, // RBAC is created in preflight
			ImagePullPolicy:    config.DefaultSonobuoyPullPolicy,
			StaticPlugins:      manifests,
			PluginEnvOverrides: nil, // TODO We'll use this later
		},
	}

	// If dry-run mode is enabled, exit before running tests
	if r.dryRun {
		log.Debugf("Dry-run mode enabled: exiting before running tests")
		return nil
	}

	err := cli.SClient.Run(runConfig)
	return err
}

func checkClusterOperators(configClient coclient.Interface) []error {
	var result []error
	// List all Cluster Operators
	coList, err := configClient.ConfigV1().ClusterOperators().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return []error{err}
	}

	// Each Cluster Operator should be available, not progressing, and not degraded
	for _, co := range coList.Items {
		for _, cond := range co.Status.Conditions {
			switch cond.Type {
			case configv1.OperatorAvailable:
				if cond.Status == configv1.ConditionFalse {
					result = append(result, fmt.Errorf("%s is unavailable", co.Name))
				}
			case configv1.OperatorProgressing:
				if cond.Status == configv1.ConditionTrue {
					result = append(result, fmt.Errorf("%s is still progressing", co.Name))
				}
			case configv1.OperatorDegraded:
				if cond.Status == configv1.ConditionTrue {
					result = append(result, fmt.Errorf("%s is in degraded state", co.Name))
				}
			}
		}
	}

	return result
}

// waitForClusterOperators waits for all cluster operators to be ready with retry logic.
// It polls cluster operators at the specified interval until all are ready or timeout is reached.
func waitForClusterOperators(ctx context.Context, configClient coclient.Interface, retryInterval time.Duration) error {
	log.Info("Waiting for cluster operators to become ready...")

	var lastErrors []error
	attempt := 0

	err := utilwait.PollUntilContextCancel(ctx, retryInterval, true, func(ctx context.Context) (bool, error) {
		attempt++

		// Check cluster operators
		errs := checkClusterOperators(configClient)

		if len(errs) == 0 {
			// All operators are ready
			log.Info("All cluster operators are ready")
			return true, nil
		}

		// Store errors for final reporting
		lastErrors = errs

		// Log transient failures as warnings
		if attempt == 1 {
			log.Warnf("Cluster operators are not ready yet (attempt %d), will retry every %s", attempt, retryInterval)
		} else {
			log.Debugf("Cluster operators still not ready (attempt %d): %d operator(s) not in ready state", attempt, len(errs))
		}

		// Log details of which operators are not ready (only at debug level to avoid spam)
		for _, err := range errs {
			log.Debugf("  - %v", err)
		}

		// Continue polling
		return false, nil
	})

	if err != nil {
		// Check if it's a timeout
		if err == context.DeadlineExceeded {
			// Provide detailed error message with last known state
			log.Errorf("Timeout waiting for cluster operators to become ready after %d attempts", attempt)
			log.Error("The following operators are not in ready state:")
			for _, opErr := range lastErrors {
				log.Errorf("  - %v", opErr)
			}
			return fmt.Errorf("timeout waiting for cluster operators to become ready: %d operator(s) still not ready after %d attempts: %v", len(lastErrors), attempt, lastErrors)
		}
		return err
	}

	return nil
}

// Check registry is in managed state. We assume Cluster Operator is stable.
func checkRegistry(irClient irclient.Interface) (bool, error) {
	irConfig, err := irClient.ImageregistryV1().Configs().Get(context.TODO(), "cluster", metav1.GetOptions{})
	if err != nil {
		return false, err
	}

	if irConfig.Spec.ManagementState != operatorv1.Managed {
		return false, nil
	}

	return true, nil
}
