//go:build !linux

package session

import "os"

func readFileNoAtime(path string) ([]byte, error) { return os.ReadFile(path) }
