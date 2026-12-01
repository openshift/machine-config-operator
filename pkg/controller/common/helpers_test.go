package common

import (
	"crypto/tls"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/coreos/go-semver/semver"

	"github.com/clarketm/json"
	ign2types "github.com/coreos/ignition/config/v2_2/types"
	ign3utils "github.com/coreos/ignition/v2/config/util"
	ign3 "github.com/coreos/ignition/v2/config/v3_6"
	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	validate3 "github.com/coreos/ignition/v2/config/validate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"github.com/openshift/client-go/machineconfiguration/clientset/versioned/fake"
	informers "github.com/openshift/client-go/machineconfiguration/informers/externalversions"
	cryptolib "github.com/openshift/library-go/pkg/crypto"
	"github.com/openshift/machine-config-operator/pkg/controller/common/fixtures"
	"github.com/openshift/machine-config-operator/test/helpers"
)

func TestTranspileCoreOSConfig(t *testing.T) {
	kubeletConfig := `
mode: 0644
path: "/etc/kubernetes/kubelet.conf"
contents:
  inline: |
    kind: KubeletConfiguration
    apiVersion: kubelet.config.k8s.io/v1beta1
`
	auditConfig := `
mode: 0644
path: "/etc/audit/rules.d/mco-audit.rules"
contents:
  inline: |
    -a exclude,always -F msgtype=NETFILTER_CFG
`
	kubeletService := `name: kubelet.service
enabled: true
contents: | 
  [Unit]
  Description=kubelet
  [Service]
  ExecStart=/usr/bin/hyperkube
`
	crioDropin := `
name: crio.service
dropins:
  - name: 10-mco-default-madv.conf
    contents: |
      [Service]
      Environment="GODEBUG=x509ignoreCN=0,madvdontneed=1"
`
	dockerDropin := `
name: docker.socket
dropins:
- name: mco-disabled.conf
  contents: |
    [Unit]
    ConditionPathExists=/enoent
`
	config, err := TranspileCoreOSConfigToIgn([]string{kubeletConfig, auditConfig}, []string{kubeletService, crioDropin, dockerDropin})
	require.NoError(t, err)
	if report := validate3.ValidateWithContext(config, nil); report.IsFatal() {
		t.Fatalf("invalid ignition V3 config found: %v", report)
	}
	require.Equal(t, len(config.Storage.Files), 2)
	require.True(t, strings.HasPrefix(*config.Storage.Files[0].Contents.Source, "data:,kind%3A%20KubeletConfiguration%0Aapi"))
	require.Equal(t, len(config.Systemd.Units), 3)
}

func TestValidateIgnition(t *testing.T) {
	// Test that an empty ignition config returns nil
	testIgn2Config := ign2types.Config{}
	isValid := ValidateIgnition(testIgn2Config)
	require.NoError(t, isValid)

	// Test that an invalid ignition config returns and error
	tempUser1 := ign2types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign2types.SSHAuthorizedKey{"5678", "abc"}}
	testIgn2Config.Passwd.Users = []ign2types.PasswdUser{tempUser1}
	isValid = ValidateIgnition(testIgn2Config)
	require.NotNil(t, isValid)

	// Test that a valid ignition config returns nil
	testIgn2Config.Ignition.Version = "2.0.0"
	ign2Mode := 420
	ign2File := ign2types.File{
		Node:          ign2types.Node{Filesystem: "root", Path: "/etc/testfileconfig"},
		FileEmbedded1: ign2types.FileEmbedded1{Mode: &ign2Mode, Contents: ign2types.FileContents{Source: "data:,helloworld"}},
	}
	testIgn2Config.Storage.Files = []ign2types.File{ign2File}
	isValid = ValidateIgnition(testIgn2Config)
	require.NoError(t, isValid)

	// Test that an empty ignition config returns nil
	testIgn3Config := ign3types.Config{}
	isValid2 := ValidateIgnition(testIgn3Config)
	require.NoError(t, isValid2)

	// Test that an invalid ignition config returns an error
	tempUser2 := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678", "abc"}}
	testIgn3Config.Passwd.Users = []ign3types.PasswdUser{tempUser2}
	isValid2 = ValidateIgnition(testIgn3Config)
	require.NotNil(t, isValid2)

	// Test that a valid ignition config returns nil
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	mode := 420
	testfiledata := "data:,greatconfigstuff"
	tempFile := ign3types.File{
		Node:          ign3types.Node{Path: "/etc/testfileconfig"},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &testfiledata}, Mode: &mode},
	}
	testIgn3Config.Storage.Files = append(testIgn3Config.Storage.Files, tempFile)
	isValid2 = ValidateIgnition(testIgn3Config)
	require.NoError(t, isValid2)

	// Ignition V3.6 onwards supports special bits.
	toTestMode := 0o1777

	testIgn3Config.Storage.Files[0].Mode = &toTestMode
	isValid2 = ValidateIgnition(testIgn3Config)
	require.Nil(t, isValid2)

	// Test that ignition V2 file modes do not have special bits (sticky, setuid, setgid) set.
	testIgn2Config.Storage.Files[0].Mode = &toTestMode
	isValid2 = ValidateIgnition(testIgn2Config)
	require.NotNil(t, isValid2)

	// Test that an invalid typed config will fail
	testInvalid := "test"
	isValid3 := ValidateIgnition(testInvalid)
	require.NotNil(t, isValid3)
}

// TestIgnitionConverterGetSupportedMinorVersions tests that the Ignition converter properly returns
// the expected supported minor versions in a sorted slice of strings
func TestIgnitionConverterGetSupportedMinorVersions(t *testing.T) {
	converter := newIgnitionConverter(buildConverterList())
	supported := []string{"2.2", "3.0", "3.1", "3.2", "3.3", "3.4", "3.5", "3.6"}
	assert.Equal(t, supported, converter.GetSupportedMinorVersions())
}

// TestIgnitionConverterGetSupportedMinorVersion
func TestIgnitionConverterGetSupportedMinorVersion(t *testing.T) {
	converter := newIgnitionConverter(buildConverterList())
	v360 := semver.New("3.6.0")
	v362 := semver.New("3.6.2")
	matchingVersion, err := converter.GetSupportedMinorVersion(*v360)
	assert.NoError(t, err)
	assert.True(t, matchingVersion.Equal(*v360))

	matchingMinorVersion, err := converter.GetSupportedMinorVersion(*v362)
	assert.NoError(t, err)
	assert.True(t, matchingMinorVersion.Equal(*v360))

	_, err = converter.GetSupportedMinorVersion(*semver.New("7.7.7"))
	assert.ErrorIs(t, err, ErrIgnitionConverterUnknownVersion)
}

// TestIgnitionConverterConvert tests that the Ignition converter is able to handle the expected
// conversions and that is able to handle error conditions
func TestIgnitionConverterConvert(t *testing.T) {
	ign3Config := ign3types.Config{
		Ignition: ign3types.Ignition{Version: ign3types.MaxVersion.String()},
		Passwd: ign3types.Passwd{
			Users: []ign3types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678", "abc"}},
			},
		},
	}

	ign2Config := ign2types.Config{
		Ignition: ign2types.Ignition{Version: ign2types.MaxVersion.String()},
		Passwd: ign2types.Passwd{
			Users: []ign2types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign2types.SSHAuthorizedKey{"5678", "abc"}},
			},
		},
	}

	converter := newIgnitionConverter(buildConverterList())
	tests := []struct {
		name          string
		inputConfig   any
		inputVersion  string
		outputVersion string
		err           error
	}{
		{
			name:          "Conversion from 2.2 to 3.6",
			inputConfig:   ign2Config,
			inputVersion:  "2.2.0",
			outputVersion: "3.6.0",
		},
		{
			name:          "Conversion from 3.6 to 2.2",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "2.2.0",
		},
		{
			name:          "Conversion from 3.6 to 3.5",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "3.5.0",
		},
		{
			name:          "Conversion from 3.6 to 3.4",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "3.4.0",
		},
		{
			name:          "Conversion from 3.6 to 3.3",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "3.3.0",
		},
		{
			name:          "Conversion from 3.6 to 3.2",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "3.2.0",
		},
		{
			name:          "Conversion from 3.6 to 3.1",
			inputConfig:   ign3Config,
			inputVersion:  "3.6.0",
			outputVersion: "3.1.0",
		},
		{
			name:          "Conversion wrong source version",
			inputConfig:   ign2Config,
			inputVersion:  "3.5.0",
			outputVersion: "3.1.0",
			err:           ErrIgnitionConverterWrongSourceType,
		},
		{
			name:          "Conversion not supported",
			inputConfig:   ign3Config,
			inputVersion:  "3.1.0",
			outputVersion: "3.5.0",
			err:           ErrIgnitionConverterUnsupportedConversion,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := converter.Convert(testCase.inputConfig, *semver.New(testCase.inputVersion), *semver.New(testCase.outputVersion))
			if testCase.err == nil {
				// fails fast, instead of continuing with empty struct and failing at assertion later.
				require.NoError(t, err)
				if testCase.outputVersion == testCase.inputVersion {
					assert.Equal(t, testCase.inputConfig, result)
				} else {
					serialized, err := json.Marshal(result)
					assert.NoError(t, err)
					// Note: Despite 2.2 uses a different type the version field can be fetched using the v3 functions
					version, report, err := ign3utils.GetConfigVersion(serialized)
					assert.NoError(t, err)
					assert.False(t, report.IsFatal())
					assert.Equal(t, testCase.outputVersion, version.String())
				}
			} else {
				assert.ErrorIs(t, err, testCase.err)
			}
		})
	}
}

