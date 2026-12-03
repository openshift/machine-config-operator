package common

import (
	"testing"

	"github.com/stretchr/testify/assert"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	opv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/machine-config-operator/pkg/daemon/constants"
	"github.com/openshift/machine-config-operator/test/helpers"
)

// TestReconcilable attempts to verify the conditions in which configs would and would not be
// reconcilable. Welcome to the longest unittest you've ever read.
func TestIsRenderedConfigReconcilable(t *testing.T) {
	oldIgnCfg := NewIgnConfig()
	// oldConfig is the current config of the fake system
	oldConfig := helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	newIgnCfg := NewIgnConfig()

	// Set improper version
	newIgnCfg.Ignition.Version = "4.0.0"

	// newConfig is the config that is being requested to apply to the system
	newConfig := helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	// Verify Ignition version mismatch react as expected
	isReconcilable := IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "Ignition", isReconcilable)
	//reset to proper Ignition version
	newIgnCfg.Ignition.Version = ign3types.MaxVersion.String()
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "Ignition", isReconcilable)

	// Verify Disk changes react as expected
	oldIgnCfg.Storage.Disks = []ign3types.Disk{
		{
			Device: "/one",
		},
	}
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "Disk", isReconcilable)

	// Verify Disk changes are allowed if an override is given
	isReconcilable = IsRenderedConfigReconcilable(
		oldConfig,
		newConfig,
		&opv1.IrreconcilableValidationOverrides{
			Storage: []opv1.IrreconcilableValidationOverridesStorage{
				opv1.IrreconcilableValidationOverridesStorageDisks,
			},
		},
	)
	checkReconcilableResults(t, "Disk", isReconcilable)

	// Match storage disks
	newIgnCfg.Storage.Disks = oldIgnCfg.Storage.Disks
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "Disk", isReconcilable)

	// Verify Filesystems changes react as expected
	oldIgnCfg.Storage.Filesystems = []ign3types.Filesystem{
		{
			Device: "/dev/sda1",
			Format: helpers.StrToPtr("ext4"),
			Path:   helpers.StrToPtr("/foo/bar"),
		},
	}
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "Filesystem", isReconcilable)

	// Verify Filesystems changes are allowed if an override is given
	isReconcilable = IsRenderedConfigReconcilable(
		oldConfig,
		newConfig,
		&opv1.IrreconcilableValidationOverrides{
			Storage: []opv1.IrreconcilableValidationOverridesStorage{
				opv1.IrreconcilableValidationOverridesStorageFileSystems,
			},
		},
	)
	checkReconcilableResults(t, "Filesystem", isReconcilable)

	// Match Storage filesystems
	newIgnCfg.Storage.Filesystems = oldIgnCfg.Storage.Filesystems
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "Filesystem", isReconcilable)

	// Verify Raid changes react as expected
	var stripe = "stripe"
	oldIgnCfg.Storage.Raid = []ign3types.Raid{
		{
			Name:    "data",
			Level:   &stripe,
			Devices: []ign3types.Device{"/dev/vda", "/dev/vdb"},
		},
	}
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "Raid", isReconcilable)

	// Verify Raid changes are allowed if an override is given
	isReconcilable = IsRenderedConfigReconcilable(
		oldConfig,
		newConfig,
		&opv1.IrreconcilableValidationOverrides{
			Storage: []opv1.IrreconcilableValidationOverridesStorage{
				opv1.IrreconcilableValidationOverridesStorageRaid,
			},
		},
	)
	checkReconcilableResults(t, "Raid", isReconcilable)

	// Match storage raid
	newIgnCfg.Storage.Raid = oldIgnCfg.Storage.Raid
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "Raid", isReconcilable)

	// Verify Passwd Groups changes unsupported
	oldIgnCfg = NewIgnConfig()
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	newIgnCfg = NewIgnConfig()
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)

	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "PasswdGroups", isReconcilable)

	tempGroup := ign3types.PasswdGroup{}
	tempGroup.Name = "testGroup"
	newIgnCfg.Passwd.Groups = []ign3types.PasswdGroup{tempGroup}
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "PasswdGroups", isReconcilable)

	// Verify Ignition kernelArguments changes unsupported
	oldIgnCfg = NewIgnConfig()
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	newIgnCfg = NewIgnConfig()
	newIgnCfg.KernelArguments.ShouldExist = []ign3types.KernelArgument{"foo=bar"}
	newIgnCfg.KernelArguments.ShouldNotExist = []ign3types.KernelArgument{"baz=foo"}

	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)

	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "KernelArguments", isReconcilable)

	// Verify Tang changes are supported (even though we don't do anything with them yet)
	oldIgnCfg = NewIgnConfig()
	oldIgnCfg.Storage.Luks = []ign3types.Luks{
		{
			Clevis: ign3types.Clevis{
				Custom: ign3types.ClevisCustom{},
				Tang: []ign3types.Tang{
					{
						URL:           "https://tang.example.com",
						Advertisement: helpers.StrToPtr(`{"payload": "...", "protected": "...", "signature": "..."}`),
						Thumbprint:    helpers.StrToPtr("TREPLACE-THIS-WITH-YOUR-TANG-THUMBPRINT"),
					},
				},
			},
			Device: helpers.StrToPtr("/dev/sdb"),
			Name:   "luks-tang",
		},
	}
	oldConfig = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	newIgnCfg = NewIgnConfig()
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)

	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkReconcilableResults(t, "LuksClevisTang", isReconcilable)

	// FIPS changes are not reconcilable
	oldConfig = helpers.CreateMachineConfigFromIgnition(NewIgnConfig())
	newIgnCfg = NewIgnConfig()
	newConfig = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	newConfig.Spec.FIPS = true

	isReconcilable = IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
	checkIrreconcilableResults(t, "FIPS", isReconcilable)

	// Cannot use MachineConfigs to create the forcefile.
	oldConfig = helpers.CreateMachineConfigFromIgnition(NewIgnConfig())
	newIgnCfg = NewIgnConfig()
	newIgnCfg.Storage.Files = []ign3types.File{
		helpers.CreateUncompressedIgn3File(constants.MachineConfigDaemonForceFile, "", 644),
	}

	checkIrreconcilableResults(t, "forcefile", isReconcilable)
}

