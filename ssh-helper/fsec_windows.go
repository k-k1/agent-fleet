//go:build windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func currentUserSID() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid, nil
}

// createPrivate makes a new file whose access list is set by the create call itself: protected
// from inheritance and granting only the current user. No handle exists before the list does.
func createPrivate(dir string) (*os.File, error) {
	sid, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, ".tmp-"+hex.EncodeToString(b[:]))
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), name), nil
}

// openPrivate opens a secret for reading and judges the object behind the handle it got: not a
// reparse point (a link or junction), and an access list that grants nobody but the user, the
// local system and Administrators. An unreadable or missing list is refused.
func openPrivate(path string) (*os.File, error) {
	sid, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*os.File, error) {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fail(err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return fail(fmt.Errorf("%s is not a regular file (or is a link)", path))
	}
	if err := checkHandleSecurity(h, path, sid); err != nil {
		return fail(err)
	}
	return os.NewFile(uintptr(h), path), nil
}

// checkHandleSecurity judges the object behind an open handle: its owner is the user (or
// Administrators) and its access list grants nobody else. An unreadable or missing list is refused.
// The owner matters: an owner can rewrite the list later, whatever it says now.
func checkHandleSecurity(h windows.Handle, path string, sid *windows.SID) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: cannot read its security descriptor: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%s: cannot read its owner", path)
	}
	if o := owner.String(); o != sid.String() && o != sidAdministrators {
		return fmt.Errorf("%s belongs to another account (%s)", path, o)
	}
	dacl, _, err := sd.DACL()
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		return fmt.Errorf("%s: cannot read its access list: %w", path, err)
	}
	var entries []aclEntry
	if dacl != nil {
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, i, &ace); err != nil {
				return err
			}
			// Only allow and deny entries carry a SID at this offset; any other kind is treated
			// as an allow entry for an unknown trustee, which fails closed.
			e := aclEntry{allow: ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE, mask: uint32(ace.Mask), sid: "unknown"}
			if ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
				e.sid = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
			}
			entries = append(entries, e)
		}
	}
	if err := aclTooWide(entries, dacl != nil, sid.String()); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// makePrivateDir creates a directory whose access list is set by the create call: protected from
// inheritance, the current user only. An existing directory is left to checkPrivateDir.
func makePrivateDir(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return nil
}

// checkPrivateDir refuses a directory that is a link or junction, is owned by another account, or
// whose access list lets anyone else in (and so replace what is inside).
func checkPrivateDir(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return &os.PathError{Op: "stat", Path: path, Err: os.ErrNotExist}
		}
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is not a plain directory (a link or junction is refused)", path)
	}
	return checkHandleSecurity(h, path, sid)
}

// tryLock takes an exclusive lock on an open file without waiting.
func tryLock(f *os.File) error {
	var ol windows.Overlapped
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errLocked
	}
	return err
}

func unlock(f *os.File) {
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}

// openLockFile opens (and with create, makes) a lock file with FILE_FLAG_OPEN_REPARSE_POINT, so a
// link in the last component is opened as the link itself, and then refuses it from the handle's
// own attributes. os.OpenFile would follow the link.
func openLockFile(path string, create bool) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	disp := uint32(windows.OPEN_EXISTING)
	if create {
		disp = windows.OPEN_ALWAYS
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, disp,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil || notPlainFile(info.FileAttributes) {
		_ = windows.CloseHandle(h)
		if err == nil {
			err = fmt.Errorf("%s is not a regular file (or is a link)", path)
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// replaceFile puts from in place of to with POSIX rename semantics (FileRenameInfoEx with
// REPLACE_IF_EXISTS | POSIX_SEMANTICS, NTFS on Windows 10 1809 and later): the name is switched in
// one step, so a reader never finds it missing, and a handle that is already open on the old file
// keeps reading the old contents. The ordinary rename (MoveFileEx) makes no such promise. There is
// no fallback to it: a volume or a Windows that does not support this, a read-only target, or a
// reader that opened the file without FILE_SHARE_DELETE all make this fail with the old file
// untouched, and the caller reports it.
func replaceFile(from, to string) error {
	toAbs, err := filepath.Abs(to)
	if err != nil {
		return err
	}
	name, err := windows.UTF16FromString(toAbs)
	if err != nil {
		return err
	}
	name = name[:len(name)-1] // the length is in bytes and excludes the terminator
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(src, windows.DELETE|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	// FILE_RENAME_INFO: Flags, RootDirectory, FileNameLength, FileName[]. The buffer is made of
	// uint64s so the handle field is aligned the way the API expects.
	type renameInfo struct {
		Flags          uint32
		RootDirectory  windows.Handle
		FileNameLength uint32
		FileName       [1]uint16
	}
	size := int(unsafe.Offsetof(renameInfo{}.FileName)) + len(name)*2 + 2
	buf := make([]uint64, (size+7)/8)
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	info.FileNameLength = uint32(len(name) * 2)
	copy(unsafe.Slice(&info.FileName[0], len(name)), name)
	if err := windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, (*byte)(unsafe.Pointer(&buf[0])), uint32(size)); err != nil {
		return fmt.Errorf("replace %s: %w", filepath.Base(to), err)
	}
	return nil
}

// syncDir does nothing on Windows: there is no way to flush a directory. The new file's contents
// are flushed before the switch (FlushFileBuffers through File.Sync), and NTFS journals the
// switch itself, so a power loss leaves the old file or the new one. What this API does not
// promise is which of the two, which is why the helper reads both forms.
func syncDir(string) error { return nil }
