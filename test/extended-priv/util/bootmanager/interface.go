package bootmanager

import (
	"errors"
	"time"
)

// ErrUnsupported is returned when an operation is not available on this boot manager.
var ErrUnsupported = errors.New("operation not supported by this boot manager")

// Executor runs commands on a remote node via oc debug node -- chroot /host.
// Node already implements this interface through its DebugNodeWithChrootStd method.
type Executor interface {
	DebugNodeWithChrootStd(cmd ...string) (stdout string, stderr string, err error)
}

// Manager is the primary interface for interacting with a node's boot manager.
type Manager interface {
	Kind() Kind
	BinaryPath() string
	GetStatus() (*Status, error)
	GetRawStatus(asJSON bool) (string, error)
	GetBootedDeployment() (*Deployment, error)
	GetStagedDeployment() (*Deployment, error)
	IsIdle() (bool, error)
	WaitIdle(timeout time.Duration) error
	GetRHCOSVersion() (string, error)
	GetCurrentBootOSImage() (string, error)
	SwitchImage(imageRef string) error
	Capabilities() Capabilities
	PackageManager() PackageManager
}

// Capabilities describes which optional operations a boot manager supports.
type Capabilities struct {
	PackageLayering   bool
	Overrides         bool
	TransactionCancel bool
	Reset             bool
	KernelArgs        bool
}

// PackageManager provides package layering operations.
// Returns nil from Manager.PackageManager() when the boot manager does not support it.
type PackageManager interface {
	InstallPackage(pkg string) (string, error)
	UninstallPackage(pkg string) (string, error)
	OverrideRemove(pkg string) (string, error)
	OverrideReplace(args ...string) (string, error)
	InstallForceReplace(pkg string) (string, error)
	Reset() error
	CancelTransaction() error
}
