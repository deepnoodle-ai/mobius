//go:build !unix

package action

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	gitCacheMu    sync.Mutex
	gitCacheLocks = map[string]*sync.Mutex{}
)

func lockGitCache(cacheDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0o755); err != nil {
		return nil, fmt.Errorf("prepare git cache dir: %w", err)
	}
	gitCacheMu.Lock()
	mu, ok := gitCacheLocks[cacheDir]
	if !ok {
		mu = &sync.Mutex{}
		gitCacheLocks[cacheDir] = mu
	}
	gitCacheMu.Unlock()
	mu.Lock()
	return func() { mu.Unlock() }, nil
}
