package extended

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"
	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	"github.com/openshift/machine-config-operator/test/extended-priv/util/architecture"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	e2e "k8s.io/kubernetes/test/e2e/framework"
)

const mapiBaseErrorMessageTemplate = `1 Degraded MAPI MachineSets | 0 Degraded ControlPlaneMachineSets | 0 Degraded CAPI MachineSets | 0 CAPI MachineDeployments | Error(s):` +
	` error syncing MAPI MachineSet %s:`

const mapiReconcileErrorMessageTemplate = mapiBaseErrorMessageTemplate + ` failed to reconcile machineset %s, err:`

const capiBaseErrorMessageTemplate = `0 Degraded MAPI MachineSets | 0 Degraded ControlPlaneMachineSets | 1 Degraded CAPI MachineSets | 0 Degraded CAPI MachineDeployments | Error(s):` +
	` error syncing CAPI MachineSet %s: failed to reconcile machineset %s, err:`

func getBaseErrorMessageTemplate(ms ManagedMachineResource) string {
	if ms.GetAPIGroup() == CAPIApiGroup {
		return capiBaseErrorMessageTemplate
	}
	return mapiBaseErrorMessageTemplate
}

// backdatedImageRunID is generated once per test binary process, so every vSphere backdated
// template this run uploads gets a name unique to that run. Without it, every run uploads under
// the exact same literal name regardless of which failure domain/folder it lands in — so a leftover
// template from an earlier (or crashed, uncleaned-up) run collides with the current run's upload,
// which is what caused both the MCO-side "resolves to multiple vms" bug and the machine-api-provider-
// vsphere actuator's own "multiple templates found" clone-time failure.
var backdatedImageRunID = strings.ReplaceAll(uuid.NewString(), "-", "")[:8]

