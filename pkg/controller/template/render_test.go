package template

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"

	configv1 "github.com/openshift/api/config/v1"
	crypto "github.com/openshift/library-go/pkg/crypto"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(m.Run())
}

func TestCloudProvider(t *testing.T) {
	dummyTemplate := []byte(`{{cloudProvider .}}`)

	cases := []struct {
		platform          configv1.PlatformType
		featureGateAccess featuregates.FeatureGateAccess
		res               string
	}{{
		platform: configv1.AWSPlatformType,
		res:      "external",
	}, {
		platform: configv1.OpenStackPlatformType,
		res:      "external",
	}, {
		platform: configv1.AzurePlatformType,
		res:      "external",
	}, {
		platform: configv1.GCPPlatformType,
		res:      "external",
	}, {
		platform: configv1.VSpherePlatformType,
		res:      "external",
	}, {
		platform: configv1.PowerVSPlatformType,
		res:      "external",
	}, {
		platform: configv1.NutanixPlatformType,
		res:      "external",
	}, {
		platform: configv1.BareMetalPlatformType,
		res:      "",
	}, {
		platform: configv1.LibvirtPlatformType,
		res:      "",
	}, {
		platform: configv1.KubevirtPlatformType,
		res:      "external",
	}, {
		platform: configv1.NonePlatformType,
		res:      "",
	}}
	for idx, c := range cases {
		name := fmt.Sprintf("case #%d", idx)
		t.Run(name, func(t *testing.T) {
			config := &mcfgv1.ControllerConfig{
				Spec: mcfgv1.ControllerConfigSpec{
					Infra: &configv1.Infrastructure{
						Status: configv1.InfrastructureStatus{
							Platform: c.platform,
							PlatformStatus: &configv1.PlatformStatus{
								Type: c.platform,
							},
						},
					},
				},
			}

			got, err := renderTemplate(RenderConfig{ControllerConfigSpec: &config.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, name, dummyTemplate)
			if err != nil {
				t.Fatalf("expected nil error %v", err)
			}

			if string(got) != c.res {
				t.Fatalf("mismatch got: %s want: %s", got, c.res)
			}
		})
	}
}

func TestCredentialProviderConfigFlag(t *testing.T) {
	dummyTemplate := []byte(`{{credentialProviderConfigFlag .}}`)

	testCases := []struct {
		platform configv1.PlatformType
		res      string
	}{
		{
			platform: configv1.AWSPlatformType,
			res:      "--image-credential-provider-bin-dir=/usr/libexec/kubelet-image-credential-provider-plugins --image-credential-provider-config=/etc/kubernetes/credential-providers/ecr-credential-provider.yaml",
		},
		{
			platform: configv1.AzurePlatformType,
			res:      "--image-credential-provider-bin-dir=/usr/libexec/kubelet-image-credential-provider-plugins --image-credential-provider-config=/etc/kubernetes/credential-providers/acr-credential-provider.yaml",
		},
		{
			platform: configv1.GCPPlatformType,
			res:      "--image-credential-provider-bin-dir=/usr/libexec/kubelet-image-credential-provider-plugins --image-credential-provider-config=/etc/kubernetes/credential-providers/gcr-credential-provider.yaml",
		},
		{
			platform: configv1.VSpherePlatformType,
			res:      "",
		},
		{
			platform: configv1.OpenStackPlatformType,
			res:      "",
		},
		{
			platform: configv1.BareMetalPlatformType,
			res:      "",
		},
	}

	for idx, c := range testCases {
		name := fmt.Sprintf("case #%d: %s", idx, c.platform)
		t.Run(name, func(t *testing.T) {
			config := &mcfgv1.ControllerConfig{
				Spec: mcfgv1.ControllerConfigSpec{
					Infra: &configv1.Infrastructure{
						Status: configv1.InfrastructureStatus{
							Platform: c.platform,
							PlatformStatus: &configv1.PlatformStatus{
								Type: c.platform,
							},
						},
					},
				},
			}

			got, err := renderTemplate(RenderConfig{ControllerConfigSpec: &config.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, name, dummyTemplate)
			if err != nil {
				t.Fatalf("expected nil error %v", err)
			}

			if string(got) != c.res {
				t.Fatalf("mismatch got: %s want: %s", got, c.res)
			}
		})
	}
}

func TestSkipMissing(t *testing.T) {
	dummyTemplate := `{{skip "%s"}}`

	cases := []struct {
		key string
		err bool
		res string
	}{
		{
			key: "",
			err: true,
			res: "",
		}, {
			key: "2two",
			err: true,
			res: "",
		}, {
			key: "test index",
			err: true,
			res: "",
		}, {
			key: "index",
			err: false,
			res: "{{.index}}",
		},
	}

	for idx, c := range cases {
		name := fmt.Sprintf("case #%d", idx)
		t.Run(name, func(t *testing.T) {
			tmpl := []byte(fmt.Sprintf(dummyTemplate, c.key))
			got, err := renderTemplate(RenderConfig{}, name, tmpl)
			if err != nil && !c.err {
				t.Fatalf("expected nil error %v", err)
			}

			if string(got) != c.res {
				t.Fatalf("mismatch got: %s want: %s", got, c.res)
			}
		})
	}
}

func TestFilterIPsForIPFamilies(t *testing.T) {
	t.Parallel()
	dual := []string{"192.0.2.10", "2001:db8::10", "192.0.2.20", "2001:db8::20"}
	cases := []struct {
		name     string
		families mcfgv1.IPFamiliesType
		in       []string
		want     []string
	}{
		{
			name:     "IPv4 drops v6 preserves order",
			families: mcfgv1.IPFamiliesIPv4,
			in:       dual,
			want:     []string{"192.0.2.10", "192.0.2.20"},
		},
		{
			name:     "IPv6 drops v4 preserves order",
			families: mcfgv1.IPFamiliesIPv6,
			in:       dual,
			want:     []string{"2001:db8::10", "2001:db8::20"},
		},
		{
			name:     "DualStack keeps both",
			families: mcfgv1.IPFamiliesDualStack,
			in:       dual,
			want:     dual,
		},
		{
			name:     "DualStackIPv6Primary keeps both",
			families: mcfgv1.IPFamiliesDualStackIPv6Primary,
			in:       dual,
			want:     dual,
		},
		{
			name:     "empty families keeps both",
			families: "",
			in:       dual,
			want:     dual,
		},
		{
			name:     "skips unparseable",
			families: mcfgv1.IPFamiliesIPv4,
			in:       []string{"not-an-ip", "192.0.2.1", "also-bad", "2001:db8::1"},
			want:     []string{"192.0.2.1"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := filterIPsForIPFamilies(tc.in, tc.families)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v want %#v", got, tc.want)
			}
		})
	}
}

func TestNodeipConfigurationVIPArgsForFamilies(t *testing.T) {
	t.Parallel()
	path := filepath.Join(templateDir, "common/on-prem/units/nodeip-configuration.service.yaml")
	templateData, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read template: %v", err)
	}

	const (
		apiV4 = "192.0.2.10"
		apiV6 = "2001:db8::10"
		ingV4 = "192.0.2.20"
		ingV6 = "2001:db8::20"
	)

	config := &mcfgv1.ControllerConfig{
		Spec: mcfgv1.ControllerConfigSpec{
			IPFamilies: mcfgv1.IPFamiliesIPv4,
			Infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{
							APIServerInternalIPs: []string{apiV4, apiV6},
							IngressIPs:           []string{ingV4, ingV6},
						},
					},
				},
			},
		},
	}

	got, err := renderTemplate(RenderConfig{
		ControllerConfigSpec: &config.Spec,
		PullSecret:           `{"dummy":"dummy"}`,
		TLSMinVersion:        "dummy",
	}, path, templateData)
	if err != nil {
		t.Fatalf("renderTemplate: %v", err)
	}
	out := string(got)
	for _, want := range []string{apiV4, ingV4} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in rendered unit\n%s", want, out)
		}
	}
	for _, drop := range []string{apiV6, ingV6} {
		if strings.Contains(out, drop) {
			t.Fatalf("did not expect %q in rendered unit with IPFamilies=IPv4\n%s", drop, out)
		}
	}
	if !strings.Contains(out, "enabled: true") {
		t.Fatalf("expected enabled: true from unfiltered VIP list\n%s", out)
	}
}

