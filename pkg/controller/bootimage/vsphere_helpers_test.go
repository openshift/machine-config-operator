package bootimage

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	osconfigv1 "github.com/openshift/api/config/v1"
)

// TestCreateNewVMTemplate_NoMatchingFailureDomain verifies that when a MachineSet's
// providerSpec.Workspace doesn't match any vCenter/failure domain in the Infrastructure object,
// createNewVMTemplate skips without error rather than degrading the CO. This covers topology-unaware
// clusters where machinesets span datastores not present in the Infrastructure failure domains.
// The function never reaches getClientsFromServerURL (no real vCenter connectivity needed).
func TestCreateNewVMTemplate_NoMatchingFailureDomain(t *testing.T) {
	providerSpec := &machinev1beta1.VSphereMachineProviderSpec{
		Workspace: &machinev1beta1.Workspace{
			Server:       "vcenter.example.com",
			Datacenter:   "dc1",
			Datastore:    "datastore1",
			ResourcePool: "/dc1/host/cluster1/Resources",
		},
	}

	infra := &osconfigv1.Infrastructure{
		Spec: osconfigv1.InfrastructureSpec{
			PlatformSpec: osconfigv1.PlatformSpec{
				VSphere: &osconfigv1.VSpherePlatformSpec{
					// Deliberately empty: no vCenters/failure domains for providerSpec.Workspace
					// to match against.
				},
			},
		},
	}

	resolvedName, patchRequired, reconcileSkipped, err := createNewVMTemplate(nil, providerSpec, infra, nil, nil, "x86_64", "9.6.20260210-0", nil)

	require.NoError(t, err)
	assert.Empty(t, resolvedName)
	assert.False(t, patchRequired)
	assert.True(t, reconcileSkipped)
}

// TestCreateNewVMTemplate_MatchingServerNoMatchingFD verifies that when the providerSpec server
// matches a vCenter entry but the workspace fields don't match any failure domain, we return
// reconcileSkipped=true without attempting vCenter authentication.
func TestCreateNewVMTemplate_MatchingServerNoMatchingFD(t *testing.T) {
	providerSpec := &machinev1beta1.VSphereMachineProviderSpec{
		Workspace: &machinev1beta1.Workspace{
			Server:       "vcenter.example.com",
			Datacenter:   "dc1",
			Datastore:    "unregistered-datastore",
			ResourcePool: "/dc1/host/cluster1/Resources",
		},
	}

	infra := &osconfigv1.Infrastructure{
		Spec: osconfigv1.InfrastructureSpec{
			PlatformSpec: osconfigv1.PlatformSpec{
				VSphere: &osconfigv1.VSpherePlatformSpec{
					VCenters: []osconfigv1.VSpherePlatformVCenterSpec{
						{Server: "vcenter.example.com"},
					},
					FailureDomains: []osconfigv1.VSpherePlatformFailureDomainSpec{
						{
							Server: "vcenter.example.com",
							Topology: osconfigv1.VSpherePlatformTopology{
								Datacenter:   "dc1",
								Datastore:    "registered-datastore", // different from providerSpec
								ResourcePool: "/dc1/host/cluster1/Resources",
							},
						},
					},
				},
			},
		},
	}

	// credsSc is nil — if getClientsFromServerURL were called it would panic.
	resolvedName, patchRequired, reconcileSkipped, err := createNewVMTemplate(nil, providerSpec, infra, nil, nil, "x86_64", "9.6.20260210-0", nil)

	require.NoError(t, err)
	assert.Empty(t, resolvedName)
	assert.False(t, patchRequired)
	assert.True(t, reconcileSkipped)
}

