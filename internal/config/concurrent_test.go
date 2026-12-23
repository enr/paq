package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// writerEnv makes the test binary act as one of the concurrent paq processes
// of TestConcurrentProcessesKeepEveryEntry, writing the entries it names.
const writerEnv = "PAQ_TEST_WRITE_ENTRY"

func TestMain(m *testing.M) {
	if key := os.Getenv(writerEnv); key != "" {
		PathOverride = os.Getenv("PAQ_TEST_MANIFEST")
		_, err := WriteManifestEntry(key, fmt.Sprintf("[apps.%s]\nversion = \"1\"\n", key), false)
		if err == nil {
			err = WriteLockEntry(key, LockEntry{Version: "1"})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Processes editing the manifest and paq.lock.toml at the same time must not
// overwrite each other's entries.
func TestConcurrentProcessesKeepEveryEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const n = 12
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), fmt.Sprintf("%s=app%d", writerEnv, i), "PAQ_TEST_MANIFEST="+path)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("writer %d: %v\n%s", i, err, out)
			}
		})
	}
	wg.Wait()

	PathOverride = path
	t.Cleanup(func() { PathOverride = "" })
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Apps) != n || len(lock.Apps) != n {
		t.Errorf("%d manifest and %d lock entries left, want %d of each", len(cfg.Apps), len(lock.Apps), n)
	}
}
