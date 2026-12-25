package spacex

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// subfolderMaxBytes bounds a sub-folder's name well below the 255 bytes a file system allows.
const subfolderMaxBytes = 100

// ErrSubfolderExists is what MakeSubfolder answers when something is at that name already.
var ErrSubfolderExists = errors.New("the space already has an entry with that name")

// ValidSubfolder reports whether name can be a child session's folder inside a space (ADR 0142,
// the sub-folder amendment): one path element of letters and digits of any script, with '-', '_'
// and '.' between them. AttachmentsDir is the space's own. Neither a leading '.' nor a leading '-'
// passes, so a name is never an agent's settings folder or read as an option.
func ValidSubfolder(name string) bool {
	if name == "" || len(name) > subfolderMaxBytes || !utf8.ValidString(name) || strings.EqualFold(name, AttachmentsDir) {
		return false
	}
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for i, r := range name {
		switch {
		case alnum(r):
		case i == 0:
			return false
		case !unicode.IsMark(r) && !strings.ContainsRune("-_.", r):
			return false
		}
	}
	return !strings.HasSuffix(name, ".")
}

// MakeSubfolder makes the new folder name directly inside the space in folder. The mkdir is what
// gives the folder to one caller: a name that is taken, by a folder, a file or a link, answers
// ErrSubfolderExists and is left alone. It holds the lock a delete of the space takes, so the
// folder is never made in one that is being moved to the trash.
func MakeSubfolder(folder, name string) error {
	if !ValidFolder(folder) || !ValidSubfolder(name) {
		return errors.New("not a space folder and sub-folder name")
	}
	lifeMu.RLock()
	defer lifeMu.RUnlock()
	top, err := os.OpenRoot(Root())
	if err != nil {
		return err
	}
	defer top.Close()
	sp, err := top.OpenRoot(folder)
	if err != nil {
		return notExistIsNotFound(err)
	}
	defer sp.Close()
	if fi, err := sp.Lstat(MarkerFile); err != nil || !fi.Mode().IsRegular() {
		return ErrNotFound
	}
	if err := sp.Mkdir(name, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrSubfolderExists
		}
		return err
	}
	return nil
}
