package operator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/klog/v2"

	configv1 "github.com/openshift/api/config/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	templatectrl "github.com/openshift/machine-config-operator/pkg/controller/template"
)

type manifest struct {
	name     string
	data     []byte
	filename string
	// mode is the file mode to write; zero means defaultManifestFileMode.
	mode os.FileMode
}

// defaultManifestFileMode is the mode of bootstrap assets unless a manifest
// asks for a stricter one.
const defaultManifestFileMode os.FileMode = 0o644

// bgpVIPPeersFileMode is the mode of the bootstrap node's frr-peers.json,
// which carries the resolved BGP peer passwords; it matches the 0600 the
// MachineConfig gives the same file on the cluster nodes. The installer copies
// the asset into /etc/kubernetes/static-pod-resources without forcing a mode,
// so the installed file keeps it.
const bgpVIPPeersFileMode os.FileMode = 0o600

// RenderBootstrap writes to destinationDir static Pods.
func RenderBootstrap(
	dependenciesFiles BootstrapDependenciesFiles,
	imgs *ctrlcommon.Images,
	destinationDir, releaseImage string,
) error {
	dependencies, err := NewBootstrapDependencies(dependenciesFiles)
	if err != nil {
		return fmt.Errorf("parsing dependencies for MCO bootstrap: %w", err)
	}

	config, err := buildSpec(dependencies, imgs, releaseImage)
	if err != nil {
		return fmt.Errorf("building spec for MCO bootstrap: %w", err)
	}

	manifests := []manifest{
		{
			name:     "manifests/machineconfigcontroller/controllerconfig.yaml",
			filename: "bootstrap/manifests/machineconfigcontroller-controllerconfig.yaml",
		}, {
			name:     "manifests/master.machineconfigpool.yaml",
			filename: "bootstrap/manifests/master.machineconfigpool.yaml",
		}, {
			name:     "manifests/worker.machineconfigpool.yaml",
			filename: "bootstrap/manifests/worker.machineconfigpool.yaml",
		}, {
			name:     "manifests/bootstrap-pod-v2.yaml",
			filename: "bootstrap/machineconfigoperator-bootstrap-pod.yaml",
		}, {
			data:     []byte(dependencies.PullSecret),
			filename: "bootstrap/manifests/machineconfigcontroller-pull-secret",
		}, {
			name:     "manifests/machineconfigserver/csr-bootstrap-role-binding.yaml",
			filename: "manifests/csr-bootstrap-role-binding.yaml",
		}, {
			name:     "manifests/machineconfigserver/kube-apiserver-serving-ca-configmap.yaml",
			filename: "manifests/kube-apiserver-serving-ca-configmap.yaml",
		},
	}

	if dependencies.Infrastructure.Status.ControlPlaneTopology == configv1.HighlyAvailableArbiterMode {
		manifests = append(manifests, manifest{
			name:     "manifests/arbiter.machineconfigpool.yaml",
			filename: "bootstrap/manifests/arbiter.machineconfigpool.yaml",
		})
	}

	manifests = appendManifestsByPlatform(manifests, dependencies.Infrastructure)

	for _, m := range manifests {
		var b []byte
		var err error
		switch {
		case m.name != "":
			klog.Info(m.name)
			b, err = renderAsset(config, m.name)
			if err != nil {
				return err
			}
		case len(m.data) > 0:
			b = m.data
		default:
			continue
		}

		if err := writeManifest(destinationDir, m, b); err != nil {
			return err
		}
	}
	return nil
}

