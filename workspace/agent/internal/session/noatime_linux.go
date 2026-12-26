package session

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// readFileNoAtime is os.ReadFile that leaves the access time alone. Only the file's owner may ask
// for that, so a refusal falls back to an ordinary read.
func readFileNoAtime(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOATIME, 0)
	if errors.Is(err, os.ErrPermission) {
		return os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
