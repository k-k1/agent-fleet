//go:build !linux

package session

import (
	"io/fs"
	"time"
)

// metaSig has no implementation here: every listing reads every file.
type metaSig struct{}

func metaSigOf(fs.FileInfo) (metaSig, bool) { return metaSig{}, false }

func (metaSig) settled(time.Time) bool { return false }