var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/longduration][Serial][Disruptive] MCO Bootimages", func() {
	defer g.GinkgoRecover()

	var (
		oc = exutil.NewCLI("mco-bootimages", exutil.KubeConfigPath())
		// worker MachineConfigPool
		wMcp                 *MachineConfigPool
		machineConfiguration *MachineConfiguration
	)

	g.JustBeforeEach(func() {
		SkipTestIfWorkersCannotBeScaled(oc.AsAdmin(), MAPI)
		// Bootimages Update functionality is only available in GCP, AWS, vSphere and Azure
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform, VspherePlatform, AzurePlatform)
		// Registered before any other cleanup so that, cleanups being LIFO, it runs last:
		// the CAPI template cleanup must happen after the machineset and MachineConfiguration
		// restorations
		g.DeferCleanup(DeleteCAPIManagedTemplates, oc)
		// The tests only manage rhel-9 machinesets, so relabel any rhel-10 ones as rhel-9
		// for the duration of the test
		relabelRhel10MachineSetsAsRhel9(oc)
		wMcp = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
		PreChecks(oc)

		// Disable skew to avoid collisions
		exutil.By("Disabling skew functionality")
		initialMachineConfiguration := machineConfiguration.GetSpecOrFail()
		DisableSkew(machineConfiguration)

		g.DeferCleanup(func() {
			exutil.By("Restoring initial MachineConfiguration spec")
			o.Expect(machineConfiguration.SetSpec(initialMachineConfiguration)).To(o.Succeed(), "Error restoring initial MachineConfiguration spec")
			logger.Infof("OK!\n")
		})
		logger.Infof("OK!\n")

	})

	g.It("[PolarionID:81403][OTP] In BootImages Machineset should update by default", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {

		// Not supported in Vsphere
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform, VspherePlatform, AzurePlatform)

		var (
			duplicatedMachinesetName = fmt.Sprintf("cloned-tc-%s", GetCurrentTestPolarionIDNumber())
			firstMachineSet          = OrFail(GetValidManagedMachineResource(oc))
			backdatedImageName       = getBackdatedBootImage(oc.AsAdmin(), firstMachineSet)
			fakeImageNameNoUpdate    = getFakeNoUpdateBootImage(oc.AsAdmin(), "81403")
		)

		exutil.By("Duplicate machineset for testing")
		machineSet, dErr := firstMachineSet.Duplicate(duplicatedMachinesetName)
		o.Expect(dErr).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
		defer machineSet.Delete()
		logger.Infof("OK!\n")

		exutil.By("Patch coreos boot image in MachineSet")
		o.Expect(machineSet.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(),
			"Error patching the value of the coreos boot image in %s", machineSet)
		logger.Infof("OK!\n")

		exutil.By("Check that the MachineSet is updated by MCO by default")
		CheckCurrentOSImageIsUpdated(machineSet, backdatedImageName)
		logger.Infof("OK!\n")

		// For none - mode i.e opt-out MachineSet are not updated with original value if we try to set with any fake value
		exutil.By("Opt-out boot images update")
		o.Expect(
			machineConfiguration.SetNoneManagedBootImagesConfig(MachineSetResource),
		).To(o.Succeed(), "Error configuring None managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Patch coreos boot image in MachineSet")
		o.Expect(machineSet.SetCoreOsBootImage(fakeImageNameNoUpdate)).To(o.Succeed(),
			"Error patching the value of the coreos boot image in %s", machineSet)
		logger.Infof("OK!\n")

		exutil.By("Check that the MachineSet is not updated by MCO in opt-out")
		CheckCurrentOSImageIsNotUpdated(machineSet, fakeImageNameNoUpdate)
		logger.Infof("OK!\n")

		exutil.By("Opt-in boot images update")
		o.Expect(
			machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, firstMachineSet.GetAPIGroup(), "", ""),
		).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		// vSphere updates templates in-place (same name, new content), so the vSphere template behind
		// backdatedImageName was likely already reconciled to the current release by the first update
		// above. Re-upload it so this second use is genuinely backdated again, or MCO will see an
		// already-current template and never trigger the update this check expects.
		if exutil.CheckPlatform(oc) == VspherePlatform {
			exutil.By("Re-upload the backdated vSphere template so it is genuinely backdated again")
			vsInfo, vsErr := machineSet.GetVSphereConnectionInfo()
			o.Expect(vsErr).NotTo(o.HaveOccurred(), "Error getting the vSphere connection info for %s", machineSet)
			folder, fErr := machineSet.GetWorkspaceFolder()
			o.Expect(fErr).NotTo(o.HaveOccurred(), "Error getting the workspace folder for %s", machineSet)
			o.Expect(exutil.DeleteVsphereTemplate(backdatedImageName, folder, vsInfo)).To(o.Succeed(),
				"Error deleting the already-updated vSphere template %s", backdatedImageName)
			backdatedImageName = getBackdatedBootImage(oc.AsAdmin(), machineSet)
			logger.Infof("OK!\n")
		}

		exutil.By("Patch coreos boot image in MachineSet")
		o.Expect(machineSet.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(),
			"Error patching the value of the coreos boot image in %s", machineSet)
		logger.Infof("OK!\n")

		exutil.By("Check that the MachineSet is updated by MCO for opt-in")
		CheckCurrentOSImageIsUpdated(machineSet, backdatedImageName)
		logger.Infof("OK!\n")

	})

	g.It("[PolarionID:74240][OTP] ManagedBootImages. Restore All MachineSet images", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		testManagedBootImagesRestoreAll(oc, MAPI)
	})

	g.It("[PolarionID:74239][OTP] ManagedBootImages. Restore Partial MachineSet images", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		testManagedBootImagesRestorePartial(oc, MAPI)
	})

	g.It("[PolarionID:74751][OTP] ManagedBootImages. Fix errors", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		testManagedBootImagesFixErrors(oc, MAPI)
	})

	g.It("[PolarionID:80436][OTP] Bootimage secret doesn't exist error upgrading stub ignition to spec 3", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		var (
			clonedMSName     = fmt.Sprintf("cloned-tc-%s-copy", GetCurrentTestPolarionIDNumber())
			clonedSecretName = fmt.Sprintf("cloned-user-data-%s-copy", GetCurrentTestPolarionIDNumber())
			// We make the the regexp end in a "$" to make sure that no more versions than the expected ones are present
			expectedFailedMessageRegexp = regexp.QuoteMeta(fmt.Sprintf(mapiReconcileErrorMessageTemplate+
				` error grabbing user data secret referenced in machineset: secrets "%s" not found`, clonedMSName, clonedMSName, clonedSecretName)) + "$"
		)

		testUserDataUpdateFailure(oc, clonedMSName, clonedSecretName, expectedFailedMessageRegexp, nil)

	})

	g.It("[PolarionID:80435][OTP] Bootimage no json data error upgrading stub ignition to spec 3", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		var (
			clonedMSName     = fmt.Sprintf("cloned-tc-%s-copy", GetCurrentTestPolarionIDNumber())
			clonedSecretName = fmt.Sprintf("cloned-user-data-%s-copy", GetCurrentTestPolarionIDNumber())
			// We make the the regexp end in a "$" to make sure that no more versions than the expected ones are present
			expectedFailedMessageRegexp = regexp.QuoteMeta(fmt.Sprintf(mapiReconcileErrorMessageTemplate+
				" failed to unmarshal decoded user-data to json (secret %s): invalid character 'h' in literal true (expecting 'r')t", clonedMSName, clonedMSName, clonedSecretName)) + "$"
		)

		setNotJSONUserData := func(_ string) (string, error) {
			logger.Infof("Setting a wrong not-json ignition data in the user-data secret")
			return "this is not json {data}", nil
		}

		testUserDataUpdateFailure(oc, clonedMSName, clonedSecretName, expectedFailedMessageRegexp, setNotJSONUserData)
	})

	g.It("[PolarionID:80434][OTP] Bootimage wrong version error upgrading stub ignition to spec 3", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		var (
			wrongIgnitionVersion = "1.2.0"
			clonedMSName         = fmt.Sprintf("cloned-tc-%s-copy", GetCurrentTestPolarionIDNumber())
			clonedSecretName     = fmt.Sprintf("cloned-user-data-%s-copy", GetCurrentTestPolarionIDNumber())
			// The supported spec versions come from a test-only helper that does not use MCO code, so that the MCO
			// is checked against an independent expectation.
			supportedVersions = strings.Join(exutil.GetSupportedIgnitionSpecVersions(), ",")
			// We make the the regexp end in a "$" to make sure that no more versions than the expected ones are present
			expectedFailedMessageRegexp = regexp.QuoteMeta(fmt.Sprintf(mapiReconcileErrorMessageTemplate+
				" converting ignition stub failed: failed to parse Ignition config: parsing Ignition config failed:"+
				" unknown version. Supported spec versions: %s", clonedMSName, clonedMSName, supportedVersions)) + "$"
		)

		setWrongIgnitionVersion := func(userData string) (string, error) {
			logger.Infof("Setting a wrong ignition version in the user-data secret")
			userDataV2, err := ConvertUserDataIgnition3ToIgnition2(userData)
			if err != nil {
				logger.Errorf("Error converting the userData info to ignition V2")
				return "", err
			}
			userDataV2, err = sjson.Set(userDataV2, "ignition.version", wrongIgnitionVersion)
			if err != nil {
				logger.Errorf("Error setting the new ignition version")
				return "", err
			}
			return userDataV2, nil
		}

		testUserDataUpdateFailure(oc, clonedMSName, clonedSecretName, expectedFailedMessageRegexp, setWrongIgnitionVersion)
	})

	g.It("[PolarionID:81395][OTP] Verify in boot-image by default update is opt-in", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {

		// Not supported in Vsphere
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform, VspherePlatform, AzurePlatform)

		testVerifyDefaultBootImageUpdateOptIn(oc, MAPI)
	})

	g.It("[PolarionID:80437][OTP] Bootimage upgrade stub ignition to spec 3", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {

		var (
			clonedMSName     = fmt.Sprintf("cloned-tc-%s-copy", GetCurrentTestPolarionIDNumber())
			clonedSecretName = fmt.Sprintf("cloned-user-data-%s-copy", GetCurrentTestPolarionIDNumber())

			machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
			machineSet           = OrFail(GetValidManagedMachineResource(oc))
			backdatedImageName   = getBackdatedBootImage(oc.AsAdmin(), machineSet)
			labelName            = "test"
			labelValue           = "update"
			initialNodeCount     = len(wMcp.GetNodesOrFail())

			userDataJSONVersionPath = `ignition.version`
		)

		exutil.By("Opt-in boot images update")

		o.Expect(
			machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, labelValue),
		).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Clone the first machineset")
		clonedMS, err := machineSet.Duplicate(clonedMSName)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
		defer clonedMS.Delete()
		logger.Infof("OK!\n")

		exutil.By("Set a 2.2.0 user-data secet in the new machine config")
		logger.Infof("Duplicating the user-data secret")
		managedSecret, err := clonedMS.GetManagedUserDataSecret()
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting user-data secret from %s", clonedMS)

		userDataModifyFunc := func(userData string) (string, error) { return convertUserDataToNewVersion(userData, "2.2.0") }
		clonedSecret, err := managedSecret.Duplicate(clonedSecretName, userDataModifyFunc)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s with a wrong ignition V2 version", managedSecret.GetName())
		defer clonedSecret.Delete()
		logger.Infof("OK!\n")

		logger.Infof("Configuring the cloned machineset to use the new user-data secret")
		o.Expect(clonedMS.SetUserDataSecret(clonedSecretName)).To(o.Succeed(),
			"Error patching MachineSet %s to use the new secret %s", clonedMS.GetName(), clonedSecretName)
		logger.Infof("OK!\n")

		exutil.By("Set a wrong boot image in the cloned image. Not Marketplace image. Updateable")
		o.Expect(clonedMS.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(), "Error setting a fake boot image in %s", clonedMS)
		logger.Infof("OK!\n")

		exutil.By("Label the cloned machineset so that its boot image is updated by MCO")
		o.Expect(clonedMS.AddLabel(labelName, labelValue)).To(o.Succeed(),
			"Error labeling %s", clonedMS)
		logger.Infof("OK!\n")

		exutil.By("Check that the cloned user-data secret is updated to the latest ignintion version")
		// We wait 15 minutes because in vsphere platforms we need to give time to MCO so that it can upload the ova file to cloud
		o.Eventually(clonedSecret.GetUserData, "15m", "15s").Should(
			HavePathWithValue(userDataJSONVersionPath, o.Equal(IgnitionDefaultVersion)),
			"The user-data secret was not updated to the latest ignition version")

		logger.Infof("OK!\n")

		exutil.By("Check that the boot image was updated with the right version")
		CheckCurrentOSImageIsUpdated(clonedMS, backdatedImageName)
		logger.Infof("OK!\n")

		exutil.By("Scale up the updated machineset to make sure that they are working fine")
		logger.Infof("Scaling up machineset %s", clonedMS.GetName())
		defer SafeCleanup(func() {
			o.Expect(clonedMS.ScaleTo(0)).To(o.Succeed(),
				"Error scaling down MachineSet %s", clonedMS.GetName())
			o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
				"MCP counts did not settle after scale-down.\n%s", wMcp.PrettyString())
		})
		o.Expect(clonedMS.ScaleTo(1)).To(o.Succeed(),
			"Error scaling up MachineSet %s", clonedMS.GetName())
		logger.Infof("Waiting %s machineset for being ready", clonedMS)
		o.Eventually(clonedMS.GetIsReady, "20m", "2m").Should(o.BeTrue(), "MachineSet %s is not ready", clonedMS.GetName())
		// When the node is created it is still executing rpm-ostree commands before joining
		// If we delete the node (scale to 0) before MCO has fully finished its job, it can degrade the MCP
		// Hence, we wait for nodes to be updated before reverting to the initial state
		o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
			"MCP counts did not settle after scale-up.\n%s", wMcp.PrettyString())
		o.Eventually(clonedMS.AllNodesUpdated, "10m", "30s").Should(o.BeTrue(), "Machineset's nodes were never updated")
		logger.Infof("OK!\n")
	})

	g.It("[PolarionID:82747][OTP] Correctly handle marketplace bootimages", g.Label("Platform:aws", "Platform:gce"), func() {
		// There is no marketplace exemption for Vsphere, we skip the test case
		// After talking with devs this test case doesn't make sense in Azure.
		// In Azure we shouldn't be allowed to manipulate the values to set invalid values, and we will always update legacy images. Hence, we skip this test case.
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform)

		testCorrectlyHandleMarketplaceBootimages(oc, MAPI)
	})

	g.It("[PolarionID:83998][OTP] Check in the boot image controller to work with multiple labels for annotation", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		testBootImageControllerMultipleLabels(oc, MAPI)
	})

	g.It("[PolarionID:89596][OTP] ManagedBootImages. Hot loop detection and recovery", g.Label("Platform:aws", "Platform:gce", "Platform:vsphere", "Platform:azure"), func() {
		var (
			clonedMSName                = fmt.Sprintf("cloned-tc-%s-%s", GetCurrentTestPolarionIDNumber(), exutil.GetRandomString()[:5])
			machineSet                  = NewMachineSetList(oc.AsAdmin(), MachineAPINamespace).GetAllOrFail()[0]
			fakeImageName               = getBackdatedBootImage(oc.AsAdmin())
			expectedHotLoopMessageRegex = regexp.QuoteMeta(fmt.Sprintf(mapiBaseErrorMessageTemplate+
				" refusing to reconcile machineset %s, hot loop detected.", clonedMSName, clonedMSName))
		)

		exutil.By("Opt-in boot images update")
		o.Expect(
			machineConfiguration.SetAllManagedBootImagesConfig(MachineSetResource),
		).To(o.Succeed(), "Error configuring ALL managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Clone the first machineset")
		clonedMS, err := machineSet.Duplicate(clonedMSName)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
		defer clonedMS.Delete()
		logger.Infof("OK!\n")

		exutil.By("Trigger hot loop by repeatedly setting a wrong boot image")
		// HotLoopLimit is 3. After 3 patches to the same target value by MCO,
		// the next attempt to patch triggers the hot loop detection.
		for i := 1; i <= 3; i++ {
			logger.Infof("Hot loop iteration %d/3: setting wrong boot image", i)
			o.Expect(clonedMS.SetCoreOsBootImage(fakeImageName)).To(o.Succeed(),
				"Error setting a fake boot image in %s (iteration %d)", clonedMS, i)

			logger.Infof("Waiting for MCO to fix the boot image (iteration %d)", i)
			o.Eventually(clonedMS.GetCoreOsBootImage, "5m", "20s").ShouldNot(o.Equal(fakeImageName),
				"MCO did not fix the boot image in %s (iteration %d)", clonedMS, i)
		}
		logger.Infof("OK!\n")

		exutil.By("Set wrong boot image one more time to trigger the hot loop error")
		o.Expect(clonedMS.SetCoreOsBootImage(fakeImageName)).To(o.Succeed(),
			"Error setting a fake boot image in %s", clonedMS)
		logger.Infof("OK!\n")

		exutil.By("Check that the hot loop error is reported in the MachineConfiguration resource")
		o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "True"),
			"Expected %s to be BootImageUpdateDegraded due to hot loop.\n%s", machineConfiguration.PrettyString())

		o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "message", o.MatchRegexp(expectedHotLoopMessageRegex)),
			"Expected hot loop error message in %s.\n%s", machineConfiguration.PrettyString())
		logger.Infof("OK!\n")

		exutil.By("Opt-out to clear the hot loop state")
		o.Expect(
			machineConfiguration.SetNoneManagedBootImagesConfig(MachineSetResource),
		).To(o.Succeed(), "Error configuring None managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Opt-in again to verify the hot loop state was cleared")
		o.Expect(
			machineConfiguration.SetAllManagedBootImagesConfig(MachineSetResource),
		).To(o.Succeed(), "Error configuring ALL managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Check that the degraded status is cleared and the boot image is restored")
		o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "False"),
			"Expected %s NOT to be BootImageUpdateDegraded after clearing hot loop.\n%s", machineConfiguration.PrettyString())

		o.Eventually(clonedMS.GetCoreOsBootImage, "5m", "20s").ShouldNot(o.Equal(fakeImageName),
			"MCO should have fixed the boot image in %s after clearing the hot loop", clonedMS)
		CheckCurrentOSImageIsUpdated(clonedMS)
		logger.Infof("OK!\n")
	})
})

