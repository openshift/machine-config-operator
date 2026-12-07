package extended

import (
	"fmt"
	"strings"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
)

var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/disruptive][Serial][Disruptive] MCO GRUB password", func() {
	defer g.GinkgoRecover()

	var oc = exutil.NewCLI("mco-grub-password", exutil.KubeConfigPath())

	g.JustBeforeEach(func() {
		PreChecks(oc)
	})

	// Note that this test implements the workaround described in Red Hat solution
	// #7034104 to automatically test regressions for SUPPORTEX-32172. It covers the
	// core procedure of setting the GRUB password via MachineConfig, password rotation,
	// node scaleup (skipped on SNO) post-GRUB password setting, and password removal.
	g.It("[SUPPORTEX-32172] Set a GRUB bootloader password on RHCOS nodes via MachineConfig using KCS 7034104 [Disruptive] [apigroup:machineconfiguration.openshift.io] [apigroup:machine.openshift.io]", func() {
		var (
			testID       = "supportex-32172"
			mcName       = fmt.Sprintf("mco-tc-%s-grub-password", testID)
			stampTag     = fmt.Sprintf("test-%s", testID)
			stampFile    = fmt.Sprintf("/var/lib/.grub_password_%s", stampTag)
			rotStampFile = fmt.Sprintf("%s-rot", stampFile)
			userCfgPath  = "/boot/grub2/user.cfg"
			scriptPath   = "/usr/local/bin/rhcos_set_grub_password.sh"
			serviceName  = "rhcos-set-grub-password.service"
			nodes        []*Node
		)

		exutil.By("Get a pool for testing")
		mcp, cleanupPool, err := GetCompactCompatibleOrCustomPool(oc.AsAdmin(), 1)
		defer SafeCleanup(func() {
			o.Expect(cleanupPool()).To(o.Succeed(), "Error cleaning up the test pool")
		})
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting pool for testing")
		nodes = mcp.GetCoreOsNodesOrFail()
		o.Expect(nodes).NotTo(o.BeEmpty(), "No CoreOS nodes found in the test pool")
		logger.Infof("Testing against pool %s with %d node(s)", mcp.GetName(), len(nodes))

		exutil.By("Verify GRUB pre-conditions on all nodes")
		for _, node := range nodes {
			reason, err := node.unmetGRUBPasswordPrecondition()
			o.Expect(err).NotTo(o.HaveOccurred(), "Error checking GRUB pre-conditions on node %s", node.GetName())
			if reason != "" {
				g.Skip(fmt.Sprintf("Node %s does not meet GRUB pre-conditions: %s", node.GetName(), reason))
			}
		}
		logger.Infof("OK!\n")

		exutil.By("Generate GRUB password hash on a cluster node")
		node := nodes[0]
		hash, err := generateGRUBPasswordHash(node)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error generating GRUB password hash on node %s", node.GetName())
		o.Expect(hash).To(o.HavePrefix("grub.pbkdf2.sha512."), "Generated hash does not have expected GRUB PBKDF2 format")
		logger.Infof("OK!\n")

		exutil.By("Create MachineConfig with GRUB password script and systemd unit")
		mc := newGRUBPasswordMC(oc, mcp, mcName, hash, stampFile, scriptPath, serviceName)

		defer func() {
			exutil.By("Cleanup: delete GRUB password MachineConfig and remove on-disk GRUB password files")
			// Safety net for failure paths; a no-op when the removal phase at the end of
			// the test already cleaned everything up.
			mc.DeleteWithWait()
			// The MC deletion removes the script and service, but user.cfg and the stamp
			// files persist on disk since they were written at runtime, so clean them up manually.
			for _, n := range mcp.GetCoreOsNodesOrFail() {
				_, err := n.RunHostCommand("rm", "-f", stampFile, rotStampFile)
				if err != nil {
					logger.Warnf("Error removing stamp files from node %s: %v", n.GetName(), err)
				}
				_, err = n.RunHostCommand("bash", "-c",
					fmt.Sprintf("mount -o remount,rw /boot && rm -f %s", userCfgPath))
				if err != nil {
					logger.Warnf("Error removing %s from node %s: %v", userCfgPath, n.GetName(), err)
				}
			}
			logger.Infof("OK!\n")
		}()

		exutil.By("Set the GRUB password: apply the MachineConfig")
		// The MachineConfig embeds the password hash; suppress the command echo so the
		// serialized FILES/UNITS parameters are not logged
		mc.GetOC().NotShowInfo()
		mc.create()
		mc.GetOC().SetShowInfo()
		mcp.waitForComplete()
		verifyGRUBPasswordOnNodes(mcp.GetCoreOsNodesOrFail(), hash, nil, []string{stampFile}, serviceName, userCfgPath)
		logger.Infof("OK!\n")

		exutil.By("Rotate the GRUB password: patch the MachineConfig with a new hash and date-stamp")
		rotHash, err := generateGRUBPasswordHash(node)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error generating rotation GRUB password hash on node %s", node.GetName())
		o.Expect(rotHash).To(o.HavePrefix("grub.pbkdf2.sha512."), "Generated rotation hash does not have expected GRUB PBKDF2 format")
		rotPatch := fmt.Sprintf(`{"spec":{"config":{"storage":{"files":[%s]},"systemd":{"units":[%s]}}}}`,
			string(MarshalOrFail(newGRUBPasswordScriptFile(rotHash, rotStampFile, scriptPath))),
			string(MarshalOrFail(newGRUBPasswordUnit(serviceName, rotStampFile, scriptPath))))
		// The patch payload embeds the password hash; suppress the command echo so it
		// is not logged
		mc.GetOC().NotShowInfo()
		err = mc.Patch("merge", rotPatch)
		mc.GetOC().SetShowInfo()
		o.Expect(err).To(o.Succeed(), "Error patching MachineConfig for password rotation")
		mcp.waitForComplete()
		// user.cfg must now hold the rotation password only, while both stamp files
		// remain on disk
		verifyGRUBPasswordOnNodes(mcp.GetCoreOsNodesOrFail(), rotHash, []string{hash}, []string{stampFile, rotStampFile}, serviceName, userCfgPath)
		logger.Infof("OK!\n")

		exutil.By("Verify a newly added node automatically receives the GRUB password")
		verifyScaleUpReceivesPassword(oc, mcp, rotHash, hash, rotStampFile, stampFile, serviceName, userCfgPath)
		logger.Infof("OK!\n")

		exutil.By("Remove the GRUB password: delete the MachineConfig and the on-disk artifacts")
		// The MC deletion removes the script and the service through the MCO. user.cfg and
		// the stamp files were written at runtime and are not owned by the MCO, so remove
		// them as part of the removal steps of the procedure.
		mc.DeleteWithWait()
		for _, n := range mcp.GetCoreOsNodesOrFail() {
			_, err := n.RunHostCommand("rm", "-f", stampFile, rotStampFile)
			o.Expect(err).NotTo(o.HaveOccurred(), "Error removing stamp files from node %s", n.GetName())
			_, err = n.RunHostCommand("bash", "-c",
				fmt.Sprintf("mount -o remount,rw /boot && rm -f %s", userCfgPath))
			o.Expect(err).NotTo(o.HaveOccurred(), "Error removing %s from node %s", userCfgPath, n.GetName())
		}
		verifyGRUBPasswordRemoved(mcp.GetCoreOsNodesOrFail(), userCfgPath, serviceName)
		logger.Infof("OK!\n")
	})
})