// TestIgnitionConverterConvertPreservesFilesAndUnits checks that file path, content, mode, ownership
// and systemd units survive down-conversion from 3.6 to every supported older spec.
func TestIgnitionConverterConvertPreservesFilesAndUnits(t *testing.T) {
	mode, uid, gid, enabled := 0o640, 1000, 1001, true
	cfg := ign3types.Config{
		Ignition: ign3types.Ignition{Version: ign3types.MaxVersion.String()},
		Storage: ign3types.Storage{Files: []ign3types.File{{
			Node: ign3types.Node{
				Path:  "/etc/mco-converter-test.conf",
				User:  ign3types.NodeUser{ID: &uid},
				Group: ign3types.NodeGroup{ID: &gid},
			},
			FileEmbedded1: ign3types.FileEmbedded1{
				Mode:     &mode,
				Contents: ign3types.Resource{Source: helpers.StrToPtr("data:,hello")},
			},
		}}},
		Systemd: ign3types.Systemd{Units: []ign3types.Unit{{
			Name:     "mco-converter-test.service",
			Enabled:  &enabled,
			Contents: helpers.StrToPtr("[Unit]\nDescription=converter test\n"),
		}}},
	}

	converter := newIgnitionConverter(buildConverterList())
	// There is no 3.6 to 3.0 conversion route, so 3.0 is only an accepted input version.
	for _, target := range []string{"3.6", "3.5", "3.4", "3.3", "3.2", "3.1", "2.2"} {
		t.Run("3.6 to "+target, func(t *testing.T) {
			out, err := converter.Convert(cfg, ign3types.MaxVersion, *semver.New(target + ".0"))
			require.NoError(t, err)
			raw, err := json.Marshal(out)
			require.NoError(t, err)

			var got struct {
				Storage struct {
					Files []struct {
						Path     string
						Mode     int
						Contents struct{ Source string }
						User     struct{ ID int }
						Group    struct{ ID int }
					}
				}
				Systemd struct {
					Units []struct {
						Name     string
						Enabled  bool
						Contents string
					}
				}
			}
			require.NoError(t, json.Unmarshal(raw, &got))

			require.Len(t, got.Storage.Files, 1)
			f := got.Storage.Files[0]
			assert.Equal(t, "/etc/mco-converter-test.conf", f.Path)
			assert.Equal(t, mode, f.Mode)
			assert.Equal(t, "data:,hello", f.Contents.Source)
			assert.Equal(t, uid, f.User.ID)
			assert.Equal(t, gid, f.Group.ID)

			require.Len(t, got.Systemd.Units, 1)
			u := got.Systemd.Units[0]
			assert.Equal(t, "mco-converter-test.service", u.Name)
			assert.True(t, u.Enabled)
			assert.Equal(t, "[Unit]\nDescription=converter test\n", u.Contents)
		})
	}
}

// TestIgnitionConverterSpecialModeBits checks that 3.6 files with special mode bits convert to 3.6
// unchanged, and that down-conversion fails instead of silently dropping the bits.
func TestIgnitionConverterSpecialModeBits(t *testing.T) {
	mode := 0o4755
	cfg := ign3types.Config{
		Ignition: ign3types.Ignition{Version: ign3types.MaxVersion.String()},
		Storage: ign3types.Storage{Files: []ign3types.File{
			helpers.CreateUncompressedIgn3File("/etc/mco-converter-setuid.test", "data:,x", mode),
		}},
	}

	converter := newIgnitionConverter(buildConverterList())

	out, err := converter.Convert(cfg, ign3types.MaxVersion, ign3types.MaxVersion)
	require.NoError(t, err)
	assert.Equal(t, cfg, out)

	for _, target := range []string{"3.5", "3.4", "3.3", "3.2", "3.1", "2.2"} {
		t.Run("3.6 to "+target, func(t *testing.T) {
			_, err := converter.Convert(cfg, ign3types.MaxVersion, *semver.New(target + ".0"))
			assert.ErrorContains(t, err, "special mode bits are not supported in spec v3.5")
		})
	}
}

// TestIgnitionConverterCustomClevisPin checks that an arbitrary custom Clevis pin is accepted by the
// parser and validator at 3.6 and rejected on down-conversion, while the pins 3.5 knows still convert.
func TestIgnitionConverterCustomClevisPin(t *testing.T) {
	newConfig := func(pin string) ign3types.Config {
		return ign3types.Config{
			Ignition: ign3types.Ignition{Version: ign3types.MaxVersion.String()},
			Storage: ign3types.Storage{Luks: []ign3types.Luks{{
				Name:   "luks-custom",
				Device: helpers.StrToPtr("/dev/sdb"),
				Clevis: ign3types.Clevis{Custom: ign3types.ClevisCustom{
					Pin:    helpers.StrToPtr(pin),
					Config: helpers.StrToPtr("{}"),
				}},
			}}},
		}
	}
	converter := newIgnitionConverter(buildConverterList())

	t.Run("custom pin is accepted at 3.6", func(t *testing.T) {
		cfg := newConfig("mypin")
		require.NoError(t, ValidateIgnition(cfg))

		parsed, err := ParseAndConvertConfig(helpers.MarshalOrDie(cfg))
		require.NoError(t, err)
		require.Len(t, parsed.Storage.Luks, 1)
		assert.Equal(t, "mypin", *parsed.Storage.Luks[0].Clevis.Custom.Pin)

		out, err := converter.Convert(cfg, ign3types.MaxVersion, ign3types.MaxVersion)
		require.NoError(t, err)
		assert.Equal(t, cfg, out)
	})

	for _, target := range []string{"3.5", "3.4", "3.3", "3.2", "3.1", "2.2"} {
		t.Run("custom pin is rejected converting to "+target, func(t *testing.T) {
			_, err := converter.Convert(newConfig("mypin"), ign3types.MaxVersion, *semver.New(target + ".0"))
			assert.ErrorContains(t, err, "arbitrary custom clevis pin 'mypin' is not supported in spec v3.5")
		})
	}

	for _, pin := range []string{"tpm2", "tang", "sss"} {
		t.Run("known pin "+pin+" converts to 3.5", func(t *testing.T) {
			_, err := converter.Convert(newConfig(pin), ign3types.MaxVersion, *semver.New("3.5.0"))
			assert.NoError(t, err)
		})
	}
}

func TestParseAndConvert(t *testing.T) {
	// Make a new Ign3.2 config
	testIgn3Config := ign3types.Config{}
	tempUser := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678", "abc"}}
	testIgn3Config.Passwd.Users = []ign3types.PasswdUser{tempUser}
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion

	// Make a Ign2 comp config
	testIgn2Config := ign2types.Config{}
	tempUser2SSHKeys := []ign2types.SSHAuthorizedKey{
		"5678",
		"5678", // Purposely duplicated.
		"abc",
	}
	tempUser2 := ign2types.PasswdUser{Name: "core", SSHAuthorizedKeys: tempUser2SSHKeys}
	testIgn2Config.Passwd.Users = []ign2types.PasswdUser{tempUser2}
	testIgn2Config.Ignition.Version = "2.2.0"

	// turn v2.2 config into a raw []byte
	rawIgn := helpers.MarshalOrDie(testIgn2Config)
	// check that it was parsed successfully
	convertedIgn, err := ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	assert.Equal(t, testIgn3Config, convertedIgn)

	// turn v3.1 config into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.2 cfg
	testIgn3Config.Ignition.Version = "3.2.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.1 cfg
	testIgn3Config.Ignition.Version = "3.1.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.0 cfg
	testIgn3Config.Ignition.Version = "3.0.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.3 cfg
	testIgn3Config.Ignition.Version = "3.3.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.4 cfg
	testIgn3Config.Ignition.Version = "3.4.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.5 cfg
	testIgn3Config.Ignition.Version = "3.5.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NoError(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a valid Ign 3.6 cfg
	testIgn3Config.Ignition.Version = "3.6.0"
	// turn it into a raw []byte
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it was parsed successfully back to the default version
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.Nil(t, err)
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	assert.Equal(t, testIgn3Config, convertedIgn)

	// Make a bad Ign3 cfg
	testIgn3Config.Ignition.Version = "21.0.0"
	rawIgn = helpers.MarshalOrDie(testIgn3Config)
	// check that it failed since this is an invalid cfg
	convertedIgn, err = ParseAndConvertConfig(rawIgn)
	require.NotNil(t, err)
	assert.Equal(t, ign3types.Config{}, convertedIgn)
}