// bootimagesCloneName returns the name for resources cloned by the bootimages test cases,
// derived from the Polarion ID of the running test. Names are kept minimal because they are
// embedded in the machine and node names, whose length is limited in some platforms (e.g. GCP).
// A suffix is only needed when a test clones several resources of the same kind.
func bootimagesCloneName(suffix string) string {
	return "tc-" + GetCurrentTestPolarionIDNumber() + suffix
}

// relabelRhel10MachineSetsAsRhel9 relabels all machinesets carrying the rhel-10 osstream
// label as rhel-9, so that the boot image tests can manage them. The initial label values
// are restored when the test finishes.
func relabelRhel10MachineSetsAsRhel9(oc *exutil.CLI) {
	exutil.By("Relabeling the rhel-10 machinesets as rhel-9")
	for _, item := range OrFail(GetAllManagedMachineResources(oc)) {
		ms := item
		stream, err := ms.GetOSStreamLabel()
		if err != nil || stream != OSImageStreamRHEL10 {
			continue
		}
		logger.Infof("Relabeling %s from %s to %s", ms.GetName(), stream, OSImageStreamRHEL9)
		o.Expect(ms.AddOSStreamLabel(OSImageStreamRHEL9)).To(o.Succeed(),
			"Error relabeling %s as %s", ms.GetName(), OSImageStreamRHEL9)
		g.DeferCleanup(func() {
			exutil.By(fmt.Sprintf("Restoring the %s osstream label in %s", stream, ms.GetName()))
			o.Expect(ms.AddOSStreamLabel(stream)).To(o.Succeed(),
				"Error restoring the osstream label in %s", ms.GetName())
		})
	}
	logger.Infof("OK!\n")
}

// testManagedBootImagesRestoreAll hosts the common logic of the
// "ManagedBootImages. Restore All MachineSet images" test case. It runs against the
// machine management API selected by apiType.
func testManagedBootImagesRestoreAll(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		machineConfiguration       = GetMachineConfiguration(oc.AsAdmin())
		wMcp                       = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		machineSet                 = OrFail(GetValidManagedMachineResource(oc, apiType))
		backdatedImageName         = getBackdatedBootImage(oc.AsAdmin(), machineSet)
		fakeImageNameNoUpdate      = getFakeNoUpdateBootImage(oc.AsAdmin(), GetCurrentTestPolarionIDNumber())
		clonedMSName               = bootimagesCloneName("")
		clonedWrongBootImageMSName = bootimagesCloneName("-wrong")
		clonedOwnedMSName          = bootimagesCloneName("-owned")
		initialNodeCount           = len(wMcp.GetNodesOrFail())
	)

	exutil.By("Prepare to restore the original Machinesets")
	for _, item := range OrFail(GetAllManagedMachineResources(oc, apiType)) {
		ms := item
		logger.Infof("Preparing to restore machineset %s", ms.GetName())
		defer ms.SetSpec(ms.GetSpecOrFail())
	}
	logger.Infof("OK!\n")

	exutil.By("Opt-in boot images update")
	o.Expect(
		machineConfiguration.SetAllManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup()),
	).To(o.Succeed(), "Error configuring ALL managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Clone first machineset")
	clonedMS, err := machineSet.Duplicate(clonedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Clone first machineset but using a wrong ")
	clonedWrongImageMS, err := machineSet.DuplicateWithBootImage(clonedWrongBootImageMSName, backdatedImageName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s using a custom boot image", machineSet)
	defer clonedWrongImageMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Clone first machineset, an owner reference will be added later to this new machineset")
	logger.Infof("Cloning machineset")
	clonedOwnedMS, err := machineSet.Duplicate(clonedOwnedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedOwnedMS.Delete()
	logger.Infof("Setting a fake owner")

	logger.Infof("OK!\n")

	exutil.By("All machinesets should use the right boot image")
	for _, ms := range OrFail(GetAllManagedMachineResources(oc, apiType)) {
		logger.Infof("Checking boot image in machineset %s", ms.GetName())
		// Check that the current boot image is the right one.
		// Original machinesets were never set to backdatedImageName, so pass empty string.
		CheckCurrentOSImageIsUpdated(ms, "")
	}
	logger.Infof("OK!\n")

	// We add the owner once it has been updated to avoid race conditions
	exutil.By("Patch last cloned machineset to add an owner reference")
	o.Expect(
		clonedOwnedMS.Patch("merge", `{"metadata":{"ownerReferences": [{"apiVersion": "fake","blockOwnerDeletion": true,"controller": true,"kind": "fakekind","name": "master","uid": "fake-uuid"}]}}`),
	).To(o.Succeed(), "Error patching %s with a fake owner", clonedOwnedMS)
	logger.Infof("OK!\n")

	exutil.By("Patch cloned machinesets to use a wrong boot image")
	o.Expect(clonedMS.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedMS)

	o.Expect(clonedWrongImageMS.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedWrongImageMS)

	o.Expect(clonedOwnedMS.SetCoreOsBootImage(fakeImageNameNoUpdate)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedOwnedMS)
	logger.Infof("OK!\n")

	exutil.By("All machinesets should use the right boot image except the one with an owner")
	clonedNames := map[string]bool{clonedMSName: true, clonedWrongBootImageMSName: true, clonedOwnedMSName: true}
	for _, ms := range OrFail(GetAllManagedMachineResources(oc, apiType)) {
		logger.Infof("Checking boot image in machineset %s", ms.GetName())

		switch name := ms.GetName(); {
		case name == clonedOwnedMSName:
			CheckCurrentOSImageIsNotUpdated(ms, fakeImageNameNoUpdate)
		case clonedNames[name]:
			// Cloned machinesets were patched with backdatedImageName
			CheckCurrentOSImageIsUpdated(ms, backdatedImageName)
			o.Eventually(ms.GetUserDataSecret, "3m", "20s").ShouldNot(o.ContainSubstring("worker-user-data-managed"),
				"%s should NOT be using the worker-user-data-managed secret after updating the image", ms)
		default:
			// Original machinesets were never patched
			CheckCurrentOSImageIsUpdated(ms, "")
		}
	}
	logger.Infof("OK!\n")

	exutil.By("Scale up one of the fixed machinesets to make sure that they are working fine")
	logger.Infof("Scaling up machineset %s", clonedMS.GetName())
	defer SafeCleanup(func() {
		o.Expect(clonedMS.ScaleTo(0)).To(o.Succeed(),
			"Error scaling down MachineSet %s", clonedMS.GetName())
		o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
			"MCP counts did not settle after scale-down.\n%s", wMcp.PrettyString())
	})
	o.Expect(clonedMS.ScaleTo(1)).To(o.Succeed(),
		"Error scaling up MachineSet %s", clonedMS.GetName())
	logger.Infof("Waiting %s machineset for being ready", clonedMS)
	o.Eventually(clonedMS.GetIsReady, "20m", "2m").Should(o.BeTrue(), "MachineSet %s is not ready", clonedMS.GetName())
	// When the node is created it is still executing rpm-ostree commands before joining
	// If we delete the node (scale to 0) before MCO has fully finished its job, it can degrade the MCP
	// Hence, we wait for nodes to be updated before reverting to the initial state
	o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
		"MCP counts did not settle after scale-up.\n%s", wMcp.PrettyString())
	o.Eventually(clonedMS.AllNodesUpdated, "10m", "30s").Should(o.BeTrue(), "Machineset's nodes were never updated")
	logger.Infof("OK!\n")
}

