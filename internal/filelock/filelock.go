// Package filelock serializes the read-modify-write sequences on a file
// between goroutines and between paq processes.
package filelock

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RetryInterval and Timeout control how long Lock waits for another process's
// lock to clear. Vars (not consts) so tests can shrink the timeout.
var (
	RetryInterval = 100 * time.Millisecond
	Timeout       = 5 * time.Second
)

// mu serializes the goroutines of this process, which would otherwise poll
// for each other's lock file.
var mu sync.Mutex

// Lock takes the lock on path, a "<path>.lock" file next to it whose directory
// is created if missing, and returns the function that releases it. A
// goroutine must release a lock before taking another one.
func Lock(path string) (unlock func(), err error) {
	mu.Lock()
	defer func() {
		if err != nil {
			mu.Unlock()
		}
	}()

	lockPath := path + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, fmt.Errorf("create dir of %s: %w", path, err)
	}

	deadline := time.Now().Add(Timeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			break
		}
		// On Windows, a lock file being deleted refuses access for a moment.
		if !os.IsExist(err) && !(runtime.GOOS == "windows" && os.IsPermission(err)) {
			return nil, fmt.Errorf("create lock file %s: %w", lockPath, err)
		}
		// The lock may have been left behind by a process killed before its
		// cleanup could run: if its owner is gone, drop it and retry.
		if removeStaleLock(lockPath) {
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is locked by another paq process (remove %s if stale)", path, lockPath)
		}
		time.Sleep(RetryInterval)
	}
	return func() {
		// Windows can't delete a file while a waiting process reads its PID.
		for range 10 {
			if err := os.Remove(lockPath); err == nil || os.IsNotExist(err) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Unlock()
	}, nil
}

// removeStaleLock removes lockPath when the PID it contains belongs to a
// process that no longer exists, and reports whether it did. A lock file that
// cannot be read, holds no usable PID, or names a live process is left alone:
// an unreadable owner is assumed alive, so the wait/timeout path still applies.
func removeStaleLock(lockPath string) bool {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	if pid == os.Getpid() || processAlive(pid) {
		return false
	}
	return os.Remove(lockPath) == nil
}
