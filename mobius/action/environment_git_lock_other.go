//go:build !unix

package action

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	gitCacheMu   sync.Mutex
	gitCacheSems = map[string]chan struct{}{}
)

func lockGitCache(ctx context.Context, cacheDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0o755); err != nil {
		return nil, fmt.Errorf("prepare git cache dir: %w", err)
	}
	gitCacheMu.Lock()
	sem, ok := gitCacheSems[cacheDir]
	if !ok {
		sem = make(chan struct{}, 1)
		gitCacheSems[cacheDir] = sem
	}
	gitCacheMu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