// TestIsRenderedConfigReconcilableIgnition36 checks that configs using 3.6 features (special mode
// bits) keep the same day-2 restrictions as older specs: only file and unit changes are reconcilable.
func TestIsRenderedConfigReconcilableIgnition36(t *testing.T) {
	const path = "/etc/mco-reconcile-special-mode.test"
	withFile := func(mode int) ign3types.Config {
		cfg := NewIgnConfig()
		cfg.Storage.Files = []ign3types.File{helpers.CreateUncompressedIgn3File(path, "data:,x", mode)}
		return cfg
	}

	testCases := []struct {
		name    string
		oldCfg  ign3types.Config
		newCfg  func() ign3types.Config
		fips    bool
		wantErr string
	}{
		{
			name:   "unchanged setuid file",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config { return withFile(0o4755) },
		},
		{
			name:   "special bit added to existing file",
			oldCfg: withFile(0o755),
			newCfg: func() ign3types.Config { return withFile(0o4755) },
		},
		{
			name:   "special bit removed from existing file",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config { return withFile(0o755) },
		},
		{
			name:   "old config at 3.5 and new config at 3.6",
			oldCfg: func() ign3types.Config { c := withFile(0o755); c.Ignition.Version = "3.5.0"; return c }(),
			newCfg: func() ign3types.Config { return withFile(0o4755) },
		},
		{
			name:    "mode above 07777 is invalid",
			oldCfg:  withFile(0o755),
			newCfg:  func() ign3types.Config { return withFile(0o17755) },
			wantErr: "illegal file mode",
		},
		{
			name:   "file append is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Storage.Files[0].Append = []ign3types.Resource{{Source: helpers.StrToPtr("data:,y")}}
				return c
			},
			wantErr: "includes append",
		},
		{
			name:   "force file is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Storage.Files = append(c.Storage.Files, helpers.CreateUncompressedIgn3File(constants.MachineConfigDaemonForceFile, "", 0o644))
				return c
			},
			wantErr: "cannot create",
		},
		{
			name:   "directory change is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Storage.Directories = []ign3types.Directory{{Node: ign3types.Node{Path: "/etc/mco-reconcile-dir"}}}
				return c
			},
			wantErr: "directories section contains changes",
		},
		{
			name:   "link addition is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Storage.Links = []ign3types.Link{{
					Node:          ign3types.Node{Path: "/etc/mco-reconcile-link"},
					LinkEmbedded1: ign3types.LinkEmbedded1{Target: helpers.StrToPtr("/etc/target")},
				}}
				return c
			},
			wantErr: "links section contains changes",
		},
		{
			name:   "disk change is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Storage.Disks = []ign3types.Disk{{Device: "/dev/sdb"}}
				return c
			},
			wantErr: "disks section contains changes",
		},
		{
			name:   "kernel argument change is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.KernelArguments.ShouldExist = []ign3types.KernelArgument{"foo=bar"}
				return c
			},
			wantErr: "kargs section contains changes",
		},
		{
			name:   "passwd group change is not reconcilable",
			oldCfg: withFile(0o4755),
			newCfg: func() ign3types.Config {
				c := withFile(0o4755)
				c.Passwd.Groups = []ign3types.PasswdGroup{{Name: "testGroup"}}
				return c
			},
			wantErr: "Passwd Groups section contains changes",
		},
		{
			name:    "FIPS change is not reconcilable",
			oldCfg:  withFile(0o4755),
			newCfg:  func() ign3types.Config { return withFile(0o4755) },
			fips:    true,
			wantErr: "FIPS",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			oldConfig := helpers.CreateMachineConfigFromIgnition(tc.oldCfg)
			newConfig := helpers.CreateMachineConfigFromIgnition(tc.newCfg())
			newConfig.Spec.FIPS = tc.fips

			err := IsRenderedConfigReconcilable(oldConfig, newConfig, nil)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestReconcilableSSH(t *testing.T) {
	// Check that updating SSH Key of user core supported
	oldIgnCfg := NewIgnConfig()
	oldMcfg := helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	tempUser1 := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678", "abc"}}
	newIgnCfg := NewIgnConfig()
	newIgnCfg.Passwd.Users = []ign3types.PasswdUser{tempUser1}
	newMcfg := helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg := IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkReconcilableResults(t, "SSH", errMsg)

	// 	Check that updating User with User that is not core is not supported
	tempUser2 := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"1234"}}
	oldIgnCfg.Passwd.Users = append(oldIgnCfg.Passwd.Users, tempUser2)
	oldMcfg = helpers.CreateMachineConfigFromIgnition(oldIgnCfg)
	tempUser3 := ign3types.PasswdUser{Name: "another user", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678"}}
	newIgnCfg.Passwd.Users[0] = tempUser3
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg = IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkIrreconcilableResults(t, "SSH", errMsg)

	// check that we cannot make updates if any other Passwd.User field is changed.
	tempUser4 := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678"}, HomeDir: helpers.StrToPtr("somedir")}
	newIgnCfg.Passwd.Users[0] = tempUser4
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg = IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkIrreconcilableResults(t, "SSH", errMsg)

	// check that we cannot add a user or have len(Passwd.Users)> 1
	tempUser5 := ign3types.PasswdUser{Name: "some user", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{"5678"}}
	newIgnCfg.Passwd.Users = append(newIgnCfg.Passwd.Users, tempUser5)
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg = IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkIrreconcilableResults(t, "SSH", errMsg)

	// check that user is not attempting to remove the only sshkey from core user
	tempUser6 := ign3types.PasswdUser{Name: "core", SSHAuthorizedKeys: []ign3types.SSHAuthorizedKey{}}
	newIgnCfg.Passwd.Users[0] = tempUser6
	newIgnCfg.Passwd.Users = newIgnCfg.Passwd.Users[:len(newIgnCfg.Passwd.Users)-1]
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg = IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkIrreconcilableResults(t, "SSH", errMsg)

	//check that empty Users does not cause panic
	newIgnCfg.Passwd.Users = nil
	newMcfg = helpers.CreateMachineConfigFromIgnition(newIgnCfg)
	errMsg = IsRenderedConfigReconcilable(oldMcfg, newMcfg, nil)
	checkReconcilableResults(t, "SSH", errMsg)
}

// checkReconcilableResults is a shortcut for verifying results that should be reconcilable
func checkReconcilableResults(t *testing.T, key string, reconcilableError error) {
	if reconcilableError != nil {
		t.Errorf("%s values should be reconcilable. Received error: %v", key, reconcilableError)
	}
}

// checkIrreconcilableResults is a shortcut for verifing results that should be irreconcilable
func checkIrreconcilableResults(t *testing.T, key string, reconcilableError error) {
	if reconcilableError == nil {
		t.Errorf("Different %s values should not be reconcilable.", key)
	}

	t.Logf("Received error: %s", reconcilableError)
}