const templateDir = "../../../templates"

var configs = map[string]string{
	"aws":               "./test_data/controller_config_aws.yaml",
	"baremetal":         "./test_data/controller_config_baremetal.yaml",
	"baremetal-arbiter": "./test_data/controller_config_baremetal_arbiter.yaml",
	"gcp":               "./test_data/controller_config_gcp.yaml",
	"openstack":         "./test_data/controller_config_openstack.yaml",
	"libvirt":           "./test_data/controller_config_libvirt.yaml",
	"mtu-migration":     "./test_data/controller_config_mtu_migration.yaml",
	"none":              "./test_data/controller_config_none.yaml",
	"external":          "./test_data/controller_config_external.yaml",
	"vsphere":           "./test_data/controller_config_vsphere.yaml",
	"kubevirt":          "./test_data/controller_config_kubevirt.yaml",
	"powervs":           "./test_data/controller_config_powervs.yaml",
	"nutanix":           "./test_data/controller_config_nutanix.yaml",
	"gcp-custom-dns":    "./test_data/controller_config_gcp_custom_dns.yaml",
	"gcp-default-dns":   "./test_data/controller_config_gcp_default_dns.yaml",
}

func TestInvalidPlatform(t *testing.T) {
	controllerConfig, err := controllerConfigFromFile(configs["aws"])
	if err != nil {
		t.Fatalf("failed to get controllerconfig config: %v", err)
	}

	expectErr := func(err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatalf("expect err %s, got nil", want)
		}
		if err.Error() != want {
			t.Fatalf("expect err %s, got %s", want, err.Error())
		}
	}

	// we must treat unrecognized constants as "none"
	controllerConfig.Spec.Infra.Status.PlatformStatus.Type = "_bad_"
	_, err = generateTemplateMachineConfigs(&RenderConfig{ControllerConfigSpec: &controllerConfig.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, templateDir)
	if err != nil {
		t.Errorf("expect nil error, got: %v", err)
	}

	// explicitly blocked
	controllerConfig.Spec.Infra.Status.PlatformStatus.Type = "_base"
	_, err = generateTemplateMachineConfigs(&RenderConfig{ControllerConfigSpec: &controllerConfig.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, templateDir)
	expectErr(err, "failed to create MachineConfig for role master: platform _base unsupported")
}

// TestUnparseableRenderedFileErrorNamesMachineConfig: a rendered file that
// does not parse fails the render with the MachineConfig name and the file's
// index, never its contents or the decoder's error text.
func TestUnparseableRenderedFileErrorNamesMachineConfig(t *testing.T) {
	const marker = "SYNTHETIC-RENDER-LEAK-MARKER"
	controllerConfig, err := controllerConfigFromFile(configs["aws"])
	require.NoError(t, err)

	dir := t.TempDir()
	files := filepath.Join(dir, masterRole, "00-test", platformBase, filesDir)
	require.NoError(t, os.MkdirAll(files, 0o755))
	// Files are transpiled in name order: a.yaml (index 0) parses and
	// b.yaml (index 1) does not.
	require.NoError(t, os.WriteFile(filepath.Join(files, "a.yaml"), []byte("path: /etc/a\ncontents:\n  inline: ok\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(files, "b.yaml"), []byte("path: /etc/b\nnull: "+marker+"\n"), 0o644))

	_, err = generateTemplateMachineConfigs(&RenderConfig{ControllerConfigSpec: &controllerConfig.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, dir)
	require.EqualError(t, err, "failed to create MachineConfig for role master: rendering MachineConfig 00-test: failed to unmarshal file 1 into struct")
	require.NotContains(t, err.Error(), marker)
}

func TestGenerateMachineConfigs(t *testing.T) {
	for test, config := range configs {
		controllerConfig, err := controllerConfigFromFile(config)
		if err != nil {
			t.Fatalf("failed to get controllerconfig config: %v", err)
		}

		cfgs, err := generateTemplateMachineConfigs(&RenderConfig{ControllerConfigSpec: &controllerConfig.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, templateDir)
		if err != nil {
			t.Fatalf("failed to generate machine configs: %v", err)
		}

		foundPullSecretMaster := false
		foundPullSecretWorker := false
		foundKubeletUnitMaster := false
		foundKubeletUnitWorker := false
		foundMTUMigrationMaster := false
		foundMTUMigrationWorker := false

		for _, cfg := range cfgs {
			if cfg.Labels == nil {
				t.Fatal("non-nil labels expected")
			}

			role, ok := cfg.Labels[mcfgv1.MachineConfigRoleLabelKey]
			if !ok || role == "" {
				t.Fatal("role label missing")
			}

			ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
			if err != nil {
				t.Errorf("Failed to parse Ignition config for %s, %s, error: %v", config, cfg.Name, err)
			}
			if role == masterRole {
				if !foundPullSecretMaster {
					foundPullSecretMaster = findIgnFile(ign.Storage.Files, "/var/lib/kubelet/config.json")
				}
				if !foundKubeletUnitMaster {
					foundKubeletUnitMaster = findIgnUnit(ign.Systemd.Units, "kubelet.service")
				}
				if !foundMTUMigrationMaster {
					foundMTUMigrationMaster = findIgnFile(ign.Storage.Files, "/usr/local/bin/mtu-migration.sh")
					foundMTUMigrationMaster = foundMTUMigrationMaster || findIgnFile(ign.Storage.Files, "/etc/systemd/system/mtu-migration.service")
				}
			} else if role == workerRole {
				if !foundPullSecretWorker {
					foundPullSecretWorker = findIgnFile(ign.Storage.Files, "/var/lib/kubelet/config.json")
				}
				if !foundKubeletUnitWorker {
					foundKubeletUnitWorker = findIgnUnit(ign.Systemd.Units, "kubelet.service")
				}
				if !foundMTUMigrationWorker {
					foundMTUMigrationWorker = findIgnFile(ign.Storage.Files, "/usr/local/bin/mtu-migration.sh")
					foundMTUMigrationWorker = foundMTUMigrationWorker || findIgnFile(ign.Storage.Files, "/etc/systemd/system/mtu-migration.service")
				}
			} else if role == arbiterRole {
				// arbiter role currently follows master output
				if !foundPullSecretMaster {
					foundPullSecretMaster = findIgnFile(ign.Storage.Files, "/var/lib/kubelet/config.json")
				}
				if !foundKubeletUnitMaster {
					foundKubeletUnitMaster = findIgnUnit(ign.Systemd.Units, "kubelet.service")
				}
				if !foundMTUMigrationMaster {
					foundMTUMigrationMaster = findIgnFile(ign.Storage.Files, "/usr/local/bin/mtu-migration.sh")
					foundMTUMigrationMaster = foundMTUMigrationMaster || findIgnFile(ign.Storage.Files, "/etc/systemd/system/mtu-migration.service")
				}
			} else {
				t.Fatalf("Unknown role %s", role)
			}
		}

		if !foundPullSecretMaster {
			t.Errorf("Failed to find pull secret for master")
		}
		if !foundKubeletUnitMaster {
			t.Errorf("Failed to find kubelet unit for master")
		}
		if !foundPullSecretWorker {
			t.Errorf("Failed to find pull secret for worker")
		}
		if !foundKubeletUnitWorker {
			t.Errorf("Failed to find kubelet unit for worker")
		}

		if test == "mtu-migration" {
			if !foundMTUMigrationMaster {
				t.Errorf("Failed to find mtu-migration files for master")
			}
			if !foundMTUMigrationWorker {
				t.Errorf("Failed to find mtu-migration files for worker")
			}
		} else {
			if foundMTUMigrationMaster {
				t.Errorf("Found mtu-migration files for master")
			}
			if foundMTUMigrationWorker {
				t.Errorf("Found mtu-migration files for worker")
			}
		}
	}
}

func TestGetPaths(t *testing.T) {
	APIIntLBIP := configv1.IP("10.10.10.4")
	APILBIP := configv1.IP("196.78.125.4")
	IngressLBIP1 := configv1.IP("196.78.125.5")
	IngressLBIP2 := configv1.IP("10.10.10.5")

	cases := []struct {
		platform configv1.PlatformType
		topology configv1.TopologyMode
		res      []string
	}{{
		platform: configv1.AWSPlatformType,
		res:      []string{strings.ToLower(string(configv1.AWSPlatformType))},
		topology: configv1.HighlyAvailableTopologyMode,
	}, {
		platform: configv1.BareMetalPlatformType,
		res:      []string{strings.ToLower(string(configv1.BareMetalPlatformType)), "on-prem"},
		topology: configv1.HighlyAvailableTopologyMode,
	}, {
		platform: configv1.BareMetalPlatformType,
		res:      []string{strings.ToLower(string(configv1.BareMetalPlatformType)), "on-prem", tnf},
		topology: configv1.DualReplicaTopologyMode,
	}, {
		platform: configv1.GCPPlatformType,
		res:      []string{strings.ToLower(string(configv1.GCPPlatformType))},
		topology: configv1.HighlyAvailableTopologyMode,
	}, {
		platform: configv1.NonePlatformType,
		res:      []string{strings.ToLower(string(configv1.NonePlatformType)), sno},
		topology: configv1.SingleReplicaTopologyMode,
	}}
	for idx, c := range cases {
		name := fmt.Sprintf("case #%d", idx)
		t.Run(name, func(t *testing.T) {
			config := &mcfgv1.ControllerConfig{
				Spec: mcfgv1.ControllerConfigSpec{
					Infra: &configv1.Infrastructure{
						Status: configv1.InfrastructureStatus{
							Platform: c.platform,
							PlatformStatus: &configv1.PlatformStatus{
								Type: c.platform,
							},
							ControlPlaneTopology: c.topology,
						},
					},
				},
			}
			if c.platform == configv1.GCPPlatformType {
				config = &mcfgv1.ControllerConfig{
					Spec: mcfgv1.ControllerConfigSpec{
						Infra: &configv1.Infrastructure{
							Status: configv1.InfrastructureStatus{
								Platform: c.platform,
								PlatformStatus: &configv1.PlatformStatus{
									Type: c.platform,
									GCP: &configv1.GCPPlatformStatus{
										CloudLoadBalancerConfig: &configv1.CloudLoadBalancerConfig{
											DNSType: configv1.ClusterHostedDNSType,
											ClusterHosted: &configv1.CloudLoadBalancerIPs{
												APIIntLoadBalancerIPs: []configv1.IP{
													APIIntLBIP,
												},
												APILoadBalancerIPs: []configv1.IP{
													APILBIP,
												},
												IngressLoadBalancerIPs: []configv1.IP{
													IngressLBIP1,
													IngressLBIP2,
												},
											},
										},
									},
								},
								ControlPlaneTopology: c.topology,
							},
						},
					},
				}
			}
			c.res = append(c.res, platformBase)

			got := getPaths(&RenderConfig{ControllerConfigSpec: &config.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, config.Spec.Platform)
			if reflect.DeepEqual(got, c.res) {
				t.Fatalf("mismatch got: %s want: %s", got, c.res)
			}
		})
	}
}

func controllerConfigFromFile(path string) (*mcfgv1.ControllerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cci, _, err := scheme.Codecs.UniversalDecoder().Decode(data, nil, &mcfgv1.ControllerConfig{})
	if err != nil {
		return nil, fmt.Errorf("unable to decode ControllerConfig manifest: %w", err)
	}
	cc, ok := cci.(*mcfgv1.ControllerConfig)
	if !ok {
		return nil, fmt.Errorf("expected manifest to decode into *mcfgv1.ControllerConfig, got %T", cci)
	}
	return cc, nil
}

func findIgnFile(files []ign3types.File, path string) bool {
	for _, f := range files {
		if f.Path == path {
			return true
		}
	}
	return false
}

func findIgnUnit(units []ign3types.Unit, name string) bool {
	for _, u := range units {
		if u.Name == name {
			return true
		}
	}
	return false
}

func TestIsBGPVIPManagement(t *testing.T) {
	dummyTemplate := []byte(`{{isBGPVIPManagement .}}`)

	cases := []struct {
		name   string
		infra  *configv1.Infrastructure
		result string
	}{
		{
			name:   "nil infra",
			infra:  nil,
			result: "false",
		},
		{
			name: "nil platform status",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{},
			},
			result: "false",
		},
		{
			name: "baremetal without VIPManagement",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type:      configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{},
					},
				},
			},
			result: "false",
		},
		{
			name: "baremetal with VIPManagement BGP",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{
							VIPManagement:        "BGP",
							APIServerInternalIPs: []string{"192.168.111.5"},
							IngressIPs:           []string{"192.168.111.4"},
						},
					},
				},
			},
			result: "true",
		},
		{
			name: "baremetal with VIPManagement BGP but no VIPs (user-managed LB)",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{
							VIPManagement: "BGP",
						},
					},
				},
			},
			result: "false",
		},
		{
			name: "baremetal with VIPManagement BGP but no ingress VIPs",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{
							VIPManagement:        "BGP",
							APIServerInternalIPs: []string{"192.168.111.5"},
						},
					},
				},
			},
			result: "false",
		},
		{
			name: "baremetal with VIPManagement Keepalived",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
						BareMetal: &configv1.BareMetalPlatformStatus{
							VIPManagement: "Keepalived",
						},
					},
				},
			},
			result: "false",
		},
		{
			name: "nil baremetal status",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.BareMetalPlatformType,
					},
				},
			},
			result: "false",
		},
		{
			name: "vsphere platform",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.VSpherePlatformType,
					},
				},
			},
			result: "false",
		},
		{
			name: "aws platform",
			infra: &configv1.Infrastructure{
				Status: configv1.InfrastructureStatus{
					PlatformStatus: &configv1.PlatformStatus{
						Type: configv1.AWSPlatformType,
					},
				},
			},
			result: "false",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := &mcfgv1.ControllerConfig{
				Spec: mcfgv1.ControllerConfigSpec{
					Infra: c.infra,
				},
			}

			got, err := renderTemplate(RenderConfig{ControllerConfigSpec: &config.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, c.name, dummyTemplate)
			if err != nil {
				t.Fatalf("expected nil error, got: %v", err)
			}
			if string(got) != c.result {
				t.Fatalf("mismatch: got %q, want %q", string(got), c.result)
			}
		})
	}
}

