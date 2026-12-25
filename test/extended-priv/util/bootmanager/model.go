package bootmanager

import "time"

// Kind identifies the boot manager binary on a node.
type Kind string

const (
	// RpmOstree is the rpm-ostree boot manager.
	RpmOstree Kind = "rpm-ostree"
	// Bootc is the bootc boot manager.
	Bootc Kind = "bootc"
)

// Status is the normalized view of the host's boot state,
// independent of whether the node runs rpm-ostree or bootc.
type Status struct {
	// Kind is the boot manager that produced this status.
	Kind Kind
	// State is "idle" or "busy". bootc has no transaction model and always reports "idle".
	State string
	// Booted is the currently running deployment.
	Booted *Deployment
	// Staged is the deployment queued for the next boot, if any.
	Staged *Deployment
	// Rollback is the previous deployment kept for rollback, if any.
	Rollback *Deployment
}

// Deployment is a single bootable filesystem tree / image entry.
type Deployment struct {
	// Image is the container image this deployment was booted from.
	Image Image
	// Version is the OS version string (e.g. "418.94.202312132018-0").
	Version string
	// Checksum is the ostree commit hash. May be empty on pure bootc systems.
	Checksum string
	// Timestamp is when the deployment was created.
	Timestamp time.Time
	// LayeredPackages are packages added on top of the base image (rpm-ostree only).
	LayeredPackages []string
	// RemovedBasePackages are base packages removed via overrides (rpm-ostree only).
	RemovedBasePackages []string
}

// Image is the container image a deployment was booted from.
type Image struct {
	// Reference is the canonical pull spec with transport prefixes stripped.
	// For example: "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:abc123"
	// The ostree-unverified-registry:, containers-storage:, etc. prefixes are removed.
	Reference string
	// Transport is the image transport: "registry", "containers-storage", "oci", etc.
	Transport string
	// Raw is the original manager-native image reference string, for debugging.
	Raw string
}
