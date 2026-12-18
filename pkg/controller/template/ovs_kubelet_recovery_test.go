package template

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const recoveryUnit = "ovs-kubelet-recovery.service"
const dependenciesGenerator = "/etc/systemd/system-generators/mco-ovs-kubelet-dependencies"
const recoverySystemdBinary = "/usr/lib/systemd/systemd"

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
	cfgs, err := GenerateMachineConfigsForRole(&RenderConfig{
		ControllerConfigSpec: &cc.Spec,
		PullSecret:           `{"dummy":"dummy"}`,
		TLSMinVersion:        "dummy",
	}, role, templateDir)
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
			cfgs, err := RunBootstrap(
				templateDir,
				cc,
				[]byte(`{"auths":{}}`),
				nil,
				ctrlcommon.TLSGroupsOptions{},
				nil,
				ctrlcommon.NewFeatureGatesHardcodedHandler(nil, nil),
			)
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
			foundOverride := false
			for _, svc := range ign.Systemd.Units {
				if svc.Name != "ovs-configuration.service" {
					continue
				}
				if tc.dropin {
					for _, dropin := range svc.Dropins {
						if dropin.Contents != nil && strings.Contains(*dropin.Contents, tc.want) {
							foundOverride = true
						}
					}
				} else if svc.Contents != nil && strings.Contains(*svc.Contents, tc.want) {
					foundOverride = true
				}
			}
			if !foundOverride {
				t.Fatalf("existing OVS configuration override %q was not preserved", tc.want)
			}
			assertRecoverySystemdWiring(t, ign, "OVNKubernetes")
		})
	}
}

func assertRecoverySystemdWiring(t *testing.T, ign ign3types.Config, network string) {
	t.Helper()
	target := findIgnSystemdUnit(ign.Systemd.Units, "kubelet-dependencies.target")
	if target == nil || target.Contents == nil {
		t.Fatal("kubelet-dependencies.target was not rendered")
	}
	const unchangedTarget = "[Unit]\n" +
		"Description=Dependencies necessary to run kubelet\n" +
		"Documentation=https://github.com/openshift/machine-config-operator/\n" +
		"Requires=basic.target network-online.target\n" +
		"Wants=NetworkManager-wait-online.service crio-wipe.service\n" +
		"Wants=rpc-statd.service chrony-wait.service\n"
	if *target.Contents != unchangedTarget {
		t.Errorf("kubelet dependency target contents changed: %q", *target.Contents)
	}
	if hasDropin(target, "10-mco-kubelet-dependencies-onfailure.conf") || hasDropin(target, "10-mco-kubelet-dependencies-upholds-services.conf") {
		t.Errorf("kubelet dependency target contains a static OVS systemd drop-in")
	}
	ovsdb := findIgnSystemdUnit(ign.Systemd.Units, "ovsdb-server.service")
	vswitchd := findIgnSystemdUnit(ign.Systemd.Units, "ovs-vswitchd.service")
	if ovsdb == nil || vswitchd == nil {
		t.Fatal("OVS systemd units were not rendered")
	}
	if hasDropin(ovsdb, "05-mco-ovsdb-upholds-vswitchd.conf") ||
		hasDropin(vswitchd, "05-mco-vswitchd-upholds-openvswitch.conf") ||
		hasDropin(vswitchd, "05-mco-vswitchd-wants-ovs-configuration.conf") {
		t.Fatal("OVS relationship drop-ins must be generated at runtime, not rendered statically")
	}
	openvswitch := findIgnSystemdUnit(ign.Systemd.Units, "openvswitch.service")
	if openvswitch == nil {
		t.Fatal("openvswitch.service was not rendered")
	}
	if hasDropin(openvswitch, "10-mco-openvswitch-wants-ovs-configuration.conf") ||
		hasDropin(openvswitch, "10-mco-openvswitch-upholds-kubelet-dependencies.conf") {
		t.Fatal("OVS systemd drop-ins must be generated at runtime")
	}
	ovsConfiguration := findIgnSystemdUnit(ign.Systemd.Units, "ovs-configuration.service")
	if ovsConfiguration == nil {
		t.Fatal("ovs-configuration.service was not rendered")
	}
	if hasDropin(ovsConfiguration, "99-mco-ovs-configuration-once.conf") {
		t.Fatal("OVS configuration service must not receive a recovery drop-in")
	}
	assertRecoveryGenerator(t, ign, network)
}

