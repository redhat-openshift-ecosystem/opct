# User Installation Guide - Disconnected Installations

## Prerequisites

- Disconnected Mirror Image Registry created
- [Private cluster installed][ocp-private]
- [You created a registry on your mirror host][ocp-registry]

## Configuring the Disconnected Mirror Registry

### Mirror images used by conformance suite

1. Extract the `openshift-tests` executable associated with the version of OpenShift you are installing.
_Note:_ The pull secret must contain both your OpenShift pull secret as well as credentials for the disconnected mirror registry.

~~~sh
PULL_SECRET=/path/to/pull-secret
OPENSHIFT_TESTS_IMAGE=$(oc get is -n openshift tests -o=jsonpath='{.spec.tags[0].from.name}')
oc image extract -a ${PULL_SECRET} "${OPENSHIFT_TESTS_IMAGE}" --file="/usr/bin/openshift-tests"
chmod +x openshift-tests
~~~

2. Extract the images and the location to where they are to be mirrored from the `openshift-tests` executable.

~~~sh
TARGET_REPO=target-registry.net/opct
./openshift-tests images --to-repository ${TARGET_REPO} > images-to-mirror
~~~

### Mirror images used by test environment

1. Append images used by OPCT to the `images-to-mirror` list:

~~~sh
./opct get images --to-repository ${TARGET_REPO} >> images-to-mirror
~~~

2. If you are running v0.7.0-rc.1 or earlier, `opct get images` does not list the OPCT dedicated controller image — mirror it manually as well. See [OPCT-520](https://redhat.atlassian.net/browse/OPCT-520) for more information:

> Replace `<version>` to the value of OPCT CLI version you are using (`opct version`)

~~~sh
echo "quay.io/opct/opct:<version> ${TARGET_REPO}/opct:<version>" >> images-to-mirror
~~~


### Mirror the images

1. Mirror the images to the disconnected mirror registry:

~~~sh
oc image mirror -a ${PULL_SECRET} -f images-to-mirror
~~~

### Mirror the upgrade target payload

To upgrade a disconnected cluster, the upgrade target release payload must
also be mirrored to a registry reachable from the cluster:

~~~sh
TARGET_RELEASE=<target-release-pullspec>
TARGET_VERSION=$(oc adm release info -a "${PULL_SECRET}" "${TARGET_RELEASE}" -o jsonpath='{.metadata.version}')
oc adm release mirror -a ${PULL_SECRET} \
    --from="${TARGET_RELEASE}" \
    --to-release-image="${TARGET_REPO}/release:${TARGET_VERSION}" \
    --to="${TARGET_REPO}/release"
~~~

Apply the image content sources printed by the command to the cluster, so
nodes can pull the target payload images through the mirror.

When running OPCT in upgrade mode, point the upgrade at the mirrored
payload — the plugin reads the mirrored payload to locate the external
test binaries automatically:

~~~sh
opct run --workflow=upgrade \
    --image-repository="${TARGET_REPO}" \
    --upgrade-to-image="${TARGET_REPO}/release:${TARGET_VERSION}"
~~~

If the upgrade target is not reachable from the cluster, OPCT fails fast
with an actionable message instead of timing out during the test binary
extraction.

## Generating the Report

Run `opct report` from a machine with internet access. It fetches the
test documentation and the baseline used to filter known failures; on a
disconnected machine both are skipped, so the report lists failures that
a connected run would exclude. The report itself is still generated.

## Preparing Your Cluster

- The Insights operator must be disabled prior to running tests. See [Disabling insights operator][disable-insights]
- The [Image Registry Operator][registry-operator] must be configured and available

For additional details and configuration options, see the [User Guide][index.md].

[index.md]: ./index.md
[ocp-private]: https://docs.openshift.com/container-platform/latest/installing/installing_bare_metal/installing-restricted-networks-bare-metal.html
[ocp-registry]: https://docs.openshift.com/container-platform/latest/installing/disconnected_install/installing-mirroring-installation-images.html#installing-mirroring-installation-images
[disable-insights]: https://docs.openshift.com/container-platform/latest/support/remote_health_monitoring/opting-out-of-remote-health-reporting.html
[registry-operator]: https://docs.openshift.com/container-platform/latest/registry/index.html