// writeManifest writes one rendered bootstrap asset under destinationDir with
// the manifest's mode. An explicit (stricter) mode is also enforced on a file
// that already exists, which the open mode alone would leave untouched; it is
// applied right after the file is opened (and truncated), before any content
// is written.
func writeManifest(destinationDir string, m manifest, data []byte) error {
	path := filepath.Join(destinationDir, m.filename)
	dirname := filepath.Dir(path)
	if err := os.MkdirAll(dirname, 0o755); err != nil {
		return err
	}
	mode := m.mode
	if mode == 0 {
		mode = defaultManifestFileMode
	}
	// Disable gosec here to avoid throwing
	// G302/G306: Expect file permissions to be 0600 or less
	// #nosec
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if m.mode != 0 {
		if err := f.Chmod(m.mode); err != nil {
			// Keep the primary error; report a close failure as well.
			return errors.Join(err, f.Close())
		}
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}

func buildSpec(dependencies *BootstrapDependencies, imgs *ctrlcommon.Images, releaseImage string) (*renderConfig, error) {

	// create ControllerConfigSpec
	spec, err := createDiscoveredControllerConfigSpec(
		dependencies.Infrastructure,
		dependencies.Network,
		dependencies.Proxy,
		dependencies.DNS)
	if err != nil {
		return nil, err
	}

	// BGP-based VIP management renders frr-k8s and kube-vip static pods at
	// bootstrap; without their images the manifests would carry empty image
	// fields and the install dies much later with no useful signal.
	if ctrlcommon.IsBGPVIPManagement(dependencies.Infrastructure) {
		if imgs.FRRK8s == "" || imgs.KubeVip == "" {
			return nil, fmt.Errorf("BGP-based VIP management is enabled but the frr-k8s (%q) or kube-vip (%q) image is missing from the release payload", imgs.FRRK8s, imgs.KubeVip)
		}
	}

	if dependencies.AdditionalTrustBundle != "" {
		spec.AdditionalTrustBundle = []byte(dependencies.AdditionalTrustBundle)
	}

	if dependencies.CloudConfig != "" {
		spec.CloudProviderConfig = dependencies.CloudConfig
	}

	// Append the kube-ca if given.
	if dependencies.KubeAPIServerServingCA != "" {
		spec.KubeAPIServerServingCAData = []byte(dependencies.KubeAPIServerServingCA)
	}
	// Set the cloud-provider CA if given.
	if dependencies.CloudProviderCA != "" {
		spec.CloudProviderCAData = []byte(dependencies.CloudProviderCA)
	}

	spec.RootCAData = []byte(dependencies.MCSCA)
	spec.BGPVIPPeersJSON = dependencies.BGPVIPPeersJSON
	spec.PullSecret = nil
	spec.BaseOSContainerImage = imgs.BaseOSContainerImage
	spec.BaseOSExtensionsContainerImage = imgs.BaseOSExtensionsContainerImage
	spec.ReleaseImage = releaseImage
	spec.Images = map[string]string{
		templatectrl.MachineConfigOperatorKey: imgs.MachineConfigOperator,

		templatectrl.APIServerWatcherKey:    imgs.MachineConfigOperator,
		templatectrl.InfraImageKey:          imgs.InfraImage,
		templatectrl.KeepalivedKey:          imgs.Keepalived,
		templatectrl.CorednsKey:             imgs.Coredns,
		templatectrl.HaproxyKey:             imgs.Haproxy,
		templatectrl.BaremetalRuntimeCfgKey: imgs.BaremetalRuntimeCfg,
		templatectrl.KubeRbacProxyKey:       imgs.KubeRbacProxy,
		templatectrl.DockerRegistryKey:      imgs.DockerRegistry,
		templatectrl.FRRK8sKey:              imgs.FRRK8s,
		templatectrl.KubeVIPKey:             imgs.KubeVip,
	}

	config := getRenderConfig("", dependencies.KubeAPIServerServingCA, spec,
		&imgs.RenderConfigImages, dependencies.Infrastructure, nil, nil, "2", nil, "")
	// The resolved peers file is only rendered into the bootstrap node's own
	// frr-peers.json; the ControllerConfig above carries the references.
	config.BGPVIPPeersFileJSON = dependencies.BGPVIPPeersFileJSON
	return config, nil
}

func appendManifestsByPlatform(manifests []manifest, infra *configv1.Infrastructure) []manifest {
	lbType := configv1.LoadBalancerTypeOpenShiftManagedDefault
	var vipManagement configv1.VIPManagementType
	if infra.Status.PlatformStatus.BareMetal != nil {
		if infra.Status.PlatformStatus.BareMetal.LoadBalancer != nil {
			lbType = infra.Status.PlatformStatus.BareMetal.LoadBalancer.Type
		}
		if ctrlcommon.IsBGPVIPManagement(infra) {
			vipManagement = configv1.VIPManagementTypeBGP
		}
		// dual-stack clusters carry one API VIP per address family; the
		// bootstrap node then needs one kube-vip instance per family
		dualStackVIPs := len(infra.Status.PlatformStatus.BareMetal.APIServerInternalIPs) > 1
		manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.BareMetalPlatformType)), lbType, vipManagement, dualStackVIPs)
	}

	if infra.Status.PlatformStatus.OpenStack != nil {
		if infra.Status.PlatformStatus.OpenStack.LoadBalancer != nil {
			lbType = infra.Status.PlatformStatus.OpenStack.LoadBalancer.Type
		}
		manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.OpenStackPlatformType)), lbType, "", false)
	}

	if infra.Status.PlatformStatus.Ovirt != nil {
		if infra.Status.PlatformStatus.Ovirt.LoadBalancer != nil {
			lbType = infra.Status.PlatformStatus.Ovirt.LoadBalancer.Type
		}
		manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.OvirtPlatformType)), lbType, "", false)
	}

	if infra.Status.PlatformStatus.VSphere != nil {
		// TODO(mko) It is not clear why for user-managed LB and for ELB we want to skip CoreDNS as every
		// other platform deploys CoreDNS without keepalived, and only vSphere skips both.
		// As this only refactors the existing code, I do not want to change this behaviour.

		// vSphere allows setting user-managed LB by simply leaving the VIPs in PlatformStatus empty.
		if len(infra.Status.PlatformStatus.VSphere.APIServerInternalIPs) == 0 {
			return manifests
		}
		if infra.Status.PlatformStatus.VSphere.LoadBalancer != nil {
			if infra.Status.PlatformStatus.VSphere.LoadBalancer.Type != configv1.LoadBalancerTypeOpenShiftManagedDefault {
				return manifests
			}
		}
		manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.VSpherePlatformType)), lbType, "", false)
	}

	if infra.Status.PlatformStatus.Nutanix != nil {
		if infra.Status.PlatformStatus.Nutanix.LoadBalancer != nil {
			lbType = infra.Status.PlatformStatus.Nutanix.LoadBalancer.Type
		}
		manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.NutanixPlatformType)), lbType, "", false)
	}

	if infra.Status.PlatformStatus.GCP != nil {
		// Generate just the CoreDNS manifests for the GCP platform only when the DNSType is `ClusterHosted`.
		if infra.Status.PlatformStatus.GCP.CloudLoadBalancerConfig != nil && infra.Status.PlatformStatus.GCP.CloudLoadBalancerConfig.DNSType == configv1.ClusterHostedDNSType {
			// We do not need the keepalived manifests to be generated because the cloud default Load Balancers are in use.
			// So, setting the lbType to `UserManaged` although the default cloud LBs are not user managed.
			lbType = configv1.LoadBalancerTypeUserManaged
			manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.GCPPlatformType)), lbType, "", false)
		}
	}
	if infra.Status.PlatformStatus.AWS != nil {
		// Generate just the CoreDNS manifests for the AWS platform only when the DNSType is `ClusterHosted`.
		if infra.Status.PlatformStatus.AWS.CloudLoadBalancerConfig != nil && infra.Status.PlatformStatus.AWS.CloudLoadBalancerConfig.DNSType == configv1.ClusterHostedDNSType {
			// We do not need the keepalived manifests to be generated because the cloud default Load Balancers are in use.
			// So, setting the lbType to `UserManaged` although the default cloud LBs are not user managed.
			lbType = configv1.LoadBalancerTypeUserManaged
			manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.AWSPlatformType)), lbType, "", false)
		}
	}
	if infra.Status.PlatformStatus.Azure != nil {
		// Generate just the CoreDNS manifests for the Azure platform only when the DNSType is `ClusterHosted`.
		if infra.Status.PlatformStatus.Azure.CloudLoadBalancerConfig != nil && infra.Status.PlatformStatus.Azure.CloudLoadBalancerConfig.DNSType == configv1.ClusterHostedDNSType {
			// We do not need the keepalived manifests to be generated because the cloud default Load Balancers are in use.
			// So, setting the lbType to `UserManaged` although the default cloud LBs are not user managed.
			lbType = configv1.LoadBalancerTypeUserManaged
			manifests = getPlatformManifests(manifests, strings.ToLower(string(configv1.AzurePlatformType)), lbType, "", false)
		}
	}

	return manifests
}