func TestMergeMachineConfigs(t *testing.T) {
	// variable setup
	cconfig := &mcfgv1.ControllerConfig{}
	cconfig.Spec.OSImageURL = "testURL"
	cconfig.Spec.BaseOSContainerImage = "newformatURL"
	fips := true
	kargs := []string{"testKarg", "kargFromIgnitionDowngrade"}
	extensions := []string{"testExtensions"}

	// Test that a singular base config that sets FIPS also sets other defaults correctly
	machineConfigFIPS := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "fips",
			Labels: map[string]string{MachineConfigRoleLabel: MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			FIPS: fips,
		},
	}
	inMachineConfigs := []*mcfgv1.MachineConfig{machineConfigFIPS}
	mergedMachineConfig, err := MergeMachineConfigs(inMachineConfigs, cconfig, nil)
	require.NoError(t, err)

	// check that the outgoing config does have the version string set,
	// despite not having a MC with an ignition conf
	outIgn := ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
	}
	rawOutIgn, err := json.Marshal(outIgn)
	require.NoError(t, err)
	expectedMachineConfig := &mcfgv1.MachineConfig{
		Spec: mcfgv1.MachineConfigSpec{
			OSImageURL:      GetBaseImageContainer(&cconfig.Spec, nil),
			KernelArguments: []string{},
			Config: runtime.RawExtension{
				Raw: rawOutIgn,
			},
			FIPS:       fips,
			KernelType: KernelTypeDefault,
			Extensions: []string{},
		},
	}
	assert.Equal(t, *mergedMachineConfig, *expectedMachineConfig)

	// Test that all other configs can also be set properly

	// we previously prevented OSImageURL from being overridden via
	// machineconfig, but now that we're doing layering, we want to
	// give that functionality back, so make sure we can override it
	machineConfigOSImageURL := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "osimageurl",
			Labels: map[string]string{MachineConfigRoleLabel: MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			OSImageURL: "overriddenURL",
		},
	}
	machineConfigKernelArgs := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "kargs",
			Labels: map[string]string{MachineConfigRoleLabel: MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			KernelArguments: kargs,
		},
	}
	machineConfigKernelType := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "kerneltype",
			Labels: map[string]string{MachineConfigRoleLabel: MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			KernelType: KernelTypeRealtime,
		},
	}
	machineConfigExtensions := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "extension",
			Labels: map[string]string{MachineConfigRoleLabel: MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			Extensions: extensions,
		},
	}

	machineConfigIgnSSHUser := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Passwd: ign3types.Passwd{
			Users: []ign3types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"1234"}},
			},
		},
	}, "ssh", MachineConfigPoolWorker)

	machineConfigIgnPasswdHashUser := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Passwd: ign3types.Passwd{
			Users: []ign3types.PasswdUser{
				{Name: "core", PasswordHash: helpers.StrToPtr("testpass")},
			},
		},
	}, "passwd", MachineConfigPoolWorker)

	// we added some v3 specific logic for kargs, make sure we didn't break the v2 path
	machineConfigIgnV2Merge := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign2types.Config{
		Ignition: ign2types.Ignition{
			Version: ign2types.MaxVersion.String(),
		},
	}, "v2", MachineConfigPoolWorker)

	machineConfigIgn := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Passwd: ign3types.Passwd{
			Users: []ign3types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678"}},
			},
		},
	}, "ssh", MachineConfigPoolWorker)

	// Now merge all of the above
	inMachineConfigs = []*mcfgv1.MachineConfig{
		machineConfigOSImageURL,
		machineConfigKernelArgs,
		machineConfigKernelType,
		machineConfigExtensions,
		machineConfigIgn,
		machineConfigFIPS,
		machineConfigIgnPasswdHashUser,
		machineConfigIgnSSHUser,
		machineConfigIgnV2Merge,
	}

	mergedMachineConfig, err = MergeMachineConfigs(inMachineConfigs, cconfig, nil)
	require.NoError(t, err)

	expectedMachineConfig = &mcfgv1.MachineConfig{
		Spec: mcfgv1.MachineConfigSpec{
			OSImageURL:      "overriddenURL",
			KernelArguments: kargs,
			Config: runtime.RawExtension{
				Raw: helpers.MarshalOrDie(ign3types.Config{
					Ignition: ign3types.Ignition{
						Version: ign3types.MaxVersion.String(),
					},
					Passwd: ign3types.Passwd{
						Users: []ign3types.PasswdUser{
							{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678", "1234"}, PasswordHash: helpers.StrToPtr("testpass")},
						},
					},
				}),
			},
			FIPS:       true,
			KernelType: KernelTypeRealtime,
			Extensions: extensions,
		},
	}
	assert.Equal(t, *mergedMachineConfig, *expectedMachineConfig)

	// Test that custom pool configuration can overwrite base pool configuration
	// Also test that other alphanumeric ordering is preserved
	filePath1 := "/etc/test1"
	filePath2 := "/etc/test2"
	mode := 420
	testDataOld := "data:,old"
	testDataNew := "data:,new"

	machineConfigWorker1 := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Storage: ign3types.Storage{
			Files: []ign3types.File{
				helpers.CreateUncompressedIgn3File(filePath1, testDataOld, mode),
			},
		},
	}, "aaa", MachineConfigPoolWorker)
	machineConfigWorker2 := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Storage: ign3types.Storage{
			Files: []ign3types.File{
				helpers.CreateUncompressedIgn3File(filePath1, testDataNew, mode),
			},
		},
	}, "bbb", MachineConfigPoolWorker)

	filePath2Gzipped, err := helpers.CreateGzippedIgn3File(filePath2, testDataOld, mode)
	require.NoError(t, err)
	machineConfigWorker3 := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Storage: ign3types.Storage{
			Files: []ign3types.File{filePath2Gzipped},
		},
	}, "ddd", MachineConfigPoolWorker)
	machineConfigInfra := helpers.CreateMachineConfigFromIgnitionWithMetadata(ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Storage: ign3types.Storage{
			Files: []ign3types.File{
				helpers.CreateUncompressedIgn3File(filePath2, testDataNew, mode),
			},
		},
	}, "ccc", "infra")

	inMachineConfigs = []*mcfgv1.MachineConfig{
		machineConfigInfra,
		machineConfigWorker1,
		machineConfigWorker2,
		machineConfigWorker3,
	}

	cconfig = &mcfgv1.ControllerConfig{}
	mergedMachineConfig, err = MergeMachineConfigs(inMachineConfigs, cconfig, nil)
	require.NoError(t, err)

	// The expectation here is that the merged config contains the MCs with name bbb (overrides aaa due to name) and ccc (overrides ddd due to pool)
	expectedMachineConfig = &mcfgv1.MachineConfig{
		Spec: mcfgv1.MachineConfigSpec{
			KernelArguments: []string{},
			Config: runtime.RawExtension{
				Raw: helpers.MarshalOrDie(ign3types.Config{
					Ignition: ign3types.Ignition{
						Version: ign3types.MaxVersion.String(),
					},
					Storage: ign3types.Storage{
						Files: []ign3types.File{
							{
								FileEmbedded1: ign3types.FileEmbedded1{
									Contents: ign3types.Resource{
										Source: &testDataNew,
									},
									Mode: &mode,
								},
								Node: ign3types.Node{
									Path:      filePath1,
									Overwrite: boolToPtr(true),
									User: ign3types.NodeUser{
										Name: helpers.StrToPtr("root"),
									},
								},
							},
							{
								FileEmbedded1: ign3types.FileEmbedded1{
									Contents: ign3types.Resource{
										Source: &testDataNew,
									},
									Mode: &mode,
								},
								Node: ign3types.Node{
									Path:      filePath2,
									Overwrite: boolToPtr(true),
									User: ign3types.NodeUser{
										Name: helpers.StrToPtr("root"),
									},
								},
							},
						},
					},
				}),
			},
			FIPS:       false,
			KernelType: KernelTypeDefault,
			Extensions: []string{},
		},
	}
	assert.Equal(t, *mergedMachineConfig, *expectedMachineConfig)
}

func TestRemoveIgnDuplicateFilesAndUnits(t *testing.T) {
	mode := 420
	testDataOld := "data:,old"
	testDataNew := "data:,new"
	testIgn2Config := ign2types.Config{}

	// file test, add a duplicate file and see if the newest one is preserved
	fileOld := ign2types.File{
		Node: ign2types.Node{
			Filesystem: "root", Path: "/etc/testfileconfig",
		},
		FileEmbedded1: ign2types.FileEmbedded1{
			Contents: ign2types.FileContents{
				Source: testDataOld,
			},
			Mode: &mode,
		},
	}
	testIgn2Config.Storage.Files = append(testIgn2Config.Storage.Files, fileOld)

	fileNew := ign2types.File{
		Node: ign2types.Node{
			Filesystem: "root", Path: "/etc/testfileconfig",
		},
		FileEmbedded1: ign2types.FileEmbedded1{
			Contents: ign2types.FileContents{
				Source: testDataNew,
			},
			Mode: &mode,
		},
	}
	testIgn2Config.Storage.Files = append(testIgn2Config.Storage.Files, fileNew)

	// unit test, add three units and three dropins with the same name as follows:
	// unitOne:
	//    contents: old
	//    dropin:
	//        name: one
	//        contents: old
	// unitTwo:
	//    dropin:
	//        name: one
	//        contents: new
	// unitThree:
	//    contents: new
	//    dropin:
	//        name: two
	//        contents: new
	// Which should result in:
	// unitFinal:
	//    contents: new
	//    dropin:
	//      - name: one
	//        contents: new
	//      - name: two
	//        contents: new
	//
	unitName := "testUnit"
	dropinNameOne := "one"
	dropinNameTwo := "two"
	dropinOne := ign2types.SystemdDropin{
		Contents: testDataOld,
		Name:     dropinNameOne,
	}
	dropinTwo := ign2types.SystemdDropin{
		Contents: testDataNew,
		Name:     dropinNameOne,
	}
	dropinThree := ign2types.SystemdDropin{
		Contents: testDataNew,
		Name:     dropinNameTwo,
	}

	unitOne := ign2types.Unit{
		Contents: testDataOld,
		Name:     unitName,
	}
	unitOne.Dropins = append(unitOne.Dropins, dropinOne)
	testIgn2Config.Systemd.Units = append(testIgn2Config.Systemd.Units, unitOne)

	unitTwo := ign2types.Unit{
		Name: unitName,
	}
	unitTwo.Dropins = append(unitTwo.Dropins, dropinTwo)
	testIgn2Config.Systemd.Units = append(testIgn2Config.Systemd.Units, unitTwo)

	unitThree := ign2types.Unit{
		Contents: testDataNew,
		Name:     unitName,
	}
	unitThree.Dropins = append(unitThree.Dropins, dropinThree)
	testIgn2Config.Systemd.Units = append(testIgn2Config.Systemd.Units, unitThree)

	convertedIgn2Config, err := removeIgnDuplicateFilesUnitsUsers(testIgn2Config)
	require.NoError(t, err)

	expectedIgn2Config := ign2types.Config{}
	expectedIgn2Config.Storage.Files = append(expectedIgn2Config.Storage.Files, fileNew)
	unitExpected := ign2types.Unit{
		Contents: testDataNew,
		Name:     unitName,
	}
	unitExpected.Dropins = append(unitExpected.Dropins, dropinThree)
	unitExpected.Dropins = append(unitExpected.Dropins, dropinTwo)
	expectedIgn2Config.Systemd.Units = append(expectedIgn2Config.Systemd.Units, unitExpected)

	assert.Equal(t, expectedIgn2Config, convertedIgn2Config)
}

