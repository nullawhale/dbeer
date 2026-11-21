//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"dbeer/helper/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	logicalRestoreManifestName = "manifest.json"
	logicalRestoreManifestMax  = 64 << 10
	logicalRestoreScriptMax    = 32 << 10
	logicalRestoreParquetMax   = 64 << 20
)

var errLogicalRestorePackage = errors.New("The selected DuckDB logical package is unsupported, incomplete or different from the reviewed files.")

type logicalRestoreSelection struct {
	path       string
	directory  fileIdentity
	manifestID [sha256.Size]byte
	tables     []logicalTable
	artifacts  []logicalPublishedArtifact
}

func logicalRestoreDirectory(path string) (int, error) {
	if !(protocol.DuckDBBackupRequest{Path: path}).ValidLogical() {
		return -1, errLogicalRestorePackage
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return -1, errLogicalRestorePackage
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, errLogicalRestorePackage
	}
	var filesystem unix.Statfs_t
	if unix.Fstatfs(fd, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 || !sameDirectory(fd, path) {
		_ = unix.Close(fd)
		return -1, errLogicalRestorePackage
	}
	return fd, nil
}

// Review exposes only declared typed facts. Apply verifies the package bytes
// against the same directory and manifest before using a private Parquet copy.
func reviewLogicalRestore(ctx context.Context, packagePath string) (logicalRestoreSelection, error) {
	fd, err := logicalRestoreDirectory(packagePath)
	if err != nil {
		return logicalRestoreSelection{}, err
	}
	defer unix.Close(fd)
	return readLogicalRestoreSelection(ctx, fd, packagePath)
}

func readLogicalRestoreSelection(ctx context.Context, fd int, path string) (logicalRestoreSelection, error) {
	var selection logicalRestoreSelection
	if err := ctx.Err(); err != nil {
		return selection, err
	}
	manifestFile, stat, err := openLogicalArtifact(fd, logicalRestoreManifestName)
	if err != nil {
		return selection, errLogicalRestorePackage
	}
	defer manifestFile.Close()
	if stat.Size == 0 || stat.Size > logicalRestoreManifestMax {
		return selection, errLogicalRestorePackage
	}
	body, err := io.ReadAll(io.NewSectionReader(manifestFile, 0, stat.Size))
	witness := backupSnapshotFile{file: manifestFile, stat: stat}
	var dirStat unix.Stat_t
	if err != nil || int64(len(body)) != stat.Size || !witness.samePath(fd, logicalRestoreManifestName) ||
		unix.Fstat(fd, &dirStat) != nil || !sameDirectory(fd, path) {
		return selection, errLogicalRestorePackage
	}
	var manifest logicalPublishedManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return selection, errLogicalRestorePackage
	}
	// v1 bundles use one exact encoding. This also rejects duplicate keys,
	// extra fields, alternate Unicode spellings and absent zero-valued fields.
	canonical, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil || !bytes.Equal(append(canonical, '\n'), body) || !validLogicalRestoreManifest(manifest) ||
		!logicalRestoreEntries(fd, manifest.Artifacts) {
		return selection, errLogicalRestorePackage
	}
	return logicalRestoreSelection{path, fileIdentity{device: dirStat.Dev, inode: dirStat.Ino}, sha256.Sum256(body),
		manifest.Tables, manifest.Artifacts}, ctx.Err()
}

func validLogicalRestoreManifest(manifest logicalPublishedManifest) bool {
	if manifest.Format != "dbeer-duckdb-parquet" || manifest.FormatVersion != 1 || len(manifest.Tables) == 0 ||
		len(manifest.Tables) > logicalMaxTables || len(manifest.Artifacts) != len(manifest.Tables)+2 {
		return false
	}
	expected := map[string]bool{"schema.sql": false, "load.sql": false}
	last := ""
	total := 0
	for _, table := range manifest.Tables {
		if !protocol.DuckDBLogicalIdentifier(table.Name) || table.Name <= last || len(table.Columns) == 0 ||
			len(table.Columns) > logicalMaxColumns || table.RowCount < 0 || table.RowCount > logicalMaxRows-total ||
			!validLogicalDigest(table.Rows) {
			return false
		}
		total += table.RowCount
		last = table.Name
		expected[table.Name+".parquet"] = true
		seen := make(map[string]bool)
		primary := false
		for _, column := range table.Columns {
			if !protocol.DuckDBLogicalIdentifier(column.Name) || !logicalScalar(column.Type) || seen[column.Name] {
				return false
			}
			seen[column.Name] = true
			if column.Name == table.PrimaryKey {
				primary = column.Type == "BIGINT" && !column.Nullable
			}
		}
		if !primary {
			return false
		}
	}

	last = ""
	var totalBytes int64
	for _, artifact := range manifest.Artifacts {
		parquet, known := expected[artifact.Name]
		if !known || artifact.Name <= last || artifact.Bytes <= 0 || !validLogicalDigest(artifact.SHA256) {
			return false
		}
		last = artifact.Name
		if parquet {
			if artifact.Bytes > logicalRestoreParquetMax-totalBytes {
				return false
			}
			totalBytes += artifact.Bytes
		} else if artifact.Bytes > logicalRestoreScriptMax {
			return false
		}
	}
	return true
}

func validLogicalDigest(text string) bool {
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

func logicalRestoreEntries(fd int, artifacts []logicalPublishedArtifact) bool {
	dir, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	file := os.NewFile(uintptr(dir), "package")
	defer file.Close()
	names, err := file.Readdirnames(len(artifacts) + 2)
	if (err != nil && err != io.EOF) || len(names) != len(artifacts)+1 {
		return false
	}
	expected := map[string]bool{logicalRestoreManifestName: true}
	for _, artifact := range artifacts {
		expected[artifact.Name] = true
	}
	for _, name := range names {
		if !expected[name] {
			return false
		}
	}
	return true
}

func stageLogicalRestoreArtifacts(ctx context.Context, input int, selected logicalRestoreSelection, target *privateLogicalDir) error {
	buffer := make([]byte, backupChunkSize)
	for _, artifact := range selected.artifacts {
		if err := verifyLogicalRestoreArtifact(ctx, input, artifact, target, buffer); err != nil {
			return err
		}
	}
	return nil
}

func verifyLogicalRestoreArtifact(ctx context.Context, input int, artifact logicalPublishedArtifact, target *privateLogicalDir, buffer []byte) error {
	source, stat, err := openLogicalArtifact(input, artifact.Name)
	if err != nil {
		return errLogicalRestorePackage
	}
	defer source.Close()
	if stat.Size != artifact.Bytes {
		return errLogicalRestorePackage
	}
	original := backupSnapshotFile{file: source, stat: stat}
	var digest [sha256.Size]byte
	// SQL files are hashed as package artifacts only. Only Parquet paths are
	// copied into the private scope that native DuckDB can access.
	if target != nil && strings.HasSuffix(artifact.Name, ".parquet") {
		if err := original.copy(ctx, target.fd, artifact.Name, buffer); err != nil {
			return err
		}
		if !original.sameCopy(target.fd, artifact.Name) {
			return errLogicalRestorePackage
		}
		digest = original.sum
	} else {
		digest, err = backupDigest(ctx, source, stat.Size, nil, buffer)
		if err != nil {
			return err
		}
	}
	if !original.samePath(input, artifact.Name) || hex.EncodeToString(digest[:]) != artifact.SHA256 {
		return errLogicalRestorePackage
	}
	return nil
}