// TestFindMatchingFailureDomain verifies the failure domain search logic that replaced
// hasMatchingFailureDomain and the inner-loop matching in createNewVMTemplate.
func TestFindMatchingFailureDomain(t *testing.T) {
	providerSpec := &machinev1beta1.VSphereMachineProviderSpec{
		Workspace: &machinev1beta1.Workspace{
			Server:       "vcenter.example.com",
			Datacenter:   "dc1",
			Datastore:    "datastore1",
			ResourcePool: "/dc1/host/cluster1/Resources/pool1",
			VMGroup:      "",
		},
	}

	tests := []struct {
		name      string
		infra     *osconfigv1.Infrastructure
		wantFound bool
		wantName  string
	}{
		{
			name: "exact match",
			infra: &osconfigv1.Infrastructure{
				Spec: osconfigv1.InfrastructureSpec{
					PlatformSpec: osconfigv1.PlatformSpec{
						VSphere: &osconfigv1.VSpherePlatformSpec{
							FailureDomains: []osconfigv1.VSpherePlatformFailureDomainSpec{
								{
									Name:   "zone-a",
									Server: "vcenter.example.com",
									Topology: osconfigv1.VSpherePlatformTopology{
										Datacenter:   "dc1",
										Datastore:    "datastore1",
										ResourcePool: "/dc1/host/cluster1/Resources/pool1",
									},
								},
							},
						},
					},
				},
			},
			wantFound: true,
			wantName:  "zone-a",
		},
		{
			name: "datastore mismatch",
			infra: &osconfigv1.Infrastructure{
				Spec: osconfigv1.InfrastructureSpec{
					PlatformSpec: osconfigv1.PlatformSpec{
						VSphere: &osconfigv1.VSpherePlatformSpec{
							FailureDomains: []osconfigv1.VSpherePlatformFailureDomainSpec{
								{
									Name:   "zone-a",
									Server: "vcenter.example.com",
									Topology: osconfigv1.VSpherePlatformTopology{
										Datacenter:   "dc1",
										Datastore:    "different-datastore",
										ResourcePool: "/dc1/host/cluster1/Resources/pool1",
									},
								},
							},
						},
					},
				},
			},
			wantFound: false,
		},
		{
			name: "empty failure domains",
			infra: &osconfigv1.Infrastructure{
				Spec: osconfigv1.InfrastructureSpec{
					PlatformSpec: osconfigv1.PlatformSpec{
						VSphere: &osconfigv1.VSpherePlatformSpec{},
					},
				},
			},
			wantFound: false,
		},
		{
			name: "nil vsphere spec",
			infra: &osconfigv1.Infrastructure{
				Spec: osconfigv1.InfrastructureSpec{
					PlatformSpec: osconfigv1.PlatformSpec{},
				},
			},
			wantFound: false,
		},
		{
			name: "resource pool path normalization",
			infra: &osconfigv1.Infrastructure{
				Spec: osconfigv1.InfrastructureSpec{
					PlatformSpec: osconfigv1.PlatformSpec{
						VSphere: &osconfigv1.VSpherePlatformSpec{
							FailureDomains: []osconfigv1.VSpherePlatformFailureDomainSpec{
								{
									Name:   "zone-a",
									Server: "vcenter.example.com",
									Topology: osconfigv1.VSpherePlatformTopology{
										Datacenter:   "dc1",
										Datastore:    "datastore1",
										ResourcePool: "/dc1/host/cluster1/Resources/pool1/",
									},
								},
							},
						},
					},
				},
			},
			wantFound: true,
			wantName:  "zone-a",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fd, found := findMatchingFailureDomain(providerSpec, tt.infra)
			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.Equal(t, tt.wantName, fd.Name)
			}
		})
	}
}

