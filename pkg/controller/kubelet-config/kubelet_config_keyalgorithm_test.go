package kubeletconfig

import (
	"context"
	"testing"

	osev1 "github.com/openshift/api/config/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/test/helpers"
)

// renderedKubeletConfigBytes returns the raw /etc/kubernetes/kubelet.conf from a generated MachineConfig.
// It does not decode into the vendored KubeletConfiguration type, so it shows exactly what the node gets.
func renderedKubeletConfigBytes(t *testing.T, ctrl *Controller, mcName string) string {
	t.Helper()

	mc, err := ctrl.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), mcName, metav1.GetOptions{})
	require.NoError(t, err)
	ign, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	require.NoError(t, err)

	for _, file := range ign.Storage.Files {
		if file.Path != kubeletConfigPath {
			continue
		}
		contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
		require.NoError(t, err)
		return string(contents)
	}

	t.Fatalf("%s does not contain %s", mcName, kubeletConfigPath)
	return ""
}

// The kubelet's clientCertificateKeyAlgorithm and serverCertificateKeyAlgorithm (Kubernetes 1.38,
// used for ML-DSA kubelet certificates) must survive the decode/merge/encode round trip and reach
// kubelet.conf. With the 1.37 kubelet config types the MCO silently dropped them while the
// KubeletConfig still reported success.
func TestKubeletConfigCertificateKeyAlgorithms(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)

			f.ccLister = append(f.ccLister, newControllerConfig(ctrlcommon.ControllerConfigName, platform))
			f.mcpLister = append(f.mcpLister, helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0"))

			kc := newKubeletConfig("mldsa-keys", &kubeletconfigv1beta1.KubeletConfiguration{}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/worker", ""))
			// Raw JSON on purpose, so the test also compiles against kubelet config types that lack the fields.
			kc.Spec.KubeletConfig = &runtime.RawExtension{Raw: []byte(`{
				"tlsMinVersion": "VersionTLS13",
				"clientCertificateKeyAlgorithm": "ML-DSA-65",
				"serverCertificateKeyAlgorithm": "ML-DSA-65"
			}`)}
			kc.Spec.TLSSecurityProfile = &osev1.TLSSecurityProfile{Type: osev1.TLSProfileModernType, Modern: &osev1.ModernTLSProfile{}}

			f.mckLister = append(f.mckLister, kc)
			f.objects = append(f.objects, kc)

			ctrl := f.newController(fgHandler)
			require.NoError(t, ctrl.syncHandler(getKey(kc, t)))

			got := renderedKubeletConfigBytes(t, ctrl, "99-worker-generated-kubelet")
			require.Contains(t, got, "clientCertificateKeyAlgorithm: ML-DSA-65")
			require.Contains(t, got, "serverCertificateKeyAlgorithm: ML-DSA-65")
			require.Contains(t, got, "tlsMinVersion: VersionTLS13")
		})
	}
}