// TestBGPVIPSecondaryFamilyRendering verifies that under BGP VIP management
// with dual-stack VIPs, a second kube-vip instance per role is rendered for
// the secondary address family (the VIPs slices' second entry), and that on
// single-stack clusters the secondary manifests land in disabled-manifests.
func TestBGPVIPSecondaryFamilyRendering(t *testing.T) {
	cases := []struct {
		name        string
		apiVIPs     []string
		ingressVIPs []string
		wantAPIPath string
		wantAPIAddr string
		wantIngPath string
		wantIngAddr string
	}{
		{
			name:        "dual-stack renders secondary instances",
			apiVIPs:     []string{"192.168.111.5", "fd2e:6f44:5dd8:c956::5"},
			ingressVIPs: []string{"192.168.111.4", "fd2e:6f44:5dd8:c956::4"},
			wantAPIPath: "/etc/kubernetes/manifests/0011-kube-vip-api-secondary.yaml",
			wantAPIAddr: "fd2e:6f44:5dd8:c956::5",
			wantIngPath: "/etc/kubernetes/manifests/0021-kube-vip-ingress-secondary.yaml",
			wantIngAddr: "fd2e:6f44:5dd8:c956::4",
		},
		{
			name:        "single-stack disables secondary instances",
			apiVIPs:     []string{"192.168.111.5"},
			ingressVIPs: []string{"192.168.111.4"},
			wantAPIPath: "/etc/kubernetes/disabled-manifests/0011-kube-vip-api-secondary.yaml",
			wantIngPath: "/etc/kubernetes/disabled-manifests/0021-kube-vip-ingress-secondary.yaml",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			controllerConfig, err := controllerConfigFromFile(configs["baremetal"])
			if err != nil {
				t.Fatalf("failed to get controllerconfig config: %v", err)
			}
			bm := controllerConfig.Spec.Infra.Status.PlatformStatus.BareMetal
			bm.VIPManagement = "BGP"
			bm.APIServerInternalIPs = tc.apiVIPs
			bm.IngressIPs = tc.ingressVIPs

			cfgs, err := generateTemplateMachineConfigs(&RenderConfig{ControllerConfigSpec: &controllerConfig.Spec, PullSecret: `{"dummy":"dummy"}`, TLSMinVersion: "dummy"}, templateDir)
			if err != nil {
				t.Fatalf("failed to generate machine configs: %v", err)
			}

			checkFile := func(role, path, addr string) {
				t.Helper()
				found := false
				for _, cfg := range cfgs {
					if cfg.Labels[mcfgv1.MachineConfigRoleLabelKey] != role {
						continue
					}
					ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
					if err != nil {
						t.Fatalf("failed to parse ignition config: %v", err)
					}
					for _, file := range ign.Storage.Files {
						if string(file.Path) != path {
							continue
						}
						found = true
						if addr == "" {
							continue
						}
						contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
						if err != nil {
							t.Fatalf("failed to decode %s: %v", path, err)
						}
						if !strings.Contains(string(contents), "value: \""+addr+"\"") {
							t.Errorf("%s does not carry secondary VIP %q:\n%s", path, addr, string(contents))
						}
					}
				}
				if !found {
					t.Errorf("no file %s rendered for role %s", path, role)
				}
			}

			checkFile(masterRole, tc.wantAPIPath, tc.wantAPIAddr)
			// the ingress instance is rendered for every role (templates/common)
			checkFile(masterRole, tc.wantIngPath, tc.wantIngAddr)
			checkFile(workerRole, tc.wantIngPath, tc.wantIngAddr)
		})
	}
}

