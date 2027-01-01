package certrotationcontroller

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	configv1 "github.com/openshift/api/config/v1"
	configlisterv1 "github.com/openshift/client-go/config/listers/config/v1"
	"github.com/openshift/library-go/pkg/crypto"
	"github.com/openshift/library-go/pkg/operator/certrotation"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/cache"
)

const (
	uncompressedIPv6VIP = "2001:0db8:4000:020c:0000:0000:0013:0031"
	compressedIPv6VIP   = "2001:db8:4000:20c::13:31"
	ipv4VIP             = "192.0.2.10"
)

func TestCanonicalizeHostnames(t *testing.T) {
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{
			name:     "uncompressed IPv6 is compressed",
			input:    []string{uncompressedIPv6VIP},
			expected: []string{compressedIPv6VIP},
		},
		{
			name:     "compressed IPv6 is unchanged",
			input:    []string{compressedIPv6VIP},
			expected: []string{compressedIPv6VIP},
		},
		{
			name:     "uppercase IPv6 is lowercased",
			input:    []string{"2001:DB8::ABCD"},
			expected: []string{"2001:db8::abcd"},
		},
		{
			name:     "IPv4 is unchanged",
			input:    []string{ipv4VIP},
			expected: []string{ipv4VIP},
		},
		{
			name:     "IPv4-mapped IPv6 is rewritten to IPv4",
			input:    []string{"::ffff:192.0.2.10"},
			expected: []string{ipv4VIP},
		},
		{
			name:     "DNS name is unchanged",
			input:    []string{"api-int.example.com"},
			expected: []string{"api-int.example.com"},
		},
		{
			name:     "mixed list keeps order and DNS names",
			input:    []string{"api-int.example.com", uncompressedIPv6VIP, ipv4VIP, "localhost"},
			expected: []string{"api-int.example.com", compressedIPv6VIP, ipv4VIP, "localhost"},
		},
		{
			name:     "empty input",
			input:    []string{},
			expected: []string{},
		},
		{
			name:     "nil input",
			input:    nil,
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := slices.Clone(tt.input)
			got := canonicalizeHostnames(tt.input)
			require.Equal(t, tt.expected, got)
			require.Equal(t, original, tt.input, "input slice must not be modified")
		})
	}
}

// TestCanonicalizedHostnamesMatchServingCertAnnotation checks that only canonicalized hostnames match the library-go hostnames annotation.
func TestCanonicalizedHostnamesMatchServingCertAnnotation(t *testing.T) {
	ca := newTestSigningCA(t)
	raw := []string{"api-int.example.com", uncompressedIPv6VIP, ipv4VIP}

	tests := []struct {
		name        string
		hostnames   []string
		expectMatch bool
	}{
		{
			name:        "canonicalized hostnames match the recorded annotation",
			hostnames:   canonicalizeHostnames(raw),
			expectMatch: true,
		},
		{
			name:        "uncompressed IPv6 does not match the recorded annotation",
			hostnames:   raw,
			expectMatch: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cert, err := ca.MakeServerCert(sets.New(tt.hostnames...), time.Hour)
			require.NoError(t, err)

			rotation := &certrotation.ServingRotation{Hostnames: func() []string { return tt.hostnames }}
			annotations := rotation.SetAnnotations(cert, map[string]string{})

			// Split the annotation the way library-go compares it.
			recorded := sets.New(strings.Split(annotations[certrotation.CertificateHostnames], ",")...)
			required := sets.New(tt.hostnames...)
			require.Equal(t, tt.expectMatch, recorded.Equal(required),
				"recorded hostnames %v, required hostnames %v", sets.List(recorded), sets.List(required))
		})
	}
}

func TestSyncHostnamesCanonicalizesIPs(t *testing.T) {
	ctrl := &CertRotationController{
		infraLister:       newTestInfraLister(t, newBareMetalInfra("https://[2001:0db8:0000:0000:0000:0000:0000:0001]:6443", uncompressedIPv6VIP, ipv4VIP)),
		hostnamesRotation: &DynamicServingRotation{hostnamesChanged: make(chan struct{}, 1)},
	}

	require.NoError(t, ctrl.syncHostnames())
	require.ElementsMatch(t, []string{"2001:db8::1", compressedIPv6VIP, ipv4VIP}, ctrl.hostnamesRotation.GetHostnames())
}

func TestGetIRIHostnamesCanonicalizesIPs(t *testing.T) {
	ctrl := &CertRotationController{
		infraLister: newTestInfraLister(t, newBareMetalInfra("https://api-int.example.com:6443", uncompressedIPv6VIP, ipv4VIP)),
	}

	hostnames, err := ctrl.getIRIHostnames()
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"api-int.example.com", "localhost", "127.0.0.1", "::1", compressedIPv6VIP, ipv4VIP}, hostnames)

	// A cert generated for these hostnames must pass isIRICertValid.
	// A nil key generator selects the legacy RSA path, matching how the IRI
	// cert is generated when no PKI configuration is in effect.
	ca := newTestSigningCA(t)
	certPEM, keyPEM, err := ctrl.generateIRICert(ca, hostnames, nil)
	require.NoError(t, err)
	secret := &corev1.Secret{
		Data: map[string][]byte{
			corev1.TLSCertKey:       certPEM,
			corev1.TLSPrivateKeyKey: keyPEM,
		},
	}
	require.True(t, ctrl.isIRICertValid(secret, ca, hostnames))
}

func newTestSigningCA(t *testing.T) *crypto.CA {
	t.Helper()
	caConfig, err := crypto.MakeSelfSignedCAConfig("test-ca", 24*time.Hour)
	require.NoError(t, err)
	certBytes, keyBytes, err := caConfig.GetPEMBytes()
	require.NoError(t, err)
	ca, err := crypto.GetCAFromBytes(certBytes, keyBytes)
	require.NoError(t, err)
	return ca
}

func newBareMetalInfra(apiServerInternalURL string, apiServerInternalIPs ...string) *configv1.Infrastructure {
	return &configv1.Infrastructure{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Status: configv1.InfrastructureStatus{
			APIServerInternalURL: apiServerInternalURL,
			PlatformStatus: &configv1.PlatformStatus{
				Type: configv1.BareMetalPlatformType,
				BareMetal: &configv1.BareMetalPlatformStatus{
					APIServerInternalIPs: apiServerInternalIPs,
				},
			},
		},
	}
}

func newTestInfraLister(t *testing.T, infra *configv1.Infrastructure) configlisterv1.InfrastructureLister {
	t.Helper()
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	require.NoError(t, indexer.Add(infra))
	return configlisterv1.NewInfrastructureLister(indexer)
}
