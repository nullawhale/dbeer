//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"dbeer/helper/internal/protocol"
	"golang.org/x/sys/unix"
)

var ErrBackupOutcomeUnknown = errors.New("The DuckDB backup may have been published. Inspect the selected destination before trying again.")

var errBackupSourceChanged = errors.New("The selected DuckDB database or its WAL changed during backup.")

const (
	backupWAL        = ".wal"
	backupCheckpoint = ".wal.checkpoint"
	backupChunkSize  = 256 << 10
)

// The caller retains its original native read-only lock and sole-owner
// reservation until the backup settles. Verify rechecks that owner.
type fileBackupOwner struct {
	resolved string
	identity fileIdentity
	verify   func(context.Context) error
	files    *backupSourceHandles
}

// Darwin fcntl locks are process-associated: closing any descriptor on the
// same inode can release the native database's lock. Retain these handles
// until after the original native database is closed, even on refusal.
type backupSourceHandles struct {
	main, wal *os.File
}

func (h *backupSourceHandles) pin(directory int, name string, optional bool) (*os.File, error) {
	slot := &h.main
	if optional {
		slot = &h.wal
	}
	if *slot != nil {
		return *slot, nil
	}
	fd, err := unix.Openat(directory, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if optional && errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, errBackupSourceChanged
	}
	*slot = os.NewFile(uintptr(fd), name)
	return *slot, nil
}

func (h *backupSourceHandles) close() {
	for _, file := range []*os.File{h.main, h.wal} {
		if file != nil {
			_ = file.Close()
		}
	}
}

type backupSnapshotFile struct {
	file     *os.File
	stat     unix.Stat_t
	sum      [sha256.Size]byte
	copyStat unix.Stat_t
}

type backupSnapshot struct {
	directory int
	parent    string
	base      string
	main      backupSnapshotFile
	wal       backupSnapshotFile
}

func openBackupSnapshot(owner fileBackupOwner) (*backupSnapshot, error) {
	parent, base := filepath.Dir(owner.resolved), filepath.Base(owner.resolved)
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errBackupSourceChanged
	}
	snapshot := &backupSnapshot{directory: fd, parent: parent, base: base}
	snapshot.main, err = openBackupSnapshotFile(owner.files, fd, base, false)
	if err != nil || snapshot.main.stat.Dev != owner.identity.device || snapshot.main.stat.Ino != owner.identity.inode {
		snapshot.close()
		return nil, errBackupSourceChanged
	}
	lock := unix.Flock_t{Type: unix.F_RDLCK, Whence: io.SeekStart}
	if unix.FcntlFlock(snapshot.main.file.Fd(), unix.F_SETLK, &lock) != nil {
		snapshot.close()
		return nil, errors.New("Cannot retain the native read lock for DuckDB backup.")
	}
	snapshot.wal, err = openBackupSnapshotFile(owner.files, fd, base+backupWAL, true)
	if err != nil || snapshot.wal.file != nil && snapshot.wal.stat.Dev != snapshot.main.stat.Dev ||
		!snapshot.samePaths() {
		snapshot.close()
		return nil, errBackupSourceChanged
	}
	return snapshot, nil
}

func openBackupSnapshotFile(handles *backupSourceHandles, directory int, name string, optional bool) (backupSnapshotFile, error) {
	file, err := handles.pin(directory, name, optional)
	original := backupSnapshotFile{file: file}
	if err != nil || file == nil {
		return original, err
	}
	if unix.Fstat(int(file.Fd()), &original.stat) != nil || original.stat.Nlink != 1 ||
		original.stat.Size < 0 || original.stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return original, errBackupSourceChanged
	}
	return original, nil
}

func (s *backupSnapshot) close() {
	_ = unix.Close(s.directory)
}

func absentBackupEntry(directory int, name string) bool {
	var entry unix.Stat_t
	return errors.Is(unix.Fstatat(directory, name, &entry, unix.AT_SYMLINK_NOFOLLOW), unix.ENOENT)
}

