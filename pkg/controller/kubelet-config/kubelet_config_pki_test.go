package kubeletconfig

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	configv1alpha1 "github.com/openshift/api/config/v1alpha1"
	"github.com/openshift/api/features"
	"github.com/openshift/library-go/pkg/pki"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/pkg/version"
	"github.com/openshift/machine-config-operator/test/helpers"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

func ecdsaKey(curve configv1alpha1.PKIECDSACurve) configv1alpha1.PKIKeyConfig {
	return configv1alpha1.PKIKeyConfig{
		Algorithm: configv1alpha1.PKIKeyAlgorithmECDSA,
		ECDSA:     configv1alpha1.PKIECDSAKeyConfig{Curve: curve},
	}
}

func rsaKey(bits int32) configv1alpha1.PKIKeyConfig {
	return configv1alpha1.PKIKeyConfig{
		Algorithm: configv1alpha1.PKIKeyAlgorithmRSA,
		RSA:       configv1alpha1.PKIRSAKeyConfig{KeySize: bits},
	}
}

func namedKey(name string, key configv1alpha1.PKIKeyConfig) configv1alpha1.PKINamedCertificateConfig {
	return configv1alpha1.PKINamedCertificateConfig{
		Name:                 name,
		PKICertificateConfig: configv1alpha1.PKICertificateConfig{Key: key},
	}
}

func TestKubeletPKIResolution(t *testing.T) {
	p256, p384 := ecdsaKey("P256"), ecdsaKey("P384")
	// Matches only examines the public key's curve or modulus length.
	publicKeys := map[kubeletconfigv1beta1.CertificateKeyAlgorithmType]crypto.PublicKey{
		"ECDSA-P256": &ecdsa.PublicKey{Curve: elliptic.P256()},
		"ECDSA-P384": &ecdsa.PublicKey{Curve: elliptic.P384()},
		"RSA-2048":   &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), 2047)},
		"RSA-3072":   &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), 3071)},
		"RSA-4096":   &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), 4095)},
	}

	for _, tc := range []struct {
		name                       string
		defaultKey, client, server configv1alpha1.PKIKeyConfig
		named                      []configv1alpha1.PKINamedCertificateConfig
		wantClient, wantServer     kubeletconfigv1beta1.CertificateKeyAlgorithmType
		wantErr                    string
	}{
		{name: "defaults", defaultKey: p384, wantClient: "ECDSA-P384", wantServer: "ECDSA-P384"},
		{name: "category overrides", defaultKey: p256, client: rsaKey(3072), server: rsaKey(4096), wantClient: "RSA-3072", wantServer: "RSA-4096"},
		{name: "named client overrides category", defaultKey: rsaKey(2048), client: p256,
			named:      []configv1alpha1.PKINamedCertificateConfig{namedKey("openshift.io/kubelet-client", p384)},
			wantClient: "ECDSA-P384", wantServer: "RSA-2048"},
		{name: "named server, empty client and unrelated key", defaultKey: rsaKey(2048), client: p384, server: p256,
			named: []configv1alpha1.PKINamedCertificateConfig{
				namedKey("other.io/kubelet-client", rsaKey(4096)), {Name: "openshift.io/kubelet-client"}, namedKey("openshift.io/kubelet-server", rsaKey(3072)),
			}, wantClient: "ECDSA-P384", wantServer: "RSA-3072"},
		{name: "legacy exceptions", defaultKey: rsaKey(2048),
			named:      []configv1alpha1.PKINamedCertificateConfig{namedKey("openshift.io/kubelet-client", p256), namedKey("openshift.io/kubelet-server", p256)},
			wantClient: "ECDSA-P256", wantServer: "ECDSA-P256"},
		{name: "missing defaults even with overrides", client: p384, server: p384, wantErr: "defaults"},
		{name: "unsupported server curve", defaultKey: p384, server: ecdsaKey("P521"), wantErr: "openshift.io/kubelet-server"},
		{name: "invalid client key size", defaultKey: p384, client: rsaKey(2500), wantErr: "openshift.io/kubelet-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var spec configv1alpha1.PKISpec
			spec.Certificates.Defaults.Key = tc.defaultKey
			spec.Certificates.ClientCertificates.Key = tc.client
			spec.Certificates.ServerCertificates.Key = tc.server
			spec.Certificates.NamedCertificates = tc.named
			opts, err := NewRenderOptions(nil, ctrlcommon.TLSGroupsOptions{}, pki.NewStaticConfigProvider(spec))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantClient, opts.clientKey)
			require.Equal(t, tc.wantServer, opts.serverKey)

			// Guard against drift between MCO's parameter selection and library-go's generator selection.
			client, err := pki.ResolveCertificateConfig(spec.Certificates, pki.CertificateTypeClient, kubeletClientCertificate)
			require.NoError(t, err)
			require.NoError(t, client.Key.Matches(publicKeys[opts.clientKey]))
			server, err := pki.ResolveCertificateConfig(spec.Certificates, pki.CertificateTypeServer, kubeletServerCertificate)
			require.NoError(t, err)
			require.NoError(t, server.Key.Matches(publicKeys[opts.serverKey]))
		})
	}
}