// TestTLSCurvePreferencesFollowTargetFIPS verifies that the TLS curve preferences rendered into kubelet.conf follow the target's FIPS state.
func TestTLSCurvePreferencesFollowTargetFIPS(t *testing.T) {
	apiServer := &configv1.APIServer{
		ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileCustomType,
				Custom: &configv1.CustomTLSProfile{
					TLSProfileSpec: configv1.TLSProfileSpec{
						Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
						MinTLSVersion: configv1.VersionTLS12,
						Groups: []configv1.TLSGroup{
							configv1.TLSGroupX25519MLKEM768,
							configv1.TLSGroupSecP256r1,
						},
					},
				},
			},
		},
	}

	// Check each role's separate kubelet template.
	renderFor := func(t *testing.T, role string, fipsEnabled bool) string {
		t.Helper()
		cc, err := controllerConfigFromFile("./test_data/controller_config_aws.yaml")
		require.NoError(t, err)
		if role == arbiterRole {
			// 01-arbiter-kubelet is only rendered for arbiter deployments.
			cc.Spec.Infra.Status.ControlPlaneTopology = configv1.HighlyAvailableArbiterMode
		}

		mcs, err := getMachineConfigsForControllerConfig("../../../templates", cc,
			[]byte(`{"dummy":"dummy"}`), "", apiServer, ctrlcommon.TLSGroupsOptions{Enabled: true, FIPSEnabled: fipsEnabled}, ctrlcommon.NewFeatureGatesHardcodedHandler(nil, nil))
		require.NoError(t, err)

		want := fmt.Sprintf("01-%s-kubelet", role)
		for _, mc := range mcs {
			if mc.Name != want {
				continue
			}
			ign, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
			require.NoError(t, err)
			data, err := ctrlcommon.GetIgnitionFileDataByPath(&ign, "/etc/kubernetes/kubelet.conf")
			require.NoError(t, err)
			return string(data)
		}
		t.Fatalf("%s was not rendered", want)
		return ""
	}

	for _, role := range []string{"master", "worker", "arbiter"} {
		t.Run(role, func(t *testing.T) {
			nonFIPS := renderFor(t, role, false)
			fips := renderFor(t, role, true)

			// 4588 is X25519MLKEM768, which library-go's allowlist excludes; 23 is
			// secp256r1, which it permits.
			require.Contains(t, nonFIPS, "4588", "a non-FIPS target keeps the post-quantum group")
			require.Contains(t, nonFIPS, "23")
			require.NotContains(t, fips, "4588", "a FIPS target drops the non-approved group")
			require.Contains(t, fips, "23", "a FIPS target keeps the approved group")

			// Rendering the same target must produce identical output.
			require.Equal(t, fips, renderFor(t, role, true))
			require.Equal(t, nonFIPS, renderFor(t, role, false))
			require.NotEqual(t, fips, nonFIPS, "the target's FIPS state must change the output")
		})
	}
}

