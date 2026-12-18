package main

import (
	"errors"
	"fmt"
)

// aclEntry is one access-control entry of a Windows file, reduced to what the decision needs.
type aclEntry struct {
	sid   string // SID in its S-1-… text form
	allow bool   // an allow entry; deny entries only narrow access
	mask  uint32
}

const (
	sidLocalSystem    = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
)

// aclTooWide returns an error when the access list lets anyone but the owning user (and the
// local system account, which no list can exclude) read or change the file. A missing list means
// "everyone" on Windows. The decision is pure so it is tested on every OS; the Windows file only
// gathers the entries.
func aclTooWide(entries []aclEntry, hasDACL bool, userSID string) error {
	if !hasDACL {
		return errors.New("the file has no access list, which grants access to everyone")
	}
	for _, e := range entries {
		if !e.allow || e.mask == 0 {
			continue
		}
		if e.sid != userSID && e.sid != sidLocalSystem && e.sid != sidAdministrators {
			return fmt.Errorf("the access list also grants access to %s", e.sid)
		}
	}
	return nil
}

// Windows file attribute bits the lock-file check looks at.
const (
	attrDirectory    = 0x10
	attrReparsePoint = 0x400
)

// notPlainFile is true for attributes of a directory or a link of any kind (a symbolic link, a
// junction, a mount point). The decision is pure so it is tested on every OS; the Windows file
// only reads the attributes from the open handle.
func notPlainFile(attrs uint32) bool { return attrs&(attrDirectory|attrReparsePoint) != 0 }
