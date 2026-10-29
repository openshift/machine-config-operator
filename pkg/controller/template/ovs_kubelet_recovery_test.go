package template

import (
	"strings"
	"testing"

	ign3types "github.com/coreos/ignition/v2/config/v3_5/types"
	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const recoveryUnit = "ovs-kubelet-recovery.service"

// Exercise the real template renderer, including common templates and platform
// overrides, rather than maintaining a separate copy of the rendered config.
func renderRecoveryConfig(t *testing.T, fixture, network, role string, configure ...func(*mcfgv1.ControllerConfig)) ign3types.Config {
	t.Helper()
	cc, err := controllerConfigFromFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cc.Spec.NetworkType = network
	for _, fn := range configure {
		fn(cc)
	}
	cfgs, err := GenerateMachineConfigsForRole(&RenderConfig{&cc.Spec, `{"dummy":"dummy"}`, "dummy", nil, nil}, role, templateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range cfgs {
		ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if findIgnUnit(ign.Systemd.Units, "kubelet-dependencies.target") {
			return ign
		}
	}
	t.Fatal("no MachineConfig contains kubelet-dependencies.target")
	return ign3types.Config{}
}

func TestOVSKubeletRecoveryTemplates(t *testing.T) {
	for name, fixture := range configs {
		for _, network := range []string{"OVNKubernetes", "OpenShiftSDN", ""} {
			for _, role := range []string{"master", "worker", "arbiter", "custom-worker"} {
				t.Run(name+"/"+network+"/"+role, func(t *testing.T) {
					ign := renderRecoveryConfig(t, fixture, network, role)
					if findIgnFile(ign.Storage.Files, "/usr/local/sbin/ovs-kubelet-recovery") || findIgnUnit(ign.Systemd.Units, recoveryUnit) {
						t.Fatal("legacy recovery script or service is still rendered")
					}

					assertRecoverySystemdWiring(t, ign, network)
				})
			}
		}
	}
}

func TestOVSKubeletRecoveryBootstrap(t *testing.T) {
	for _, network := range []string{"OVNKubernetes", "OpenShiftSDN", ""} {
		t.Run(network, func(t *testing.T) {
			cc, err := controllerConfigFromFile(configs["aws"])
			if err != nil {
				t.Fatal(err)
			}
			cc.Spec.NetworkType = network
			cfgs, err := RunBootstrap(templateDir, cc, []byte(`{"auths":{}}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			baseConfigs := 0
			for _, cfg := range cfgs {
				ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
				if err != nil {
					t.Fatal(err)
				}
				if !findIgnUnit(ign.Systemd.Units, "kubelet-dependencies.target") {
					continue
				}
				baseConfigs++
				if findIgnFile(ign.Storage.Files, "/usr/local/sbin/ovs-kubelet-recovery") || findIgnUnit(ign.Systemd.Units, recoveryUnit) {
					t.Errorf("legacy recovery script or service is still rendered in %s", cfg.Name)
				}
				assertRecoverySystemdWiring(t, ign, network)
			}
			if baseConfigs != 2 {
				t.Errorf("expected master and worker base configs, got %d", baseConfigs)
			}
		})
	}
}

func TestOVSKubeletRecoveryPlatformOverrides(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*mcfgv1.ControllerConfig)
		want      string
		dropin    bool
	}{
		{
			name: "azure",
			configure: func(cc *mcfgv1.ControllerConfig) {
				cc.Spec.Infra.Status.PlatformStatus = &configv1.PlatformStatus{Type: configv1.AzurePlatformType}
			},
			want: "Before=kubelet-dependencies.target node-valid-hostname.service dnsmasq.service",
		},
		{
			name: "single-node",
			configure: func(cc *mcfgv1.ControllerConfig) {
				cc.Spec.Infra.Status.ControlPlaneTopology = configv1.SingleReplicaTopologyMode
			},
			want: "Before=kubelet-dependencies.target node-valid-hostname.service",
		},
		{
			name: "two-node-with-fencing",
			configure: func(cc *mcfgv1.ControllerConfig) {
				cc.Spec.Infra.Status.ControlPlaneTopology = configv1.DualReplicaTopologyMode
			},
			want:   "ConditionPathExists=!/var/run/ovs-config-executed",
			dropin: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ign := renderRecoveryConfig(t, configs["baremetal"], "OVNKubernetes", "master", tc.configure)
			if findIgnUnit(ign.Systemd.Units, recoveryUnit) || findIgnFile(ign.Storage.Files, "/usr/local/sbin/ovs-kubelet-recovery") {
				t.Fatal("legacy recovery helper was rendered")
			}
			for _, svc := range ign.Systemd.Units {
				if svc.Name != "ovs-configuration.service" {
					continue
				}
				if tc.dropin {
					for _, dropin := range svc.Dropins {
						if dropin.Contents != nil && strings.Contains(*dropin.Contents, tc.want) {
							return
						}
					}
				} else if svc.Contents != nil && strings.Contains(*svc.Contents, tc.want) {
					return
				}
			}
			t.Fatalf("existing OVS configuration override %q was not preserved", tc.want)
		})
	}
}

func assertRecoverySystemdWiring(t *testing.T, ign ign3types.Config, network string) {
	t.Helper()
	target := findIgnSystemdUnit(ign.Systemd.Units, "kubelet-dependencies.target")
	if target == nil || target.Contents == nil {
		t.Fatal("kubelet-dependencies.target was not rendered")
	}
	if network == "OVNKubernetes" {
		for _, expected := range []string{
			"Requires=nmstate-configuration.service",
			"StartLimitIntervalSec=20min",
			"StartLimitBurst=3",
			"OnFailure=crio.service kubelet.service",
		} {
			if !strings.Contains(*target.Contents, expected) {
				t.Errorf("kubelet dependency target missing %q", expected)
			}
		}
	} else {
		for _, unexpected := range []string{"Requires=nmstate-configuration.service", "OnFailure=crio.service kubelet.service"} {
			if strings.Contains(*target.Contents, unexpected) {
				t.Errorf("non-OVN kubelet dependency target contains %q", unexpected)
			}
		}
		const unchangedTarget = "[Unit]\n" +
			"Description=Dependencies necessary to run kubelet\n" +
			"Documentation=https://github.com/openshift/machine-config-operator/\n" +
			"Requires=basic.target network-online.target\n" +
			"Wants=NetworkManager-wait-online.service crio-wipe.service\n" +
			"Wants=rpc-statd.service chrony-wait.service\n"
		if *target.Contents != unchangedTarget {
			t.Errorf("non-OVN kubelet dependency target changed: %q", *target.Contents)
		}
	}
	ovsdb := findIgnSystemdUnit(ign.Systemd.Units, "ovsdb-server.service")
	vswitchd := findIgnSystemdUnit(ign.Systemd.Units, "ovs-vswitchd.service")
	if ovsdb == nil || vswitchd == nil {
		t.Fatal("OVS systemd units were not rendered")
	}
	if network == "OVNKubernetes" {
		assertDropin(t, ovsdb, "05-mco-upholds-vswitchd.conf", "Upholds=ovs-vswitchd.service")
		assertDropin(t, vswitchd, "05-mco-upholds-openvswitch.conf", "Upholds=openvswitch.service")
	} else if hasDropin(ovsdb, "05-mco-upholds-vswitchd.conf") || hasDropin(vswitchd, "05-mco-upholds-openvswitch.conf") {
		t.Fatalf("Upholds drop-ins must not be rendered for network type %q", network)
	}
	openvswitch := findIgnSystemdUnit(ign.Systemd.Units, "openvswitch.service")
	if openvswitch == nil {
		t.Fatal("openvswitch.service was not rendered")
	}
	if network == "OVNKubernetes" {
		assertDropin(t, openvswitch, "10-mco-wants-ovs-configuration.conf", "Wants=ovs-configuration.service")
	} else if hasDropin(openvswitch, "10-mco-wants-ovs-configuration.conf") {
		t.Fatalf("ovs-configuration.service must not be wanted for network type %q", network)
	}
}

func assertDropin(t *testing.T, unit *ign3types.Unit, name, expected string) {
	t.Helper()
	for _, dropin := range unit.Dropins {
		if dropin.Name == name && dropin.Contents != nil && strings.Contains(*dropin.Contents, expected) {
			return
		}
	}
	t.Fatalf("%s does not contain %s=%q", unit.Name, name, expected)
}

func hasDropin(unit *ign3types.Unit, name string) bool {
	for _, dropin := range unit.Dropins {
		if dropin.Name == name {
			return true
		}
	}
	return false
}

func findIgnSystemdUnit(units []ign3types.Unit, name string) *ign3types.Unit {
	for i := range units {
		if units[i].Name == name {
			return &units[i]
		}
	}
	return nil
}