// TestSetDefaultFileOverwrite ensures that if no default overwrite is provided, MergeMachineConfigs defaults it to true
// Otherwise, the user-provided value is preserved.
func TestSetDefaultFileOverwrite(t *testing.T) {
	// Set up Files entries
	mode := 420
	testfiledata := "data:,test"
	tempFileNoDefault := ign3types.File{
		Node:          ign3types.Node{Path: "/etc/testfileconfig1"},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &testfiledata}, Mode: &mode},
	}
	tempFileOvewriteTrue := ign3types.File{
		Node:          ign3types.Node{Path: "/etc/testfileconfig1", Overwrite: boolToPtr(true)},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &testfiledata}, Mode: &mode},
	}
	tempFileOverwriteFalse := ign3types.File{
		Node:          ign3types.Node{Path: "/etc/testfileconfig2", Overwrite: boolToPtr(false)},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &testfiledata}, Mode: &mode},
	}

	// Set up two Ignition configs, one with overwrite: no default, overwrite: false (to be passed to MergeMachineConfigs)
	// and one with a overwrite: true, overwrite: false (the expected output)
	testIgn3ConfigPreMerge := ign3types.Config{}
	testIgn3ConfigPreMerge.Ignition.Version = InternalMCOIgnitionVersion
	testIgn3ConfigPreMerge.Storage.Files = append(testIgn3ConfigPreMerge.Storage.Files, tempFileNoDefault)
	testIgn3ConfigPreMerge.Storage.Files = append(testIgn3ConfigPreMerge.Storage.Files, tempFileOverwriteFalse)

	testIgn3ConfigPostMerge := ign3types.Config{}
	testIgn3ConfigPostMerge.Ignition.Version = InternalMCOIgnitionVersion
	testIgn3ConfigPostMerge.Storage.Files = append(testIgn3ConfigPostMerge.Storage.Files, tempFileOvewriteTrue)
	testIgn3ConfigPostMerge.Storage.Files = append(testIgn3ConfigPostMerge.Storage.Files, tempFileOverwriteFalse)

	// Convert and create the expected pre-merge config
	rawOutIgnPreMerge, err := json.Marshal(testIgn3ConfigPreMerge)
	machineConfigPreMerge := &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "overwrite",
			Labels: map[string]string{"machineconfiguration.openshift.io/role": MachineConfigPoolWorker},
		},
		Spec: mcfgv1.MachineConfigSpec{
			Config: runtime.RawExtension{
				Raw: rawOutIgnPreMerge,
			},
		},
	}
	require.NoError(t, err)

	cconfig := &mcfgv1.ControllerConfig{}
	mergedMachineConfig, err := MergeMachineConfigs([]*mcfgv1.MachineConfig{machineConfigPreMerge}, cconfig, nil)
	require.NoError(t, err)

	// Convert and create the expected post-merge config
	rawOutIgnPostMerge, err := json.Marshal(testIgn3ConfigPostMerge)
	require.NoError(t, err)
	expectedMachineConfig := &mcfgv1.MachineConfig{
		Spec: mcfgv1.MachineConfigSpec{
			KernelArguments: []string{},
			KernelType:      KernelTypeDefault,
			Extensions:      []string{},
			Config: runtime.RawExtension{
				Raw: rawOutIgnPostMerge,
			},
		},
	}
	assert.Equal(t, *mergedMachineConfig, *expectedMachineConfig)
}

// TestIgnitionMergeCompressed tests https://github.com/coreos/butane/issues/332
func TestIgnitionMergeCompressed(t *testing.T) {
	testIgn3Config := ign3types.Config{}
	testIgn3Config.Ignition.Version = InternalMCOIgnitionVersion
	mode := 420
	testfiledata := "data:;base64,H4sIAAAAAAAAA0vLz+cCAKhlMn4EAAAA"
	compression := "gzip"
	tempFile := ign3types.File{
		Node:          ign3types.Node{Path: "/etc/testfileconfig"},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &testfiledata, Compression: &compression}, Mode: &mode},
	}
	testIgn3Config.Storage.Files = append(testIgn3Config.Storage.Files, tempFile)

	testIgn3Config2 := ign3types.Config{}
	testIgn3Config2.Ignition.Version = InternalMCOIgnitionVersion
	testIgn3Config2.Storage.Files = append(testIgn3Config2.Storage.Files, NewIgnFile("/etc/testfileconfig", "hello world"))

	merged := ign3.Merge(testIgn3Config, testIgn3Config2)
	assert.NotNil(t, merged)
	mergedFile := merged.Storage.Files[0]
	contents, err := DecodeIgnitionFileContents(mergedFile.Contents.Source, mergedFile.Contents.Compression)
	require.NoError(t, err)
	assert.Equal(t, string(contents), "hello world")
}

func TestCalculateConfigFileDiffs(t *testing.T) {
	var testIgn3ConfigOld ign3types.Config
	var testIgn3ConfigNew ign3types.Config

	oldTempFile := NewIgnFile("/etc/kubernetes/kubelet-ca.crt", "oldcertificates")
	newTempFile := NewIgnFile("/etc/kubernetes/kubelet-ca.crt", "newcertificates")

	// Make an "old" config with the existing file in it
	testIgn3ConfigOld.Ignition.Version = InternalMCOIgnitionVersion
	testIgn3ConfigOld.Storage.Files = append(testIgn3ConfigOld.Storage.Files, oldTempFile)

	// Make a "new" config with a change to that file
	testIgn3ConfigNew.Ignition.Version = InternalMCOIgnitionVersion
	testIgn3ConfigNew.Storage.Files = append(testIgn3ConfigNew.Storage.Files, newTempFile)

	// If it works, it should notice the file changed
	expectedDiffFileSet := []string{"/etc/kubernetes/kubelet-ca.crt"}
	actualDiffFileSet := CalculateConfigFileDiffs(&testIgn3ConfigOld, &testIgn3ConfigNew)
	unchangedDiffFileset := CalculateConfigFileDiffs(&testIgn3ConfigOld, &testIgn3ConfigOld)

	if !reflect.DeepEqual(expectedDiffFileSet, actualDiffFileSet) {
		t.Errorf("Actual file diff: %s did not match expected: %s", actualDiffFileSet, expectedDiffFileSet)
	}

	if !reflect.DeepEqual(unchangedDiffFileset, []string{}) {
		t.Errorf("File changes detected where there should have been none: %s", unchangedDiffFileset)
	}
}

func TestParseAndConvertGzippedConfig(t *testing.T) {
	testCases := []struct {
		name     string
		ignBytes []byte
	}{
		{
			name:     "Compressed and Encoded Ignition",
			ignBytes: fixtures.CompressedAndEncodedIgnConfig,
		},
		{
			name:     "Compressed Ignition",
			ignBytes: fixtures.CompressedIgnConfig,
		},
		{
			name:     "Uncompressed Ignition",
			ignBytes: fixtures.IgnConfig,
		},
	}

	expectedIgnition := ign3types.Config{
		Ignition: ign3types.Ignition{
			Version: ign3types.MaxVersion.String(),
		},
		Storage: ign3types.Storage{
			Files: []ign3types.File{
				helpers.CreateUncompressedIgn3File("/etc/hello-worker", "data:,hello%20world%0A", 420),
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			parsedIgn, err := ParseAndConvertGzippedConfig(testCase.ignBytes)
			assert.Nil(t, err)
			assert.Equal(t, expectedIgnition, parsedIgn)
		})
	}
}