// testManagedBootImagesRestorePartial hosts the common logic of the
// "ManagedBootImages. Restore Partial MachineSet images" test case. It runs against the
// machine management API selected by apiType.
func testManagedBootImagesRestorePartial(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		machineConfiguration   = GetMachineConfiguration(oc.AsAdmin())
		wMcp                   = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		machineSet             = OrFail(GetValidManagedMachineResource(oc, apiType))
		backdatedImageName     = getBackdatedBootImage(oc.AsAdmin(), machineSet)
		fakeImageNameNoUpdate  = getFakeNoUpdateBootImage(oc.AsAdmin(), GetCurrentTestPolarionIDNumber())
		clonedMSLabelName      = bootimagesCloneName("-label")
		clonedMSNoLabelName    = bootimagesCloneName("-no-label")
		clonedMSLabelOwnedName = bootimagesCloneName("-label-owned")
		labelName              = "test"
		labelValue             = "update"
		initialNodeCount       = len(wMcp.GetNodesOrFail())
	)

	exutil.By("Opt-in boot images update")

	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, labelValue),
	).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Clone the first machineset twice")
	clonedMSLabel, err := machineSet.Duplicate(clonedMSLabelName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMSLabel.Delete()

	clonedMSNoLabel, err := machineSet.Duplicate(clonedMSNoLabelName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMSNoLabel.Delete()
	logger.Infof("OK!\n")

	exutil.By("Clone first machineset again and set an owner for the cloned machineset")
	logger.Infof("Cloning machineset")
	clonedMSLabelOwned, err := machineSet.Duplicate(clonedMSLabelOwnedName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMSLabelOwned.Delete()
	logger.Infof("Setting a fake owner")

	o.Expect(
		clonedMSLabelOwned.Patch("merge", `{"metadata":{"ownerReferences": [{"apiVersion": "fake","blockOwnerDeletion": true,"controller": true,"kind": "fakekind","name": "master","uid": "fake-uuid"}]}}`),
	).To(o.Succeed(), "Error patching %s with a fake owner", clonedMSLabelOwned)
	logger.Infof("OK!\n")

	exutil.By("Label one of the cloned images and the clonned image with the owner configuration")
	o.Expect(clonedMSLabel.AddLabel(labelName, labelValue)).To(o.Succeed(),
		"Error labeling %s", clonedMSLabel)
	o.Expect(clonedMSLabelOwned.AddLabel(labelName, labelValue)).To(o.Succeed(),
		"Error labeling %s", clonedMSLabel)
	logger.Infof("OK!\n")

	exutil.By("Patch the clonned machineset to configure a new boot image")
	o.Expect(clonedMSLabel.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedMSLabel)

	o.Expect(clonedMSNoLabel.SetCoreOsBootImage(fakeImageNameNoUpdate)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedMSNoLabel)

	o.Expect(clonedMSLabelOwned.SetCoreOsBootImage(fakeImageNameNoUpdate)).To(o.Succeed(),
		"Error setting a new boot image in %s", clonedMSLabelOwned)
	logger.Infof("OK!\n")

	exutil.By("The labeled machineset without owner should be updated")
	CheckCurrentOSImageIsUpdated(clonedMSLabel, backdatedImageName)
	// Check that the user-data secret is the right one
	o.Eventually(clonedMSLabel.GetUserDataSecret, "3m", "20s").ShouldNot(o.ContainSubstring("worker-user-data-managed"),
		"%s should NOT be using the worker-user-data-managed secret after updating the image", clonedMSLabel)

	logger.Infof("OK!\n")

	exutil.By("The labeled machineset with owner should NOT be updated")
	CheckCurrentOSImageIsNotUpdated(clonedMSLabelOwned, fakeImageNameNoUpdate)
	logger.Infof("OK!\n")

	exutil.By("The machineset without label should NOT be updated")
	CheckCurrentOSImageIsNotUpdated(clonedMSNoLabel, fakeImageNameNoUpdate)
	logger.Infof("OK!\n")

	exutil.By("Scale up the fixed machinessetset to make sure that it is working fine")
	logger.Infof("Scaling up machineset %s", clonedMSLabel.GetName())
	defer SafeCleanup(func() {
		o.Expect(clonedMSLabel.ScaleTo(0)).To(o.Succeed(),
			"Error scaling down MachineSet %s", clonedMSLabel.GetName())
		o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
			"MCP counts did not settle after scale-down.\n%s", wMcp.PrettyString())
	})
	o.Expect(clonedMSLabel.ScaleTo(1)).To(o.Succeed(),
		"Error scaling up MachineSet %s", clonedMSLabel.GetName())
	logger.Infof("Waiting %s machineset for being ready", clonedMSLabel)
	o.Eventually(clonedMSLabel.GetIsReady, "20m", "2m").Should(o.BeTrue(), "MachineSet %s is not ready", clonedMSLabel.GetName())
	// When the node is created it is still executing rpm-ostree commands before joining
	// If we delete the node (scale to 0) before MCO has fully finished its job, it can degrade the MCP
	// Hence, we wait for nodes to be updated before reverting to the initial state
	o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
		"MCP counts did not settle after scale-up.\n%s", wMcp.PrettyString())
	o.Eventually(clonedMSLabel.AllNodesUpdated, "10m", "30s").Should(o.BeTrue(), "Machineset's nodes were never updated")
	logger.Infof("OK!\n")
}

// testManagedBootImagesFixErrors hosts the common logic of the "ManagedBootImages. Fix errors"
// test case. It runs against the machine management API selected by apiType.
func testManagedBootImagesFixErrors(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
		machineSet           = OrFail(GetValidManagedMachineResource(oc, apiType))
		backdatedImageName   = getBackdatedBootImage(oc.AsAdmin(), machineSet)
		clonedMSName         = bootimagesCloneName("")
		labelName            = "test"
		labelValue           = "update"
		fakearch             = "fake-arch"
		arch                 = machineSet.GetArchitectureOrFail()
		msType               = "MAPI"
	)
	if machineSet.GetAPIGroup() == CAPIApiGroup {
		msType = "CAPI"
	}
	syncContext := "machineset"
	if msType == "CAPI" {
		syncContext = "CAPI MachineSet"
	}
	expectedFailedMessageRegexp := regexp.QuoteMeta("Error(s): error syncing " + msType + " MachineSet " +
		clonedMSName +
		": failed to fetch arch during " + syncContext + " sync: invalid architecture value found in annotation: " + fakearch)

	exutil.By("Opt-in boot images update")

	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, labelValue),
	).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Clone the first machineset")
	clonedMS, err := machineSet.Duplicate(clonedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Set a wrong architecture in the cloned image")
	o.Expect(clonedMS.SetArchitecture(fakearch)).To(o.Succeed(), "Error setting a fake architecture in %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Set a wrong boot image in the cloned image")
	o.Expect(clonedMS.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(), "Error setting a fake boot image in %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that no failures are being reported")
	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "False"),
		"Expected %s not to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateProgressing", "status", "False"),
		"Expected %s not to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())
	logger.Infof("OK!\n")

	exutil.By("Label the cloned machineset so that its boot image is updated by MCO")
	o.Expect(clonedMS.AddLabel(labelName, labelValue)).To(o.Succeed(),
		"Error labeling %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that an error is reported in the machineconfiguration resource and that there is no progress")
	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "True"),
		"Expected %s to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "message", o.MatchRegexp(expectedFailedMessageRegexp)),
		"Expected %s to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateProgressing", "status", "False"),
		"Progress status is not the expected one.\n%s", machineConfiguration.PrettyString())

	// since it will be in "progressing" status for a very short time, we cant poll the value. We need to use the lasttransition date
	lastProgressTransition := machineConfiguration.GetOrFail(`{.status.conditions[?(@.type=="BootImageUpdateProgressing")].lastTransitionTime}`)
	logger.Infof("OK!\n")

	exutil.By("Set the right architecture in the cloneed machineset")
	o.Expect(clonedMS.SetArchitecture(arch.String())).To(o.Succeed(), "Error fixing the problem in the architecture in %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that no error is reported anymore in the machineconfiguration resource and the progress was OK")
	// We need to poll requently since it will be on "progressing" status a very short time
	o.Eventually(machineConfiguration, "20s", "1s").ShouldNot(HaveConditionField("BootImageUpdateProgressing", "lastTransitionTime", lastProgressTransition),
		"Progress status did not change, but it should have been moved to 'true' and back to 'false' .\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "10m", "10s").Should(HaveConditionField("BootImageUpdateProgressing", "status", "False"),
		"Progress status is not the expected one.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "False"),
		"Expected %s to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())
	logger.Infof("OK!\n")

	exutil.By("Check that the boot image was updated")
	CheckCurrentOSImageIsUpdated(clonedMS, backdatedImageName)
	logger.Infof("OK!\n")
}