// verifyScaleUpReceivesPassword provisions a new node using custom pool booting. Only the
// CURRENT stamp file should exist on the new node. The scale-up is skipped on single-node
// topologies, when the test pool is the master pool, and when no worker machineset is
// available to clone.
func verifyScaleUpReceivesPassword(oc *exutil.CLI, mcp *MachineConfigPool,
	hash, staleHash, currentStampFile, previousStampFile string, serviceName, userCfgPath string) {
	// Explicit single-node topology guard: nothing can be scaled on a SNO cluster. The
	// rest of the test (set, rotation, removal) is still exercised on the single node.
	if exutil.IsSingleNodeTopology(oc) {
		exutil.By("Node scale-up verification skipped: single-node topology")
		return
	}
	if mcp.GetName() == MachineConfigPoolMaster {
		exutil.By(fmt.Sprintf("Node scale-up verification skipped: the test pool is the %s pool", MachineConfigPoolMaster))
		return
	}

	source, err := GetValidManagedMachineResource(oc.AsAdmin())
	if err != nil {
		exutil.By(fmt.Sprintf("Node scale-up verification skipped: no worker machineset available to clone (%v)", err))
		return
	}
	// Skip scale tests when machines are managed with CAPI until
	// https://redhat.atlassian.net/browse/OCPBUGS-140590 is fixed.
	if source.GetAPIGroup() == CAPIApiGroup {
		exutil.By("Node scale-up verification skipped due to OCPBUGS-140590.")
		return
	}

	// Snapshot the pool size before scaling so the settlement checks below are derived
	// from the observed pool size.
	initialCount := len(mcp.GetCoreOsNodesOrFail())

	exutil.By(fmt.Sprintf("Clone %s targeting pool %s", source.GetName(), mcp.GetName()))
	cloneName := fmt.Sprintf("%s-grub-scaleup", mcp.GetName())
	clonedMS, err := source.Duplicate(cloneName)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error cloning machineset %s", source.GetName())
	defer SafeCleanup(func() {
		o.Expect(clonedMS.ScaleTo(0)).To(o.Succeed(), "Error scaling down cloned machineset %s", cloneName)
		o.Expect(mcp.WaitForPoolToBeSettled(initialCount)).To(o.Succeed(),
			"Custom pool did not settle back at %d node(s) after scaling down the clone.\n%s", initialCount, mcp.PrettyString())
		o.Expect(clonedMS.Delete()).To(o.Succeed(), "Error deleting cloned machineset %s", cloneName)
	})
	o.Expect(clonedMS.SetPool(mcp.GetName())).To(o.Succeed(),
		"Error targeting pool %s from cloned machineset %s", mcp.GetName(), cloneName)

	exutil.By(fmt.Sprintf("Scale the clone to 1 replica and wait for the node to first-boot into pool %s", mcp.GetName()))
	o.Expect(clonedMS.ScaleTo(1)).To(o.Succeed(), "Error scaling clone %s to 1 replica", cloneName)
	o.Eventually(clonedMS.GetIsReady, "20m", "2m").Should(o.BeTrue(), "Cloned machineset %s is not ready", cloneName)
	o.Expect(mcp.WaitForPoolToBeSettled(initialCount+1)).To(o.Succeed(),
		"Custom pool did not settle at %d node(s) after scale-up.\n%s", initialCount+1, mcp.PrettyString())

	exutil.By(fmt.Sprintf("Identify the node created by cloned machineset %s", cloneName))
	cloneNodes, err := clonedMS.GetNodes()
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the nodes that belong to cloned machineset %s", cloneName)
	// The clone runs at a single replica, so its only node is the newly added node
	o.Expect(cloneNodes).To(o.HaveLen(1), "Expected exactly one node from cloned machineset %s", cloneName)
	newNode := cloneNodes[0]

	// Ensure the new node only got the refreshed password.
	rfPreviousStamp := NewRemoteFile(newNode, previousStampFile)
	o.Expect(rfPreviousStamp.Exists()).To(o.BeFalse(),
		"Pre-rotation stamp file %s should not exist on freshly added node %s", previousStampFile, newNode.GetName())
	verifyGRUBPasswordOnNodes([]*Node{newNode}, hash, []string{staleHash}, []string{currentStampFile}, serviceName, userCfgPath)
}