func assertRecoveryGenerator(t *testing.T, ign ign3types.Config, network string) {
	t.Helper()
	file := findIgnFileByPath(ign.Storage.Files, dependenciesGenerator)
	if network != "OVNKubernetes" {
		if file != nil {
			t.Errorf("non-OVN configuration includes systemd generator %s", dependenciesGenerator)
		}
		return
	}
	if file == nil {
		t.Fatalf("OVNKubernetes configuration does not include systemd generator %s", dependenciesGenerator)
	}
	if file.Mode == nil || *file.Mode != 0755 {
		t.Errorf("systemd generator mode = %v, want 0755", file.Mode)
	}
	if file.Contents.Source == nil {
		t.Fatal("systemd generator has no inline contents")
	}
	contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
	if err != nil {
		t.Fatalf("decode systemd generator: %v", err)
	}
	for _, expected := range []string{
		"version_output=$(/usr/lib/systemd/systemd --version 2>/dev/null)",
		"if [ \"$major\" -lt 249 ]",
		"Upholds=ovs-vswitchd.service",
		"Upholds=openvswitch.service",
		"Wants=ovs-configuration.service",
		"OnFailure=crio.service kubelet.service",
	} {
		if !strings.Contains(string(contents), expected) {
			t.Errorf("systemd generator is missing %q", expected)
		}
	}
	for _, unexpected := range []string{
		"Upholds=kubelet-dependencies.target",
		"Upholds=crio.service kubelet.service",
		"ConditionPathExists=",
		"AssertPathExists=",
		"RemainAfterExit=yes",
		"ovs-configuration.service.d/",
	} {
		if strings.Contains(string(contents), unexpected) {
			t.Errorf("systemd generator must not include %q", unexpected)
		}
	}
}

func TestOVSKubeletRecoveryGeneratorVersionGate(t *testing.T) {
	ign := renderRecoveryConfig(t, configs["aws"], "OVNKubernetes", "worker")
	file := findIgnFileByPath(ign.Storage.Files, dependenciesGenerator)
	if file == nil || file.Contents.Source == nil {
		t.Fatal("OVN dependencies generator was not rendered")
	}
	generator, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
	if err != nil {
		t.Fatalf("decode systemd generator: %v", err)
	}

	tests := []struct {
		name       string
		version    string
		commandErr bool
		want       bool
	}{
		{name: "below minimum", version: "248", want: false},
		{name: "minimum supported", version: "249", want: true},
		{name: "current systemd", version: "257", want: true},
		{name: "release suffix", version: "257-23.el10_2.2", want: true},
		{name: "invalid version", version: "unknown", want: false},
		{name: "version command failure", commandErr: true, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			generatorPath := filepath.Join(root, "generator")
			binDir := filepath.Join(root, "bin")
			if err := os.MkdirAll(binDir, 0755); err != nil {
				t.Fatal(err)
			}
			mockSystemd := "#!/bin/bash\n"
			if tc.commandErr {
				mockSystemd += "exit 1\n"
			} else {
				mockSystemd += fmt.Sprintf("printf 'systemd %%s (test)\\n' %q\n", tc.version)
			}
			if err := os.WriteFile(filepath.Join(binDir, "systemd"), []byte(mockSystemd), 0755); err != nil {
				t.Fatal(err)
			}
			generatorWithMockBinary := strings.Replace(string(generator), recoverySystemdBinary, filepath.Join(binDir, "systemd"), 1)
			if generatorWithMockBinary == string(generator) {
				t.Fatalf("generator does not invoke %s", recoverySystemdBinary)
			}
			if err := os.WriteFile(generatorPath, []byte(generatorWithMockBinary), 0755); err != nil {
				t.Fatal(err)
			}
			normalDir := filepath.Join(root, "normal")
			earlyDir := filepath.Join(root, "early")
			lateDir := filepath.Join(root, "late")
			for _, dir := range []string{normalDir, earlyDir, lateDir} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(generatorPath, normalDir, earlyDir, lateDir)
			t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run generator: %v\n%s", err, output)
			}

			generated := map[string]string{
				"ovsdb-server.service.d/05-mco-ovsdb-upholds-vswitchd.conf":                "Upholds=ovs-vswitchd.service",
				"ovs-vswitchd.service.d/05-mco-vswitchd-upholds-openvswitch.conf":          "Upholds=openvswitch.service",
				"openvswitch.service.d/10-mco-openvswitch-wants-ovs-configuration.conf":    "Wants=ovs-configuration.service",
				"kubelet-dependencies.target.d/10-mco-kubelet-dependencies-onfailure.conf": "OnFailure=crio.service kubelet.service",
			}
			for relativePath, expectedDirective := range generated {
				contents, err := os.ReadFile(filepath.Join(normalDir, relativePath))
				if tc.want {
					if err != nil {
						t.Errorf("expected generated drop-in %s: %v", relativePath, err)
					} else {
						for _, required := range []string{"[Unit]", expectedDirective} {
							if !strings.Contains(string(contents), required) {
								t.Errorf("generated drop-in %s lacks %q", relativePath, required)
							}
						}
					}
				} else if err == nil {
					t.Errorf("unexpected generated drop-in %s", relativePath)
				} else if !os.IsNotExist(err) {
					t.Errorf("check generated drop-in %s: %v", relativePath, err)
				}
			}
		})
	}
}

func hasDropin(unit *ign3types.Unit, name string) bool {
	for _, dropin := range unit.Dropins {
		if dropin.Name == name {
			return true
		}
	}
	return false
}

func findIgnFileByPath(files []ign3types.File, path string) *ign3types.File {
	for i := range files {
		if files[i].Path == path {
			return &files[i]
		}
	}
	return nil
}

func findIgnSystemdUnit(units []ign3types.Unit, name string) *ign3types.Unit {
	for i := range units {
		if units[i].Name == name {
			return &units[i]
		}
	}
	return nil
}
