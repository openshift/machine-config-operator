package daemon

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	opv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/machine-config-operator/pkg/apihelpers"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/pkg/daemon/constants"
	"github.com/openshift/machine-config-operator/pkg/daemon/osrelease"
	"github.com/openshift/machine-config-operator/test/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vincent-petithory/dataurl"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func newMockDaemon() Daemon {
	// Create a Daemon instance with mocked clients
	return Daemon{
		mock:             true,
		name:             "nodeName",
		os:               osrelease.OperatingSystem{},
		kubeClient:       k8sfake.NewSimpleClientset(),
		bootedOSImageURL: "test",
	}
}

func setupTempDirWithEtc(t *testing.T) (string, func()) {
	t.Helper()

	// Make a temp dir to put the testing files in, and make sure we clean it up
	testDir := t.TempDir()

	// Stub out a test directory structure -- we need to create /etc so createOrigFile can use it
	etcDir := filepath.Join(testDir, "etc")
	err := os.MkdirAll(etcDir, 0o755)
	require.NoError(t, err)

	oldOrigParentDirPath := origParentDirPath
	oldNoOrigParentDirPath := noOrigParentDirPath

	// Override these package variables so files get written to our testing location
	origParentDirPath = filepath.Join(testDir, origParentDirPath)
	noOrigParentDirPath = filepath.Join(testDir, noOrigParentDirPath)

	return testDir, func() {
		// Make sure path variables get put back for other tests
		origParentDirPath = oldOrigParentDirPath
		noOrigParentDirPath = oldNoOrigParentDirPath
	}
}

func TestTruncate(t *testing.T) {
	assert.Equal(t, truncate("", 10), "")
	assert.Equal(t, truncate("", 1), "")
	assert.Equal(t, truncate("a", 1), "a")
	assert.Equal(t, truncate("abcde", 1), "a [4 more chars]")
	assert.Equal(t, truncate("abcde", 4), "abcd [1 more chars]")
	assert.Equal(t, truncate("abcde", 7), "abcde")
	assert.Equal(t, truncate("abcde", 5), "abcde")
}

func TestRunCmdSync(t *testing.T) {
	err := runCmdSync("echo", "hello", "world")
	assert.Nil(t, err)

	err = runCmdSync("false", "something")
	assert.NotNil(t, err)
}

func TestMachineConfigDiff(t *testing.T) {
	oldIgnCfg := ctrlcommon.NewIgnConfig()
	oldConfig := helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	oldConfig.ObjectMeta = metav1.ObjectMeta{Name: "oldconfig"}
	newIgnCfg := ctrlcommon.NewIgnConfig()
	newConfig := helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	newConfig.ObjectMeta = metav1.ObjectMeta{Name: "newconfig"}
	diff, err := newMachineConfigDiff(oldConfig, newConfig)
	assert.Nil(t, err)
	assert.True(t, diff.isEmpty())

	newConfig.Spec.OSImageURL = "quay.io/example/foo@sha256:b5bb9d8014a0f9b1d61e21e796d78dccdf1352f23cd32812f4850b878ae4944c"
	diff, err = newMachineConfigDiff(oldConfig, newConfig)
	assert.Nil(t, err)
	assert.False(t, diff.isEmpty())
	assert.True(t, diff.osUpdate)

	emptyMc := canonicalizeEmptyMC(nil)
	otherEmptyMc := canonicalizeEmptyMC(nil)
	emptyMc.Spec.KernelArguments = nil
	otherEmptyMc.Spec.KernelArguments = []string{}
	diff, err = newMachineConfigDiff(emptyMc, otherEmptyMc)
	assert.Nil(t, err)
	assert.True(t, diff.isEmpty())

	passwdTestCases := []struct {
		name        string
		passwdUsers []ign3types.PasswdUser
		baseMC      *mcfgv1.MachineConfig
	}{
		{
			name: "SSH key changes recognized - Empty MC",
			passwdUsers: []ign3types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"1234"}},
			},
			baseMC: canonicalizeEmptyMC(nil),
		},
		{
			name: "SSH key changes recognized - New Key",
			passwdUsers: []ign3types.PasswdUser{
				{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"1234"}},
			},
			baseMC: helpers.CreateMachineConfigFromIgnition(ign3types.Config{
				Ignition: ign3types.Ignition{
					Version: ign3types.MaxVersion.String(),
				},
				Passwd: ign3types.Passwd{
					Users: []ign3types.PasswdUser{
						{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678"}},
					},
				},
			}),
		},
		{
			name: "PasswordHash changes recognized - Empty MC",
			passwdUsers: []ign3types.PasswdUser{
				{Name: "core", PasswordHash: helpers.StrToPtr("testpass")},
			},
			baseMC: canonicalizeEmptyMC(nil),
		},
		{
			name: "PasswordHash changes recognized - Password Change",
			passwdUsers: []ign3types.PasswdUser{
				{Name: "core", PasswordHash: helpers.StrToPtr("testpass")},
			},
			baseMC: helpers.CreateMachineConfigFromIgnition(ign3types.Config{
				Ignition: ign3types.Ignition{
					Version: ign3types.MaxVersion.String(),
				},
				Passwd: ign3types.Passwd{
					Users: []ign3types.PasswdUser{
						{Name: "core", PasswordHash: helpers.StrToPtr("newtestpass")},
					},
				},
			}),
		},
	}

	for _, testCase := range passwdTestCases {
		t.Run(testCase.name, func(t *testing.T) {
			newIgnCfg := ctrlcommon.NewIgnConfig()
			newIgnCfg.Passwd.Users = testCase.passwdUsers
			newMC := helpers.CreateMachineConfigFromIgnition(newIgnCfg)

			diff, err = newMachineConfigDiff(testCase.baseMC, newMC)
			assert.Nil(t, err)
			assert.False(t, diff.isEmpty())
			assert.True(t, diff.passwd)
		})
	}

	oclTestCases := []struct {
		name          string
		oldMC         *mcfgv1.MachineConfig
		newMC         *mcfgv1.MachineConfig
		oclEnabled    bool
		revertFromOCL bool
		osUpdate      bool
	}{
		{
			name:  "Empty MCs",
			oldMC: canonicalizeEmptyMC(nil),
			newMC: canonicalizeEmptyMC(nil),
		},
		{
			name:  "Non-OCL MCs",
			oldMC: newConfig,
			newMC: newConfig,
		},
		{
			name:     "Non-OCL OS update",
			oldMC:    oldConfig,
			newMC:    newConfig,
			osUpdate: true,
		},
		{
			name:       "OCL enabled no OS update",
			oldMC:      embedOCLImageInMachineConfig("image-pullspec", oldConfig),
			newMC:      embedOCLImageInMachineConfig("image-pullspec", oldConfig),
			oclEnabled: true,
		},
		{
			name:       "OCL enabled with OS update",
			oldMC:      embedOCLImageInMachineConfig("image-pullspec", oldConfig),
			newMC:      embedOCLImageInMachineConfig("other-pullspec", oldConfig),
			oclEnabled: true,
			osUpdate:   true,
		},
		{
			name:       "OCL enabled but not rolled out yet",
			oldMC:      newConfig,
			newMC:      embedOCLImageInMachineConfig("image-pullspec", newConfig),
			osUpdate:   true,
			oclEnabled: true,
		},
		{
			name:          "Revert to non-OCL",
			oldMC:         embedOCLImageInMachineConfig("image-pullspec", newConfig),
			newMC:         newConfig,
			osUpdate:      true,
			revertFromOCL: true,
			oclEnabled:    true,
		},
	}

	for _, testCase := range oclTestCases {
		t.Run(testCase.name, func(t *testing.T) {
			diff, err := newMachineConfigDiff(testCase.oldMC, testCase.newMC)
			assert.NoError(t, err)

			assert.Equal(t, testCase.oclEnabled, diff.oclEnabled, "OCL enabled mismatch")
			assert.Equal(t, testCase.revertFromOCL, diff.revertFromOCL, "Revert from OCL mismatch")
			assert.Equal(t, testCase.osUpdate, diff.osUpdate, "OS Update mismatch")
		})
	}
}