// verifyGRUBPasswordOnNodes asserts that each node has the GRUB password described by
// hash in /boot/grub2/user.cfg (and none of the stale hashes), with mode 0400, the
// stamp files on disk, and the password service either completed successfully or
// skipped via its stamp-file condition.
func verifyGRUBPasswordOnNodes(nodes []*Node, hash string, staleHashes, stampFiles []string, serviceName, userCfgPath string) {
	for _, n := range nodes {
		logger.Infof("Verifying node %s", n.GetName())

		exutil.By(fmt.Sprintf("Check %s on node %s", userCfgPath, n.GetName()))
		userCfgContent, err := n.RunHostCommand("cat", userCfgPath)
		o.Expect(err).NotTo(o.HaveOccurred(),
			"%s should be readable on node %s", userCfgPath, n.GetName())
		// user.cfg contains the password hash, so the assertions report match results
		// instead of echoing the file content in failure messages.
		o.Expect(strings.Contains(userCfgContent, `set superusers="root"`)).To(o.BeTrue(),
			"Unexpected content in %s on node %s: missing superusers entry", userCfgPath, n.GetName())
		o.Expect(strings.Contains(userCfgContent, "password_pbkdf2 root "+hash)).To(o.BeTrue(),
			"Current password hash not found in %s on node %s", userCfgPath, n.GetName())
		for _, stale := range staleHashes {
			o.Expect(strings.Contains(userCfgContent, stale)).To(o.BeFalse(),
				"Stale password hash still present in %s on node %s", userCfgPath, n.GetName())
		}

		permissions, err := n.RunHostCommand("stat", "-c", "%a", userCfgPath)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking permissions of %s on node %s", userCfgPath, n.GetName())
		modeFound := false
		for line := range strings.SplitSeq(permissions, "\n") {
			if strings.TrimSpace(line) == "400" {
				modeFound = true
				break
			}
		}
		o.Expect(modeFound).To(o.BeTrue(),
			"%s should have mode 0400 on node %s; stat output:\n%s", userCfgPath, n.GetName(), permissions)
		logger.Infof("OK!\n")

		exutil.By(fmt.Sprintf("Check %s status on node %s", serviceName, n.GetName()))
		// systemctl status encodes the unit state in its exit code, so the unit state
		// is validated via the output
		svcStatus, err := n.RunHostCommand("bash", "-c", fmt.Sprintf("systemctl status %s --no-pager || true", serviceName))
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking %s status on node %s", serviceName, n.GetName())
		o.Expect(svcStatus).To(o.Or(
			// Active (exited) with success on the boot that wrote the password
			o.ContainSubstring("status=0/SUCCESS"),
			// Skipped on a later boot via the stamp-file condition: a fresh node skips
			// on its second (post-provisioning) boot, and existing nodes skip on any
			// reboot after the password was set. systemd 256 prints "Condition: start
			// condition unmet" and "skipped because of an unmet condition check".
			o.ContainSubstring("condition unmet"),
			o.ContainSubstring("unmet condition"),
		), "Unexpected service status on node %s:\n%s", n.GetName(), svcStatus)
		logger.Infof("OK!\n")

		for _, stamp := range stampFiles {
			exutil.By(fmt.Sprintf("Check stamp file %s exists on node %s", stamp, n.GetName()))
			rfStamp := NewRemoteFile(n, stamp)
			o.Expect(rfStamp.Exists()).To(o.BeTrue(),
				"Stamp file %s should exist on node %s", stamp, n.GetName())
		}
		logger.Infof("OK!\n")
	}
}

