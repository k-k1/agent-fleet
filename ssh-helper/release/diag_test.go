package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestDiagLockPrimitives(t *testing.T) {
	prims := map[string]string{
		"mkdir":   `mkdir "$L" 2>/dev/null`,
		"symlink": `ln -s x "$L" 2>/dev/null`,
		"noclob":  `( set -C; : >"$L" ) 2>/dev/null`,
		"link":    `ln "$S" "$L" 2>/dev/null`,
	}
	for name, cmd := range prims {
		double := 0
		for round := 0; round < 200; round++ {
			d := t.TempDir()
			src := filepath.Join(d, "src")
			os.WriteFile(src, nil, 0o644)
			lock := filepath.Join(d, "lock")
			var wg sync.WaitGroup
			var mu sync.Mutex
			wins := 0
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c := exec.Command("sh", "-c", cmd)
					c.Env = append(os.Environ(), "L="+lock, "S="+src)
					if c.Run() == nil {
						mu.Lock()
						wins++
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
			if wins != 1 {
				double++
			}
		}
		if double > 0 {
			t.Errorf("%s: %d of 200 rounds without exactly one winner", name, double)
		}
	}
	fmt.Println()
}