func getPlatformManifests(manifests []manifest, platformName string, lbType configv1.PlatformLoadBalancerType, vipManagement configv1.VIPManagementType, dualStackVIPs bool) []manifest {
	var corednsName string
	var corefileName string
	switch platformName {
	case strings.ToLower(string(configv1.GCPPlatformType)), strings.ToLower(string(configv1.AWSPlatformType)), strings.ToLower(string(configv1.AzurePlatformType)):
		corednsName = "manifests/cloud-platform-alt-dns/coredns.yaml"
		corefileName = "manifests/cloud-platform-alt-dns/coredns-corefile.tmpl"
	default:
		corednsName = "manifests/on-prem/coredns.yaml"
		corefileName = "manifests/on-prem/coredns-corefile.tmpl"
	}

	platformManifests := append([]manifest{},
		manifest{
			name:     corednsName,
			filename: platformName + "/manifests/coredns.yaml",
		},
		manifest{
			name:     corefileName,
			filename: platformName + "/static-pod-resources/coredns/Corefile.tmpl",
		},
	)

	if lbType == configv1.LoadBalancerTypeOpenShiftManagedDefault || lbType == "" {
		if vipManagement == "BGP" {
			platformManifests = append(platformManifests,
				manifest{name: "manifests/on-prem/0000-frr-k8s.yaml", filename: platformName + "/manifests/0000-frr-k8s.yaml"},
				manifest{name: "manifests/on-prem/frr.conf.tmpl", filename: platformName + "/static-pod-resources/frr-k8s/frr.conf.tmpl"},
				manifest{name: "manifests/on-prem/frr-peers.json.tmpl", filename: platformName + "/static-pod-resources/frr-k8s/frr-peers.json", mode: bgpVIPPeersFileMode},
				manifest{name: "manifests/on-prem/frr-startup-daemons", filename: platformName + "/static-pod-resources/frr-k8s/startup/daemons"},
				manifest{name: "manifests/on-prem/frr-startup-vtysh.conf", filename: platformName + "/static-pod-resources/frr-k8s/startup/vtysh.conf"},
				manifest{name: "manifests/on-prem/0010-kube-vip-api.yaml", filename: platformName + "/manifests/0010-kube-vip-api.yaml"},
			)
			if dualStackVIPs {
				platformManifests = append(platformManifests,
					manifest{name: "manifests/on-prem/0011-kube-vip-api-secondary.yaml", filename: platformName + "/manifests/0011-kube-vip-api-secondary.yaml"},
				)
			}
		} else {
			platformManifests = append(platformManifests,
				manifest{
					name:     "manifests/on-prem/keepalived.yaml",
					filename: platformName + "/manifests/keepalived.yaml",
				},
				manifest{
					name:     "manifests/on-prem/keepalived.conf.tmpl",
					filename: platformName + "/static-pod-resources/keepalived/keepalived.conf.tmpl",
				},
			)
		}
	}

	return append(manifests, platformManifests...)
}