func TestValidateMachineConfigExtensions(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		extensions  []string
		errExpected bool
	}{
		{
			name:       "Supported",
			extensions: []string{"sysstat", "sandboxed-containers"},
		},
		{
			name:        "Unsupported",
			extensions:  []string{"unsupported1", "unsupported2"},
			errExpected: true,
		},
	}

	for _, testCase := range testCases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			mcfgSpec := mcfgv1.MachineConfigSpec{
				Extensions: testCase.extensions,
			}

			err := ValidateMachineConfigExtensions(mcfgSpec)

			if testCase.errExpected {
				assert.Error(t, err)
				for _, ext := range testCase.extensions {
					assert.Contains(t, err.Error(), ext)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestGetPackagesForSupportedExtensions(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		extensions       []string
		expectedPackages []string
		errExpected      bool
	}{
		{
			name:        "Unsupported extension",
			extensions:  []string{"unsupported"},
			errExpected: true,
		},
		{
			name:             "Supported single multi-package extension",
			extensions:       []string{"two-node-ha"},
			expectedPackages: []string{"pacemaker", "pcs", "fence-agents-all"},
		},
		{
			name:             "Supported single package extension",
			extensions:       []string{"sysstat"},
			expectedPackages: []string{"sysstat"},
		},
		{
			name:             "Supported single multi-package extension",
			extensions:       []string{"kerberos"},
			expectedPackages: []string{"krb5-workstation", "libkadm5"},
		},
		{
			name:             "Supported multiple multi-package extensions",
			extensions:       []string{"ipsec", "kerberos"},
			expectedPackages: []string{"NetworkManager-libreswan", "libreswan", "openvswitch3.5-ipsec", "krb5-workstation", "libkadm5"},
		},
	}

	for _, testCase := range testCases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			pkgs, err := GetPackagesForSupportedExtensions(testCase.extensions)
			if testCase.errExpected {
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)
			assert.Equal(t, testCase.expectedPackages, pkgs)
		})
	}
}

// `TestGetMachinesByState` tests the GetMachinesByState helper function for nodes in both layered
// and non-layered MCPs.
func TestGetMachinesByState(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		nodes         []*corev1.Node
		currentConfig string
		currentImage  string
		updated       []*corev1.Node
		degraded      []*corev1.Node
		ready         []*corev1.Node
		unavailable   []*corev1.Node
		layered       bool
		mosc          *mcfgv1.MachineOSConfig
		mosb          *mcfgv1.MachineOSBuild
	}{
		{
			name:          "no nodes",
			nodes:         []*corev1.Node{},
			currentConfig: machineConfigV1,
		}, {
			name: "node with nil annotations",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "node1",
						Annotations: nil,
					},
				},
			},
			unavailable: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "node1",
						Annotations: nil,
					},
				},
			},
		}, {
			name: "node with empty annotations",
			nodes: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "node1",
						Annotations: map[string]string{},
					},
				},
			},
			unavailable: []*corev1.Node{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "node1",
						Annotations: map[string]string{},
					},
				},
			},
		}, {
			name: "1 node updated, 1 node ready, 1 updating, 1 not acted upon, 0 degraded",
			nodes: []*corev1.Node{
				newNode(machineConfigV0, machineConfigV0),
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV0, machineConfigV1),
			},
			currentConfig: machineConfigV1,
			updated:       []*corev1.Node{newNode(machineConfigV1, machineConfigV1)},
			ready:         []*corev1.Node{newNode(machineConfigV1, machineConfigV1)},
			unavailable:   []*corev1.Node{newNode(machineConfigV0, machineConfigV1)},
		}, {
			name: "2 node updated, 1 updating",
			nodes: []*corev1.Node{
				newNode(machineConfigV0, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
			},
			currentConfig: machineConfigV1,
			updated:       []*corev1.Node{newNode(machineConfigV1, machineConfigV1), newNode(machineConfigV1, machineConfigV1)},
			ready:         []*corev1.Node{newNode(machineConfigV1, machineConfigV1), newNode(machineConfigV1, machineConfigV1)},
			unavailable:   []*corev1.Node{newNode(machineConfigV0, machineConfigV1)},
		}, {
			name: "2 node updated, 1 updating, but 1 updated node is NotReady",
			nodes: []*corev1.Node{
				newNode(machineConfigV0, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
				helpers.NewNodeWithReady("node-2", machineConfigV1, machineConfigV1, corev1.ConditionFalse),
			},
			currentConfig: machineConfigV1,
			updated:       []*corev1.Node{newNode(machineConfigV1, machineConfigV1), helpers.NewNodeWithReady("node-2", machineConfigV1, machineConfigV1, corev1.ConditionFalse)},
			ready:         []*corev1.Node{newNode(machineConfigV1, machineConfigV1)},
			unavailable:   []*corev1.Node{newNode(machineConfigV0, machineConfigV1), helpers.NewNodeWithReady("node-2", machineConfigV1, machineConfigV1, corev1.ConditionFalse)},
		}, {
			name: "1 layered node updated, 1 updating, 1 not acted upon",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV0, imageV0, imageV0),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV0, machineConfigV1, imageV0, imageV1),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
			updated:       []*corev1.Node{newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1)},
			ready:         []*corev1.Node{newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1)},
			unavailable:   []*corev1.Node{newLayeredNode(machineConfigV0, machineConfigV1, imageV0, imageV1)},
		}, {
			name: "2 layered nodes updated, 1 updating MachineConfig",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
			updated: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			ready: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			unavailable: []*corev1.Node{newLayeredNode(machineConfigV0, machineConfigV1, imageV1, imageV1)},
		}, {
			name: "2 layered nodes updated, 1 updating image",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV0, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
			updated: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			ready: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			unavailable: []*corev1.Node{newLayeredNode(machineConfigV1, machineConfigV1, imageV0, imageV1)},
		}, {
			name: "2 layered nodes updated, 1 updating, but 1 updated node is NotReady",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV1, imageV0, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				helpers.NewLayeredNodeWithReady("node-2", machineConfigV1, machineConfigV1, imageV1, imageV1, corev1.ConditionFalse),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
			updated: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				helpers.NewLayeredNodeWithReady("node-2", machineConfigV1, machineConfigV1, imageV1, imageV1, corev1.ConditionFalse),
			},
			ready: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			unavailable: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV1, imageV0, imageV1),
				helpers.NewLayeredNodeWithReady("node-2", machineConfigV1, machineConfigV1, imageV1, imageV1, corev1.ConditionFalse),
			},
		}, {
			name: "Layered pool with unlayered nodes, 2 updated, 1 not layered and not updating",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newNode(machineConfigV0, machineConfigV0),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
			updated: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
			ready: []*corev1.Node{
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
				newLayeredNode(machineConfigV1, machineConfigV1, imageV1, imageV1),
			},
		}, {
			name: "Layered pool with image not built, 3 not updated or ready, 0 updating",
			nodes: []*corev1.Node{
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
			},
			currentConfig: machineConfigV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV1).MachineOSBuild(),
		}, {
			name: "Unlayered pool with 1 layered node, 2 updated, 1 not acted upon",
			nodes: []*corev1.Node{
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, imageV1),
			},
			currentConfig: machineConfigV1,
			updated: []*corev1.Node{
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
			},
			ready: []*corev1.Node{
				newNode(machineConfigV1, machineConfigV1),
				newNode(machineConfigV1, machineConfigV1),
			},
		}, {
			name: "Pool with image mode disabling, 1 node updating, 2 nodes not acted upon",
			nodes: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, ""),
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, imageV1),
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, imageV1),
			},
			currentConfig: machineConfigV0,
			layered:       false,
			unavailable: []*corev1.Node{
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, ""),
			},
		}, {
			name: "Nodes with mixed states",
			nodes: []*corev1.Node{
				newNodeWithState(machineConfigV0, machineConfigV0, "Degraded"),
				newNodeWithState(machineConfigV0, machineConfigV0, "Done"),
				newNodeWithState(machineConfigV0, machineConfigV0, "Unreconcilable"),
				newNodeWithState(machineConfigV0, machineConfigV1, "Working"),
				newNodeWithState(machineConfigV0, machineConfigV1, "Rebooting"),
			},
			currentConfig: machineConfigV0,
			updated: []*corev1.Node{
				newNodeWithState(machineConfigV0, machineConfigV0, "Done"),
			},
			ready: []*corev1.Node{
				newNodeWithState(machineConfigV0, machineConfigV0, "Done"),
			},
			unavailable: []*corev1.Node{
				newNodeWithState(machineConfigV0, machineConfigV0, "Degraded"),
				newNodeWithState(machineConfigV0, machineConfigV0, "Unreconcilable"),
				newNodeWithState(machineConfigV0, machineConfigV1, "Working"),
				newNodeWithState(machineConfigV0, machineConfigV1, "Rebooting"),
			},
			degraded: []*corev1.Node{
				newNodeWithState(machineConfigV0, machineConfigV0, "Degraded"),
				newNodeWithState(machineConfigV0, machineConfigV0, "Unreconcilable"),
			},
		}, {
			name: "Layered nodes with mixed states",
			nodes: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Degraded"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Done"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Unreconcilable"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV1, imageV1, imageV1, "Working"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV1, imageV1, imageV1, "Rebooting"),
			},
			currentConfig: machineConfigV0,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV0).MachineOSBuild(),
			updated: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Done"),
			},
			ready: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Done"),
			},
			unavailable: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Degraded"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Unreconcilable"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV1, imageV1, imageV1, "Working"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV1, imageV1, imageV1, "Rebooting"),
			},
			degraded: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Degraded"),
				newLayeredNodeWithState(machineConfigV0, machineConfigV0, imageV1, imageV1, "Unreconcilable"),
			},
		}, {
			name: "0 layered nodes updated, 2 degraded",
			nodes: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV1, machineConfigV0, imageV1, imageV1, "Degraded"),
				newLayeredNodeWithState(machineConfigV1, machineConfigV0, imageV1, imageV1, "Unreconcilable"),
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, imageV1),
				newLayeredNode(machineConfigV0, machineConfigV0, imageV1, imageV1),
			},
			currentConfig: machineConfigV1,
			currentImage:  imageV1,
			layered:       true,
			mosc:          helpers.NewMachineOSConfigBuilder("mosc-1").WithCurrentImagePullspec(imageV1).WithMachineConfigPool("pool-1").MachineOSConfig(),
			mosb:          helpers.NewMachineOSBuildBuilder("mosb-1").WithDesiredConfig(machineConfigV0).MachineOSBuild(),
			degraded: []*corev1.Node{
				newLayeredNodeWithState(machineConfigV1, machineConfigV0, imageV1, imageV1, "Degraded"),
				newLayeredNodeWithState(machineConfigV1, machineConfigV0, imageV1, imageV1, "Unreconcilable"),
			},
		},
	}

	for _, test := range tests {
		test := test

		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			pool := helpers.NewMachineConfigPoolBuilder("pool-1").WithMachineConfig(test.currentConfig).MachineConfigPool()
			machinesByState := GetMachinesByState(pool, test.nodes, test.mosc, test.mosb, test.layered)

			if !reflect.DeepEqual(machinesByState.Updated, test.updated) {
				t.Fatalf("mismatch for updated nodes. expected: %v got %v", test.updated, machinesByState.Updated)
			}
			if !reflect.DeepEqual(len(machinesByState.Ready), len(test.ready)) {
				t.Fatalf("mismatch for ready nodes. expected: %v got %v", test.ready, machinesByState.Ready)
			}
			if !reflect.DeepEqual(machinesByState.Degraded, test.degraded) {
				t.Fatalf("mismatch for degraded nodes. expected: %v got %v", test.degraded, machinesByState.Degraded)
			}
			if !reflect.DeepEqual(machinesByState.Unavailable, test.unavailable) {
				t.Fatalf("mismatch for unavailable nodes. expected: %v got %v", test.unavailable, machinesByState.Unavailable)
			}

			if t.Failed() {
				helpers.DumpNodesAndPools(t, test.nodes, []*mcfgv1.MachineConfigPool{pool})
			}
		})
	}
}

