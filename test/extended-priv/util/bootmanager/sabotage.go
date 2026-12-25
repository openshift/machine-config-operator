package bootmanager

import (
	"fmt"
	"path/filepath"
	"strings"

	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
)

// NodeAccess extends Executor with the node operations needed to sabotage and restore the boot manager binary.
type NodeAccess interface {
	Executor
	CopyFromLocal(from, to string) error
	DebugNodeWithChroot(cmd ...string) (string, error)
	GetName() string
}

func binaryName(mgr Manager) string {
	return filepath.Base(mgr.BinaryPath())
}

func backupPath(mgr Manager) string {
	return "/var/tmp/" + binaryName(mgr)
}

func fakeScriptRemotePath(mgr Manager) string {
	return "/var/tmp/" + binaryName(mgr) + "-fake.sh"
}

// ReplaceBinary copies a local fake script to the node and bind-mounts it over the boot manager binary.
// The original binary is backed up to the path the fake script expects, so the fake can forward
// the commands it does not intercept to the real binary.
func ReplaceBinary(mgr Manager, node NodeAccess, localScriptPath string) error {
	binaryPath := mgr.BinaryPath()
	backup := backupPath(mgr)
	fake := fakeScriptRemotePath(mgr)
	logger.Infof("Replacing %s with %s on node %s", binaryPath, localScriptPath, node.GetName())

	if err := node.CopyFromLocal(localScriptPath, fake); err != nil {
		return fmt.Errorf("error copying %s to node %s: %w", localScriptPath, node.GetName(), err)
	}
	_, err := node.DebugNodeWithChroot("sh", "-c",
		"chmod +x "+fake+" && "+
			"{ nsenter --mount=/proc/1/ns/mnt umount -l "+binaryPath+" 2>/dev/null || true; } && "+
			"cp "+binaryPath+" "+backup+" && "+
			"nsenter --mount=/proc/1/ns/mnt mount --bind "+fake+" "+binaryPath+" && "+
			"restorecon -v "+binaryPath)
	return err
}

// RestoreBinary unmounts the bind-mounted fake and removes the backup and fake script files.
func RestoreBinary(mgr Manager, node NodeAccess) error {
	binaryPath := mgr.BinaryPath()
	backup := backupPath(mgr)
	fake := fakeScriptRemotePath(mgr)
	logger.Infof("Restoring %s on node %s", binaryPath, node.GetName())

	_, err := node.DebugNodeWithChroot("sh", "-c", strings.Join([]string{
		"pkill -9 -x " + binaryName(mgr),
		"nsenter --mount=/proc/1/ns/mnt umount -l " + binaryPath + " 2>/dev/null",
		"rm -f " + backup + " " + fake,
	}, "; "))
	return err
}