// testCorrectlyHandleMarketplaceBootimages hosts the common logic of the
// "Correctly handle marketplace bootimages" test case. It runs against the machine
// management API selected by apiType.
func testCorrectlyHandleMarketplaceBootimages(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		clonedMSName     = bootimagesCloneName("")
		clonedSecretName = bootimagesCloneName("")

		fakeImageName = "fake-image" // not updateable

		machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
		machineSet           = OrFail(GetValidManagedMachineResource(oc, apiType))
		labelName            = "test"
		labelValue           = "update"

		userDataJSONVersionPath = `ignition.version`
	)

	exutil.By("Opt-in boot images update")
	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, labelValue),
	).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Clone the first machineset")
	clonedMS, err := machineSet.Duplicate(clonedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Set a 2.2.0 user-data secet in the new machine config")
	logger.Infof("Duplicating the user-data secret")
	managedSecret, err := clonedMS.GetManagedUserDataSecret()
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting user-data secret from %s", clonedMS)

	userDataModifyFunc := func(userData string) (string, error) { return convertUserDataToNewVersion(userData, "2.2.0") }
	clonedSecret, err := managedSecret.Duplicate(clonedSecretName, userDataModifyFunc)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s with a wrong ignition V2 version", managedSecret.GetName())
	defer clonedSecret.Delete()
	logger.Infof("OK!\n")

	logger.Infof("Configuring the cloned machineset to use the new user-data secret")
	o.Expect(clonedMS.SetUserDataSecret(clonedSecretName)).To(o.Succeed(),
		"Error patching MachineSet %s to use the new secret %s", clonedMS.GetName(), clonedSecretName)
	logger.Infof("OK!\n")

	exutil.By("Set a wrong boot image in the cloned image. Non-updateable image")
	o.Expect(clonedMS.SetCoreOsBootImage(fakeImageName)).To(o.Succeed(), "Error setting a fake boot image in %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Label the cloned machineset so that its boot image is updated by MCO")
	o.Expect(clonedMS.AddLabel(labelName, labelValue)).To(o.Succeed(),
		"Error labeling %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that the bootimage was not updated")
	o.Consistently(clonedMS.GetCoreOsBootImage, "5m", "20s").Should(o.ContainSubstring(fakeImageName),
		"%s was updated, but it shouldn't be updated", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that the cloned user-data secret was not updated")
	o.Consistently(clonedSecret.GetUserData, "2m", "15s").Should(
		HavePathWithValue(userDataJSONVersionPath, o.Equal("2.2.0")),
		"The user-data secret was not updated, but it shouldn't be updated")
	logger.Infof("OK!\n")
}

// testBootImageControllerMultipleLabels hosts the common logic of the "Check in the boot image
// controller to work with multiple labels for annotation" test case. It runs against the
// machine management API selected by apiType.
func testBootImageControllerMultipleLabels(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		clonedMSName         = bootimagesCloneName("")
		machineSet           = OrFail(GetValidManagedMachineResource(oc, apiType))
		machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
		arch                 = machineSet.GetArchitectureOrFail()
	)

	exutil.By("Clone the first machineset")
	clonedMS, err := machineSet.Duplicate(clonedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Patch different architecture in the cloneed machineset to check error is not reported")
	setArchitectureAndCheckStatus(clonedMS, machineConfiguration, "kubernetes.io/arch=amd64,topology.ebs.csi.aws.com/zone=eu-central-1a")

	setArchitectureAndCheckStatus(clonedMS, machineConfiguration, "kubernetes.io/arch=amd64, topology.ebs.csi.aws.com/zone=eu-central-1a")

	setArchitectureAndCheckStatus(clonedMS, machineConfiguration, "topology.ebs.csi.aws.com/zone=eu-central-1a,kubernetes.io/arch=amd64")

	setArchitectureAndCheckStatus(clonedMS, machineConfiguration, "kubernetes.io/arch=s390x,topology.ebs.csi.aws.com/zone=eu-central-1a,node.kubernetes.io/instance-type=m5.large")

	exutil.By("Set the original architecture in the cloneed machineset")
	setArchitectureAndCheckStatus(clonedMS, machineConfiguration, arch.String())
}

// testVerifyDefaultBootImageUpdateOptIn hosts the common logic of the
// "Verify in boot-image by default update is opt-in" test case. It runs against the
// machine management API selected by apiType.
func testVerifyDefaultBootImageUpdateOptIn(oc *exutil.CLI, apiType MachineAPIType) {
	var (
		machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
		machineSet           = OrFail(GetValidManagedMachineResource(oc, apiType))

		apiGroup = machineSet.GetAPIGroup()
	)

	exutil.By("To check the default opt-in in machieconfiguration")
	if !strings.Contains(machineConfiguration.GetSpecOrFail(), "managedBootImages") {
		checkManagedBootImagesStatus(machineConfiguration, apiGroup, "All")
	} else {
		o.Expect(machineConfiguration.GetSpecOrFail()).Should(o.ContainSubstring(machineConfiguration.GetOrFail(`{.status.managedBootImagesStatus.machineManagers[0].selection.mode}`)))
	}
	logger.Infof("OK!\n")

	exutil.By("To patch the Partial Mode in machineConfiguration")
	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, apiGroup, "", ""),
	).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")
	checkManagedBootImagesStatus(machineConfiguration, apiGroup, "Partial")
	logger.Infof("OK\n")

	exutil.By("To patch the All Mode in machieConfiguration")
	o.Expect(
		machineConfiguration.SetAllManagedBootImagesConfig(MachineSetResource, apiGroup),
	).To(o.Succeed(), "Error configuring All managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")
	checkManagedBootImagesStatus(machineConfiguration, apiGroup, "All")
	logger.Infof("OK\n")

	exutil.By("Opt-out boot images update")
	o.Expect(machineConfiguration.SetNoneManagedBootImagesConfig(MachineSetResource)).To(o.Succeed(), "Error configuring None managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")
	checkManagedBootImagesStatus(machineConfiguration, apiGroup, "None")
	logger.Infof("OK\n")
}

