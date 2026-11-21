//go:build darwin

package exportfile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"dbeer/helper/internal/protocol"
	"golang.org/x/sys/unix"
)

// exclusiveExport retains both directories, so a renamed or replaced parent
// cannot redirect publication or cleanup to another directory.
type exclusiveExport struct {
	parent    *os.File
	stage     *os.File
	path      string
	stageName string
}

const newExportName = "output"

func newExclusiveExport(request protocol.ExportRequest) (*exclusiveExport, *os.File, error) {
	if !request.ValidForDuckDBRunToFile() && !request.ValidForDuckDBParquet() {
		return nil, nil, ErrInvalidRequest
	}
	path := filepath.Dir(request.Path)
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return nil, nil, ErrIO
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, ErrIO
	}
	parent := os.NewFile(uintptr(fd), path)
	d := &exclusiveExport{parent: parent, path: request.Path}
	fail := func() (*exclusiveExport, *os.File, error) {
		d.close()
		return nil, nil, ErrIO
	}
	identity, err := fileIdentity(parent)
	var filesystem unix.Statfs_t
	if err != nil || identity != *request.Destination.ParentIdentity ||
		unix.Fstatfs(fd, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 ||
		!d.parentCurrent() {
		return fail()
	}
	var entry unix.Stat_t
	if !errors.Is(unix.Fstatat(fd, filepath.Base(d.path), &entry, unix.AT_SYMLINK_NOFOLLOW), unix.ENOENT) {
		return fail()
	}
	var random [16]byte
	rand.Read(random[:])
	name := fmt.Sprintf(".dbeer-export-%x", random)
	if err := unix.Mkdirat(fd, name, 0700); err != nil {
		return fail()
	}
	stageFD, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail()
	}
	d.stage, d.stageName = os.NewFile(uintptr(stageFD), name), name
	out, err := unix.Openat(stageFD, newExportName, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fail()
	}
	return d, os.NewFile(uintptr(out), newExportName), nil
}

func (d *exclusiveExport) parentCurrent() bool {
	path := filepath.Dir(d.path)
	real, err := filepath.EvalSymlinks(path)
	info, statErr := d.parent.Stat()
	current, pathErr := os.Lstat(path)
	return err == nil && real == path && statErr == nil && pathErr == nil && os.SameFile(info, current)
}

func sameExclusiveFile(name string, fd int, original os.FileInfo) bool {
	var current unix.Stat_t
	record, ok := original.Sys().(*syscall.Stat_t)
	return ok && unix.Fstatat(fd, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		current.Dev == record.Dev && current.Ino == record.Ino && current.Size == original.Size() &&
		current.Mtim.Sec == record.Mtimespec.Sec && current.Mtim.Nsec == record.Mtimespec.Nsec &&
		current.Mode&unix.S_IFMT == unix.S_IFREG && current.Nlink == 1
}

func (d *exclusiveExport) publish(original os.FileInfo) error {
	parent, stage := int(d.parent.Fd()), int(d.stage.Fd())
	base := filepath.Base(d.path)
	if !sameExclusiveFile(newExportName, stage, original) || !d.parentCurrent() {
		return ErrIO
	}
	if err := unix.RenameatxNp(stage, newExportName, parent, base, unix.RENAME_EXCL); err != nil {
		return ErrIO
	}
	if unix.Fsync(parent) != nil || !d.parentCurrent() || !sameExclusiveFile(base, parent, original) {
		return ErrPublicationUnknown
	}
	return nil
}

func (d *exclusiveExport) close() {
	if d.stage != nil {
		stage, parent := int(d.stage.Fd()), int(d.parent.Fd())
		_ = unix.Unlinkat(stage, newExportName, 0)
		var opened, named unix.Stat_t
		if unix.Fstat(stage, &opened) == nil && unix.Fstatat(parent, d.stageName, &named, unix.AT_SYMLINK_NOFOLLOW) == nil &&
			opened.Dev == named.Dev && opened.Ino == named.Ino {
			_ = unix.Unlinkat(parent, d.stageName, unix.AT_REMOVEDIR)
		}
		_ = d.stage.Close()
		d.stage = nil
	}
	if d.parent != nil {
		_ = d.parent.Close()
		d.parent = nil
	}
}
