package bootmanager

import (
	"context"
	"fmt"
	"strings"
	"time"

	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
	"k8s.io/apimachinery/pkg/util/wait"
)

const rpmOstreeBinaryPath = "/usr/bin/rpm-ostree"

type rpmOstreeManager struct {
	exec Executor
}

var _ Manager = (*rpmOstreeManager)(nil)
var _ PackageManager = (*rpmOstreeManager)(nil)

func NewRpmOstreeManager(exec Executor) Manager {
	return &rpmOstreeManager{exec: exec}
}

func (m *rpmOstreeManager) Kind() Kind         { return RpmOstree }
func (m *rpmOstreeManager) BinaryPath() string { return rpmOstreeBinaryPath }

func (m *rpmOstreeManager) GetStatus() (*Status, error) {
	raw, err := m.GetRawStatus(true)
	if err != nil {
		return nil, err
	}
	return parseRpmOstreeStatus(raw)
}

func (m *rpmOstreeManager) GetRawStatus(asJSON bool) (string, error) {
	args := []string{"rpm-ostree", "status"}
	if asJSON {
		args = append(args, "--json")
	}
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd(args...)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree status: %w\nstderr: %s", err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) GetBootedDeployment() (*Deployment, error) {
	s, err := m.GetStatus()
	if err != nil {
		return nil, err
	}
	if s.Booted == nil {
		return nil, fmt.Errorf("no booted deployment found in rpm-ostree status")
	}
	return s.Booted, nil
}

func (m *rpmOstreeManager) GetRHCOSVersion() (string, error) {
	dep, err := m.GetBootedDeployment()
	if err != nil {
		return "", err
	}
	return dep.Version, nil
}

func (m *rpmOstreeManager) GetCurrentBootOSImage() (string, error) {
	dep, err := m.GetBootedDeployment()
	if err != nil {
		return "", err
	}
	return dep.Image.Reference, nil
}

func (m *rpmOstreeManager) GetStagedDeployment() (*Deployment, error) {
	s, err := m.GetStatus()
	if err != nil {
		return nil, err
	}
	return s.Staged, nil
}

func (m *rpmOstreeManager) IsIdle() (bool, error) {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "status")
	if err != nil {
		return false, fmt.Errorf("rpm-ostree status: %w\nstderr: %s", err, stderr)
	}
	return strings.Contains(stdout, "State: idle"), nil
}

func (m *rpmOstreeManager) WaitIdle(timeout time.Duration) error {
	return wait.PollUntilContextTimeout(context.TODO(), 10*time.Second, timeout, true, func(_ context.Context) (bool, error) {
		idle, err := m.IsIdle()
		if err != nil {
			logger.Infof("Error waiting for boot manager status to report idle state: %s. Try next round", err)
			return false, nil
		}
		return idle, nil
	})
}

func (m *rpmOstreeManager) SwitchImage(imageRef string) error {
	_, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "rebase", "ostree-unverified-registry:"+imageRef)
	if err != nil {
		return fmt.Errorf("rpm-ostree rebase: %w\nstderr: %s", err, stderr)
	}
	return nil
}

func (m *rpmOstreeManager) Capabilities() Capabilities {
	return Capabilities{
		PackageLayering:   true,
		Overrides:         true,
		TransactionCancel: true,
		Reset:             true,
		KernelArgs:        true,
	}
}

func (m *rpmOstreeManager) PackageManager() PackageManager {
	return m
}

func (m *rpmOstreeManager) InstallPackage(pkg string) (string, error) {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "install", pkg)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree install %s: %w\nstderr: %s", pkg, err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) UninstallPackage(pkg string) (string, error) {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "uninstall", pkg)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree uninstall %s: %w\nstderr: %s", pkg, err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) OverrideRemove(pkg string) (string, error) {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "override", "remove", pkg)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree override remove %s: %w\nstderr: %s", pkg, err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) OverrideReplace(args ...string) (string, error) {
	cmdArgs := append([]string{"rpm-ostree", "override", "replace"}, args...)
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd(cmdArgs...)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree override replace: %w\nstderr: %s", err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) InstallForceReplace(pkg string) (string, error) {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "install", "--force-replacefiles", pkg)
	if err != nil {
		return "", fmt.Errorf("rpm-ostree install --force-replacefiles %s: %w\nstderr: %s", pkg, err, stderr)
	}
	return stdout, nil
}

func (m *rpmOstreeManager) Reset() error {
	_, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "reset")
	if err != nil {
		return fmt.Errorf("rpm-ostree reset: %w\nstderr: %s", err, stderr)
	}
	return nil
}

func (m *rpmOstreeManager) CancelTransaction() error {
	stdout, stderr, err := m.exec.DebugNodeWithChrootStd("rpm-ostree", "cancel")
	if err != nil {
		return fmt.Errorf("rpm-ostree cancel: %w\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	return nil
}