// The transitional create-only seed is indistinguishable from an intentional
// RSA-2048 policy. Only the expanded Legacy profile carries the P-256 pins.
func TestKubeletPKITransitionalSeed(t *testing.T) {
	var spec configv1alpha1.PKISpec
	require.NoError(t, yaml.Unmarshal([]byte(`certificateManagement:
  mode: Custom
  custom:
    defaults:
      key:
        algorithm: RSA
        rsa:
          keySize: 2048
`), &spec))
	opts, err := NewRenderOptions(nil, ctrlcommon.TLSGroupsOptions{}, pki.NewStaticConfigProvider(spec))
	require.NoError(t, err)
	cfg := &kubeletconfigv1beta1.KubeletConfiguration{}
	opts.applyCertificateKeys(cfg)
	require.Equal(t, ptr.To(kubeletconfigv1beta1.CertificateKeyAlgorithmRSA2048), cfg.ClientCertificateKeyAlgorithm)
	require.Equal(t, ptr.To(kubeletconfigv1beta1.CertificateKeyAlgorithmRSA2048), cfg.ServerCertificateKeyAlgorithm)
}

func TestKubeletPKIDisabled(t *testing.T) {
	ctrl := newFixture(t).newController(nil)
	require.Nil(t, ctrl.pkiConfigProvider)
	require.Nil(t, ctrl.pkiListerSynced)
}

