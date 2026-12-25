package bootmanager

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// rpmOstreeJSONStatus mirrors the JSON output of `rpm-ostree status --json`.
// Fields match github.com/coreos/rpmostree-client-go/pkg/client.Status,
// but we define our own to avoid importing that package (which exec's locally).

const (
	stateIdle         = "idle"
	transportRegistry = "registry"
)

type rpmOstreeJSONStatus struct {
	Deployments []rpmOstreeJSONDeployment `json:"deployments"`
	Transaction *[]string                 `json:"transaction"`
}

type rpmOstreeJSONDeployment struct {
	ID                      string   `json:"id"`
	OSName                  string   `json:"osname"`
	Serial                  int32    `json:"serial"`
	BaseChecksum            *string  `json:"base-checksum"`
	Checksum                string   `json:"checksum"`
	Version                 string   `json:"version"`
	Timestamp               uint64   `json:"timestamp"`
	Booted                  bool     `json:"booted"`
	Staged                  bool     `json:"staged"`
	Origin                  string   `json:"origin"`
	CustomOrigin            []string `json:"custom-origin"`
	ContainerImageReference string   `json:"container-image-reference"`
	RequestedPackages       []string `json:"requested-packages"`
	RequestedBaseRemovals   []string `json:"requested-base-removals"`
}

// parseRpmOstreeStatus parses the JSON output of `rpm-ostree status --json`
// into the normalized Status model.
func parseRpmOstreeStatus(jsonData string) (*Status, error) {
	var raw rpmOstreeJSONStatus
	if err := json.Unmarshal([]byte(jsonData), &raw); err != nil {
		return nil, fmt.Errorf("failed to parse rpm-ostree status JSON: %w", err)
	}

	status := &Status{
		Kind: RpmOstree,
	}

	// Determine idle state from the transaction field
	if raw.Transaction == nil {
		status.State = stateIdle
	} else {
		status.State = "busy"
	}

	for i := range raw.Deployments {
		d := convertRpmOstreeDeployment(&raw.Deployments[i])
		switch {
		case raw.Deployments[i].Booted:
			status.Booted = d
		case raw.Deployments[i].Staged:
			status.Staged = d
		case status.Rollback == nil:
			// The first non-booted, non-staged deployment is the rollback
			status.Rollback = d
		}
	}

	return status, nil
}

// convertRpmOstreeDeployment converts a raw rpm-ostree JSON deployment into the normalized Deployment model.
func convertRpmOstreeDeployment(raw *rpmOstreeJSONDeployment) *Deployment {
	d := &Deployment{
		Version:             raw.Version,
		Checksum:            raw.Checksum,
		LayeredPackages:     raw.RequestedPackages,
		RemovedBasePackages: raw.RequestedBaseRemovals,
	}

	if raw.Timestamp > 0 {
		d.Timestamp = time.Unix(int64(raw.Timestamp), 0)
	}

	if raw.BaseChecksum != nil {
		d.Checksum = *raw.BaseChecksum
	}

	// Ensure slices are never nil for consistent comparisons
	if d.LayeredPackages == nil {
		d.LayeredPackages = []string{}
	}
	if d.RemovedBasePackages == nil {
		d.RemovedBasePackages = []string{}
	}

	d.Image = parseContainerImageReference(raw.ContainerImageReference)

	return d
}

// parseContainerImageReference parses an ostree container image reference string
// like "ostree-unverified-registry:quay.io/org/image@sha256:abc" into the normalized Image model.
// It strips transport prefixes to produce a clean pull spec in Image.Reference.
func parseContainerImageReference(raw string) Image {
	if raw == "" {
		return Image{}
	}

	img := Image{Raw: raw}

	// Parse the ostree image reference scheme.
	// Known prefixes: ostree-unverified-registry:, ostree-unverified-image:, ostree-image-signed:,
	// ostree-remote-registry:<remote>:, ostree-remote-image:<remote>:
	//
	// After stripping the prefix we may still have a containers-storage: or registry: transport.
	ref := raw
	transport := ""

	switch {
	case strings.HasPrefix(ref, "ostree-unverified-registry:"):
		ref = strings.TrimPrefix(ref, "ostree-unverified-registry:")
		transport = transportRegistry
	case strings.HasPrefix(ref, "ostree-image-signed:"):
		ref = strings.TrimPrefix(ref, "ostree-image-signed:")
	case strings.HasPrefix(ref, "ostree-unverified-image:"):
		ref = strings.TrimPrefix(ref, "ostree-unverified-image:")
	case strings.HasPrefix(ref, "ostree-remote-registry:"):
		ref = strings.TrimPrefix(ref, "ostree-remote-registry:")
		// Format is remote:image — strip the remote name
		if idx := strings.Index(ref, ":"); idx >= 0 {
			ref = ref[idx+1:]
		}
		transport = transportRegistry
	case strings.HasPrefix(ref, "ostree-remote-image:"):
		ref = strings.TrimPrefix(ref, "ostree-remote-image:")
		// Format is remote:transport:image — strip the remote name
		if idx := strings.Index(ref, ":"); idx >= 0 {
			ref = ref[idx+1:]
		}
	}

	// Now ref might still have a transport prefix like "containers-storage:" or "docker://"
	switch {
	case strings.HasPrefix(ref, "containers-storage:"):
		ref = strings.TrimPrefix(ref, "containers-storage:")
		transport = "containers-storage"
	case strings.HasPrefix(ref, "docker://"):
		ref = strings.TrimPrefix(ref, "docker://")
		transport = transportRegistry
	case strings.HasPrefix(ref, "registry:"):
		ref = strings.TrimPrefix(ref, "registry:")
		transport = transportRegistry
	case strings.HasPrefix(ref, "oci:"):
		ref = strings.TrimPrefix(ref, "oci:")
		transport = "oci"
	default:
		// If we stripped an ostree-unverified-registry: earlier, transport is already set
		// and ref is the bare image. If no known prefix matched, treat as registry.
		if transport == "" {
			transport = transportRegistry
		}
	}

	img.Reference = ref
	img.Transport = transport
	return img
}
