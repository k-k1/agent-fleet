package session

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// readFileNoAtime is os.ReadFile that leaves the access time alone. Only the file's owner may ask
// for that, and a filesystem may not know the flag, so any refusal but "no such file" falls back to
// an ordinary read, whose answer stands.
func readFileNoAtime(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOATIME, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err != nil {
		return os.ReadFile(path)
	}
	defer f.Close()
	return io.ReadAll(f)
}
