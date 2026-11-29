package fleet

import (
	"context"
	"sync"
	"time"
)

// Workspace sizes measured with du, for clusters whose kubelet can't say
// (a local-path workspace is a folder on the node's disk, and the kubelet
// reports the whole disk). du walks every file, so each workspace is
// measured in the background at most every sizeEvery, and Monitor shows
// the last answer meanwhile.
const (
	sizeEvery   = 5 * time.Minute
	sizeTimeout = 45 * time.Second
)

type sizeEntry struct {
	gb       float64
	at       time.Time
	inflight bool
}

var wsSizes = struct {
	mu sync.Mutex
	m  map[string]*sizeEntry
}{m: map[string]*sizeEntry{}}

// workspaceSize returns the last measured size of a pod's workspace in GB
// (-1 when never measured) and starts a new measurement when that one is
// missing or old.
func (c *Client) workspaceSize(pod string) float64 {
	if c.Kube.RESTConfig == nil {
		return -1 // no way to exec (a fake client in tests)
	}
	key := c.Kube.RESTConfig.Host + "/" + c.Kube.Namespace + "/" + pod
	wsSizes.mu.Lock()
	defer wsSizes.mu.Unlock()
	e := wsSizes.m[key]
	if e == nil {
		e = &sizeEntry{gb: -1}
		wsSizes.m[key] = e
	}
	if !e.inflight && time.Since(e.at) > sizeEvery {
		e.inflight = true
		go c.measure(key, pod, e)
	}
	return e.gb
}

func (c *Client) measure(key, pod string, e *sizeEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), sizeTimeout)
	defer cancel()
	b, err := c.WorkspaceBytes(ctx, pod)
	wsSizes.mu.Lock()
	defer wsSizes.mu.Unlock()
	e.inflight, e.at = false, time.Now() // a failure also waits sizeEvery
	if err == nil {
		e.gb = float64(b) / gib
	}
	if len(wsSizes.m) > 500 { // pods come and go; forget the oldest
		for k, v := range wsSizes.m {
			if k != key && !v.inflight && time.Since(v.at) > sizeEvery {
				delete(wsSizes.m, k)
			}
		}
	}
}
