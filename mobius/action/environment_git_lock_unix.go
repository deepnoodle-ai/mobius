//go:build unix

package action

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

var (
	gitCacheMu    sync.Mutex
	gitCacheLocks = map[string]*sync.Mutex{}
)

func gitCacheProcessLock(cacheDir string) *sync.Mutex {
	gitCacheMu.Lock()
	defer gitCacheMu.Unlock()
	mu, ok := gitCacheLocks[cacheDir]
	if !ok {
		mu = &sync.Mutex{}
		gitCacheLocks[cacheDir] = mu
	}
	return mu
}

// lockGitCache serializes mutations of a shared bare object cache both across
// goroutines in this worker and across processes sharing the workspace.
func lockGitCache(cacheDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0o755); err != nil {
		return nil, fmt.Errorf("prepare git cache dir: %w", err)
	}
	mu := gitCacheProcessLock(cacheDir)
	mu.Lock()

	lockPath := cacheDir + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("open git cache lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		mu.Unlock()
		return nil, fmt.Errorf("lock git cache: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		mu.Unlock()
	}, nil
}