// TestCrioMetricsProxyTLSPropagation verifies that all three TLS fields
// (cipher suites, min version, curve preferences) are rendered correctly in
// criometricsproxy.yaml for all three roles.
func TestCrioMetricsProxyTLSPropagation(t *testing.T) {
	apiServerWithGroups := &configv1.APIServer{
		ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileCustomType,
				Custom: &configv1.CustomTLSProfile{
					TLSProfileSpec: configv1.TLSProfileSpec{
						Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
						MinTLSVersion: configv1.VersionTLS13,
						Groups: []configv1.TLSGroup{
							configv1.TLSGroupSecP256r1,
							configv1.TLSGroupSecP384r1,
						},
					},
				},
			},
		},
	}
	apiServerWithoutGroups := &configv1.APIServer{
		ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileCustomType,
				Custom: &configv1.CustomTLSProfile{
					TLSProfileSpec: configv1.TLSProfileSpec{
						Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
						MinTLSVersion: configv1.VersionTLS13,
					},
				},
			},
		},
	}

	groupIDs, _ := crypto.TLSGroupsToCurvePreferences([]configv1.TLSGroup{
		configv1.TLSGroupSecP256r1,
		configv1.TLSGroupSecP384r1,
	})
	groups := make([]string, len(groupIDs))
	for i, id := range groupIDs {
		groups[i] = fmt.Sprintf("%d", id)
	}

	renderFor := func(t *testing.T, role string, apiServer *configv1.APIServer, groupOpts ctrlcommon.TLSGroupsOptions) string {
		t.Helper()
		cc, err := controllerConfigFromFile("./test_data/controller_config_aws.yaml")
		require.NoError(t, err)
		if role == arbiterRole {
			cc.Spec.Infra.Status.ControlPlaneTopology = configv1.HighlyAvailableArbiterMode
		}
		mcs, err := getMachineConfigsForControllerConfig("../../../templates", cc,
			[]byte(`{"dummy":"dummy"}`), "", apiServer, groupOpts, ctrlcommon.NewFeatureGatesHardcodedHandler(nil, nil))
		require.NoError(t, err)

		want := fmt.Sprintf("01-%s-kubelet", role)
		for _, mc := range mcs {
			if mc.Name != want {
				continue
			}
			ign, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
			require.NoError(t, err)
			data, err := ctrlcommon.GetIgnitionFileDataByPath(&ign, "/etc/kubernetes/manifests/criometricsproxy.yaml")
			require.NoError(t, err)
			return string(data)
		}
		t.Fatalf("%s was not rendered", want)
		return ""
	}

	for _, role := range []string{"master", "worker", "arbiter"} {
		t.Run(role, func(t *testing.T) {
			withGroups := renderFor(t, role, apiServerWithGroups, ctrlcommon.TLSGroupsOptions{Enabled: true, FIPSEnabled: false})
			withoutGroups := renderFor(t, role, apiServerWithoutGroups, ctrlcommon.TLSGroupsOptions{Enabled: true, FIPSEnabled: false})

			// Cipher suite and min-version must always appear.
			// GetSecurityProfileCiphers converts to IANA names before storing in RenderConfig.
			require.Contains(t, withGroups, "tls-cipher-suites=TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256")
			require.Contains(t, withGroups, "tls-min-version=VersionTLS13")

			// Curve preferences appear only when the profile includes groups and the gate is enabled.
			require.Contains(t, withGroups, "tls-curve-preferences="+strings.Join(groups, ","))
			require.NotContains(t, withoutGroups, "tls-curve-preferences")
		})
	}
}