func newTestIgnitionFile(i uint) ign3types.File {
	mode := 0o644
	return ign3types.File{
		Node:          ign3types.Node{Path: fmt.Sprintf("/etc/config%d", i)},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: helpers.StrToPtr(fmt.Sprintf("data:,config%d", i))}, Mode: &mode},
	}
}

func newMachineConfigFromFiles(files []ign3types.File) *mcfgv1.MachineConfig {
	newIgnCfg := ctrlcommon.NewIgnConfig()
	newIgnCfg.Storage.Files = files
	newConfig := helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	return newConfig
}

func TestReconcilableDiff(t *testing.T) {
	var oldFiles []ign3types.File
	nOldFiles := uint(10)
	for i := uint(0); i < nOldFiles; i++ {
		oldFiles = append(oldFiles, newTestIgnitionFile(uint(i)))
	}
	oldConfig := newMachineConfigFromFiles(oldFiles)
	newConfig := newMachineConfigFromFiles(append(oldFiles, newTestIgnitionFile(nOldFiles+1)))

	diff, err := reconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "add file", err)
	assert.Equal(t, diff.osUpdate, false)
	assert.Equal(t, diff.passwd, false)
	assert.Equal(t, diff.units, false)
	assert.Equal(t, diff.files, true)

	newConfig = newMachineConfigFromFiles(nil)
	diff, err = reconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "remove all files", err)
	assert.Equal(t, diff.osUpdate, false)
	assert.Equal(t, diff.passwd, false)
	assert.Equal(t, diff.units, false)
	assert.Equal(t, diff.files, true)

	newConfig = newMachineConfigFromFiles(oldFiles)
	newConfig.Spec.OSImageURL = "example.com/rhel-coreos:new"
	diff, err = reconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "os update", err)
	assert.Equal(t, diff.osUpdate, true)
	assert.Equal(t, diff.passwd, false)
	assert.Equal(t, diff.units, false)
	assert.Equal(t, diff.files, false)
}

func TestKernelAguments(t *testing.T) {
	tests := []struct {
		oldKargs []string
		newKargs []string
		out      []string
	}{
		{
			oldKargs: nil,
			newKargs: []string{"hello=world"},
			out:      []string{"--append=hello=world"},
		},
		{
			oldKargs: []string{"hello=world"},
			newKargs: nil,
			out:      []string{"--delete-if-present=hello=world"},
		},
		{
			oldKargs: []string{"foo", "bar=1", "hello=world"},
			newKargs: []string{"hello=world"},
			out:      []string{"--delete-if-present=foo", "--delete-if-present=bar=1", "--delete-if-present=hello=world", "--append=hello=world"},
		},
		{
			oldKargs: []string{"foo", "bar=1 hello=world", "baz"},
			newKargs: []string{"foo", "bar=1", "hello=world"},
			out: []string{
				"--delete-if-present=foo", "--delete-if-present=bar=1", "--delete-if-present=hello=world", "--delete-if-present=baz",
				"--append=foo", "--append=bar=1", "--append=hello=world",
			},
		},
		{
			oldKargs: []string{" baz=test bar=\"hello world\""},
			newKargs: []string{" baz=test bar=\"hello world\"", "foo"},
			out: []string{
				"--delete-if-present=baz=test", "--delete-if-present=bar=\"hello world\"",
				"--append=baz=test", "--append=bar=\"hello world\"", "--append=foo",
			},
		},
		{
			oldKargs: []string{"hugepagesz=1G hugepages=4", "hugepagesz=2M hugepages=4"},
			newKargs: []string{"hugepagesz=1G hugepages=4", "hugepagesz=2M hugepages=6"},
			out: []string{
				"--delete-if-present=hugepagesz=1G", "--delete-if-present=hugepages=4", "--delete-if-present=hugepagesz=2M", "--delete-if-present=hugepages=4",
				"--append=hugepagesz=1G", "--append=hugepages=4", "--append=hugepagesz=2M", "--append=hugepages=6",
			},
		},
	}

	rand.Seed(time.Now().UnixNano())
	for idx, test := range tests {
		t.Run(fmt.Sprintf("case#%d", idx), func(t *testing.T) {
			res := generateKargs(test.oldKargs, test.newKargs)

			if !reflect.DeepEqual(test.out, res) {
				t.Errorf("Failed kernel arguments processing: expected: %v but result is: %v", test.out, res)
			}
		})
	}
}