// getCoreOsBootImageFromConfigMap retrieves the boot image from the coreos-bootimages ConfigMap for the given platform and architecture
func getCoreOsBootImageFromConfigMap(platform, region string, arch architecture.Architecture, coreosBootimagesCM *ConfigMap) (string, error) {
	var (
		coreOsBootImagePath string
		// transform amd64 naming to x86_64 naming
		stringArch = arch.GNUString()
	)

	logger.Infof("Looking for coreos boot image for architecture %s in %s", stringArch, coreosBootimagesCM)

	streamJSON, err := coreosBootimagesCM.GetDataValue("stream")
	if err != nil {
		return "", err
	}
	parsedStream := gjson.Parse(streamJSON)

	switch platform {
	case AWSPlatform:
		if region == "" {
			return "", fmt.Errorf("region is empty for platform %s. The region is mandatory if we want to get the boot image value", platform)
		}
		coreOsBootImagePath = fmt.Sprintf(`architectures.%s.images.%s.regions.%s.image`, stringArch, platform, region)
	case GCPPlatform:
		namePath := fmt.Sprintf(`architectures.%s.images.%s.name`, stringArch, platform)
		projectPath := fmt.Sprintf(`architectures.%s.images.%s.project`, stringArch, platform)
		name := parsedStream.Get(namePath).String()
		project := parsedStream.Get(projectPath).String()
		if name == "" || project == "" {
			return "", fmt.Errorf("GCP boot image name or project not found for arch %s", stringArch)
		}
		return fmt.Sprintf("projects/%s/global/images/%s", project, name), nil
	case VspherePlatform:
		coreOsBootImagePath = fmt.Sprintf(`architectures.%s.artifacts.%s.release`, stringArch, "vmware")
	case AzurePlatform:
		coreOsBootImagePath = fmt.Sprintf(`architectures.%s.rhel-coreos-extensions.marketplace.%s.no-purchase-plan.hyperVGen2`, stringArch, "azure")
	default:
		return "", fmt.Errorf("Machineset.GetCoreOsBootImage method is only supported for GCP, Vsphere, Azure, and AWS platforms")
	}

	currentCoreOsBootImage := parsedStream.Get(coreOsBootImagePath).String()

	if currentCoreOsBootImage == "" {
		logger.Warnf("The coreos boot image for architecture %s in %s IS EMPTY. ImagePath: %s", stringArch, coreosBootimagesCM, coreOsBootImagePath)
	}

	return currentCoreOsBootImage, nil
}

// getCoreOsBootImageFromConfigMapOrFail gets the boot image and fails the test if there's an error
func getCoreOsBootImageFromConfigMapOrFail(platform, region string, arch architecture.Architecture, coreosBootimagesCM *ConfigMap) string {
	image, err := getCoreOsBootImageFromConfigMap(platform, region, arch, coreosBootimagesCM)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the boot image from %s for platform %s and arch %s", coreosBootimagesCM, platform, arch)
	return image
}

// getCoreOsBootImageFromConfigMapForStream retrieves the boot image for a specific osImageStream from the
// coreos-bootimages ConfigMap. It reads from the "streams" data key which contains per-stream
// boot image metadata indexed by stream name (e.g. "rhel-9", "rhel-10").
func getCoreOsBootImageFromConfigMapForStream(platform, region string, arch architecture.Architecture, streamName string, coreosBootimagesCM *ConfigMap) (string, error) {
	var (
		coreOsBootImagePath string
		stringArch          = arch.GNUString()
	)

	logger.Infof("Looking for coreos boot image for stream %s, architecture %s in %s", streamName, stringArch, coreosBootimagesCM)

	streamsJSON, err := coreosBootimagesCM.GetDataValue("streams")
	if err != nil {
		return "", fmt.Errorf("error reading 'streams' from %s: %w", coreosBootimagesCM, err)
	}

	streamData := gjson.Parse(streamsJSON).Get(streamName)
	if !streamData.Exists() {
		return "", fmt.Errorf("stream '%s' not found in coreos-bootimages streams data", streamName)
	}

	switch platform {
	case AWSPlatform:
		if region == "" {
			return "", fmt.Errorf("region is empty for platform %s. The region is mandatory if we want to get the boot image value", platform)
		}
		coreOsBootImagePath = fmt.Sprintf(`architectures.%s.images.%s.regions.%s.image`, stringArch, platform, region)
	case GCPPlatform:
		namePath := fmt.Sprintf(`architectures.%s.images.%s.name`, stringArch, platform)
		projectPath := fmt.Sprintf(`architectures.%s.images.%s.project`, stringArch, platform)
		name := streamData.Get(namePath).String()
		project := streamData.Get(projectPath).String()
		if name == "" || project == "" {
			return "", fmt.Errorf("GCP boot image name or project not found for stream '%s', arch %s", streamName, stringArch)
		}
		bootImage := fmt.Sprintf("projects/%s/global/images/%s", project, name)
		logger.Infof("Boot image for stream %s: %s", streamName, bootImage)
		return bootImage, nil
	case VspherePlatform:
		baseImageURL, urlErr := getCoreOsBootImageURLFromConfigMapForStream(platform, arch, streamName, coreosBootimagesCM)
		if urlErr != nil {
			return "", urlErr
		}
		return path.Base(baseImageURL), nil
	case AzurePlatform:
		coreOsBootImagePath = fmt.Sprintf(`architectures.%s.rhel-coreos-extensions.marketplace.%s.no-purchase-plan.hyperVGen2`, stringArch, "azure")
	case BaremetalPlatform:
		rawPath := fmt.Sprintf(`architectures.%s.artifacts.metal.formats.raw\.gz.disk`, stringArch)
		rawDisk := streamData.Get(rawPath)
		if !rawDisk.Exists() {
			return "", fmt.Errorf("metal raw.gz not found for stream '%s', arch %s (path: %s)", streamName, stringArch, rawPath)
		}
		url := rawDisk.Get("location").String()
		sha256 := rawDisk.Get("sha256").String()
		if url == "" || sha256 == "" {
			return "", fmt.Errorf("metal raw.gz url or sha256 empty for stream '%s', arch %s", streamName, stringArch)
		}
		bootImage := fmt.Sprintf(`{"url":"%s","checksum":"%s"}`, url, sha256)
		logger.Infof("Boot image for stream %s: %s", streamName, bootImage)
		return bootImage, nil
	default:
		return "", fmt.Errorf("getCoreOsBootImageFromConfigMapForStream is only supported for GCP, Vsphere, Azure, AWS and Baremetal platforms")
	}

	bootImage := streamData.Get(coreOsBootImagePath).String()
	if bootImage == "" {
		return "", fmt.Errorf("boot image not found for stream '%s', arch %s, platform %s in %s (path: %s)",
			streamName, stringArch, platform, coreosBootimagesCM, coreOsBootImagePath)
	}

	logger.Infof("Boot image for stream %s: %s", streamName, bootImage)
	return bootImage, nil
}

// getCoreOsBootImageURLFromConfigMapForStream retrieves the boot image download URL for a specific
// osImageStream from the coreos-bootimages ConfigMap's "streams" data key.
// This is the configmap equivalent of GetBaseImageURLFromRHCOSImageInfo.
func getCoreOsBootImageURLFromConfigMapForStream(platform string, arch architecture.Architecture, streamName string, coreosBootimagesCM *ConfigMap) (string, error) {
	var platformKey, format string
	switch platform {
	case AWSPlatform:
		platformKey, format = "aws", "vmdk.gz"
	case GCPPlatform:
		platformKey, format = "gcp", "tar.gz"
	case VspherePlatform:
		platformKey, format = "vmware", "ova"
	case BaremetalPlatform:
		platformKey, format = "metal", "raw.gz"
	default:
		return "", fmt.Errorf("getCoreOsBootImageURLFromConfigMapForStream is not supported for platform %s", platform)
	}

	stringArch := arch.GNUString()

	streamsJSON, err := coreosBootimagesCM.GetDataValue("streams")
	if err != nil {
		return "", fmt.Errorf("error reading 'streams' from %s: %w", coreosBootimagesCM, err)
	}

	streamData := gjson.Parse(streamsJSON).Get(streamName)
	if !streamData.Exists() {
		return "", fmt.Errorf("stream '%s' not found in coreos-bootimages streams data", streamName)
	}

	imagePath := fmt.Sprintf(`architectures.%s.artifacts.%s.formats.%s.disk.location`, stringArch, platformKey, strings.ReplaceAll(format, ".", `\.`))
	imageURL := streamData.Get(imagePath).String()
	if imageURL == "" {
		return "", fmt.Errorf("boot image URL not found for stream '%s', arch %s, platform %s (path: %s)", streamName, stringArch, platform, imagePath)
	}

	logger.Infof("Boot image URL for stream %s: %s", streamName, imageURL)
	return imageURL, nil
}

// GetRHCOSVersionFromConfigMap retrieves the RHCOS release version from the coreos-bootimages ConfigMap
func GetRHCOSVersionFromConfigMap(oc *exutil.CLI) string {
	coreosBootimagesCM := NewConfigMap(oc.AsAdmin(), MachineConfigNamespace, "coreos-bootimages")
	streamJSON, err := coreosBootimagesCM.GetDataValue("stream")
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting stream data from coreos-bootimages configmap")

	parsedStream := gjson.Parse(streamJSON)
	// Get the release version from  aws artifacts
	rhcosVersion := parsedStream.Get("architectures.x86_64.artifacts.aws.release").String()
	o.Expect(rhcosVersion).NotTo(o.BeEmpty(), "RHCOS version not found in coreos-bootimages configmap")

	return rhcosVersion
}