func TestFeatureGateEnabled(t *testing.T) {
	const gate = "PodAndContainerStatsFromCRI"
	dummyTemplate := []byte(fmt.Sprintf(`{{if featureGateEnabled . %q}}on{{else}}off{{end}}`, gate))

	cases := []struct {
		name         string
		featureGates ctrlcommon.FeatureGatesHandler
		res          string
	}{{
		name:         "enabled",
		featureGates: ctrlcommon.NewFeatureGatesHardcodedHandler([]configv1.FeatureGateName{gate}, nil),
		res:          "on",
	}, {
		name:         "disabled",
		featureGates: ctrlcommon.NewFeatureGatesHardcodedHandler(nil, []configv1.FeatureGateName{gate}),
		res:          "off",
	}, {
		name:         "unknown gate",
		featureGates: ctrlcommon.NewFeatureGatesHardcodedHandler(nil, nil),
		res:          "off",
	}, {
		name:         "nil handler",
		featureGates: nil,
		res:          "off",
	}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderTemplate(RenderConfig{FeatureGates: c.featureGates}, c.name, dummyTemplate)
			if err != nil {
				t.Fatalf("expected nil error, got %v", err)
			}
			if string(got) != c.res {
				t.Fatalf("mismatch got: %s want: %s", got, c.res)
			}
		})
	}
}

