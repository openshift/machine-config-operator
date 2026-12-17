package mustgather

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/openshift/machine-config-operator/devex/cmd/mcdiff/internal/node"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

// NodeReader reads host files from a must-gather archive.
type NodeReader struct {
	mg *MustGather
}

var _ node.Reader = (*NodeReader)(nil)
var _ node.Getter = (*MustGather)(nil)

// GetNode loads a Node object from the must-gather archive. Used to detect the
// node's MachineConfigPool from labels when --pool is not set.
func (m *MustGather) GetNode(ctx context.Context, name string) (*corev1.Node, error) {
	_ = ctx
	if m == nil {
		return nil, fmt.Errorf("must-gather archive is not configured")
	}
	data, p, err := m.findClusterObject("core", "nodes", name)
	if err != nil {
		if !errors.Is(err, errObjectNotFound) {
			return nil, fmt.Errorf("failed to get node %q from must-gather: %w", name, err)
		}
		return nil, fmt.Errorf("failed to get node %q from must-gather: %w: %w", name, node.ErrNodeNotFound, err)
	}
	var n corev1.Node
	if err := decodeBytes(data, &n); err != nil {
		return nil, fmt.Errorf("failed to decode node %q from %s: %w", name, p, err)
	}
	if n.Name == "" {
		n.Name = name
	}
	klog.V(4).Info("loaded Node from must-gather")
	return &n, nil
}

func (r *NodeReader) ReadFile(ctx context.Context, nodeName, filePath string) ([]byte, *int, error) {
	_ = ctx
	if r == nil || r.mg == nil {
		return nil, nil, fmt.Errorf("must-gather node reader is not configured")
	}
	if nodeName == "" {
		return nil, nil, fmt.Errorf("node name must not be empty")
	}
	if err := validateObjectName(nodeName); err != nil {
		return nil, nil, fmt.Errorf("invalid node name: %w", err)
	}
	if filePath == "" || !strings.HasPrefix(filePath, "/") {
		return nil, nil, fmt.Errorf("path %q must be an absolute Unix path", filePath)
	}

	data, mode, ok, err := r.mg.hostSnapshot(nodeName, filePath)
	if err != nil {
		return nil, nil, err
	}
	if ok {
		klog.V(2).Info("reading host file from must-gather snapshot")
		return data, mode, nil
	}

	present, err := r.mg.nodePresent(nodeName)
	if err != nil {
		return nil, nil, err
	}
	if present {
		return nil, nil, fmt.Errorf("file %q is missing on node %q in must-gather: %w", filePath, nodeName, node.ErrFileNotFound)
	}
	return nil, nil, fmt.Errorf("node %q not found in must-gather: %w", nodeName, node.ErrNodeNotFound)
}

func (m *MustGather) hostSnapshot(nodeName, filePath string) ([]byte, *int, bool, error) {
	if err := validateObjectName(nodeName); err != nil {
		return nil, nil, false, err
	}
	cleaned := path.Clean(filePath)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
		return nil, nil, false, fmt.Errorf("invalid host path %q", filePath)
	}
	candidates := []string{
		filepath.Join(m.Root, "nodes", nodeName, "host", rel),
		filepath.Join(m.Root, "host_files", nodeName, rel),
		filepath.Join(m.Root, "machine_config_ondisk", nodeName, "files", rel),
	}
	for _, candidate := range candidates {
		data, info, ok, err := m.readRegular(candidate)
		if err != nil {
			return nil, nil, false, err
		}
		if !ok {
			continue
		}
		mode := int(info.Mode().Perm())
		return data, &mode, true, nil
	}
	return nil, nil, false, nil
}

func (m *MustGather) nodePresent(nodeName string) (bool, error) {
	if err := validateObjectName(nodeName); err != nil {
		return false, err
	}
	if _, _, err := m.findClusterObject("core", "nodes", nodeName); err == nil {
		return true, nil
	} else if !errors.Is(err, errObjectNotFound) {
		return false, err
	}
	dirs := []string{
		filepath.Join(m.Root, "nodes", nodeName),
		filepath.Join(m.Root, "host_files", nodeName),
		filepath.Join(m.Root, "machine_config_ondisk", nodeName),
	}
	for _, d := range dirs {
		ok, err := dirExists(m.Root, d)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}