func TestComputeClusterFromResourcePool(t *testing.T) {
	tests := []struct {
		name    string
		rpPath  string
		want    string
		wantErr bool
	}{
		{
			name:   "default resource pool",
			rpPath: "/dc1/host/cluster1/Resources",
			want:   "/dc1/host/cluster1",
		},
		{
			name:   "named resource pool",
			rpPath: "/dc1/host/cluster1/Resources/pool1",
			want:   "/dc1/host/cluster1",
		},
		{
			name:   "nested resource pool",
			rpPath: "/dc1/host/cluster1/Resources/pool1/subpool",
			want:   "/dc1/host/cluster1",
		},
		{
			name:   "trailing slash cleaned",
			rpPath: "/dc1/host/cluster1/Resources/",
			want:   "/dc1/host/cluster1",
		},
		{
			name:   "cluster name starts with Resources",
			rpPath: "/dc1/host/Resources-cluster/Resources/pool1",
			want:   "/dc1/host/Resources-cluster",
		},
		{
			name:    "no Resources segment",
			rpPath:  "/dc1/host/cluster1",
			wantErr: true,
		},
		{
			name:    "empty path",
			rpPath:  "",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := computeClusterFromResourcePool(tt.rpPath)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestBuildSyntheticFailureDomain(t *testing.T) {
	tests := []struct {
		name         string
		providerSpec *machinev1beta1.VSphereMachineProviderSpec
		wantErr      bool
		wantCluster  string
		wantNetwork  string
	}{
		{
			name: "valid providerSpec",
			providerSpec: &machinev1beta1.VSphereMachineProviderSpec{
				Workspace: &machinev1beta1.Workspace{
					Server:       "vcenter.example.com",
					Datacenter:   "dc1",
					Datastore:    "datastore1",
					ResourcePool: "/dc1/host/cluster1/Resources/pool1",
				},
				Network: machinev1beta1.NetworkSpec{
					Devices: []machinev1beta1.NetworkDeviceSpec{
						{NetworkName: "VM Network"},
					},
				},
			},
			wantCluster: "/dc1/host/cluster1",
			wantNetwork: "VM Network",
		},
		{
			name: "no resource pool",
			providerSpec: &machinev1beta1.VSphereMachineProviderSpec{
				Workspace: &machinev1beta1.Workspace{
					Server:     "vcenter.example.com",
					Datacenter: "dc1",
				},
				Network: machinev1beta1.NetworkSpec{
					Devices: []machinev1beta1.NetworkDeviceSpec{
						{NetworkName: "VM Network"},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "no network devices",
			providerSpec: &machinev1beta1.VSphereMachineProviderSpec{
				Workspace: &machinev1beta1.Workspace{
					Server:       "vcenter.example.com",
					Datacenter:   "dc1",
					ResourcePool: "/dc1/host/cluster1/Resources",
				},
			},
			wantErr: true,
		},
		{
			name: "empty network name",
			providerSpec: &machinev1beta1.VSphereMachineProviderSpec{
				Workspace: &machinev1beta1.Workspace{
					Server:       "vcenter.example.com",
					Datacenter:   "dc1",
					ResourcePool: "/dc1/host/cluster1/Resources",
				},
				Network: machinev1beta1.NetworkSpec{
					Devices: []machinev1beta1.NetworkDeviceSpec{
						{NetworkName: ""},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fd, err := buildSyntheticFailureDomain(tt.providerSpec)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "default", fd.Name)
			assert.Equal(t, tt.providerSpec.Workspace.Server, fd.Server)
			assert.Equal(t, tt.providerSpec.Workspace.Datacenter, fd.Topology.Datacenter)
			assert.Equal(t, tt.wantCluster, fd.Topology.ComputeCluster)
			require.Len(t, fd.Topology.Networks, 1)
			assert.Equal(t, tt.wantNetwork, fd.Topology.Networks[0])
			assert.Equal(t, tt.providerSpec.Workspace.Datastore, fd.Topology.Datastore)
			assert.Equal(t, tt.providerSpec.Workspace.ResourcePool, fd.Topology.ResourcePool)
		})
	}
}

func newTestVM(inventoryPath string) *object.VirtualMachine {
	vm := object.NewVirtualMachine(nil, types.ManagedObjectReference{})
	vm.InventoryPath = inventoryPath
	return vm
}

func newTestFolder(inventoryPath string) *object.Folder {
	folder := object.NewFolder(nil, types.ManagedObjectReference{})
	folder.InventoryPath = inventoryPath
	return folder
}

// TestIsInFolder verifies the folder-scoping check used to distinguish MCO-managed template VMs
// from customer-managed VMs that merely share a name. govmomi's finder searches by name across the
// entire vCenter inventory, so a name match alone doesn't guarantee the VM lives where MCO expects
// (providerSpec.Workspace.Folder) — only a direct child of that folder counts as MCO-owned.
func TestIsInFolder(t *testing.T) {
	workspaceFolder := newTestFolder("/dc1/vm/openshift4-folder")

	tests := []struct {
		name   string
		vm     *object.VirtualMachine
		folder *object.Folder
		want   bool
	}{
		{
			name:   "direct child of workspace folder",
			vm:     newTestVM("/dc1/vm/openshift4-folder/infra-rhcos-fd1"),
			folder: workspaceFolder,
			want:   true,
		},
		{
			name:   "sibling folder",
			vm:     newTestVM("/dc1/vm/customer-folder/infra-rhcos-fd1"),
			folder: workspaceFolder,
			want:   false,
		},
		{
			name:   "directly under the datacenter's default vm folder",
			vm:     newTestVM("/dc1/vm/infra-rhcos-fd1"),
			folder: workspaceFolder,
			want:   false,
		},
		{
			name:   "nested subfolder beneath the workspace folder",
			vm:     newTestVM("/dc1/vm/openshift4-folder/nested/infra-rhcos-fd1"),
			folder: workspaceFolder,
			want:   false,
		},
		{
			name:   "nil folder (workspace folder unresolved) trusts the match",
			vm:     newTestVM("/dc1/vm/customer-folder/infra-rhcos-fd1"),
			folder: nil,
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isInFolder(tt.vm, tt.folder))
		})
	}
}

// TestTemplateSearchPath verifies the folder-scoped path used to disambiguate templates that share a
// name across folders (OCPBUGS-105426): a bare-name finder.VirtualMachine search matches anywhere in
// vCenter and errors out with "resolves to multiple vms" if two same-named templates exist in different
// folders, even when one of them unambiguously lives in the workspace folder MCO manages.
func TestTemplateSearchPath(t *testing.T) {
	tests := []struct {
		name   string
		folder string
		vmName string
		want   string
	}{
		{
			name:   "scopes to the workspace folder",
			folder: "/dc1/vm/openshift4-folder",
			vmName: "rhcos-template",
			want:   "/dc1/vm/openshift4-folder/rhcos-template",
		},
		{
			name:   "no folder configured stays unscoped",
			folder: "",
			vmName: "rhcos-template",
			want:   "rhcos-template",
		},
		{
			name:   "template already an absolute inventory path stays unscoped",
			folder: "/dc1/vm/openshift4-folder",
			vmName: "/dc1/vm/customer-folder/rhcos-template",
			want:   "/dc1/vm/customer-folder/rhcos-template",
		},
		{
			name:   "trailing slash on folder does not produce a double slash",
			folder: "/dc1/vm/openshift4-folder/",
			vmName: "rhcos-template",
			want:   "/dc1/vm/openshift4-folder/rhcos-template",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, templateSearchPath(tt.folder, tt.vmName))
		})
	}
}

const testClusterPath = "/dc1/host/cluster1"

func testMoRef(kind, value string) types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: kind, Value: value}
}

func testDVPGRef(value string) types.ManagedObjectReference {
	return testMoRef("DistributedVirtualPortgroup", value)
}

func newTestDVPG(value string) object.NetworkReference {
	return object.NewDistributedVirtualPortgroup(nil, testDVPGRef(value))
}

func newTestStandardNetwork(value string) object.NetworkReference {
	return object.NewNetwork(nil, testMoRef("Network", value))
}

func newTestOpaqueNetwork(value string) object.NetworkReference {
	return object.NewOpaqueNetwork(nil, testMoRef("OpaqueNetwork", value))
}

func newTestDVS(value string) object.NetworkReference {
	return object.NewDistributedVirtualSwitch(nil, testMoRef("VmwareDistributedVirtualSwitch", value))
}

// newTestDVPGs returns one distributed port group per managed object ID.
func newTestDVPGs(values ...string) []object.NetworkReference {
	networks := make([]object.NetworkReference, 0, len(values))
	for _, v := range values {
		networks = append(networks, newTestDVPG(v))
	}
	return networks
}

// fakeNetworkLister fakes *find.Finder and records the requested path.
type fakeNetworkLister struct {
	networks []object.NetworkReference
	err      error
	gotPath  string
}

func (f *fakeNetworkLister) NetworkList(_ context.Context, path string) ([]object.NetworkReference, error) {
	f.gotPath = path
	return f.networks, f.err
}

// TestResolveFailureDomainNetwork covers OCPBUGS-160873: same-name NSX port groups resolve to the one
// attached to the compute cluster.
func TestResolveFailureDomainNetwork(t *testing.T) {
	errClusterRead := errors.New("property collector unavailable")

	tests := []struct {
		name             string
		network          string
		listed           []object.NetworkReference
		listErr          error
		clusterNetworks  []types.ManagedObjectReference
		clusterErr       error
		wantRef          types.ManagedObjectReference
		wantErrIs        error
		wantNotFound     bool
		wantErrContains  []string
		wantClusterCalls int
	}{
		{
			name:             "unique name is returned without reading the cluster networks",
			network:          "VM Network",
			listed:           newTestDVPGs("dvportgroup-1"),
			wantRef:          testDVPGRef("dvportgroup-1"),
			wantClusterCalls: 0,
		},
		{
			name:             "absolute inventory path is passed to govmomi unchanged",
			network:          "/dc1/network/NSX_SEG",
			listed:           newTestDVPGs("dvportgroup-42"),
			wantRef:          testDVPGRef("dvportgroup-42"),
			wantClusterCalls: 0,
		},
		{
			name:             "managed object ID is passed to govmomi unchanged",
			network:          "dvportgroup-42",
			listed:           newTestDVPGs("dvportgroup-42"),
			wantRef:          testDVPGRef("dvportgroup-42"),
			wantClusterCalls: 0,
		},
		{
			name:             "not found error from govmomi is returned unwrapped",
			network:          "missing",
			listErr:          &find.NotFoundError{},
			wantNotFound:     true,
			wantClusterCalls: 0,
		},
		{
			name:             "other lister errors are returned unwrapped",
			network:          "VM Network",
			listErr:          errors.New("boom"),
			wantClusterCalls: 0,
		},
		{
			name:    "reported NSX layout selects the port group attached to the compute cluster",
			network: "NSX_KUBERNETES_IKSSBX",
			// Port groups from the bug report; only dvportgroup-4489147 is attached to the cluster.
			listed: newTestDVPGs("dvportgroup-4489147", "dvportgroup-4489149", "dvportgroup-4489150",
				"dvportgroup-4489151", "dvportgroup-4489153", "dvportgroup-4489154"),
			clusterNetworks: []types.ManagedObjectReference{
				testMoRef("Network", "network-1"),
				testDVPGRef("dvportgroup-9"),
				testDVPGRef("dvportgroup-4489147"),
			},
			wantRef:          testDVPGRef("dvportgroup-4489147"),
			wantClusterCalls: 1,
		},
		{
			name:             "no candidate attached to the compute cluster fails and lists the candidates",
			network:          "NSX_SEG",
			listed:           newTestDVPGs("dvportgroup-1", "dvportgroup-2", "dvportgroup-3"),
			clusterNetworks:  []types.ManagedObjectReference{testDVPGRef("dvportgroup-9")},
			wantErrContains:  []string{"path 'NSX_SEG' resolves to multiple networks", "(dvportgroup-1, dvportgroup-2, dvportgroup-3)", "none is attached", testClusterPath},
			wantClusterCalls: 1,
		},
		{
			name:             "more than one candidate attached to the compute cluster fails",
			network:          "NSX_SEG",
			listed:           newTestDVPGs("dvportgroup-1", "dvportgroup-2", "dvportgroup-3"),
			clusterNetworks:  []types.ManagedObjectReference{testDVPGRef("dvportgroup-1"), testDVPGRef("dvportgroup-2")},
			wantErrContains:  []string{"path 'NSX_SEG' resolves to multiple networks", "2 are attached", testClusterPath, "(dvportgroup-1, dvportgroup-2)", "cannot choose one"},
			wantClusterCalls: 1,
		},
		{
			name:             "failure to read the cluster networks is wrapped",
			network:          "NSX_SEG",
			listed:           newTestDVPGs("dvportgroup-1", "dvportgroup-2"),
			clusterErr:       errClusterRead,
			wantErrIs:        errClusterRead,
			wantErrContains:  []string{"path 'NSX_SEG' resolves to multiple networks: property collector unavailable"},
			wantClusterCalls: 1,
		},
		{
			name:             "distributed switch sharing the name is skipped because it is not a cluster network",
			network:          "shared-name",
			listed:           []object.NetworkReference{newTestDVS("dvs-1"), newTestDVPG("dvportgroup-2")},
			clusterNetworks:  []types.ManagedObjectReference{testDVPGRef("dvportgroup-2")},
			wantRef:          testDVPGRef("dvportgroup-2"),
			wantClusterCalls: 1,
		},
		{
			name:             "standard port group attached to the cluster wins over a same-name distributed port group",
			network:          "shared-name",
			listed:           []object.NetworkReference{newTestStandardNetwork("network-5"), newTestDVPG("dvportgroup-6")},
			clusterNetworks:  []types.ManagedObjectReference{testMoRef("Network", "network-5")},
			wantRef:          testMoRef("Network", "network-5"),
			wantClusterCalls: 1,
		},
		{
			name:             "opaque network attached to the cluster is selected",
			network:          "shared-name",
			listed:           []object.NetworkReference{newTestOpaqueNetwork("network-o-1"), newTestDVPG("dvportgroup-7")},
			clusterNetworks:  []types.ManagedObjectReference{testMoRef("OpaqueNetwork", "network-o-1")},
			wantRef:          testMoRef("OpaqueNetwork", "network-o-1"),
			wantClusterCalls: 1,
		},
		{
			name:             "managed object type must match, not only the value",
			network:          "NSX_SEG",
			listed:           newTestDVPGs("x-1", "x-2"),
			clusterNetworks:  []types.ManagedObjectReference{testMoRef("Network", "x-1")},
			wantErrContains:  []string{"none is attached"},
			wantClusterCalls: 1,
		},
		{
			name:             "empty result without an error does not panic",
			network:          "NSX_SEG",
			listed:           []object.NetworkReference{},
			wantErrContains:  []string{"network 'NSX_SEG' not found"},
			wantClusterCalls: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lister := &fakeNetworkLister{networks: tt.listed, err: tt.listErr}
			clusterCalls := 0
			getClusterNetworks := func(context.Context) ([]types.ManagedObjectReference, error) {
				clusterCalls++
				return tt.clusterNetworks, tt.clusterErr
			}

			got, err := resolveFailureDomainNetwork(context.Background(), lister, getClusterNetworks, testClusterPath, tt.network)

			assert.Equal(t, tt.network, lister.gotPath, "network string must reach govmomi unchanged")
			assert.Equal(t, tt.wantClusterCalls, clusterCalls)

			if tt.wantRef != (types.ManagedObjectReference{}) {
				require.NoError(t, err)
				require.NotNil(t, got)
				assert.Equal(t, tt.wantRef, got.Reference())
				return
			}

			require.Error(t, err)
			assert.Nil(t, got)
			if tt.listErr != nil {
				assert.Same(t, tt.listErr, err, "lister errors must be returned unwrapped")
			}
			if tt.wantNotFound {
				var notFound *find.NotFoundError
				assert.ErrorAs(t, err, &notFound)
			}
			if tt.wantErrIs != nil {
				assert.ErrorIs(t, err, tt.wantErrIs)
			}
			for _, s := range tt.wantErrContains {
				assert.Contains(t, err.Error(), s)
			}
		})
	}
}