// testUserDataUpdateFailure function that executes the common parts of the update spec v3 negative test cases
func testUserDataUpdateFailure(oc *exutil.CLI, clonedMSName, clonedSecretName, expectedFailedMessageRegexp string, userDataModifyFunc func(userData string) (string, error)) {

	var (
		machineConfiguration   = GetMachineConfiguration(oc.AsAdmin())
		machineSet             = OrFail(GetValidManagedMachineResource(oc))
		backdatedImageName     = getBackdatedBootImage(oc.AsAdmin(), machineSet)
		labelName              = "test"
		labelValue             = "update"
		secondLabelValue       = "update2"
		machineClusterOperator = NewResource(oc.AsAdmin(), "ClusterOperator", "machine-config")
		clonedSecret           ManagedUserDataSecret
	)

	exutil.By("Opt-in boot images update")
	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, labelValue),
	).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Clone the first machineset")
	clonedMS, err := machineSet.Duplicate(clonedMSName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
	defer clonedMS.Delete()
	logger.Infof("OK!\n")

	exutil.By("Set a wrong user-data secret in the cloned machineset")
	if userDataModifyFunc != nil {
		logger.Infof("Duplicating the user-data secret")
		managedSecret, err := clonedMS.GetManagedUserDataSecret()
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting user-data secret from %s", clonedMS)

		clonedSecret, err = managedSecret.Duplicate(clonedSecretName, userDataModifyFunc)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s with a wrong ignition V2 version", managedSecret.GetName())
		defer clonedSecret.Delete()

	} else {
		logger.Infof("The %s user-data secret will not be created. Testing with a non-existing user-data secret", clonedSecretName)
	}

	logger.Infof("Configuring the cloned machineset to use the new user-data secret")
	o.Expect(clonedMS.SetUserDataSecret(clonedSecretName)).To(o.Succeed(),
		"Error patching MachineSet %s to use the new secret %s", clonedMS.GetName(), clonedSecretName)
	logger.Infof("OK!\n")
	exutil.By("Set a wrong boot image in the cloned image")
	o.Expect(clonedMS.SetCoreOsBootImage(backdatedImageName)).To(o.Succeed(), "Error setting a fake boot image in %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Label the cloned machineset so that its boot image is updated by MCO")
	o.Expect(clonedMS.AddLabel(labelName, labelValue)).To(o.Succeed(),
		"Error labeling %s", clonedMS)
	logger.Infof("OK!\n")

	exutil.By("Check that an error is reported in the machineconfiguration resource")
	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "True"),
		"Expected %s to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "message", o.MatchRegexp(expectedFailedMessageRegexp)),
		"Expected %s to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	logger.Infof("OK!\n")

	exutil.By("Check that the machine-config CO is degraded reporting the right message")
	o.Eventually(machineClusterOperator, "5m", "10s").Should(BeDegraded(),
		"%s is not degraded when the user-data uses a wrong ignition version", machineClusterOperator)
	o.Eventually(machineClusterOperator, "5m", "10s").Should(HaveDegradedMessage(o.MatchRegexp(expectedFailedMessageRegexp)),
		"%s is not degraded when the user-data uses a wrong ignition version", machineClusterOperator)

	logger.Infof("OK!\n")

	exutil.By("Remove the machineset from the updated list")
	o.Expect(
		machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSet.GetAPIGroup(), labelName, secondLabelValue),
	).To(o.Succeed(), "Error re-configuring the Partial managedBootImages in the 'cluster' MachineConfiguration resource")
	logger.Infof("OK!\n")

	exutil.By("Check that the status is restored")
	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "False"),
		"Expected %s NOT to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())
	o.Eventually(machineClusterOperator, "5m", "10s").ShouldNot(BeDegraded(),
		"%s is still degraded after removing the machineset is not updated anymore", machineClusterOperator)
	logger.Infof("OK!\n")

	checkMCCPanic(oc)
}

// checkManagedBootImagesStatus helps to verify the mode is updated in ManagedBootStatus after we patch the new changes in managedBootImages spec field
func checkManagedBootImagesStatus(mc *MachineConfiguration, apiGroup, mode string) {
	exutil.By("Check the ManagedBootImage Status")
	o.Eventually(func() (string, error) {
		mbiStatus, err := mc.GetManagedBootImagesModeForManager(MachineSetResource, apiGroup)
		logger.Infof("%s", mbiStatus)
		return mbiStatus, err
	}, "5m", "10s").
		Should(o.Equal(mode), "Error: The %s mode does not match even after patched for apiGroup %s", mode, apiGroup)
}

// getBackdatedBootImage returns a valid boot image value for testing based on platform
// MCO will only update images previously published in the installer. This function returns one of those valid images
func getBackdatedBootImage(oc *exutil.CLI, ms ManagedMachineResource) string {
	var (
		platform = exutil.CheckPlatform(oc)
	)

	switch platform {
	case AWSPlatform:
		// RHCOS 4.12 AMIs per region, from https://github.com/openshift/installer/blob/release-4.12/data/data/coreos/rhcos.json
		backdatedAMIs := map[string]string{
			"af-south-1":     "ami-0422676091bb78731",
			"ap-east-1":      "ami-017f906bb54acfd99",
			"ap-northeast-1": "ami-037f7e8d0dc950d11",
			"ap-northeast-2": "ami-0a18c136a1903a2e3",
			"ap-northeast-3": "ami-09beba5c87bcec024",
			"ap-south-1":     "ami-0cc4437f97ef143ec",
			"ap-south-2":     "ami-0504e7a2db47da9eb",
			"ap-southeast-1": "ami-027acff3ce48e4eed",
			"ap-southeast-2": "ami-0f4aca32cc957ea1c",
			"ap-southeast-3": "ami-0f340321ebee4b713",
			"ap-southeast-4": "ami-05381daaeaf823dd1",
			"ca-central-1":   "ami-05647a33ef035d728",
			"ca-west-1":      "ami-008dced4fde41d1f4",
			"eu-central-1":   "ami-01e1f97fd1c113991",
			"eu-central-2":   "ami-065acce84d4598954",
			"eu-north-1":     "ami-0b72ef2f4e9aca146",
			"eu-south-1":     "ami-09736dd27e69b109a",
			"eu-south-2":     "ami-04a7d232bfca8ccaf",
			"eu-west-1":      "ami-04fa8ddcead8110a9",
			"eu-west-2":      "ami-052d3c3a5a5c83a82",
			"eu-west-3":      "ami-06e9203420d48e8e9",
			"il-central-1":   "ami-0ce9a037bbd55c857",
			"me-central-1":   "ami-02d31e1160bca115c",
			"me-south-1":     "ami-07caa52515e8291fe",
			"sa-east-1":      "ami-0de793dfbf8148181",
			"us-east-1":      "ami-0c321aac14de997e3",
			"us-east-2":      "ami-0fce6015e3592d4a5",
			"us-gov-east-1":  "ami-08981a10e7aca4aef",
			"us-gov-west-1":  "ami-042544030e96bb199",
			"us-west-1":      "ami-0a0fd8c46d72e5a9d",
			"us-west-2":      "ami-011274ede94622942",
		}
		region := getCurrentRegionOrFail(oc.AsAdmin())
		ami, ok := backdatedAMIs[region]
		o.Expect(ok).To(o.BeTrue(), "No backdated AMI found for region %s", region)
		return ami
	case GCPPlatform:
		// In GCP all images located in projects/rhcos-cloud/global/images are considered valid for update
		return "projects/rhcos-cloud/global/images" + "/updateble-fake-image"
	case AzurePlatform:
		// In Azure we need to configure the whole image, not only one field. We need an image in resourceID and an empty sku field
		// We use a similar resourceID as the one generated in a normal installation. Note that it contains "gen2", so it should use "hyperVGen2"
		return `{"offer":"","publisher":"","resourceID":"/resourceGroups/fake-499nn-rg/providers/Microsoft.Compute/galleries/gallery_fake21az_499nn/images/fake-499nn-gen2/versions/latest","sku":"","version":""}`
	case VspherePlatform:
		// In Vsphere we need the image to be present in the vcenter, so we need to manually upload it
		var (
			// We will use 4.16 as the original version that will be updated to the current version
			imageVersion = "4.16"
			// Vsphere only support AMD64
			arch = architecture.AMD64
		)

		// Get the right base image name from the rhcos json info stored in the github repositories
		exutil.By(fmt.Sprintf("Get the base image for version %s", imageVersion))
		baseImage, err := GetBaseImageFromRHCOSImageInfo(platform, imageVersion, OSImageStreamRHEL9, arch, "")
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the base image")
		logger.Infof("Using base image %s", baseImage)

		baseImageURL, err := GetBaseImageURLFromRHCOSImageInfo(platform, imageVersion, OSImageStreamRHEL9, arch)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the base image URL")

		// To avoid collisions with other test runs (including leftovers from a crashed, uncleaned-up
		// run) we prefix with a per-run-unique ID in addition to the "mcotest-" marker.
		baseImage = fmt.Sprintf("mcotest-%s-%s", backdatedImageRunID, baseImage)
		o.Expect(
			uploadBaseImageToCloud(ms, platform, baseImageURL, baseImage),
		).To(o.Succeed(), "Error uploading the base image %s to the cloud", baseImageURL)
		logger.Infof("Uplodated: %s", baseImage)
		logger.Infof("OK!\n")

		return baseImage
	default:
		return ""
	}
}