func TestWriteFiles(t *testing.T) {
	testDir, cleanup := setupTempDirWithEtc(t)
	defer cleanup()

	d := newMockDaemon()

	contents := []byte("hello world\n")
	encodedContents := dataurl.EncodeBytes(contents)

	// gzip contents
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := writer.Write(contents)
	assert.Nil(t, err)
	err = writer.Close()
	assert.Nil(t, err)
	gzippedContents := dataurl.EncodeBytes(buffer.Bytes())

	// use current user so test doesn't try to chown to root
	currentUser, err := user.Current()
	assert.Nil(t, err)
	currentUid, err := strconv.Atoi(currentUser.Uid)
	assert.Nil(t, err)
	currentGid, err := strconv.Atoi(currentUser.Gid)
	assert.Nil(t, err)

	filePath := filepath.Join(testDir, "test")
	node := ign3types.Node{
		Path:  filePath,
		User:  ign3types.NodeUser{ID: &currentUid},
		Group: ign3types.NodeGroup{ID: &currentGid},
	}

	mode := 420

	tests := []struct {
		name             string
		files            []ign3types.File
		expectedErr      error
		expectedContents []byte
	}{
		{
			name: "basic file write",
			files: []ign3types.File{{
				Node:          node,
				FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &encodedContents}, Mode: &mode},
			}},
			expectedContents: contents,
		},
		{
			name: "write file with compressed contents",
			files: []ign3types.File{{
				Node:          node,
				FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &gzippedContents, Compression: helpers.StrToPtr("gzip")}, Mode: &mode},
			}},
			expectedContents: contents,
		},
		{
			name: "try to write file with unsupported compression type",
			files: []ign3types.File{{
				Node:          node,
				FileEmbedded1: ign3types.FileEmbedded1{Contents: ign3types.Resource{Source: &encodedContents, Compression: helpers.StrToPtr("xz")}, Mode: &mode},
			}},
			expectedErr: fmt.Errorf("could not decode file %q: %w", filePath, fmt.Errorf("unsupported compression type %q", "xz")),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := d.writeFiles(test.files, true)
			assert.Equal(t, test.expectedErr, err)
			if test.expectedContents != nil {
				fileContents, err := os.ReadFile(filePath)
				assert.Nil(t, err)
				assert.Equal(t, string(test.expectedContents), string(fileContents))
			}
			os.RemoveAll(filePath)
		})
	}
}

// This test provides a false sense of security. Given the combination of the
// mock mode in the MCD coupled with the inputs into this test, it effectively
// no-ops and does not test what we think it tests.
func TestUpdateSSHKeys(t *testing.T) {
	d := newMockDaemon()

	// Set up machineconfigs that are identical except for SSH keys
	tempUser := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"1234", "4567"}}
	newIgnCfg := ctrlcommon.NewIgnConfig()
	oldIgnConfig := ctrlcommon.NewIgnConfig()
	newIgnCfg.Passwd.Users = []ign3types.PasswdUser{tempUser}
	err := d.updateSSHKeys(newIgnCfg.Passwd.Users, oldIgnConfig.Passwd.Users)
	if err != nil {
		t.Errorf("Expected no error. Got %s.", err)
	}

	// if Users is empty, nothing should happen and no error should ever be generated
	newIgnCfg2 := ctrlcommon.NewIgnConfig()
	newIgnCfg2.Passwd.Users = []ign3types.PasswdUser{}
	err = d.updateSSHKeys(newIgnCfg2.Passwd.Users, oldIgnConfig.Passwd.Users)
	if err != nil {
		t.Errorf("Expected no error. Got: %s", err)
	}
}

// This test should fail until Ignition validation enabled.
// Ignition validation does not permit writing files to relative paths.
func TestInvalidIgnConfig(t *testing.T) {
	oldIgnConfig := ctrlcommon.NewIgnConfig()
	oldMcfg := helpers.CreateMachineConfigFromIgnition(oldIgnConfig)

	// create file to write that contains an impermissable relative path
	tempFileContents := ign3types.Resource{Source: helpers.StrToPtr("data:,hello%20world%0A")}
	tempMode := 420
	newIgnConfig := ctrlcommon.NewIgnConfig()
	newIgnFile := ign3types.File{
		Node:          ign3types.Node{Path: "home/core/test"},
		FileEmbedded1: ign3types.FileEmbedded1{Contents: tempFileContents, Mode: &tempMode},
	}
	newIgnConfig.Storage.Files = append(newIgnConfig.Storage.Files, newIgnFile)
	newMcfg := helpers.CreateMachineConfigFromIgnition(newIgnConfig)
	_, err := reconcilable(oldMcfg, newMcfg, nil)
	assert.NotNil(t, err, "Expected error. Relative Paths should fail general ignition validation")

	newIgnConfig.Storage.Files[0].Node.Path = "/home/core/test"
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnConfig)
	diff, err := reconcilable(oldMcfg, newMcfg, nil)
	assert.Nil(t, err, "Expected no error. Absolute paths should not fail general ignition validation")
	assert.Equal(t, diff.files, true)
}

func TestDropinCheck(t *testing.T) {
	tests := []struct {
		service  string
		dropin   string
		path     string
		expected bool
	}{
		{
			service:  "kubelet.service",
			dropin:   "10-foo.conf",
			path:     "/etc/systemd/system/kubelet.service.d/10-foo.conf",
			expected: true,
		},
		{
			service:  "kubelet.service",
			dropin:   "10-foo.conf",
			path:     "/usr/etc/systemd/system/kubelet.service.d/10-foo.conf",
			expected: false,
		},
		{
			service:  "kubelet.service",
			dropin:   "10-foo.conf",
			path:     "/etc/systemd/system/crio.service.d/10-foo.conf",
			expected: false,
		},
		{
			service:  "kubelet.service",
			dropin:   "10-foo.conf",
			path:     "/etc/systemd/system/kubelet.service.d/20-bar.conf",
			expected: false,
		},
	}

	d := newMockDaemon()

	for idx, test := range tests {
		t.Run(fmt.Sprintf("case#%d", idx), func(t *testing.T) {
			ignCfg := ctrlcommon.NewIgnConfig()
			ignCfg.Systemd.Units = []ign3types.Unit{
				{
					Name: test.service,
					Dropins: []ign3types.Dropin{
						{
							Name:     test.dropin,
							Contents: helpers.StrToPtr("[Unit]"),
						},
						{
							Name:     "99-other.conf",
							Contents: helpers.StrToPtr("[Unit]"),
						},
					},
				},
				{
					Name: "other.service",
				},
			}

			actual := d.isPathInDropins(test.path, &ignCfg.Systemd)

			if !reflect.DeepEqual(test.expected, actual) {
				t.Errorf("Failed stale file check: expected: %v but result is: %v", test.expected, actual)
			}
		})
	}
}