func TestContainerRuntimeStatsConfig(t *testing.T) {
	const (
		gate         = "PodAndContainerStatsFromCRI"
		statsSection = "[crio.stats]"
	)
	crioTemplate := filepath.Join(templateDir, "master", "01-master-container-runtime", "_base", "files", "crio.yaml")
	b, err := os.ReadFile(crioTemplate)
	if err != nil {
		t.Fatalf("failed to read crio template: %v", err)
	}

	spec := &mcfgv1.ControllerConfigSpec{Images: map[string]string{"infraImageKey": "test-pause-image"}}

	cases := []struct {
		name         string
		featureGates ctrlcommon.FeatureGatesHandler
		want         bool
	}{{
		name:         "gate enabled renders stats config",
		featureGates: ctrlcommon.NewFeatureGatesHardcodedHandler([]configv1.FeatureGateName{gate}, nil),
		want:         true,
	}, {
		name:         "gate disabled omits stats config",
		featureGates: ctrlcommon.NewFeatureGatesHardcodedHandler(nil, []configv1.FeatureGateName{gate}),
		want:         false,
	}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderTemplate(RenderConfig{ControllerConfigSpec: spec, FeatureGates: c.featureGates}, c.name, b)
			if err != nil {
				t.Fatalf("expected nil error, got %v", err)
			}
			rendered := string(got)
			if present := strings.Contains(rendered, statsSection); present != c.want {
				t.Fatalf("stats section presence = %v, want %v; rendered:\n%s", present, c.want, rendered)
			}
			if c.want {
				for _, s := range []string{"collection_period = 10", "included_pod_metrics = [", `"all",`} {
					if !strings.Contains(rendered, s) {
						t.Fatalf("expected rendered config to contain %q; rendered:\n%s", s, rendered)
					}
				}
			}
		})
	}
}
