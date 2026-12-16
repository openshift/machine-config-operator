package kubeletconfig

import (
	"context"
	"fmt"

	configv1 "github.com/openshift/api/config/v1"
	configv1alpha1 "github.com/openshift/api/config/v1alpha1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"github.com/openshift/library-go/pkg/pki"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"
	"k8s.io/utils/ptr"
)

const (
	kubeletClientCertificate = "openshift.io/kubelet-client"
	kubeletServerCertificate = "openshift.io/kubelet-server"
)

// RenderOptions holds the cluster settings shared by the node, feature gate and
// KubeletConfig renderers. Each of them writes a complete kubelet.conf.
type RenderOptions struct {
	apiServer            *configv1.APIServer
	groups               ctrlcommon.TLSGroupsOptions
	clientKey, serverKey kubeletconfigv1beta1.CertificateKeyAlgorithmType
	pkiErr               error // Runtime only: recover keys independently for each pool.
}

// NewRenderOptions resolves both keys from the same policy snapshot before
// rendering any pool. A nil provider means ConfigurablePKI is disabled.
func NewRenderOptions(apiServer *configv1.APIServer, groups ctrlcommon.TLSGroupsOptions, provider pki.ConfigProvider) (RenderOptions, error) {
	opts := RenderOptions{apiServer: apiServer, groups: groups}
	if provider == nil {
		return opts, nil
	}

	spec, err := provider.Config()
	if err != nil {
		return RenderOptions{}, fmt.Errorf("reading PKI/cluster for kubelet certificates: %w", err)
	}
	policy := spec.Certificates
	// As in library-go, invalid defaults are an error even if both keys are overridden.
	if _, err := pki.KeyPairGeneratorFromAPI(policy.Defaults.Key); err != nil {
		return RenderOptions{}, fmt.Errorf("invalid PKI/cluster certificate defaults: %w", err)
	}
	opts.clientKey, err = kubeletKeyAlgorithm(policy, policy.ClientCertificates, kubeletClientCertificate)
	if err != nil {
		return RenderOptions{}, err
	}
	opts.serverKey, err = kubeletKeyAlgorithm(policy, policy.ServerCertificates, kubeletServerCertificate)
	if err != nil {
		return RenderOptions{}, err
	}
	return opts, nil
}

// The kubelet generates its own keys. library-go's ResolveCertificateConfig
// returns a generator, not the parameters MCO must pass to the kubelet. Keep
// the same precedence here: a named key overrides its category, then defaults.
func kubeletKeyAlgorithm(policy configv1alpha1.PKICertificatePolicy, category configv1alpha1.PKICertificateConfig, name string) (kubeletconfigv1beta1.CertificateKeyAlgorithmType, error) {
	key := category.Key
	if key.Algorithm == "" {
		key = policy.Defaults.Key
	}
	for _, named := range policy.NamedCertificates {
		if named.Name == name && named.Key.Algorithm != "" {
			key = named.Key
			break
		}
	}

	switch key.Algorithm {
	case configv1alpha1.PKIKeyAlgorithmECDSA:
		switch key.ECDSA.Curve {
		case configv1alpha1.PKIECDSACurveP256:
			return kubeletconfigv1beta1.CertificateKeyAlgorithmECDSAP256, nil
		case configv1alpha1.PKIECDSACurveP384:
			return kubeletconfigv1beta1.CertificateKeyAlgorithmECDSAP384, nil
		default:
			return "", fmt.Errorf("%s: kubelet does not support ECDSA curve %q", name, key.ECDSA.Curve)
		}
	case configv1alpha1.PKIKeyAlgorithmRSA:
		switch key.RSA.KeySize {
		case 2048:
			return kubeletconfigv1beta1.CertificateKeyAlgorithmRSA2048, nil
		case 3072:
			return kubeletconfigv1beta1.CertificateKeyAlgorithmRSA3072, nil
		case 4096:
			return kubeletconfigv1beta1.CertificateKeyAlgorithmRSA4096, nil
		default:
			return "", fmt.Errorf("%s: kubelet does not support RSA key size %d", name, key.RSA.KeySize)
		}
	default:
		return "", fmt.Errorf("%s: unsupported key algorithm %q", name, key.Algorithm)
	}
}

// A PKI error must not prevent unrelated kubelet updates, including regenerating
// the controller version on upgrade. Restore only the key settings, not the rest
// of the old kubelet.conf. Explicit KubeletConfig fields are merged afterwards.
func (ctrl *Controller) poolRenderOptions(opts RenderOptions, pool *mcfgv1.MachineConfigPool, previous *mcfgv1.MachineConfig) (RenderOptions, error) {
	if opts.pkiErr == nil {
		return opts, nil
	}

	// A new 99 config can mask the entire existing 98/97 kubelet.conf. Inherit
	// its pool's keys rather than implicitly reverting to kubelet defaults.
	if previous == nil || previous.Name == "" {
		var err error
		previous, err = ctrl.previousPoolKubeletConfig(pool)
		if err != nil {
			return RenderOptions{}, err
		}
	}
	if previous == nil {
		ctrl.eventRecorder.Eventf(pool, corev1.EventTypeWarning, "KubeletPKIInvalid",
			"%v; no previous kubelet settings for pool %s, leaving policy-derived keys unset", opts.pkiErr, pool.Name)
		return opts, nil
	}
	ctrl.eventRecorder.Eventf(pool, corev1.EventTypeWarning, "KubeletPKIInvalid",
		"%v; retaining kubelet certificate key settings from %s", opts.pkiErr, previous.Name)
	cfg, err := findMachineConfigKubeletConfig(previous)
	if err != nil {
		return RenderOptions{}, fmt.Errorf("cannot recover kubelet certificate key settings from %s: %w", previous.Name, err)
	}
	opts.clientKey = ptr.Deref(cfg.ClientCertificateKeyAlgorithm, "")
	opts.serverKey = ptr.Deref(cfg.ServerCertificateKeyAlgorithm, "")
	return opts, nil
}

func (ctrl *Controller) previousPoolKubeletConfig(pool *mcfgv1.MachineConfigPool) (*mcfgv1.MachineConfig, error) {
	// Only read the pool's base configurations. A different KubeletConfig
	// may have its own per-field overrides that must not leak into this one.
	for _, prefix := range []string{managedFeaturesKeyPrefix, managedNodeConfigKeyPrefix} {
		name := fmt.Sprintf("%s-%s-generated-kubelet", prefix, pool.Name)
		mc, err := ctrl.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		return mc, err
	}
	return nil, nil
}

// A changed kubelet.conf normally triggers a rolling reboot in each affected
// pool. Even after a reboot, these settings only select keys for new CSRs.
// The kubelet owns renewal; deleting its credentials can interrupt API access
// or prevent automatic approval of a serving CSR.
func (opts RenderOptions) applyCertificateKeys(cfg *kubeletconfigv1beta1.KubeletConfiguration) {
	// Pin policy values even when they match this build's kubelet default.
	if opts.clientKey != "" {
		cfg.ClientCertificateKeyAlgorithm = ptr.To(opts.clientKey)
	}
	if opts.serverKey != "" {
		cfg.ServerCertificateKeyAlgorithm = ptr.To(opts.serverKey)
	}
}