// Test to see if the correct action is calculated given a machineconfig diff
// i.e. whether we need to reboot and what actions need to be taken if no reboot is needed
func TestCalculatePostConfigChangeAction(t *testing.T) {
	files := map[string]ign3types.File{
		"pullsecret1":     ctrlcommon.NewIgnFile("/var/lib/kubelet/config.json", "kubelet conf 1\n"),
		"pullsecret2":     ctrlcommon.NewIgnFile("/var/lib/kubelet/config.json", "kubelet conf 2\n"),
		"registries1":     ctrlcommon.NewIgnFile("/etc/containers/registries.conf", "registries content 1\n"),
		"registries2":     ctrlcommon.NewIgnFile("/etc/containers/registries.conf", "registries content 2\n"),
		"randomfile1":     ctrlcommon.NewIgnFile("/etc/random-reboot-file", "test\n"),
		"randomfile2":     ctrlcommon.NewIgnFile("/etc/random-reboot-file", "test 2\n"),
		"kubeletCA1":      ctrlcommon.NewIgnFile("/etc/kubernetes/kubelet-ca.crt", "kubeletCA1\n"),
		"kubeletCA2":      ctrlcommon.NewIgnFile("/etc/kubernetes/kubelet-ca.crt", "kubeletCA2\n"),
		"policy1":         ctrlcommon.NewIgnFile("/etc/containers/policy.json", "policy1"),
		"policy2":         ctrlcommon.NewIgnFile("/etc/containers/policy.json", "policy2"),
		"containers-gpg1": ctrlcommon.NewIgnFile("/etc/machine-config-daemon/no-reboot/containers-gpg.pub", "containers-gpg1"),
		"containers-gpg2": ctrlcommon.NewIgnFile("/etc/machine-config-daemon/no-reboot/containers-gpg.pub", "containers-gpg2"),
		"restart-crio1":   ctrlcommon.NewIgnFile("/etc/pki/ca-trust/source/anchors/openshift-config-user-ca-bundle.crt", "restart-crio1"),
		"restart-crio2":   ctrlcommon.NewIgnFile("/etc/pki/ca-trust/source/anchors/openshift-config-user-ca-bundle.crt", "restart-crio2"),
	}

	tests := []struct {
		oldConfig      *mcfgv1.MachineConfig
		newConfig      *mcfgv1.MachineConfig
		expectedAction []string
	}{
		{
			// test that a normal file change is reboot
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["randomfile1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["randomfile2"]}),
			expectedAction: []string{postConfigChangeActionReboot},
		},
		{
			// test that a pull secret change is none
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["pullsecret1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["pullsecret2"]}),
			expectedAction: []string{postConfigChangeActionNone},
		},
		{
			// test that a SSH key change is none
			oldConfig:      helpers.NewMachineConfigExtended("00-test", nil, nil, []ign3types.File{}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			newConfig:      helpers.NewMachineConfigExtended("01-test", nil, nil, []ign3types.File{}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key2"}, []string{}, false, []string{}, "default", "dummy://"),
			expectedAction: []string{postConfigChangeActionNone},
		},
		{
			// test that a registries change is reload
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["registries1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["registries2"]}),
			expectedAction: []string{postConfigChangeActionReloadCrio},
		},
		{
			// test that a kubelet CA change is none
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["kubeletCA1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["kubeletCA2"]}),
			expectedAction: []string{postConfigChangeActionNone},
		},
		{
			// test that a registries change (reload) overwrites pull secret (none)
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["registries1"], files["pullsecret1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["registries2"], files["pullsecret2"]}),
			expectedAction: []string{postConfigChangeActionReloadCrio},
		},
		{
			// test that a osImage change (reboot) overwrites registries (reload) and SSH keys (none)
			oldConfig:      helpers.NewMachineConfigExtended("00-test", nil, nil, []ign3types.File{files["registries1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			newConfig:      helpers.NewMachineConfigExtended("01-test", nil, nil, []ign3types.File{files["registries2"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key2"}, []string{}, false, []string{}, "default", "dummy1://"),
			expectedAction: []string{postConfigChangeActionReboot},
		},
		{
			// test that adding a pull secret is none
			oldConfig:      helpers.NewMachineConfigExtended("00-test", nil, nil, []ign3types.File{files["registries1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			newConfig:      helpers.NewMachineConfigExtended("01-test", nil, nil, []ign3types.File{files["registries1"], files["pullsecret2"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			expectedAction: []string{postConfigChangeActionNone},
		},
		{
			// test that removing a registries is crio reload
			oldConfig:      helpers.NewMachineConfigExtended("00-test", nil, nil, []ign3types.File{files["randomfile1"], files["registries1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			newConfig:      helpers.NewMachineConfigExtended("01-test", nil, nil, []ign3types.File{files["randomfile1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			expectedAction: []string{postConfigChangeActionReloadCrio},
		},
		{
			// mixed test - final should be reboot due to kargs changes
			oldConfig:      helpers.NewMachineConfigExtended("00-test", nil, nil, []ign3types.File{files["registries1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key1"}, []string{}, false, []string{}, "default", "dummy://"),
			newConfig:      helpers.NewMachineConfigExtended("01-test", nil, nil, []ign3types.File{files["pullsecret2"], files["kubeletCA1"]}, []ign3types.Unit{}, []ign3types.SSHAuthorizedKey{"key2"}, []string{}, false, []string{"karg1"}, "default", "dummy://"),
			expectedAction: []string{postConfigChangeActionReboot},
		},
		{
			// test that updating policy.json is crio reload
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["policy1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["policy2"]}),
			expectedAction: []string{postConfigChangeActionReloadCrio},
		},
		{
			// test that updating containers-gpg.pub is crio reload
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["containers-gpg1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["containers-gpg2"]}),
			expectedAction: []string{postConfigChangeActionReloadCrio},
		},
		{
			// test that updating openshift-config-user-ca-bundle.crt is crio restart
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["restart-crio1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["restart-crio2"]}),
			expectedAction: []string{postConfigChangeActionRestartCrio},
		},
		{
			// test that updating openshift-config-user-ca-bundle.crt is crio restart and that it overrides a following crio reload
			oldConfig:      helpers.NewMachineConfig("00-test", nil, "dummy://", []ign3types.File{files["restart-crio1"]}),
			newConfig:      helpers.NewMachineConfig("01-test", nil, "dummy://", []ign3types.File{files["restart-crio2"], files["containers-gpg1"]}),
			expectedAction: []string{postConfigChangeActionRestartCrio},
		},
	}

	for idx, test := range tests {
		t.Run(fmt.Sprintf("case#%d", idx), func(t *testing.T) {
			oldIgnConfig, err := ctrlcommon.ParseAndConvertConfig(test.oldConfig.Spec.Config.Raw)
			if err != nil {
				t.Errorf("parsing old Ignition config failed: %v", err)
			}
			newIgnConfig, err := ctrlcommon.ParseAndConvertConfig(test.newConfig.Spec.Config.Raw)
			if err != nil {
				t.Errorf("parsing new Ignition config failed: %v", err)
			}
			mcDiff, err := newMachineConfigDiff(test.oldConfig, test.newConfig)
			if err != nil {
				t.Errorf("error creating machineConfigDiff: %v", err)
			}
			diffFileSet := ctrlcommon.CalculateConfigFileDiffs(&oldIgnConfig, &newIgnConfig)
			calculatedAction, err := calculatePostConfigChangeAction(mcDiff, diffFileSet)

			if !reflect.DeepEqual(test.expectedAction, calculatedAction) {
				t.Errorf("Failed calculating config change action: expected: %v but result is: %v. Error: %v", test.expectedAction, calculatedAction, err)
			}
		})
	}
}

// checkReconcilableResults is a shortcut for verifying results that should be reconcilable
func checkReconcilableResults(t *testing.T, key string, reconcilableError error) {
	if reconcilableError != nil {
		t.Errorf("%s values should be reconcilable. Received error: %v", key, reconcilableError)
	}
}

// TestOriginalFileBackupRestore tests backikg up and restoring original files (files that are present in the base image and
// get overwritten by a machine configuration)
func TestOriginalFileBackupRestore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("Non-Linux OS %q detected, skipping test", runtime.GOOS)
	}

	testDir, cleanup := setupTempDirWithEtc(t)
	defer cleanup()

	// Write a file in the /tmp dir to test whether orig files are selectively preserved
	controlFile := filepath.Join(testDir, "control-file")
	err := os.WriteFile(controlFile, []byte("control file contents"), 0o755)
	assert.Nil(t, err)

	// Back up the tmp file
	err = createOrigFile(controlFile, controlFile)
	assert.Nil(t, err)

	// Now try again and make sure it knows it's already backed up if it should be
	err = createOrigFile(controlFile, controlFile)
	assert.Nil(t, err)

	// Check whether there is an orig preservation for the path - OK: there is no back up for the tmp file
	_, err = os.Stat(origFileName(controlFile))
	assert.True(t, os.IsNotExist(err))
}

func TestFindClosestFilePolicyPathMatch(t *testing.T) {
	policyActions := map[string][]opv1.NodeDisruptionPolicyStatusAction{
		"Empty":       {},
		"None":        {{Type: opv1.NoneStatusAction}},
		"Reboot":      {{Type: opv1.RebootStatusAction}},
		"RestartCrio": {{Type: opv1.RestartStatusAction, Restart: &opv1.RestartService{ServiceName: "crio.service"}}},
		"ReloadCrio":  {{Type: opv1.ReloadStatusAction, Reload: &opv1.ReloadService{ServiceName: "crio.service"}}},
	}

	tests := []struct {
		diffPath             string
		filePolicies         []opv1.NodeDisruptionPolicyStatusFile
		expectedPathFound    bool
		expectedActionsFound []opv1.NodeDisruptionPolicyStatusAction
	}{
		{
			// test that an file with no policies returns no actions
			diffPath: "/etc/mco/test",
			filePolicies: []opv1.NodeDisruptionPolicyStatusFile{
				{
					Path:    "/etc/example",
					Actions: policyActions["None"],
				},
			},
			expectedPathFound:    false,
			expectedActionsFound: policyActions["Empty"],
		},
		{
			// test that a file with a valid policy returns the correct actions
			diffPath: "/etc/mco/test1",
			filePolicies: []opv1.NodeDisruptionPolicyStatusFile{
				{
					Path:    "/etc/mco/test1",
					Actions: policyActions["None"],
				},
				{
					Path:    "/etc/mco/test2",
					Actions: policyActions["Reboot"],
				},
			},
			expectedPathFound:    true,
			expectedActionsFound: policyActions["None"],
		},
		{
			// test that a file with multiple path policies returns the correct actions(closest match)
			diffPath: "/etc/mco/f1/f2/example",
			filePolicies: []opv1.NodeDisruptionPolicyStatusFile{
				{
					Path:    "/etc/mco/f1",
					Actions: policyActions["None"],
				},
				{
					Path:    "/etc/mco/f1/f2",
					Actions: policyActions["Reboot"],
				},
				{
					Path:    "/etc/mco/f1/f2/f3",
					Actions: policyActions["ReloadCrio"],
				},
			},
			expectedPathFound:    true,
			expectedActionsFound: policyActions["Reboot"],
		},
		{
			// test that a file with multiple path policies returns the correct actions when there is an exact match
			diffPath: "/etc/mco/f1/f2/f3",
			filePolicies: []opv1.NodeDisruptionPolicyStatusFile{
				{
					Path:    "/etc/mco/f1",
					Actions: policyActions["None"],
				},
				{
					Path:    "/etc/mco/f1/f2",
					Actions: policyActions["Reboot"],
				},
				{
					Path:    "/etc/mco/f1/f2/f3",
					Actions: policyActions["ReloadCrio"],
				},
			},
			expectedPathFound:    true,
			expectedActionsFound: policyActions["ReloadCrio"],
		},
		{
			// test that a file with a partial parent dir match, but no actual dir match does not return any action
			diffPath: "/etc/mco/f1/f2/f3",
			filePolicies: []opv1.NodeDisruptionPolicyStatusFile{
				{
					Path:    "/etc/mco/f1/test",
					Actions: policyActions["None"],
				},
				{
					Path:    "/etc/mco/f1/f2/test",
					Actions: policyActions["Reboot"],
				},
				{
					Path:    "/etc/mco/f1/f2/f3/f4",
					Actions: policyActions["ReloadCrio"],
				},
			},
			expectedPathFound:    false,
			expectedActionsFound: policyActions["Empty"],
		},
	}

	for idx, test := range tests {
		t.Run(fmt.Sprintf("case#%d", idx), func(t *testing.T) {
			pathFound, actionsFound := ctrlcommon.FindClosestFilePolicyPathMatch(test.diffPath, test.filePolicies)

			if !reflect.DeepEqual(test.expectedPathFound, pathFound) {
				t.Errorf("Failed finding node disruption file policy action: expected: %v but result is: %v.", test.expectedPathFound, pathFound)
			}
			if !reflect.DeepEqual(test.expectedActionsFound, actionsFound) {
				t.Errorf("Failed calculating node disruption file policy action: expected: %v but result is: %v.", test.expectedActionsFound, actionsFound)
			}
		})
	}
}

func TestGenerateExtensionsArgs(t *testing.T) {
	tests := []struct {
		name         string
		installedSet sets.Set[string]
		extensions   []string
		expected     []string
	}{
		{
			name:         "no extensions installed, no extensions required",
			installedSet: sets.New[string](),
			extensions:   []string{},
			expected:     []string{},
		},
		{
			name:         "no extensions installed, install sysstat",
			installedSet: sets.New[string](),
			extensions:   []string{"sysstat"},
			expected:     []string{constants.RPMOSTreeInstallArg, "sysstat"},
		},
		{
			name:         "no extensions installed, install multiple extensions",
			installedSet: sets.New[string](),
			extensions:   []string{"sysstat", "ipsec"},
			expected:     []string{constants.RPMOSTreeInstallArg, "NetworkManager-libreswan", constants.RPMOSTreeInstallArg, "sysstat", constants.RPMOSTreeInstallArg, "libreswan", constants.RPMOSTreeInstallArg, "openvswitch3.5-ipsec"},
		},
		{
			name:         "sysstat already installed, require sysstat",
			installedSet: sets.New("sysstat"),
			extensions:   []string{"sysstat"},
			expected:     []string{},
		},
		{
			name:         "sysstat installed, no extensions required",
			installedSet: sets.New("sysstat"),
			extensions:   []string{},
			expected:     []string{constants.RPMOSTreeUninstallArg, "sysstat"},
		},
		{
			name:         "sysstat and ipsec installed, only sysstat required",
			installedSet: sets.New("sysstat", "NetworkManager-libreswan", "libreswan", "openvswitch3.5-ipsec"),
			extensions:   []string{"sysstat"},
			expected:     []string{constants.RPMOSTreeUninstallArg, "NetworkManager-libreswan", constants.RPMOSTreeUninstallArg, "libreswan", constants.RPMOSTreeUninstallArg, "openvswitch3.5-ipsec"},
		},
		{
			name:         "some packages installed, switch to different extension",
			installedSet: sets.New("sysstat"),
			extensions:   []string{"ipsec"},
			expected:     []string{constants.RPMOSTreeInstallArg, "NetworkManager-libreswan", constants.RPMOSTreeInstallArg, "libreswan", constants.RPMOSTreeInstallArg, "openvswitch3.5-ipsec", constants.RPMOSTreeUninstallArg, "sysstat"},
		},
		{
			name:         "complex scenario with two-node-ha",
			installedSet: sets.New("pacemaker", "sysstat"),
			extensions:   []string{"two-node-ha", "usbguard"},
			expected:     []string{constants.RPMOSTreeInstallArg, "fence-agents-all", constants.RPMOSTreeInstallArg, "pcs", constants.RPMOSTreeInstallArg, "usbguard", constants.RPMOSTreeUninstallArg, "sysstat"},
		},
		{
			name:         "non-extension packages installed should not be uninstalled",
			installedSet: sets.New("random-package", "another-package"),
			extensions:   []string{"sysstat"},
			expected:     []string{constants.RPMOSTreeInstallArg, "sysstat"},
		},
		{
			name:         "all supported extensions",
			installedSet: sets.New[string](),
			extensions:   []string{"two-node-ha", "ipsec", "usbguard", "kerberos", "kernel-devel", "sandboxed-containers", "sysstat"},
			expected:     []string{constants.RPMOSTreeInstallArg, "NetworkManager-libreswan", constants.RPMOSTreeInstallArg, "fence-agents-all", constants.RPMOSTreeInstallArg, "kata-containers", constants.RPMOSTreeInstallArg, "kernel-devel", constants.RPMOSTreeInstallArg, "kernel-headers", constants.RPMOSTreeInstallArg, "krb5-workstation", constants.RPMOSTreeInstallArg, "libkadm5", constants.RPMOSTreeInstallArg, "libreswan", constants.RPMOSTreeInstallArg, "openvswitch3.5-ipsec", constants.RPMOSTreeInstallArg, "pacemaker", constants.RPMOSTreeInstallArg, "pcs", constants.RPMOSTreeInstallArg, "sysstat", constants.RPMOSTreeInstallArg, "usbguard"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create MachineConfig with the test extensions
			newConfig := &mcfgv1.MachineConfig{
				Spec: mcfgv1.MachineConfigSpec{
					Extensions: tt.extensions,
				},
			}

			result := generateExtensionsArgs(tt.installedSet, newConfig)

			// Sort both slices for comparison since order of packages within install/uninstall groups may vary
			assert.ElementsMatch(t, tt.expected, result, "generateExtensionsArgs result mismatch")
		})
	}
}

// MockPodmanInterface for testing podmanCopy function
type MockPodmanInterface struct {
	createContainerFunc               func(additionalArgs []string, containerName, imgURL string) ([]byte, error)
	getPodmanImageInfoByReferenceFunc func(reference string) (*PodmanImageInfo, error)
	getPodmanInfoFunc                 func() (*PodmanInfo, error)
}

func (m *MockPodmanInterface) GetPodmanImageInfoByReference(reference string) (*PodmanImageInfo, error) {
	if m.getPodmanImageInfoByReferenceFunc != nil {
		return m.getPodmanImageInfoByReferenceFunc(reference)
	}
	return nil, fmt.Errorf("not implemented in mock")
}

func (m *MockPodmanInterface) GetPodmanInfo() (*PodmanInfo, error) {
	if m.getPodmanInfoFunc != nil {
		return m.getPodmanInfoFunc()
	}
	return nil, fmt.Errorf("not implemented in mock")
}

func (m *MockPodmanInterface) CreatePodmanContainer(additionalArgs []string, containerName, imgURL string) ([]byte, error) {
	if m.createContainerFunc != nil {
		return m.createContainerFunc(additionalArgs, containerName, imgURL)
	}
	return []byte("test-container-id"), nil
}

func TestCreateLayeredImportPolicy_TaggedOSImageWithRestrictivePolicy(t *testing.T) {
	const (
		target     = "quay.io/openshift/os:stable"
		imageID    = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		repoDigest = "quay.io/openshift/os@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	hostPolicy := []byte(`{
		"default": [{"type":"reject"}],
		"transports": {
			"docker": {
				"quay.io": [{"type":"insecureAcceptAnything"}]
			}
		}
	}`)
	imageInfo := &PodmanImageInfo{
		ID:          imageID,
		RepoDigests: []string{repoDigest},
		// RepoDigest remains empty because target is a tag, not a repo digest.
	}
	var inspectedReference string
	mockPodman := &MockPodmanInterface{
		getPodmanImageInfoByReferenceFunc: func(reference string) (*PodmanImageInfo, error) {
			inspectedReference = reference
			return imageInfo, nil
		},
		getPodmanInfoFunc: func() (*PodmanInfo, error) {
			return &PodmanInfo{Store: PodmanStorageConfig{GraphDriverName: "overlay", GraphRoot: "/var/lib/containers/storage"}}, nil
		},
	}
	daemon := &Daemon{
		podmanInterface:   mockPodman,
		NodeUpdaterClient: &RpmOstreeClient{podmanInterface: mockPodman},
	}

	policyPath, err := daemon.createLayeredImportPolicyFromContent(target, t.TempDir(), hostPolicy)
	require.NoError(t, err)
	require.FileExists(t, policyPath)
	assert.Equal(t, target, inspectedReference)
	assert.Empty(t, imageInfo.RepoDigest)

	policyContent, err := os.ReadFile(policyPath)
	require.NoError(t, err)
	var patchedPolicy struct {
		Default []struct {
			Type string `json:"type"`
		} `json:"default"`
		Transports map[string]map[string][]struct {
			Type string `json:"type"`
		} `json:"transports"`
	}
	require.NoError(t, json.Unmarshal(policyContent, &patchedPolicy))
	require.Len(t, patchedPolicy.Default, 1)
	assert.Equal(t, "reject", patchedPolicy.Default[0].Type)
	assert.Equal(t, "insecureAcceptAnything", patchedPolicy.Transports["docker"]["quay.io"][0].Type)

	expectedKey := "[overlay@/var/lib/containers/storage]" + target + "@" + imageID
	storageRules := patchedPolicy.Transports[imagePolicyTransportContainerStorage]
	require.Len(t, storageRules, 1)
	require.Contains(t, storageRules, expectedKey)
	require.Len(t, storageRules[expectedKey], 1)
	assert.Equal(t, "insecureAcceptAnything", storageRules[expectedKey][0].Type)
	assert.NotContains(t, storageRules, "")
}

func TestCreateLayeredImportPolicyFromContent_InvalidPolicySkipsPatch(t *testing.T) {
	daemon := &Daemon{}
	policyPath, err := daemon.createLayeredImportPolicyFromContent(
		"quay.io/openshift/os:stable",
		t.TempDir(),
		[]byte("not valid JSON"),
	)
	require.NoError(t, err)
	assert.Empty(t, policyPath)
}

// Assisted by: Cursor
func TestPodmanCopy_CreateContainerCall(t *testing.T) {
	imgURL := "quay.io/openshift/test:latest"
	osImageContentDir := "/tmp/test-content"

	// Track the call to CreatePodmanContainer
	var capturedArgs []string
	var capturedContainerName string
	var capturedImgURL string

	mockPodman := &MockPodmanInterface{
		createContainerFunc: func(additionalArgs []string, containerName, imgURL string) ([]byte, error) {
			capturedArgs = additionalArgs
			capturedContainerName = containerName
			capturedImgURL = imgURL
			return []byte("test-container-id-123"), nil
		},
	}

	// Note: This test will fail at podmanRemove since we're only testing the interface call
	// The function will return an error, but we can verify the CreatePodmanContainer was called correctly
	err := podmanCopy(mockPodman, imgURL, osImageContentDir)

	// Verify the CreatePodmanContainer was called with correct parameters
	expectedArgs := []string{"--net=none", "--annotation=org.openshift.machineconfigoperator.pivot=true"}
	assert.Equal(t, expectedArgs, capturedArgs, "CreatePodmanContainer should be called with correct additional args")
	assert.Contains(t, capturedContainerName, "pivot-", "Container name should contain pivot prefix")
	assert.Equal(t, imgURL, capturedImgURL, "Image URL should match")

	// The function will error at podmanRemove, but that's expected in this unit test
	// We're only testing that the CreatePodmanContainer interface is called correctly
	assert.Error(t, err, "Expected error from podmanRemove since we're not mocking that part")
}

func TestLegacyExtensionPackageUpgradeScenario(t *testing.T) {
	// This test validates the upgrade scenario from 4.x to 5.0 where the new MCD
	// code runs before the OS image update. It mocks the RPM query to simulate
	// package installation state and verifies that AreAllPackagesInstalled correctly
	// matches against both current and legacy package sets.

	// Save and restore the original execRpmQuery
	originalExecRpmQuery := execRpmQuery
	defer func() { execRpmQuery = originalExecRpmQuery }()

	extension := "ipsec"

	// Get all valid package sets (current + legacy)
	validSets := ctrlcommon.GetAllValidPackageSetsForExtension(extension)
	require.Greater(t, len(validSets), 0, "Should have at least one valid package set")

	// Test Scenario 1: Old system (4.x) with only libreswan packages
	installedPkgs := map[string]bool{
		"NetworkManager-libreswan": true,
		"libreswan":                true,
		// openvswitch3.5-ipsec is NOT installed yet
	}

	// Mock the RPM query to return our simulated installation state
	execRpmQuery = func(pkg string) (bool, error) {
		installed, exists := installedPkgs[pkg]
		return exists && installed, nil
	}

	// Try to verify packages using AreAllPackagesInstalled
	foundMatch := false
	for _, pkgSet := range validSets {
		allInstalled, missingPkgs, err := AreAllPackagesInstalled(pkgSet)
		require.NoError(t, err, "RPM query should not error")

		if allInstalled {
			foundMatch = true
			t.Logf("Found matching package set during upgrade (4.x state): %v", pkgSet)
			require.ElementsMatch(t, []string{"NetworkManager-libreswan", "libreswan"}, pkgSet,
				"Should match the legacy package set without openvswitch-ipsec")
			break
		} else {
			t.Logf("Package set %v not fully installed, missing: %v", pkgSet, missingPkgs)
		}
	}

	require.True(t, foundMatch, "Should find a valid package set matching the old OS image state (legacy packages)")

	// Test Scenario 2: New system (5.0) with all packages installed
	installedPkgs["openvswitch3.5-ipsec"] = true

	// Try to verify packages again with the updated installation state
	foundNewMatch := false
	for _, pkgSet := range validSets {
		allInstalled, missingPkgs, err := AreAllPackagesInstalled(pkgSet)
		require.NoError(t, err, "RPM query should not error")

		if allInstalled {
			foundNewMatch = true
			t.Logf("Found matching package set after upgrade (5.0 state): %v", pkgSet)
			require.ElementsMatch(t, []string{"NetworkManager-libreswan", "libreswan", "openvswitch3.5-ipsec"}, pkgSet,
				"Should match the current package set with openvswitch-ipsec")
			break
		} else {
			t.Logf("Package set %v not fully installed, missing: %v", pkgSet, missingPkgs)
		}
	}

	require.True(t, foundNewMatch, "Should find a valid package set matching the new OS image state (current packages)")
}

// TestFRRPeersFileChangeIsNonDisruptive locks the node side of a BGP VIP peer
// password rotation: the template controller re-renders 00-master with only
// frr-peers.json changed, and with the default cluster policies that diff
// maps to the None action, so the update needs neither a drain nor a reboot.
func TestFRRPeersFileChangeIsNonDisruptive(t *testing.T) {
	const frrPeersPath = "/etc/kubernetes/static-pod-resources/frr-k8s/frr-peers.json"
	clusterPolicies := apihelpers.MergeClusterPolicies(opv1.NodeDisruptionPolicyConfig{})

	actions := calculatePostConfigChangeNodeDisruptionActionFromMCDiffs(false, []string{frrPeersPath}, nil, clusterPolicies)
	assert.Equal(t, []opv1.NodeDisruptionPolicyStatusAction{{Type: opv1.NoneStatusAction}}, actions)
	assert.False(t, apihelpers.CheckNodeDisruptionActionsForTargetActions(actions, opv1.RebootStatusAction))

	oldIgn := ctrlcommon.NewIgnConfig()
	newIgn := ctrlcommon.NewIgnConfig()
	drain, err := isDrainRequiredForNodeDisruptionActions(actions, oldIgn, newIgn)
	require.NoError(t, err)
	assert.False(t, drain)
}

func TestStripIrreconcilableStorageSections(t *testing.T) {
	ignCfg := ctrlcommon.NewIgnConfig()

	ignCfg.Storage.Files = []ign3types.File{
		newTestIgnitionFile(0),
		newTestIgnitionFile(1),
	}
	ignCfg.Storage.Disks = []ign3types.Disk{
		{Device: "/dev/sda"},
	}
	ignCfg.Storage.Filesystems = []ign3types.Filesystem{
		{Device: "/dev/sda1", Path: helpers.StrToPtr("/var/lib/containers"), Format: helpers.StrToPtr("xfs")},
	}
	ignCfg.Storage.Raid = []ign3types.Raid{
		{Name: "md0", Level: helpers.StrToPtr("raid1"), Devices: []ign3types.Device{"/dev/sda1", "/dev/sdb1"}},
	}
	ignCfg.Storage.Directories = []ign3types.Directory{
		{Node: ign3types.Node{Path: "/etc/foo"}},
	}
	ignCfg.Storage.Links = []ign3types.Link{
		{Node: ign3types.Node{Path: "/etc/bar"}, LinkEmbedded1: ign3types.LinkEmbedded1{Target: helpers.StrToPtr("/etc/baz")}},
	}

	mc := helpers.CreateMachineConfigFromIgnition(ignCfg)
	mc.Name = "rendered-worker-test"
	mc.Spec.OSImageURL = "registry.example.com/rhcos:latest"
	mc.Spec.KernelArguments = []string{"quiet"}

	stripped, err := stripIrreconcilableStorageSections(mc)
	require.NoError(t, err)

	// Original MC must not be mutated
	origIgnCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	require.NoError(t, err)
	assert.Len(t, origIgnCfg.Storage.Disks, 1, "original disks must be unchanged")
	assert.Len(t, origIgnCfg.Storage.Filesystems, 1, "original filesystems must be unchanged")

	// Stripped MC should have irreconcilable sections removed
	strippedIgnCfg, err := ctrlcommon.ParseAndConvertConfig(stripped.Spec.Config.Raw)
	require.NoError(t, err)

	assert.Empty(t, strippedIgnCfg.Storage.Disks, "disks should be stripped")
	assert.Empty(t, strippedIgnCfg.Storage.Filesystems, "filesystems should be stripped")
	assert.Empty(t, strippedIgnCfg.Storage.Raid, "raid should be stripped")
	assert.Empty(t, strippedIgnCfg.Storage.Directories, "directories should be stripped")
	assert.Empty(t, strippedIgnCfg.Storage.Links, "links should be stripped")

	// Files must be preserved
	assert.Len(t, strippedIgnCfg.Storage.Files, 2, "files should be preserved")

	// Non-Ignition fields must be preserved
	assert.Equal(t, mc.Name, stripped.Name)
	assert.Equal(t, mc.Spec.OSImageURL, stripped.Spec.OSImageURL)
	assert.Equal(t, mc.Spec.KernelArguments, stripped.Spec.KernelArguments)

	// The stripped MC should now be reconcilable against an empty MC
	emptyMC := canonicalizeEmptyMC(nil)
	_, err = reconcilable(emptyMC, stripped, nil)
	assert.NoError(t, err, "stripped MC should be reconcilable against an empty MC")

	// The original MC should NOT be reconcilable against an empty MC
	_, err = reconcilable(emptyMC, mc, nil)
	assert.Error(t, err, "original MC with storage sections should not be reconcilable against an empty MC")
}

func TestSkopeoVersionOutputSupportsMultiArchSigstore(t *testing.T) {
	tests := []struct {
		name      string
		output    string
		expected  bool
		expectErr bool
	}{
		// A complete X.Y.Z-mr<N> vendor build is compared as X.Y.Z (OCPBUGS-149748).
		{name: "vendor build at minimum", output: "skopeo version 1.22.2-mr45 commit: abcdefg\n", expected: true},
		// Plain versions keep their existing comparison results.
		{name: "plain minimum", output: "skopeo version 1.22.2 commit: abcdefg", expected: true},
		{name: "plain above minimum", output: "skopeo version 1.23.0 commit: abcdefg", expected: true},
		// Older builds stay below the minimum.
		{name: "older vendor build", output: "skopeo version 1.22.1-mr45 commit: abcdefg", expected: false},
		{name: "older plain version", output: "skopeo version 1.22.1 commit: abcdefg", expected: false},
		// Genuine pre-releases reach semver unchanged.
		{name: "pre-release", output: "skopeo version 1.22.2-rc1 commit: abcdefg", expected: false},
		{name: "pre-release with vendor suffix", output: "skopeo version 1.22.2-rc1-mr45 commit: abcdefg", expected: false},
		// Build metadata and extra suffix forms reach semver unchanged.
		{name: "vendor suffix with build metadata", output: "skopeo version 1.22.2-mr45+build1 commit: abcdefg", expected: false},
		{name: "vendor suffix with extra identifier", output: "skopeo version 1.22.2-mr45.1 commit: abcdefg", expected: false},
		{name: "four-component version with vendor suffix", output: "skopeo version 1.22.2.1-mr45 commit: abcdefg", expectErr: true},
		// Malformed output keeps the existing error handling.
		{name: "empty output", output: "", expectErr: true},
		{name: "missing version", output: "skopeo version", expectErr: true},
		{name: "unparseable version", output: "skopeo version not-a-version commit: abcdefg", expectErr: true},
		{name: "vendor suffix only", output: "skopeo version -mr45 commit: abcdefg", expectErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			supported, err := skopeoVersionOutputSupportsMultiArchSigstore(tt.output)
			if tt.expectErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.expected, supported)
		})
	}
}

func TestNormalizeSkopeoVersionForSemver(t *testing.T) {
	tests := []struct {
		version  string
		expected string
	}{
		// Complete X.Y.Z-mr<N> tokens are cut at the first dash.
		{version: "1.22.2-mr45", expected: "1.22.2"},
		{version: "1.22.1-mr45", expected: "1.22.1"},
		// Every other token is returned unchanged.
		{version: "1.22.2", expected: "1.22.2"},
		{version: "1.22.2-rc1", expected: "1.22.2-rc1"},
		{version: "1.22.2-rc1-mr45", expected: "1.22.2-rc1-mr45"},
		{version: "1.22.2-mr45+build1", expected: "1.22.2-mr45+build1"},
		{version: "1.22.2-mr45.1", expected: "1.22.2-mr45.1"},
		{version: "1.22.2.1-mr45", expected: "1.22.2.1-mr45"},
		{version: "v1.22.2-mr45", expected: "v1.22.2-mr45"},
		{version: "1.22.2-MR45", expected: "1.22.2-MR45"},
		{version: "-mr45", expected: "-mr45"},
	}

	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			assert.Equal(t, tt.expected, normalizeSkopeoVersionForSemver(tt.version))
		})
	}
}