// verifyGRUBPasswordRemoved asserts that the GRUB password is fully removed from the nodes:
// user.cfg no longer exists and the password service is no longer installed.
func verifyGRUBPasswordRemoved(nodes []*Node, userCfgPath, serviceName string) {
	for _, n := range nodes {
		logger.Infof("Verifying node %s", n.GetName())

		exutil.By(fmt.Sprintf("Check %s no longer exists on node %s", userCfgPath, n.GetName()))
		userCfgCheck, err := n.RunHostCommand("bash", "-c",
			fmt.Sprintf("if [[ -f %s ]]; then echo \"EXISTS\"; else echo \"GONE\"; fi", userCfgPath))
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking %s on node %s", userCfgPath, n.GetName())
		o.Expect(userCfgCheck).To(o.ContainSubstring("GONE"),
			"%s should have been removed from node %s:\n%s", userCfgPath, n.GetName(), userCfgCheck)

		exutil.By(fmt.Sprintf("Check %s is no longer installed on node %s", serviceName, n.GetName()))
		// systemctl cat exits non-zero when no unit file exists, so the exit code is
		// neutralized and the unit presence is validated via the output
		unitCheck, err := n.RunHostCommand("bash", "-c",
			fmt.Sprintf("systemctl cat %s >/dev/null 2>&1 && echo \"PRESENT\" || echo \"GONE\"", serviceName))
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking %s on node %s", serviceName, n.GetName())
		o.Expect(unitCheck).To(o.ContainSubstring("GONE"),
			"%s should have been uninstalled from node %s:\n%s", serviceName, n.GetName(), unitCheck)
		logger.Infof("OK!\n")
	}
}

// newGRUBPasswordMC returns a MachineConfig that installs the rhcos_set_grub_password.sh script
// and the rhcos-set-grub-password.service unit for the given password hash and stamp file.
func newGRUBPasswordMC(oc *exutil.CLI, mcp *MachineConfigPool, name, hash, stampFile, scriptPath, serviceName string) *MachineConfig {
	scriptFile := newGRUBPasswordScriptFile(hash, stampFile, scriptPath)
	unit := newGRUBPasswordUnit(serviceName, stampFile, scriptPath)

	mc := NewMachineConfig(oc.AsAdmin(), name, mcp.GetName())
	mc.parameters = []string{
		fmt.Sprintf("FILES=[%s]", string(MarshalOrFail(scriptFile))),
		fmt.Sprintf("UNITS=[%s]", string(MarshalOrFail(unit))),
	}
	mc.skipWaitForMcp = true
	return mc
}