func sameBackupStat(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Nlink == b.Nlink && a.Mode == b.Mode &&
		a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func (f backupSnapshotFile) samePath(directory int, name string) bool {
	if f.file == nil {
		return absentBackupEntry(directory, name)
	}
	var open, current unix.Stat_t
	return unix.Fstat(int(f.file.Fd()), &open) == nil && sameBackupStat(open, f.stat) &&
		unix.Fstatat(directory, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil && sameBackupStat(current, f.stat)
}

func (s *backupSnapshot) samePaths() bool {
	return sameDirectory(s.directory, s.parent) && s.main.samePath(s.directory, s.base) &&
		s.wal.samePath(s.directory, s.base+backupWAL) && absentBackupEntry(s.directory, s.base+backupCheckpoint)
}

type backupRead struct {
	ctx context.Context
	io.Reader
}

func (r backupRead) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func backupDigest(ctx context.Context, file *os.File, size int64, output io.Writer, buffer []byte) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	digest := sha256.New()
	if output == nil {
		output = digest
	} else {
		output = io.MultiWriter(output, digest)
	}
	reader := backupRead{ctx, io.NewSectionReader(file, 0, size)}
	count, err := io.CopyBuffer(output, reader, buffer)
	if err != nil {
		return result, err
	}
	if count != size {
		return result, errBackupSourceChanged
	}
	copy(result[:], digest.Sum(nil))
	return result, ctx.Err()
}

func (f *backupSnapshotFile) copy(ctx context.Context, directory int, name string, buffer []byte) error {
	if f.file == nil {
		return nil
	}
	fd, err := unix.Openat(directory, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return errors.New("Cannot reserve the private DuckDB backup file.")
	}
	target := os.NewFile(uintptr(fd), name)
	defer target.Close()
	f.sum, err = backupDigest(ctx, f.file, f.stat.Size, target, buffer)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errBackupSourceChanged) {
			return err
		}
		return errors.New("Cannot copy the DuckDB backup to the selected volume.")
	}
	targetSum, err := backupDigest(ctx, target, f.stat.Size, nil, buffer)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || f.sum != targetSum || target.Sync() != nil ||
		unix.Fstat(fd, &f.copyStat) != nil || f.copyStat.Size != f.stat.Size || f.copyStat.Nlink != 1 {
		return errors.New("Cannot verify and sync the copied DuckDB backup bytes.")
	}
	return nil
}