func TestFilterNetworksAttachedToCluster(t *testing.T) {
	tests := []struct {
		name            string
		candidates      []object.NetworkReference
		clusterNetworks []types.ManagedObjectReference
		want            []string
	}{
		{
			name:            "no candidates",
			candidates:      nil,
			clusterNetworks: []types.ManagedObjectReference{testDVPGRef("dvportgroup-1")},
			want:            []string{},
		},
		{
			name:            "no cluster networks",
			candidates:      newTestDVPGs("dvportgroup-1"),
			clusterNetworks: nil,
			want:            []string{},
		},
		{
			name:            "candidate order is preserved",
			candidates:      newTestDVPGs("dvportgroup-3", "dvportgroup-1", "dvportgroup-2"),
			clusterNetworks: []types.ManagedObjectReference{testDVPGRef("dvportgroup-1"), testDVPGRef("dvportgroup-3")},
			want:            []string{"dvportgroup-3", "dvportgroup-1"},
		},
		{
			name:       "server GUID is ignored when matching",
			candidates: newTestDVPGs("dvportgroup-1"),
			clusterNetworks: []types.ManagedObjectReference{
				{Type: "DistributedVirtualPortgroup", Value: "dvportgroup-1", ServerGUID: "6f6a4b0c-0000-0000-0000-000000000000"},
			},
			want: []string{"dvportgroup-1"},
		},
		{
			name:            "same value with a different type does not match",
			candidates:      newTestDVPGs("x-1"),
			clusterNetworks: []types.ManagedObjectReference{testMoRef("Network", "x-1")},
			want:            []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterNetworksAttachedToCluster(tt.candidates, tt.clusterNetworks)
			assert.Equal(t, tt.want, networkRefValues(got))
		})
	}
}

