//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

var errOwnedLogicalBackup = errors.New("Cannot complete the private DuckDB logical backup operation.")

type ownedLogicalArtifact struct {
	name   string
	bytes  int64
	digest [sha256.Size]byte
}

// The directories and contents are held by their original descriptors. Names
// are only used for native DuckDB calls and matching directory-entry operations.
type privateLogicalDir struct {
	fd, parent int
	name, path string
}

func makePrivateLogicalDir(parent int, path, name string) (*privateLogicalDir, error) {
	if name == "" {
		var random [16]byte
		rand.Read(random[:])
		name = ".dbeer-duckdb-logical-" + hex.EncodeToString(random[:])
	}
	if err := unix.Mkdirat(parent, name, 0o700); err != nil {
		return nil, errOwnedLogicalBackup
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errOwnedLogicalBackup
	}
	directory := &privateLogicalDir{fd: fd, parent: parent, name: name, path: filepath.Join(path, name)}
	if !directory.matchesPath() {
		directory.close()
		return nil, errOwnedLogicalBackup
	}
	return directory, nil
}

func (d *privateLogicalDir) linked() bool {
	var held, entry unix.Stat_t
	return unix.Fstat(d.fd, &held) == nil &&
		unix.Fstatat(d.parent, d.name, &entry, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		held.Dev == entry.Dev && held.Ino == entry.Ino && entry.Mode&unix.S_IFMT == unix.S_IFDIR
}

func (d *privateLogicalDir) matchesPath() bool { return d.linked() && sameDirectory(d.fd, d.path) }

func (d *privateLogicalDir) entries() ([]fs.DirEntry, error) {
	fd, err := unix.Openat(d.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), d.name)
	defer f.Close()
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

func (d *privateLogicalDir) close(files ...string) {
	if d.linked() {
		for _, name := range files {
			// Unlink only expected artifacts relative to the held inode.
			_ = unix.Unlinkat(d.fd, name, 0)
		}
		if d.linked() {
			_ = unix.Unlinkat(d.parent, d.name, unix.AT_REMOVEDIR)
		}
	}
	_ = unix.Close(d.fd)
	d.fd = -1
}

// The restore consumes this instance's generated files while their exact
// manifest matches, with a fresh owned target on every verification.
type ownedLogicalBackup struct {
	root     *privateLogicalDir
	bundle   *privateLogicalDir
	manifest []ownedLogicalArtifact
	proof    logicalWitness
}

func stageOwnedLogicalBackup(ctx context.Context, source fileBackupOwner, parentFD int, parent string) (*ownedLogicalBackup, error) {
	root, err := makePrivateLogicalDir(parentFD, parent, "")
	if err != nil {
		return nil, err
	}
	backup := &ownedLogicalBackup{root: root}
	complete := false
	defer func() {
		if !complete {
			backup.Close()
		}
	}()
	const copyName = "snapshot.duckdb"
	copyPath := filepath.Join(root.path, copyName)
	if err := physicalFileBackup(ctx, source, copyPath, restorePrivateFileBackup); err != nil {
		return nil, err
	}
	if !root.matchesPath() {
		return nil, errOwnedLogicalBackup
	}
	backup.bundle, err = makePrivateLogicalDir(root.fd, root.path, "parquet")
	if err != nil {
		return nil, err
	}
	directory := backup.bundle.path
	err = withLogicalNativeOwner(ctx, []string{directory}, logicalDatabasePaths(copyPath), func(conn db.Connection) error {
		if !backup.root.matchesPath() || !backup.bundle.matchesPath() {
			return errOwnedLogicalBackup
		}
		if err := logicalNativeExec(ctx, conn, "ATTACH "+logicalLiteral(copyPath)+" AS dbeer_source (READ_ONLY)"); err != nil {
			return err
		}
		if err := logicalNativeExec(ctx, conn, "USE dbeer_source"); err != nil {
			return err
		}
		backup.proof, err = reviewedLogicalCatalog(ctx, conn)
		if err != nil {
			return err
		}
		if !backup.root.matchesPath() || !backup.bundle.matchesPath() {
			return errOwnedLogicalBackup
		}
		return logicalNativeExec(ctx, conn, "EXPORT DATABASE "+logicalLiteral(directory)+" (FORMAT PARQUET)")
	})
	if err != nil {
		return nil, err
	}
	if !backup.root.matchesPath() || !backup.bundle.matchesPath() || unix.Unlinkat(root.fd, copyName, 0) != nil {
		return nil, errOwnedLogicalBackup
	}
	files, err := inspectLogicalArtifacts(ctx, backup.bundle, false)
	if err != nil {
		return nil, err
	}
	if len(files) != len(backup.proof.tables)+2 {
		return nil, errLogicalProof
	}
	if err := backup.proof.writeReviewedScripts(backup.bundle.fd); err != nil {
		return nil, err
	}
	backup.manifest, err = inspectLogicalArtifacts(ctx, backup.bundle, false)
	if err != nil {
		return nil, err
	}
	complete = true
	return backup, nil
}

func (b *ownedLogicalBackup) VerifyPrivateRestore(ctx context.Context) error {
	current, err := inspectLogicalArtifacts(ctx, b.bundle, false)
	if err != nil {
		return err
	}
	if !slices.Equal(current, b.manifest) || !b.root.matchesPath() || !b.bundle.matchesPath() {
		return errOwnedLogicalBackup
	}
	restored, err := makePrivateLogicalDir(b.root.fd, b.root.path, "")
	if err != nil {
		return err
	}
	const targetName = "imported.duckdb"
	defer restored.close(targetName, targetName+backupWAL, targetName+backupCheckpoint)
	target := filepath.Join(restored.path, targetName)
	paths := append(logicalDatabasePaths(target), b.bundle.path)
	for _, artifact := range b.manifest {
		paths = append(paths, filepath.Join(b.bundle.path, artifact.name))
	}
	err = withLogicalNativeOwner(ctx, nil, paths, func(conn db.Connection) error {
		for _, sql := range []string{
			"ATTACH " + logicalLiteral(target) + " AS dbeer_target",
			"USE dbeer_target",
			"IMPORT DATABASE " + logicalLiteral(b.bundle.path),
			"CHECKPOINT dbeer_target",
		} {
			if !b.root.matchesPath() || !b.bundle.matchesPath() || !restored.matchesPath() {
				return errOwnedLogicalBackup
			}
			if err := logicalNativeExec(ctx, conn, sql); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	current, err = inspectLogicalArtifacts(ctx, b.bundle, false)
	if err != nil {
		return err
	}
	if !slices.Equal(current, b.manifest) || !restored.matchesPath() ||
		!absentBackupEntry(restored.fd, targetName+backupWAL) || !absentBackupEntry(restored.fd, targetName+backupCheckpoint) {
		return errOwnedLogicalBackup
	}
	return b.verifyStandaloneRestore(ctx, target)
}

func (b *ownedLogicalBackup) verifyStandaloneRestore(ctx context.Context, target string) error {
	database, err := openNativeFile(target, "READ_ONLY")
	if err != nil {
		return errLogicalProof
	}
	defer db.Close(&database)
	var conn db.Connection
	defer db.Disconnect(&conn)
	if db.Connect(database, &conn) != db.StateSuccess {
		return errLogicalProof
	}
	proof, err := reviewedLogicalCatalog(ctx, conn)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(proof, b.proof) {
		return errLogicalProof
	}
	return nil
}

func (b *ownedLogicalBackup) Close() {
	if b.bundle != nil {
		if b.root.linked() {
			files := []string{"schema.sql", "load.sql", "manifest.json"}
			for _, table := range b.proof.tables {
				files = append(files, table.Name+".parquet")
			}
			b.bundle.close(files...)
		} else {
			_ = unix.Close(b.bundle.fd)
			b.bundle.fd = -1
		}
	}
	b.root.close("snapshot.duckdb", "snapshot.duckdb"+backupWAL, "snapshot.duckdb"+backupCheckpoint)
}

func logicalLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func logicalDatabasePaths(path string) []string {
	return []string{path, path + backupWAL, path + backupCheckpoint}
}

// Install the generated local scopes on an empty in-memory catalog before
// attaching either private file.
func withLogicalNativeOwner(ctx context.Context, directories, paths []string, run func(db.Connection) error) error {
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		return errOwnedLogicalBackup
	}
	defer db.DestroyConfig(&config)
	for _, setting := range [][2]string{
		{"duckdb_api", "go"}, {"allow_unsigned_extensions", "false"}, {"allow_community_extensions", "false"},
		{"autoinstall_known_extensions", "false"}, {"autoload_known_extensions", "false"},
		{"threads", "2"}, {"memory_limit", "256MB"}, {"max_temp_directory_size", "0B"},
	} {
		if db.SetConfig(config, setting[0], setting[1]) != db.StateSuccess {
			return errOwnedLogicalBackup
		}
	}
	var database db.Database
	var message string
	defer db.Close(&database)
	if db.OpenExt(":memory:", &database, config, &message) != db.StateSuccess {
		return errOwnedLogicalBackup
	}
	var conn db.Connection
	defer db.Disconnect(&conn)
	if db.Connect(database, &conn) != db.StateSuccess {
		return errOwnedLogicalBackup
	}
	for _, setting := range []struct {
		name  string
		paths []string
	}{{"allowed_directories", directories}, {"allowed_paths", paths}} {
		if len(setting.paths) == 0 {
			continue
		}
		quoted := make([]string, 0, len(setting.paths))
		for _, path := range setting.paths {
			if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
				return errOwnedLogicalBackup
			}
			quoted = append(quoted, logicalLiteral(path))
		}
		if err := logicalNativeExec(ctx, conn, "SET "+setting.name+" = ["+strings.Join(quoted, ",")+"]"); err != nil {
			return err
		}
	}
	for _, sql := range []string{"SET enable_external_access = false", "SET lock_configuration = true"} {
		if err := logicalNativeExec(ctx, conn, sql); err != nil {
			return err
		}
	}
	return run(conn)
}

func logicalNativeExec(ctx context.Context, conn db.Connection, sql string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var result db.Result
	defer db.DestroyResult(&result)
	stop := interruptRawRead(ctx, conn)
	state := db.Query(conn, sql, &result)
	stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	if state != db.StateSuccess {
		return errOwnedLogicalBackup
	}
	return nil
}

func inspectLogicalArtifacts(ctx context.Context, directory *privateLogicalDir, publishedManifest bool) ([]ownedLogicalArtifact, error) {
	var folder unix.Stat_t
	if unix.Fstat(directory.fd, &folder) != nil || folder.Mode&0o077 != 0 || !directory.linked() {
		return nil, errOwnedLogicalBackup
	}
	entries, err := directory.entries()
	if err != nil || len(entries) < 2 || len(entries) > logicalMaxTables+3 {
		return nil, errOwnedLogicalBackup
	}
	artifacts := make([]ownedLogicalArtifact, 0, len(entries))
	buffer := make([]byte, backupChunkSize)
	var load, schema bool
	for _, entry := range entries {
		name := entry.Name()
		switch name {
		case "schema.sql":
			schema = true
		case "load.sql":
			load = true
		case "manifest.json":
			if !publishedManifest {
				return nil, errOwnedLogicalBackup
			}
		default:
			if filepath.Ext(name) != ".parquet" {
				return nil, errOwnedLogicalBackup
			}
		}
		file, stat, err := openLogicalArtifact(directory.fd, name)
		if err != nil {
			return nil, errOwnedLogicalBackup
		}
		digest, err := backupDigest(ctx, file, stat.Size, nil, buffer)
		_ = file.Close()
		var current unix.Stat_t
		if unix.Fstatat(directory.fd, name, &current, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameBackupStat(stat, current) {
			return nil, errOwnedLogicalBackup
		}
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, ownedLogicalArtifact{name, stat.Size, digest})
	}
	if !schema || !load || !directory.linked() {
		return nil, errOwnedLogicalBackup
	}
	return artifacts, nil
}

func openLogicalArtifact(directoryFD int, name string) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	fd, err := unix.Openat(directoryFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, stat, err
	}
	if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Size < 0 {
		_ = unix.Close(fd)
		return nil, stat, errOwnedLogicalBackup
	}
	return os.NewFile(uintptr(fd), name), stat, nil
}
