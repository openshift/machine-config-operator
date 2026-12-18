package bootmanager

import (
	"fmt"
	"sync"
)

// Detect probes the node and returns the appropriate Manager.
func Detect(exec Executor) (Manager, error) {
	kind, err := detectKind(exec)
	if err != nil {
		return nil, err
	}
	return NewManager(kind, exec)
}

// NewManager returns a Manager for kind bound to exec.
func NewManager(kind Kind, exec Executor) (Manager, error) {
	switch kind {
	case RpmOstree:
		return NewRpmOstreeManager(exec), nil
	default:
		return nil, fmt.Errorf("unsupported boot manager kind %q", kind)
	}
}

func detectKind(exec Executor) (Kind, error) {
	_, _, err := exec.DebugNodeWithChrootStd("rpm-ostree", "status", "--json")
	if err == nil {
		return RpmOstree, nil
	}

	return "", fmt.Errorf("no supported boot manager found on node (bootc detection not yet implemented)")
}

// DetectorCache caches the detected manager kind per node name so detection runs at most once per node.
type DetectorCache struct {
	mu    sync.Mutex
	cache map[string]Kind
}

// NewDetectorCache creates a new empty cache.
func NewDetectorCache() *DetectorCache {
	return &DetectorCache{cache: make(map[string]Kind)}
}

// CachedDetect returns a manager bound to exec, using the cached kind when this node was already probed.
func (dc *DetectorCache) CachedDetect(nodeName string, exec Executor) (Manager, error) {
	dc.mu.Lock()
	defer dc.mu.Unlock()

	kind, ok := dc.cache[nodeName]
	if !ok {
		var err error
		kind, err = detectKind(exec)
		if err != nil {
			return nil, err
		}
		dc.cache[nodeName] = kind
	}

	return NewManager(kind, exec)
}