// `TestIsMachineUpdatedMCN` tests the IsMachineUpdatedMCN helper function for nodes in both
// layered and non-layered MCPs.
// Assisted-by: Cursor.
func TestIsMachineUpdatedMCN(t *testing.T) {
	tests := []struct {
		name     string
		mcn      *mcfgv1.MachineConfigNode
		mcp      *mcfgv1.MachineConfigPool
		mosc     *mcfgv1.MachineOSConfig
		mosb     *mcfgv1.MachineOSBuild
		layered  bool
		expected bool
	}{
		{
			name: "nil mcn should return false",
			mcn:  nil,
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			layered:  false,
			expected: false,
		},
		{
			name: "nil mcp should return false",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "",
					},
				},
			},
			mcp:      nil,
			layered:  false,
			expected: false,
		},
		{
			name: "non-layered: updated machine (config matches, no image)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			layered:  false,
			expected: true,
		},
		{
			name: "non-layered: not updated machine (config doesn't match)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-def456",
						},
					},
				},
			},
			layered:  false,
			expected: false,
		},
		{
			name: "non-layered: not updated machine (has image when shouldn't)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			layered:  false,
			expected: false,
		},
		{
			name: "layered: nil mosc should return false",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc:     nil,
			mosb:     &mcfgv1.MachineOSBuild{},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: nil mosb should return false",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb:     nil,
			layered:  true,
			expected: false,
		},
		{
			name: "layered: updated machine (all conditions match)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: true,
		},
		{
			name: "layered: not updated machine (config version doesn't match)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-def456",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: not updated machine (image doesn't match)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:def456",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: not updated machine (mosc has no image)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: not updated machine (mosb machine config name doesn't match)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-def456",
					},
				},
			},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: not updated machine (mosb machine config is nil)",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "",
					},
				},
			},
			layered:  true,
			expected: false,
		},
		{
			name: "layered: updated machine with different image versions",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "rendered-worker-abc123",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:xyz789",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:xyz789",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: true,
		},
		{
			name: "non-layered: machine with empty desired config",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			layered:  false,
			expected: false,
		},
		{
			name: "layered: machine with empty desired config",
			mcn: &mcfgv1.MachineConfigNode{
				Status: mcfgv1.MachineConfigNodeStatus{
					ConfigVersion: &mcfgv1.MachineConfigNodeStatusMachineConfigVersion{
						Desired: "",
					},
					ConfigImage: mcfgv1.MachineConfigNodeStatusConfigImage{
						DesiredImage: "quay.io/openshift/okd-content@sha256:abc123",
					},
				},
			},
			mcp: &mcfgv1.MachineConfigPool{
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-abc123",
						},
					},
				},
			},
			mosc: &mcfgv1.MachineOSConfig{
				Status: mcfgv1.MachineOSConfigStatus{
					CurrentImagePullSpec: "quay.io/openshift/okd-content@sha256:abc123",
				},
			},
			mosb: &mcfgv1.MachineOSBuild{
				Spec: mcfgv1.MachineOSBuildSpec{
					MachineConfig: mcfgv1.MachineConfigReference{
						Name: "rendered-worker-abc123",
					},
				},
			},
			layered:  true,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsMachineUpdatedMCN(tt.mcn, tt.mcp, tt.mosc, tt.mosb, tt.layered)
			assert.Equal(t, tt.expected, result, "IsMachineUpdatedMCN returned unexpected result")
		})
	}
}

func TestGetEffectiveOSImageStreamName(t *testing.T) {
	tests := []struct {
		name           string
		pool           *mcfgv1.MachineConfigPool
		workerPool     *mcfgv1.MachineConfigPool
		expectedStream string
		expectError    bool
	}{
		{
			name: "custom pool with explicit stream",
			pool: func() *mcfgv1.MachineConfigPool {
				p := helpers.NewMachineConfigPool("infra", helpers.InfraSelector, nil, "")
				p.Spec.OSImageStream.Name = "rhel-10"
				return p
			}(),
			workerPool: func() *mcfgv1.MachineConfigPool {
				p := helpers.NewMachineConfigPool("worker", helpers.WorkerSelector, nil, "")
				p.Spec.OSImageStream.Name = "rhel-9"
				return p
			}(),
			expectedStream: "rhel-10",
			expectError:    false,
		},
		{
			name: "custom pool inherits from worker",
			pool: helpers.NewMachineConfigPool("infra", helpers.InfraSelector, nil, ""),
			workerPool: func() *mcfgv1.MachineConfigPool {
				p := helpers.NewMachineConfigPool("worker", helpers.WorkerSelector, nil, "")
				p.Spec.OSImageStream.Name = "rhel-9"
				return p
			}(),
			expectedStream: "rhel-9",
			expectError:    false,
		},
		{
			name:           "custom pool without worker pool uses default",
			pool:           helpers.NewMachineConfigPool("infra", helpers.InfraSelector, nil, ""),
			workerPool:     nil,
			expectedStream: "",
			expectError:    false,
		},
		{
			name:           "standard pool (worker) uses default",
			pool:           helpers.NewMachineConfigPool("worker", helpers.WorkerSelector, nil, ""),
			workerPool:     nil,
			expectedStream: "",
			expectError:    false,
		},
		{
			name:           "standard pool (master) uses default",
			pool:           helpers.NewMachineConfigPool("master", helpers.MasterSelector, nil, ""),
			workerPool:     nil,
			expectedStream: "",
			expectError:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create fake client and informer
			objects := []runtime.Object{}
			if tt.workerPool != nil {
				objects = append(objects, tt.workerPool)
			}

			fakeClient := fake.NewSimpleClientset(objects...)
			informerFactory := informers.NewSharedInformerFactory(fakeClient, 0)
			mcpLister := informerFactory.Machineconfiguration().V1().MachineConfigPools().Lister()

			// Start informer and wait for cache sync
			stopCh := make(chan struct{})
			defer close(stopCh)
			informerFactory.Start(stopCh)
			informerFactory.WaitForCacheSync(stopCh)

			// Call the function
			streamName, err := GetEffectiveOSImageStreamName(tt.pool, mcpLister)

			// Check error
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedStream, streamName)
			}
		})
	}
}

func makeCRIODropIn(runtime string) string {
	return "[crio.runtime]\ndefault_runtime = \"" + runtime + "\"\n"
}