// newGRUBPasswordScriptFile returns the Ignition file definition of the
// rhcos_set_grub_password.sh script.
func newGRUBPasswordScriptFile(hash, stampFile, scriptPath string) ign32File {
	return ign32File{
		Path:     scriptPath,
		Mode:     new(0o700),
		Contents: ign32Contents{Source: GetBase64EncodedFileSourceContent(buildGRUBPasswordScript(hash, stampFile))},
	}
}

// newGRUBPasswordUnit returns the Ignition unit definition of the
// rhcos-set-grub-password.service unit.
func newGRUBPasswordUnit(serviceName, stampFile, scriptPath string) ign32Unit {
	service := buildGRUBPasswordService(stampFile, scriptPath)
	enabled := true
	return ign32Unit{
		Name:     serviceName,
		Enabled:  &enabled,
		Contents: &service,
	}
}

// generateGRUBPasswordHash generates a GRUB PBKDF2 password hash on the given node by
// running grub2-mkpasswd-pbkdf2 with a randomly generated password. The password is
// created on the node itself so that it never appears in the test process or in the
// executed command line; only the hash is returned to the test, which never needs the
// password itself.
func generateGRUBPasswordHash(node *Node) (string, error) {
	out, err := node.RunHostCommand("bash", "-c",
		`pw=$(tr -dc A-Za-z0-9 </dev/urandom | head -c 32); printf "%s\n%s\n" "$pw" "$pw" | grub2-mkpasswd-pbkdf2`)
	if err != nil {
		return "", fmt.Errorf("error generating GRUB password hash on node %s: %w", node.GetName(), err)
	}
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if hash, found := strings.CutPrefix(line, "PBKDF2 hash of your password is "); found {
			hash = strings.TrimSpace(hash)
			if !strings.HasPrefix(hash, "grub.pbkdf2.") {
				return "", fmt.Errorf("unexpected hash format on node %s: expected a grub.pbkdf2. prefix", node.GetName())
			}
			return hash, nil
		}
	}
	return "", fmt.Errorf("no PBKDF2 hash line found in the output of node %s", node.GetName())
}

// buildGRUBPasswordScript returns the content of the rhcos_set_grub_password.sh script.
func buildGRUBPasswordScript(hash, stampFile string) string {
	return fmt.Sprintf(`#!/bin/bash
set -euo pipefail

STAMPFILE="%s"
GRUBPASSWORD="%s"

main() {
  # Validate GRUB config (tolerant: matches 'source $prefix/user.cfg' on RHCOS 418.94
  # and 'source ${prefix}/user.cfg' on RHCOS 9.6+ templates)
  if [[ $(grep -Ec 'source \$\{?prefix\}?/user\.cfg' '/boot/grub2/grub.cfg') < 1 ]]; then
    echo "Invalid GRUB config: Missing user.cfg"
    return 1
  fi
  if [[ $(grep -c 'bls-append-except-default=grub_users=""' '/sysroot/ostree/repo/config') != 1 ]]; then
    echo "Invalid ostree repo config: Missing bls-append-except-default"
    return 1
  fi
  mount -o remount,rw /boot
  echo -e "set superusers=\"root\"\npassword_pbkdf2 root ${GRUBPASSWORD}" > /boot/grub2/user.cfg
  chmod 400 /boot/grub2/user.cfg
  touch "${STAMPFILE}"
}

main "${@}"
`, stampFile, hash)
}

// buildGRUBPasswordService returns the content of the rhcos-set-grub-password.service unit.
func buildGRUBPasswordService(stampFile, scriptPath string) string {
	return fmt.Sprintf(`[Unit]
Description=Set GRUB password
ConditionPathExists=!%s
RequiresMountsFor=/boot
Before=machine-config-daemon-firstboot.service kubelet.service

[Service]
Type=oneshot
RemainAfterExit=yes
MountFlags=slave
ExecStart=%s

[Install]
WantedBy=multi-user.target
`, stampFile, scriptPath)
}
