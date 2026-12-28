//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
	"golang.org/x/sys/unix"
)

var errLogicalPublicationUnknown = errors.New("The DuckDB logical backup may have been published. Inspect the selected destination before trying again.")

type logicalPublishedArtifact struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type logicalPublishedManifest struct {
	logicalObjects
	Format        string                     `json:"format"`
	FormatVersion int                        `json:"formatVersion"`
	Tables        []logicalTable             `json:"tables"`
	Artifacts     []logicalPublishedArtifact `json:"artifacts"`
}

func (s *Session) BackupDuckDBLogical(ctx context.Context, destination string) (bool, error) {
	owner, release, err := s.reserveBackupOwner()
	if err != nil {
		return false, err
	}
	defer release()
	err = logicalBackupPublish(ctx, owner, destination)
	return errors.Is(err, errLogicalPublicationUnknown), err
}

func logicalBackupPublish(ctx context.Context, source fileBackupOwner, destination string) error {
	if !(protocol.DuckDBBackupRequest{Path: destination}).ValidLogical() {
		return errOwnedLogicalBackup
	}
	selectedParent := filepath.Dir(destination)
	parent, err := filepath.EvalSymlinks(selectedParent)
	if err != nil {
		return errOwnedLogicalBackup
	}
	parentFD, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errOwnedLogicalBackup
	}
	defer unix.Close(parentFD)
	var filesystem unix.Statfs_t
	base := filepath.Base(destination)
	if unix.Fstatfs(parentFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 || !absentBackupEntry(parentFD, base) {
		return errOwnedLogicalBackup
	}
	backup, err := stageOwnedLogicalBackup(ctx, source, parentFD, parent)
	if err != nil {
		return err
	}
	defer backup.Close()
	if err := backup.VerifyPrivateRestore(ctx); err != nil {
		return err
	}
	expected, err := backup.writePublicationManifest()
	if err != nil {
		return err
	}
	stageFD, directoryFD := backup.root.fd, backup.bundle.fd
	for _, file := range expected {
		handle, _, err := openLogicalArtifact(directoryFD, file.name)
		if err != nil {
			return errOwnedLogicalBackup
		}
		modeErr := handle.Chmod(0o600)
		syncErr := handle.Sync()
		closeErr := handle.Close()
		if modeErr != nil || syncErr != nil || closeErr != nil {
			return errOwnedLogicalBackup
		}
	}
	observed, err := inspectLogicalArtifacts(ctx, backup.bundle, true)
	if err != nil {
		return err
	}
	if !slices.Equal(expected, observed) || unix.Fsync(directoryFD) != nil {
		return errOwnedLogicalBackup
	}
	if err := source.verify(ctx); err != nil {
		return err
	}
	if !sameDirectory(parentFD, selectedParent) || !backup.root.matchesPath() ||
		!backup.bundle.matchesPath() || !absentBackupEntry(parentFD, base) {
		return errOwnedLogicalBackup
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.RenameatxNp(stageFD, backup.bundle.name, parentFD, base, unix.RENAME_EXCL); err != nil {
		if errors.Is(err, unix.EEXIST) || backup.bundle.linked() {
			return errOwnedLogicalBackup
		}
		return errLogicalPublicationUnknown
	}
	if unix.Fsync(parentFD) != nil || !sameDirectory(parentFD, selectedParent) || !sameDirectory(directoryFD, destination) {
		return errLogicalPublicationUnknown
	}
	return nil
}

func (b *ownedLogicalBackup) writePublicationManifest() ([]ownedLogicalArtifact, error) {
	tables := slices.Clone(b.proof.tables)
	if b.proof.version == logicalVersion1 {
		for i := range tables {
			tables[i].PrimaryKey = tables[i].PrimaryKeyColumns[0]
			tables[i].PrimaryKeyColumns = nil
		}
	}
	manifest := logicalPublishedManifest{logicalObjects: b.proof.objects, Format: "dbeer-duckdb-parquet", FormatVersion: b.proof.version, Tables: tables}
	for _, file := range b.manifest {
		manifest.Artifacts = append(manifest.Artifacts, logicalPublishedArtifact{file.name, file.bytes, hex.EncodeToString(file.digest[:])})
	}
	// Never publish a backup that the bounded restore reader cannot open.
	if !validLogicalRestoreManifest(manifest) {
		return nil, errLogicalScope
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil || len(data)+1 > logicalRestoreManifestMax {
		return nil, errOwnedLogicalBackup
	}
	data = append(data, '\n')
	name := "manifest.json"
	if err := writePrivateLogicalFile(b.bundle.fd, name, data); err != nil {
		return nil, err
	}
	files := append(slices.Clone(b.manifest), ownedLogicalArtifact{name, int64(len(data)), sha256.Sum256(data)})
	slices.SortFunc(files, func(a, b ownedLogicalArtifact) int { return strings.Compare(a.name, b.name) })
	return files, nil
}

func writePrivateLogicalFile(directoryFD int, name string, data []byte) error {
	fd, err := unix.Openat(directoryFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return errOwnedLogicalBackup
	}
	f := os.NewFile(uintptr(fd), name)
	n, writeErr := f.Write(data)
	closeErr := f.Close()
	if n != len(data) || writeErr != nil || closeErr != nil {
		_ = unix.Unlinkat(directoryFD, name, 0)
		return errOwnedLogicalBackup
	}
	return nil
}