func TestDetectRuncInMachineConfig(t *testing.T) {
	tests := []struct {
		name       string
		mc         *mcfgv1.MachineConfig
		expectedMC string
	}{
		{
			name:       "no CRI-O drop-ins",
			mc:         helpers.NewMachineConfig("test", nil, "", nil),
			expectedMC: "",
		},
		{
			name: "runc in single drop-in",
			mc: helpers.NewMachineConfig("test-runc", nil, "", []ign3types.File{
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/00-default", makeCRIODropIn("runc"), 0o644),
			}),
			expectedMC: "test-runc",
		},
		{
			name: "crun in single drop-in",
			mc: helpers.NewMachineConfig("test", nil, "", []ign3types.File{
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/00-default", makeCRIODropIn("crun"), 0o644),
			}),
			expectedMC: "",
		},
		{
			name: "runc overridden by crun in later drop-in",
			mc: helpers.NewMachineConfig("test", nil, "", []ign3types.File{
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/00-default", makeCRIODropIn("runc"), 0o644),
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/01-ctrcfg", makeCRIODropIn("crun"), 0o644),
			}),
			expectedMC: "",
		},
		{
			name: "crun overridden by runc in later drop-in",
			mc: helpers.NewMachineConfig("test-runc-override", nil, "", []ign3types.File{
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/00-default", makeCRIODropIn("crun"), 0o644),
				helpers.CreateEncodedIgn3File("/etc/crio/crio.conf.d/01-ctrcfg", makeCRIODropIn("runc"), 0o644),
			}),
			expectedMC: "test-runc-override",
		},
		{
			name: "non-CRI-O files are ignored",
			mc: helpers.NewMachineConfig("test", nil, "", []ign3types.File{
				helpers.CreateEncodedIgn3File("/etc/other/config", makeCRIODropIn("runc"), 0o644),
			}),
			expectedMC: "",
		},
		{
			name: "empty config raw",
			mc: &mcfgv1.MachineConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "test"},
			},
			expectedMC: "",
		},
		{
			name: "runc in gzip-compressed drop-in",
			mc: func() *mcfgv1.MachineConfig {
				gzFile, err := helpers.CreateGzippedIgn3File("/etc/crio/crio.conf.d/00-default", makeCRIODropIn("runc"), 0o644)
				if err != nil {
					t.Fatalf("failed to create gzipped file: %v", err)
				}
				return helpers.NewMachineConfig("test-runc-gzip", nil, "", []ign3types.File{gzFile})
			}(),
			expectedMC: "test-runc-gzip",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcName, err := DetectRuncInMachineConfig(tt.mc)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedMC, mcName)
		})
	}
}

func TestGetAllValidPackageSetsForExtension(t *testing.T) {
	tests := []struct {
		name                 string
		extension            string
		expectedSetCount     int
		shouldContainCurrent bool
		shouldContainLegacy  bool
	}{
		{
			name:                 "ipsec extension should have both current and legacy sets",
			extension:            "ipsec",
			expectedSetCount:     2, // current + 1 legacy
			shouldContainCurrent: true,
			shouldContainLegacy:  true,
		},
		{
			name:                 "usbguard extension should only have current set",
			extension:            "usbguard",
			expectedSetCount:     1, // only current, no legacy
			shouldContainCurrent: true,
			shouldContainLegacy:  false,
		},
		{
			name:                 "non-existent extension should return empty",
			extension:            "non-existent",
			expectedSetCount:     0,
			shouldContainCurrent: false,
			shouldContainLegacy:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			packageSets := GetAllValidPackageSetsForExtension(tt.extension)

			require.Equal(t, tt.expectedSetCount, len(packageSets),
				"Expected %d package sets for extension %q", tt.expectedSetCount, tt.extension)

			if tt.shouldContainCurrent {
				// Verify current package set is included
				currentPackages := SupportedExtensions()[tt.extension]
				found := false
				for _, pkgSet := range packageSets {
					if reflect.DeepEqual(pkgSet, currentPackages) {
						found = true
						break
					}
				}
				require.True(t, found, "Current package set should be included for extension %q", tt.extension)
			}

			if tt.shouldContainLegacy {
				// Verify historical set is included
				history := LegacyExtensionPackages()
				if historicalSet, exists := history[tt.extension]; exists {
					found := false
					for _, pkgSet := range packageSets {
						if reflect.DeepEqual(pkgSet, historicalSet) {
							found = true
							break
						}
					}
					require.True(t, found, "Legacy package set should be included for extension %q", tt.extension)
				}
			}
		})
	}
}

func customProfileWithGroups(groups ...configv1.TLSGroup) *configv1.TLSSecurityProfile {
	return &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				Ciphers:       []string{"ECDHE-ECDSA-AES128-GCM-SHA256"},
				MinTLSVersion: configv1.VersionTLS12,
				Groups:        groups,
			},
		},
	}
}

func TestGetSecurityProfileGroups(t *testing.T) {
	testCases := []struct {
		name     string
		profile  *configv1.TLSSecurityProfile
		expected []int32
	}{
		{
			name:     "nil profile",
			profile:  nil,
			expected: []int32{4588, 29, 23, 24},
		},
		{
			name:     "old profile",
			profile:  &configv1.TLSSecurityProfile{Type: configv1.TLSProfileOldType},
			expected: []int32{4588, 29, 23, 24},
		},
		{
			name:     "intermediate profile",
			profile:  &configv1.TLSSecurityProfile{Type: configv1.TLSProfileIntermediateType},
			expected: []int32{4588, 29, 23, 24},
		},
		{
			name:     "modern profile",
			profile:  &configv1.TLSSecurityProfile{Type: configv1.TLSProfileModernType},
			expected: []int32{4588, 29, 23, 24},
		},
		{
			name:     "custom type without a custom spec",
			profile:  &configv1.TLSSecurityProfile{Type: configv1.TLSProfileCustomType},
			expected: []int32{4588, 29, 23, 24},
		},
		{
			name:     "custom profile without groups",
			profile:  customProfileWithGroups(),
			expected: nil,
		},
		{
			name:     "custom profile with groups is translated to IANA codepoints",
			profile:  customProfileWithGroups(configv1.TLSGroupX25519MLKEM768, configv1.TLSGroupX25519),
			expected: []int32{4588, 29},
		},
		{
			name: "all known groups",
			profile: customProfileWithGroups(
				configv1.TLSGroupSecP256r1,
				configv1.TLSGroupSecP384r1,
				configv1.TLSGroupSecP521r1,
				configv1.TLSGroupX25519,
				configv1.TLSGroupSecP256r1MLKEM768,
				configv1.TLSGroupX25519MLKEM768,
				configv1.TLSGroupSecP384r1MLKEM1024,
			),
			expected: []int32{23, 24, 25, 29, 4587, 4588, 4589},
		},
		{
			name:     "unknown group is dropped",
			profile:  customProfileWithGroups(configv1.TLSGroup("NotAGroup"), configv1.TLSGroupX25519),
			expected: []int32{29},
		},
		{
			name:     "all groups filtered out falls back to defaults",
			profile:  customProfileWithGroups(configv1.TLSGroup("NotAGroup")),
			expected: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, GetSecurityProfileGroups(tc.profile, TLSGroupsOptions{Enabled: true}))
		})
	}
}

func TestFilterFIPSApprovedCurvePreferences(t *testing.T) {
	require.Nil(t, FilterFIPSApprovedCurvePreferences(nil), "empty input stays nil")

	require.Equal(t, []int32{23, 24, 25}, FilterFIPSApprovedCurvePreferences([]int32{23, 24, 25}),
		"approved curves are preserved in order")

	require.Equal(t, []int32{23}, FilterFIPSApprovedCurvePreferences([]int32{4588, 29, 23}),
		"non-approved curves are dropped")

	require.Nil(t, FilterFIPSApprovedCurvePreferences([]int32{4588, 29}),
		"nothing approved means the key is omitted, not rendered as an empty list")
}

func TestGetSecurityProfileGroupsFromAPIServer(t *testing.T) {
	require.Nil(t, GetSecurityProfileGroupsFromAPIServer(nil, TLSGroupsOptions{}))

	apiServer := &configv1.APIServer{
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: customProfileWithGroups(configv1.TLSGroupSecP256r1),
		},
	}
	require.Equal(t, []int32{23}, GetSecurityProfileGroupsFromAPIServer(apiServer, TLSGroupsOptions{Enabled: true}))

	// With the gate disabled, an unset profile must not emit curves.
	require.Nil(t, GetSecurityProfileGroupsFromAPIServer(&configv1.APIServer{}, TLSGroupsOptions{}))
}

func TestGetSecurityProfileGroupsFromAPIServerDefaultProfile(t *testing.T) {
	for _, input := range []struct {
		name      string
		apiServer *configv1.APIServer
	}{
		{name: "missing APIServer"},
		{name: "unset profile", apiServer: &configv1.APIServer{}},
	} {
		for _, test := range []struct {
			name string
			opts TLSGroupsOptions
			want []int32
		}{
			{name: "gate disabled"},
			{name: "gate disabled with FIPS target", opts: TLSGroupsOptions{FIPSEnabled: true}},
			{name: "gate enabled", opts: TLSGroupsOptions{Enabled: true}, want: []int32{4588, 29, 23, 24}},
			{name: "gate enabled with FIPS target", opts: TLSGroupsOptions{Enabled: true, FIPSEnabled: true}, want: []int32{23, 24}},
		} {
			t.Run(input.name+"/"+test.name, func(t *testing.T) {
				require.Equal(t, test.want, GetSecurityProfileGroupsFromAPIServer(input.apiServer, test.opts))
			})
		}
	}
}

// Ciphers and minTLSVersion must keep behaving exactly as before the groups
// support was factored out into getTLSProfileSpec.
func TestGetSecurityProfileCiphersUnchanged(t *testing.T) {
	minVersion, ciphers := GetSecurityProfileCiphers(nil)
	expectedMin, expectedCiphers := GetSecurityProfileCiphers(&configv1.TLSSecurityProfile{Type: configv1.TLSProfileIntermediateType})
	require.Equal(t, expectedMin, minVersion)
	require.Equal(t, expectedCiphers, ciphers)

	// Custom type with no custom spec falls back to intermediate.
	minVersion, ciphers = GetSecurityProfileCiphers(&configv1.TLSSecurityProfile{Type: configv1.TLSProfileCustomType})
	require.Equal(t, expectedMin, minVersion)
	require.Equal(t, expectedCiphers, ciphers)
}