// getReleaseFromVsphereTemplate gets the release version from the vSphere template
// used by the given BootImageResource, using its matching failure domain.
// Only ManagedMachineResource implementations are supported; ControlPlaneMachineSets will return an error.
func getReleaseFromVsphereTemplate(bir BootImageResource) (string, error) {
	ms, ok := bir.(ManagedMachineResource)
	if !ok {
		return "", fmt.Errorf("getReleaseFromVsphereTemplate only supports ManagedMachineResource implementations")
	}

	vsphereTemplate, err := bir.GetCoreOsBootImage()
	if err != nil {
		return "", err
	}

	vsInfo, err := ms.GetVSphereConnectionInfo()
	if err != nil {
		return "", err
	}

	folder, err := ms.GetWorkspaceFolder()
	if err != nil {
		return "", err
	}

	return exutil.GetReleaseFromVsphereTemplate(vsphereTemplate, folder, vsInfo)
}

// CheckCurrentOSImageIsUpdated checks that the machineset/controlplanemachineset is using the bootimage expected in the current cluster version.
// It also verifies that the image reference changed from fakeImageName (on non-vSphere platforms) or that the
// template name was preserved (on vSphere, where the MCO updates the OVA in-place without renaming the template).
func CheckCurrentOSImageIsUpdated(bir BootImageResource, fakeImageName string) {
	var (
		oc                 = bir.GetOC()
		platform           = exutil.CheckPlatform(oc)
		region             = getCurrentRegionOrFail(oc)
		arch               = bir.GetArchitectureOrFail()
		coreosBootimagesCM = NewConfigMap(oc.AsAdmin(), MachineConfigNamespace, "coreos-bootimages")
	)

	currentCoreOsBootImage := getCoreOsBootImageFromConfigMapOrFail(platform, region, arch, coreosBootimagesCM)
	logger.Infof("Current coreOsBootImage: %s", currentCoreOsBootImage)
	o.Expect(currentCoreOsBootImage).NotTo(o.BeEmpty(), "Could not find the right coreOS image for this platform")

	switch platform {
	case AWSPlatform, GCPPlatform:
		o.Eventually(bir.GetCoreOsBootImage, "5m", "20s").Should(o.ContainSubstring(currentCoreOsBootImage),
			"%s was NOT updated to use the right boot image", bir)
		if fakeImageName != "" {
			o.Expect(bir.GetCoreOsBootImage()).NotTo(o.Equal(fakeImageName),
				"%s boot image was not updated, it still has the fake image", bir)
		}
	case VspherePlatform:
		o.Eventually(func() (string, error) {
			return getReleaseFromVsphereTemplate(bir)
		}, "5m", "20s").
			Should(o.Equal(currentCoreOsBootImage), "The image used to update %s doesn't have the right version", bir)
		if fakeImageName != "" {
			o.Expect(bir.GetCoreOsBootImage()).To(o.Equal(fakeImageName),
				"%s template name was changed, but MCO should update the OVA in-place without renaming the template", bir)
		}
	case AzurePlatform:
		parsedImage := gjson.Parse(currentCoreOsBootImage)
		sku := parsedImage.Get("sku").String()
		version := parsedImage.Get("version").String()
		offer := parsedImage.Get("offer").String()
		publisher := parsedImage.Get("publisher").String()

		o.Eventually(bir.GetCoreOsBootImage, "5m", "20s").Should(o.And(
			HavePathWithValue("publisher", o.Equal(publisher)),
			HavePathWithValue("offer", o.Equal(offer)),
			HavePathWithValue("sku", o.Equal(sku)),
			HavePathWithValue("version", o.Equal(version)),
			HavePathWithValue("resourceID", o.BeEmpty()),
			HavePathWithValue("type", o.Equal("MarketplaceNoPlan"))),
			"%s was NOT updated to use the right boot image", bir)
		if fakeImageName != "" {
			o.Expect(bir.GetCoreOsBootImage()).NotTo(o.Equal(fakeImageName),
				"%s boot image was not updated, it still has the fake image", bir)
		}
	default:
		e2e.Failf("Platform not supported in CheckCurrentOSImageIsUpdated: %s", platform)
	}
}

// CheckCurrentOSImageIsNotUpdated checks that the machineset/controlplanemachineset is NOT using the current cluster bootimage,
// i.e. the MCO has not updated it. On vSphere, where the template name doesn't change during updates, it checks that the
// RHCOS version inside the template has not been updated to the current version.
func CheckCurrentOSImageIsNotUpdated(bir BootImageResource, fakeImageName string) {
	var (
		oc       = bir.GetOC()
		platform = exutil.CheckPlatform(oc)
	)

	switch platform {
	case VspherePlatform:
		var (
			region             = getCurrentRegionOrFail(oc)
			arch               = bir.GetArchitectureOrFail()
			coreosBootimagesCM = NewConfigMap(oc.AsAdmin(), MachineConfigNamespace, "coreos-bootimages")
		)
		currentCoreOsBootImage := getCoreOsBootImageFromConfigMapOrFail(platform, region, arch, coreosBootimagesCM)
		o.Expect(currentCoreOsBootImage).NotTo(o.BeEmpty(), "Could not find the right coreOS image for this platform")

		o.Consistently(func() string {
			release, err := getReleaseFromVsphereTemplate(bir)
			if err != nil {
				// A non-existing template means the MCO did not update it
				return ""
			}
			return release
		}, "15s", "5s").ShouldNot(o.Equal(currentCoreOsBootImage),
			"%s was updated but it should NOT have been", bir)
	case AzurePlatform:
		// Compare by resourceID only to avoid field-ordering sensitivity in the full Image JSON.
		expectedResourceID := gjson.Get(fakeImageName, "resourceID").String()
		o.Consistently(func() (string, error) {
			img, err := bir.GetCoreOsBootImage()
			if err != nil {
				return "", err
			}
			return gjson.Get(img, "resourceID").String(), nil
		}, "15s", "5s").Should(o.Equal(expectedResourceID),
			"%s was updated but it should NOT have been", bir)
	default:
		o.Consistently(bir.GetCoreOsBootImage, "15s", "5s").Should(o.Equal(fakeImageName),
			"%s was updated but it should NOT have been", bir)
	}
}

// getFakeNoUpdateBootImage returns a platform-appropriate fake boot image value that will not be
// recognised as a valid managed image by MCO, so the resource carrying it is expected to stay
// unchanged. On Azure the image field is a struct, so a plain string would be rejected by the
// MachineSet admission webhook; we wrap it in a minimal Image JSON object instead.
func getFakeNoUpdateBootImage(oc *exutil.CLI, id string) string {
	if exutil.CheckPlatform(oc) == AzurePlatform {
		return fmt.Sprintf(`{"offer":"","publisher":"","resourceID":"fake-noupdate-image-%s","sku":"","version":""}`, id)
	}
	return "fake-noupdate-image-" + id
}

// setArchitectureAndCheckStatus sets the capacity labels annotation on the cloned machineset and checks the status.
// If archValue already contains "kubernetes.io/arch=", it is used as the raw annotation value.
// Otherwise, "kubernetes.io/arch=" is prepended automatically.
func setArchitectureAndCheckStatus(clonedMS ManagedMachineResource, machineConfiguration *MachineConfiguration, archValue string) {
	labels := archValue
	if !strings.Contains(archValue, "kubernetes.io/arch=") {
		labels = "kubernetes.io/arch=" + archValue
	}

	exutil.By(fmt.Sprintf("Set a %s architecture in the cloned machineset", labels))
	o.Expect(clonedMS.SetAutoscalerLabels(labels)).To(o.Succeed(), "Error setting architecture %s in %s", labels, clonedMS)
	logger.Infof("Architecture %s set in %s\n", labels, clonedMS)

	exutil.By("Check that no failures are being reported")
	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateDegraded", "status", "False"),
		"Expected %s not to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())

	o.Eventually(machineConfiguration, "5m", "20s").Should(HaveConditionField("BootImageUpdateProgressing", "status", "False"),
		"Expected %s not to be BootImageUpdateDegraded.\n%s", machineConfiguration.PrettyString())
	logger.Infof("No failures are being reported\n")
}