func (f backupSnapshotFile) sameCopy(directory int, name string) bool {
	if f.file == nil {
		return absentBackupEntry(directory, name)
	}
	var current unix.Stat_t
	return unix.Fstatat(directory, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil && sameBackupStat(current, f.copyStat)
}

func (s *backupSnapshot) verify(ctx context.Context, buffer []byte) error {
	if !s.samePaths() {
		return errBackupSourceChanged
	}
	for _, original := range []*backupSnapshotFile{&s.main, &s.wal} {
		if original.file == nil {
			continue
		}
		repeated, err := backupDigest(ctx, original.file, original.stat.Size, nil, buffer)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || repeated != original.sum {
			return errBackupSourceChanged
		}
	}
	if !s.samePaths() {
		return errBackupSourceChanged
	}
	return nil
}

func backupDestinationFree(directory int, base string) bool {
	return absentBackupEntry(directory, base) && backupSidecarsAbsent(directory, base)
}

func backupSidecarsAbsent(directory int, base string) bool {
	return absentBackupEntry(directory, base+backupWAL) && absentBackupEntry(directory, base+backupCheckpoint)
}

func (s *backupSnapshot) isSourceSidecar(directory int, base string) bool {
	// Look up the stem through the filesystem so case-insensitive or
	// normalization-insensitive paths are compared by their actual identity.
	for _, suffix := range []string{backupWAL, backupCheckpoint} {
		if len(base) <= len(suffix) || !strings.EqualFold(base[len(base)-len(suffix):], suffix) {
			continue
		}
		var entry unix.Stat_t
		if unix.Fstatat(directory, base[:len(base)-len(suffix)], &entry, 0) == nil &&
			entry.Dev == s.main.stat.Dev && entry.Ino == s.main.stat.Ino {
			return true
		}
	}
	return false
}

func physicalFileBackup(ctx context.Context, owner fileBackupOwner, path string, restore func(context.Context, string) error) error {
	if !(protocol.DuckDBSettings{Path: path}).Valid() || filepath.Clean(path) != path {
		return errors.New("Choose a new local DuckDB file for the backup.")
	}
	if err := owner.verify(ctx); err != nil {
		return err
	}
	snapshot, err := openBackupSnapshot(owner)
	if err != nil {
		return err
	}
	defer snapshot.close()

	selectedParent := filepath.Dir(path)
	parent, err := filepath.EvalSymlinks(selectedParent)
	if err != nil {
		return errors.New("The selected DuckDB backup directory is unavailable.")
	}
	parentFD, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("The selected DuckDB backup directory is unavailable.")
	}
	defer unix.Close(parentFD)
	var filesystem unix.Statfs_t
	if unix.Fstatfs(parentFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 {
		return errors.New("Choose a DuckDB backup destination on a local filesystem.")
	}
	base := filepath.Base(path)
	if !backupDestinationFree(parentFD, base) || snapshot.isSourceSidecar(parentFD, base) {
		return errors.New("The selected DuckDB backup path or its sidecar files are unavailable.")
	}

	var random [16]byte
	rand.Read(random[:])
	stageName := fmt.Sprintf(".dbeer-duckdb-backup-%x", random)
	if err := unix.Mkdirat(parentFD, stageName, 0700); err != nil {
		return errors.New("Cannot reserve a private DuckDB backup directory.")
	}
	defer unix.Unlinkat(parentFD, stageName, unix.AT_REMOVEDIR)
	stageFD, err := unix.Openat(parentFD, stageName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("Cannot open the private DuckDB backup directory.")
	}
	defer unix.Close(stageFD)
	defer unix.Unlinkat(stageFD, base, 0)
	defer unix.Unlinkat(stageFD, base+backupWAL, 0)
	defer unix.Unlinkat(stageFD, base+backupCheckpoint, 0)

	buffer := make([]byte, backupChunkSize)
	if err := snapshot.main.copy(ctx, stageFD, base, buffer); err != nil {
		return err
	}
	if err := snapshot.wal.copy(ctx, stageFD, base+backupWAL, buffer); err != nil {
		return err
	}
	if !snapshot.samePaths() {
		return errBackupSourceChanged
	}

	stagePath := filepath.Join(parent, stageName)
	if !sameDirectory(parentFD, selectedParent) || !sameDirectory(stageFD, stagePath) ||
		!snapshot.main.sameCopy(stageFD, base) || !snapshot.wal.sameCopy(stageFD, base+backupWAL) {
		return errors.New("The selected DuckDB backup directory moved.")
	}
	// Use the selected basename before reopening to preserve its DuckDB name.
	if err := restore(ctx, filepath.Join(stagePath, base)); err != nil {
		return err
	}
	staged, err := verifyStagedFile(stageFD, stagePath, base)
	if err != nil {
		return err
	}
	if staged.Dev != snapshot.main.copyStat.Dev || staged.Ino != snapshot.main.copyStat.Ino {
		return errors.New("The restored DuckDB backup file changed identity.")
	}

	if err := owner.verify(ctx); err != nil {
		return err
	}
	if err := snapshot.verify(ctx, buffer); err != nil {
		return err
	}
	if !sameDirectory(parentFD, selectedParent) || !sameDirectory(stageFD, stagePath) ||
		!stagedBackupAt(stageFD, base, staged) || !backupDestinationFree(parentFD, base) {
		return errors.New("The selected DuckDB backup directory or destination changed.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.RenameatxNp(stageFD, base, parentFD, base, unix.RENAME_EXCL); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errors.New("The selected DuckDB backup destination already exists.")
		}
		if stagedBackupAt(stageFD, base, staged) {
			return errors.New("Cannot publish the private DuckDB backup at the selected destination.")
		}
		return ErrBackupOutcomeUnknown
	}
	if unix.Fsync(parentFD) != nil || !sameDirectory(parentFD, selectedParent) ||
		!stagedBackupAt(parentFD, base, staged) || !backupSidecarsAbsent(parentFD, base) {
		return ErrBackupOutcomeUnknown
	}
	return nil
}

func stagedBackupAt(directory int, name string, staged unix.Stat_t) bool {
	// A rename may change ctime, so check identity and the data stamp.
	var current unix.Stat_t
	return unix.Fstatat(directory, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		current.Dev == staged.Dev && current.Ino == staged.Ino && current.Nlink == 1 &&
		current.Size == staged.Size && current.Mode == staged.Mode && current.Mtim == staged.Mtim
}