func TestKubeletPKIReconciliation(t *testing.T) {
	f := newFixture(t)
	f.ccLister = append(f.ccLister, newControllerConfig(ctrlcommon.ControllerConfigName, configv1.AWSPlatformType))
	f.nodeLister = append(f.nodeLister, createNewDefaultNodeconfig())
	f.featLister = append(f.featLister, createNewDefaultFeatureGate())
	f.mcpLister = append(f.mcpLister, helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0"),
		helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0"))
	kc := newKubeletConfig("override", &kubeletconfigv1beta1.KubeletConfiguration{
		ClientCertificateKeyAlgorithm: ptr.To(kubeletconfigv1beta1.CertificateKeyAlgorithmRSA4096),
	}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/worker", ""))
	f.mckLister = append(f.mckLister, kc)
	f.objects = append(f.objects, kc)

	ctrl := f.newController(ctrlcommon.NewFeatureGatesHardcodedHandler([]configv1.FeatureGateName{features.FeatureGateConfigurablePKI}, nil))
	ctx := t.Context()
	go f.configInformers.Config().V1alpha1().PKIs().Informer().Run(ctx.Done())
	require.True(t, cache.WaitForCacheSync(ctx.Done(), ctrl.pkiListerSynced))
	recorder := record.NewFakeRecorder(32)
	ctrl.eventRecorder = recorder
	require.NoError(t, ctrl.syncNodeConfigHandler("cluster"))
	require.NotEmpty(t, recorder.Events)
	require.Contains(t, <-recorder.Events, "Warning KubeletPKIInvalid")
	require.NotContains(t, renderedKubeletConfigBytes(t, ctrl, "98-master-generated-kubelet"), "CertificateKeyAlgorithm:")

	// Drive the real informer through the fake config client. Never edit the
	// KubeletConfig or change the controller version to force a re-render.
	syncPKI := func() error {
		t.Helper()
		require.Eventually(t, func() bool { return ctrl.nodeConfigQueue.Len() > 0 }, 5*time.Second, 10*time.Millisecond)
		key, quit := ctrl.nodeConfigQueue.Get()
		require.False(t, quit)
		defer ctrl.nodeConfigQueue.Done(key)
		require.Equal(t, "cluster", key)
		return ctrl.syncNodeConfigHandler(key)
	}
	pkis := f.oseclient.ConfigV1alpha1().PKIs()
	obj := &configv1alpha1.PKI{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}}
	obj.Spec.Certificates.Defaults.Key = ecdsaKey("P256")
	obj, err := pkis.Create(ctx, obj, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, syncPKI())
	master := renderedKubeletConfigBytes(t, ctrl, "98-master-generated-kubelet")
	require.Contains(t, master, "clientCertificateKeyAlgorithm: ECDSA-P256")
	require.Contains(t, master, "serverCertificateKeyAlgorithm: ECDSA-P256")
	require.Contains(t, renderedKubeletConfigBytes(t, ctrl, "99-worker-generated-kubelet"), "clientCertificateKeyAlgorithm: RSA-4096")

	obj.Spec.Certificates.Defaults.Key = ecdsaKey("P384")
	obj, err = pkis.Update(ctx, obj, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, syncPKI())
	for _, name := range []string{"97-master", "98-master", "97-worker", "98-worker", "99-worker"} {
		cfg := renderedKubeletConfigBytes(t, ctrl, name+"-generated-kubelet")
		require.Contains(t, cfg, "serverCertificateKeyAlgorithm: ECDSA-P384", name)
		if name == "99-worker" {
			require.Contains(t, cfg, "clientCertificateKeyAlgorithm: RSA-4096")
		} else {
			require.Contains(t, cfg, "clientCertificateKeyAlgorithm: ECDSA-P384", name)
		}
	}

	// Simulate the API server returning the same Ignition with sorted JSON keys.
	mcs := f.client.MachineconfigurationV1().MachineConfigs()
	configs, err := mcs.List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	for i := range configs.Items {
		mc := &configs.Items[i]
		var doc map[string]any
		require.NoError(t, json.Unmarshal(mc.Spec.Config.Raw, &doc))
		mc.Spec.Config.Raw, err = json.Marshal(doc)
		require.NoError(t, err)
		_, err = mcs.Update(ctx, mc, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	f.client.ClearActions()
	obj.Spec.Certificates.CACertificates.Key = rsaKey(4096)
	obj, err = pkis.Update(ctx, obj, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, syncPKI())
	for _, action := range f.client.Actions() {
		if action.GetResource().Resource == "machineconfigs" {
			require.NotEqual(t, "update", action.GetVerb())
		}
	}

	// An invalid policy must not strand the pool with older MCs during an upgrade.
	for i := range configs.Items {
		mc := &configs.Items[i]
		mc.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey] = "previous-version"
		_, err = mcs.Update(ctx, mc, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	recorder = record.NewFakeRecorder(32)
	ctrl.eventRecorder = recorder
	obj.Spec.Certificates.Defaults.Key = rsaKey(3072)
	obj.Spec.Certificates.ServerCertificates.Key = ecdsaKey("P521")
	_, err = pkis.Update(ctx, obj, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, syncPKI())
	require.NotEmpty(t, recorder.Events)
	require.Contains(t, <-recorder.Events, "P521")
	for _, old := range configs.Items {
		mc, err := mcs.Get(ctx, old.Name, metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, version.Hash, mc.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey], old.Name)
		got := renderedKubeletConfigBytes(t, ctrl, old.Name)
		require.Contains(t, got, "serverCertificateKeyAlgorithm: ECDSA-P384")
		require.NotContains(t, got, "RSA-3072", "do not apply a partial policy")
	}

	// A newly generated 99 must not shadow the last good algorithm from 98.
	require.NoError(t, mcs.Delete(ctx, "99-worker-generated-kubelet", metav1.DeleteOptions{}))
	require.NoError(t, pkis.Delete(ctx, "cluster", metav1.DeleteOptions{}))
	require.NoError(t, syncPKI())
	worker := renderedKubeletConfigBytes(t, ctrl, "99-worker-generated-kubelet")
	require.Contains(t, worker, "serverCertificateKeyAlgorithm: ECDSA-P384")
	require.Contains(t, worker, "clientCertificateKeyAlgorithm: RSA-4096")

	obj.Spec.Certificates.ServerCertificates.Key = rsaKey(4096)
	obj.ResourceVersion = ""
	_, err = pkis.Create(ctx, obj, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, syncPKI())
	require.Contains(t, renderedKubeletConfigBytes(t, ctrl, "98-master-generated-kubelet"), "clientCertificateKeyAlgorithm: RSA-3072")
	require.Contains(t, renderedKubeletConfigBytes(t, ctrl, "99-worker-generated-kubelet"), "serverCertificateKeyAlgorithm: RSA-4096")
}