// fakeClusterNetworkRoundTripper answers the property collector call made by clusterNetworkRefs.
type fakeClusterNetworkRoundTripper struct {
	networks   []types.ManagedObjectReference
	err        error
	gotObj     types.ManagedObjectReference
	gotPathSet []string
}

func (f *fakeClusterNetworkRoundTripper) RoundTrip(_ context.Context, req, res soap.HasFault) error {
	if f.err != nil {
		return f.err
	}
	reqBody, ok := req.(*methods.RetrievePropertiesExBody)
	if !ok {
		return fmt.Errorf("unexpected request %T", req)
	}
	spec := reqBody.Req.SpecSet[0]
	f.gotObj = spec.ObjectSet[0].Obj
	f.gotPathSet = spec.PropSet[0].PathSet
	res.(*methods.RetrievePropertiesExBody).Res = &types.RetrievePropertiesExResponse{
		Returnval: &types.RetrieveResult{
			Objects: []types.ObjectContent{{
				Obj: f.gotObj,
				PropSet: []types.DynamicProperty{{
					Name: "network",
					Val:  types.ArrayOfManagedObjectReference{ManagedObjectReference: f.networks},
				}},
			}},
		},
	}
	return nil
}

// TestClusterNetworkRefs checks that clusterNetworkRefs reads the cluster's network property.
func TestClusterNetworkRefs(t *testing.T) {
	clusterRef := testMoRef("ClusterComputeResource", "domain-c1")
	newCluster := func(rt soap.RoundTripper) *object.ClusterComputeResource {
		cluster := object.NewClusterComputeResource(&vim25.Client{RoundTripper: rt}, clusterRef)
		cluster.InventoryPath = testClusterPath
		return cluster
	}

	t.Run("returns the cluster's network property", func(t *testing.T) {
		attached := []types.ManagedObjectReference{testDVPGRef("dvportgroup-4489147"), testMoRef("Network", "network-1")}
		rt := &fakeClusterNetworkRoundTripper{networks: attached}

		got, err := clusterNetworkRefs(context.Background(), newCluster(rt))

		require.NoError(t, err)
		assert.Equal(t, attached, got)
		assert.Equal(t, clusterRef, rt.gotObj)
		assert.Equal(t, []string{"network"}, rt.gotPathSet)
	})

	t.Run("property collector errors are wrapped with the cluster path", func(t *testing.T) {
		errCollector := errors.New("session expired")
		rt := &fakeClusterNetworkRoundTripper{err: errCollector}

		got, err := clusterNetworkRefs(context.Background(), newCluster(rt))

		require.Error(t, err)
		assert.Nil(t, got)
		assert.ErrorIs(t, err, errCollector)
		assert.Contains(t, err.Error(), testClusterPath)
	})
}

// TestIsNetworkAvailable pins current behavior: a standard port group must be on the host, while
// distributed and opaque networks are always treated as available.
func TestIsNetworkAvailable(t *testing.T) {
	hostNetworks := []types.ManagedObjectReference{
		testMoRef("Network", "network-1"),
		testDVPGRef("dvportgroup-1"),
	}

	tests := []struct {
		name    string
		network object.NetworkReference
		want    bool
	}{
		{
			name:    "standard port group present on the host",
			network: newTestStandardNetwork("network-1"),
			want:    true,
		},
		{
			name:    "standard port group missing from the host",
			network: newTestStandardNetwork("network-2"),
			want:    false,
		},
		{
			name:    "distributed port group is treated as available",
			network: newTestDVPG("dvportgroup-2"),
			want:    true,
		},
		{
			name:    "opaque network is treated as available",
			network: newTestOpaqueNetwork("network-o-1"),
			want:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isNetworkAvailable(tt.network, hostNetworks))
		})
	}
}