// TestGetSecurityProfileGroupsIndependentOfRenderer verifies all four
// renderer/target FIPS combinations in separate processes.
// Subprocesses vary the renderer's FIPS state, which is fixed at process startup.
// Only the target's FIPS state should affect the result.
func TestGetSecurityProfileGroupsIndependentOfRenderer(t *testing.T) {
	if os.Getenv("MCO_TLS_GROUPS_FIPS_HELPER") == "1" {
		rendererFIPS, err := strconv.ParseBool(os.Getenv("MCO_RENDERER_FIPS"))
		require.NoError(t, err)
		targetFIPS, err := strconv.ParseBool(os.Getenv("MCO_TARGET_FIPS"))
		require.NoError(t, err)

		require.Equal(t, rendererFIPS, cryptolib.IsFIPSEnabled(),
			"the subprocess must actually run with the requested renderer FIPS state")
		assertTLSGroupsForTargetFIPS(t, targetFIPS)
		return
	}

	for _, test := range []struct {
		name     string
		renderer bool
		target   bool
	}{
		{name: "non-FIPS renderer, non-FIPS target", renderer: false, target: false},
		{name: "FIPS renderer, non-FIPS target", renderer: true, target: false},
		{name: "non-FIPS renderer, FIPS target", renderer: false, target: true},
		{name: "FIPS renderer, FIPS target", renderer: true, target: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestGetSecurityProfileGroupsIndependentOfRenderer$")
			env := make([]string, 0, len(os.Environ())+4)
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, "GODEBUG=") {
					env = append(env, value)
				}
			}
			cmd.Env = append(env,
				"GODEBUG=fips140="+map[bool]string{false: "off", true: "on"}[test.renderer],
				"MCO_TLS_GROUPS_FIPS_HELPER=1",
				"MCO_RENDERER_FIPS="+strconv.FormatBool(test.renderer),
				"MCO_TARGET_FIPS="+strconv.FormatBool(test.target),
			)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "subprocess failed:\n%s", output)
		})
	}
}

func assertTLSGroupsForTargetFIPS(t *testing.T, targetFIPS bool) {
	t.Helper()

	profile := &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
				MinTLSVersion: configv1.VersionTLS12,
				Groups: []configv1.TLSGroup{
					configv1.TLSGroupX25519MLKEM768, // not FIPS-approved by library-go
					configv1.TLSGroupX25519,         // not FIPS-approved
					configv1.TLSGroupSecP256r1,      // approved
					configv1.TLSGroupSecP384r1,      // approved
				},
			},
		},
	}

	want := []int32{4588, 29, 23, 24}
	if targetFIPS {
		want = []int32{23, 24}
	}
	require.Equal(t, want, GetSecurityProfileGroups(profile, TLSGroupsOptions{Enabled: true, FIPSEnabled: targetFIPS}))
}

// TestIsFIPSEnabledForMachineConfigs covers the target-side signal that feeds
// the parameter above. It mirrors MergeMachineConfigs: any MachineConfig setting
// fips: true turns FIPS on for the pool.
func TestIsFIPSEnabledForMachineConfigs(t *testing.T) {
	mc := func(name string, fips bool) *mcfgv1.MachineConfig {
		return &mcfgv1.MachineConfig{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       mcfgv1.MachineConfigSpec{FIPS: fips},
		}
	}

	require.False(t, IsFIPSEnabledForMachineConfigs(nil), "no MachineConfigs means no FIPS")
	require.False(t, IsFIPSEnabledForMachineConfigs([]*mcfgv1.MachineConfig{mc("a", false), mc("b", false)}))
	require.True(t, IsFIPSEnabledForMachineConfigs([]*mcfgv1.MachineConfig{mc("a", false), mc("99-fips", true)}),
		"one MachineConfig setting fips: true turns it on, as MergeMachineConfigs does")
	require.False(t, IsFIPSEnabledForMachineConfigs([]*mcfgv1.MachineConfig{nil}), "a nil entry must not panic")
}

// TestGetSecurityProfileGroupsFeatureGate tests all profile-derived groups with TLSGroupPreferences.
func TestGetSecurityProfileGroupsFeatureGate(t *testing.T) {
	named := func(t configv1.TLSProfileType) *configv1.TLSSecurityProfile {
		return &configv1.TLSSecurityProfile{Type: t}
	}

	// Every predefined profile declares the same four groups today.
	allFour := []int32{4588, 29, 23, 24}

	for _, test := range []struct {
		name    string
		profile *configv1.TLSSecurityProfile
		gateOff []int32
		gateOn  []int32
	}{
		{
			name:    "no profile configured at all",
			profile: nil,
			gateOff: nil,
			gateOn:  allFour,
		},
		{name: "Old", profile: named(configv1.TLSProfileOldType), gateOff: nil, gateOn: allFour},
		{name: "Intermediate", profile: named(configv1.TLSProfileIntermediateType), gateOff: nil, gateOn: allFour},
		{name: "Modern", profile: named(configv1.TLSProfileModernType), gateOff: nil, gateOn: allFour},
		{
			name:    "Custom with groups",
			profile: customProfileWithGroups(configv1.TLSGroupSecP256r1),
			gateOff: nil,
			gateOn:  []int32{23},
		},
		{
			name:    "Custom without groups",
			profile: customProfileWithGroups(),
			gateOff: nil,
			gateOn:  nil,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.gateOff,
				GetSecurityProfileGroups(test.profile, TLSGroupsOptions{Enabled: false}),
				"with the gate off no profile contributes groups")
			require.Equal(t, test.gateOn,
				GetSecurityProfileGroups(test.profile, TLSGroupsOptions{Enabled: true}),
				"with the gate on named and Custom profiles contribute groups")
		})
	}

	// FIPS filtering also applies to named profiles.
	t.Run("named profile groups are still FIPS filtered", func(t *testing.T) {
		require.Equal(t, []int32{23, 24},
			GetSecurityProfileGroups(named(configv1.TLSProfileModernType),
				TLSGroupsOptions{Enabled: true, FIPSEnabled: true}),
			"Modern's X25519MLKEM768 and X25519 are dropped for a FIPS target")
	})
}

// TestTranspileCoreOSConfigToIgnDoesNotEchoFileContents locks the generic
// helper's error sanitization: a rendered file that does not parse may carry
// secrets (the BGP VIP peers file holds resolved passwords), and decoder
// errors can quote file keys and values, so the helper reports only the
// failing file's index, without any decoder text. The cases call the helper
// directly; some use inputs that the BGP password validation would reject
// before rendering.
func TestTranspileCoreOSConfigToIgnDoesNotEchoFileContents(t *testing.T) {
	const marker = "SYNTHETIC-HELPER-LEAK-MARKER"
	const validFile = "path: /etc/valid\ncontents:\n  inline: ok\n"
	for name, file := range map[string]string{
		"unterminated flow mapping": "path: /etc/example\ncontents: {inline: " + marker + "\n",
		"NEL breaks a block scalar": "mode: 0600\npath: \"/etc/example\"\ncontents:\n  inline: |-\n    {\"password\":\"" + marker + "\u0085-tail\"}\n",
		"unsupported null map key":  "path: /etc/example\nnull: " + marker + "\n",
		"unknown anchor":            "path: /etc/example\ncontents:\n  inline: *" + marker + "\n",
		"string into int field":     "path: /etc/example\nmode: " + marker + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				files []string
				want  string
			}{
				{files: []string{file}, want: "failed to unmarshal file 0 into struct"},
				// After a file that parses, the failing file's own index.
				{files: []string{validFile, file}, want: "failed to unmarshal file 1 into struct"},
			} {
				_, err := TranspileCoreOSConfigToIgn(tc.files, nil)
				require.Error(t, err)
				assert.NotContains(t, err.Error(), marker)
				assert.EqualError(t, err, tc.want)
			}
		})
	}
}

func TestGetGoTLSConfig(t *testing.T) {
	intermediateMinVersion := string(configv1.TLSProfiles[configv1.TLSProfileIntermediateType].MinTLSVersion)
	intermediateCiphers := configv1.TLSProfiles[configv1.TLSProfileIntermediateType].Ciphers

	testCases := []struct {
		name             string
		curvePreferences []int32
		wantCurves       []tls.CurveID
	}{
		{
			name:             "nil groups leaves CurvePreferences nil so Go uses its defaults",
			curvePreferences: nil,
			wantCurves:       nil,
		},
		{
			name:             "empty non-nil groups leaves CurvePreferences nil so Go uses its defaults",
			curvePreferences: []int32{},
			wantCurves:       nil,
		},
		{
			name:             "valid groups are set",
			curvePreferences: []int32{4588, 29},
			wantCurves:       []tls.CurveID{4588, 29},
		},
		{
			name:             "out-of-range values are filtered out leaving CurvePreferences nil",
			curvePreferences: []int32{-1, 70000},
			wantCurves:       nil,
		},
		{
			name:             "out-of-range values mixed with valid are filtered out",
			curvePreferences: []int32{-1, 29, 70000},
			wantCurves:       []tls.CurveID{29},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := GetGoTLSConfig(intermediateMinVersion, intermediateCiphers, tc.curvePreferences)
			require.Equal(t, tc.wantCurves, cfg.CurvePreferences)
		})
	}
}
