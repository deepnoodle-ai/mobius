//go:build unix

package action

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

var (
	gitCacheMu    sync.Mutex
	gitCacheSems  = map[string]chan struct{}{}
)

func gitCacheProcessSem(cacheDir string) chan struct{} {
	gitCacheMu.Lock()
	defer gitCacheMu.Unlock()
	sem, ok := gitCacheSems[cacheDir]
	if !ok {
		sem = make(chan struct{}, 1)
		gitCacheSems[cacheDir] = sem
	}
	return sem
}

// lockGitCache serializes mutations of a shared bare object cache both across
// goroutines in this worker and across processes sharing the workspace, while
// honoring ctx cancellation.
func lockGitCache(ctx context.Context, cacheDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(cacheDir), 0o755); err != nil {
		return nil, fmt.Errorf("prepare git cache dir: %w", err)
	}
	sem := gitCacheProcessSem(cacheDir)
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	lockPath := cacheDir + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		<-sem
		return nil, fmt.Errorf("open git cache lock: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			<-sem
			return nil, fmt.Errorf("lock git cache: %w", err)
		}
		if err := sleepContext(ctx, 25*time.Millisecond); err != nil {
			_ = f.Close()
			<-sem
			return nil, err
		}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		<-sem
	}, nil
}
