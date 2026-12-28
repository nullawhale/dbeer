//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

var errLogicalRestoreDestination = errors.New("The selected DuckDB restore destination must be a new local database file outside the package.")
var errLogicalRestoreUnknown = errors.New("The DuckDB restore may have been published. Inspect the selected destination before trying again.")

func restoreLogicalPackage(ctx context.Context, selected logicalRestoreSelection, destination string) error {
	if !(protocol.DuckDBBackupRequest{Path: destination}).Valid() || filepath.Ext(destination) != ".duckdb" ||
		filepath.Base(destination) == ".duckdb" || validateNativeFilePath(destination) != nil {
		return errLogicalRestoreDestination
	}
	parent := filepath.Dir(destination)
	if parent == selected.path || strings.HasPrefix(parent, selected.path+"/") {
		return errLogicalRestoreDestination
	}
	parentFD, err := logicalRestoreDirectory(parent)
	if err != nil {
		return errLogicalRestoreDestination
	}
	defer unix.Close(parentFD)
	base := filepath.Base(destination)
	var parentStat unix.Stat_t
	if unix.Fstat(parentFD, &parentStat) != nil || !backupDestinationFree(parentFD, base) ||
		(fileIdentity{device: parentStat.Dev, inode: parentStat.Ino}) == selected.directory {
		return errLogicalRestoreDestination
	}

	inputFD, err := logicalRestoreDirectory(selected.path)
	if err != nil {
		return err
	}
	defer unix.Close(inputFD)
	current, err := readLogicalRestoreSelection(ctx, inputFD, selected.path)
	if err != nil {
		return err
	}
	if current.directory != selected.directory || current.manifestID != selected.manifestID {
		return errLogicalRestorePackage
	}

	// Native paths stay in the current user's private temporary directory.
	// Only descriptor-relative copies and rename touch the selected volume.
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || strings.ContainsAny(temporary, "*?[]{}") {
		return errLogicalProof
	}
	temporaryFD, err := logicalRestoreDirectory(temporary)
	if err != nil {
		return errLogicalProof
	}
	defer unix.Close(temporaryFD)
	var temporaryStat unix.Stat_t
	if unix.Fstat(temporaryFD, &temporaryStat) != nil || temporaryStat.Uid != uint32(os.Geteuid()) || temporaryStat.Mode&0o077 != 0 {
		return errLogicalProof
	}
	root, err := makePrivateLogicalDir(temporaryFD, temporary, "")
	if err != nil {
		return errLogicalProof
	}
	defer root.close()
	parquet, err := makePrivateLogicalDir(root.fd, root.path, "parquet")
	if err != nil {
		return errLogicalRestoreDestination
	}
	parquetNames := make([]string, 0, len(current.tables))
	for _, table := range current.tables {
		parquetNames = append(parquetNames, table.Name+".parquet")
	}
	defer parquet.close(parquetNames...)
	target, err := makePrivateLogicalDir(root.fd, root.path, "database")
	if err != nil {
		return errLogicalRestoreDestination
	}
	defer target.close(base, base+backupWAL, base+backupCheckpoint)

	if err := stageLogicalRestoreArtifacts(ctx, inputFD, current, parquet); err != nil {
		return err
	}
	if err := loadLogicalRestore(ctx, root, parquet, target, base, current); err != nil {
		return err
	}
	staged, err := verifyStagedFile(target.fd, target.path, base)
	if err != nil {
		return errLogicalProof
	}
	if err := verifyLogicalRestoredObjects(ctx, filepath.Join(target.path, base), current.tables, current.objects); err != nil {
		return err
	}
	if !sameDirectory(inputFD, selected.path) || !root.matchesPath() || !target.matchesPath() {
		return errLogicalRestorePackage
	}
	return copyLogicalRestoreToDestination(ctx, parentFD, parent, target, base, staged)
}

func copyLogicalRestoreToDestination(ctx context.Context, parentFD int, parent string, target *privateLogicalDir,
	base string, staged unix.Stat_t) error {
	file, stamp, err := openLogicalArtifact(target.fd, base)
	if err != nil {
		return errLogicalProof
	}
	defer file.Close()
	if !sameBackupStat(stamp, staged) || !sameDirectory(parentFD, parent) || !backupDestinationFree(parentFD, base) {
		return errLogicalRestoreDestination
	}
	snapshot := backupSnapshotFile{file: file, stat: stamp}
	publication, err := makePrivateLogicalDir(parentFD, parent, "")
	if err != nil {
		return errLogicalRestoreDestination
	}
	defer publication.close(base)
	if err := snapshot.copy(ctx, publication.fd, base, make([]byte, backupChunkSize)); err != nil {
		return err
	}
	if !snapshot.samePath(target.fd, base) {
		return errLogicalProof
	}
	return publishLogicalRestoredFile(ctx, parentFD, parent, publication, base, snapshot.copyStat)
}

func loadLogicalRestore(ctx context.Context, root, parquet, target *privateLogicalDir,
	base string, selected logicalRestoreSelection) error {
	result := filepath.Join(target.path, base)
	if validateNativeFilePath(result) != nil {
		return errLogicalRestoreDestination
	}
	paths := logicalDatabasePaths(result)
	for _, table := range selected.tables {
		paths = append(paths, filepath.Join(parquet.path, table.Name+".parquet"))
	}
	current := func() bool {
		return root.matchesPath() && parquet.matchesPath() && target.matchesPath()
	}
	err := withLogicalNativeOwner(ctx, nil, paths, func(conn db.Connection) error {
		witness := logicalWitness{version: selected.version, objects: selected.objects}
		for _, expected := range selected.tables {
			if !current() {
				return errLogicalRestoreDestination
			}
			observed := expected
			observed.RowCount = 0
			relation := "system.main.read_parquet(" + logicalLiteral(filepath.Join(parquet.path, expected.Name+".parquet")) + ")"
			relation, err := expected.parquetRelation(ctx, conn, relation)
			if err == nil {
				err = observed.reviewRowsFrom(ctx, conn, &witness, relation, expected.RowCount+1)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || observed.RowCount != expected.RowCount || observed.Rows != expected.Rows {
				return errLogicalProof
			}
		}
		if !current() {
			return errLogicalRestoreDestination
		}
		for _, sql := range []string{"ATTACH " + logicalLiteral(result) + " AS dbeer_restore", "USE dbeer_restore"} {
			if err := logicalNativeExec(ctx, conn, sql); err != nil {
				return err
			}
		}
		ordered, err := logicalLoadOrder(selected.tables)
		if err != nil {
			return err
		}
		for _, sql := range selected.objects.beforeTables() {
			if err := logicalNativeExec(ctx, conn, sql); err != nil {
				return err
			}
		}
		for _, table := range ordered {
			if !current() {
				return errLogicalRestoreDestination
			}
			for _, sql := range table.logicalSchemaSQL() {
				if err := logicalNativeExec(ctx, conn, sql); err != nil {
					return err
				}
			}
			if err := logicalNativeExec(ctx, conn, table.copyLogicalParquetSQL(filepath.Join(parquet.path, table.Name+".parquet"))); err != nil {
				return err
			}
		}
		for _, sql := range selected.objects.afterTables() {
			if err := logicalNativeExec(ctx, conn, sql); err != nil {
				return err
			}
		}
		return logicalNativeExec(ctx, conn, "CHECKPOINT dbeer_restore")
	})
	if err != nil {
		return err
	}
	if !current() {
		return errLogicalRestoreDestination
	}
	buffer := make([]byte, backupChunkSize)
	for _, artifact := range selected.artifacts {
		if strings.HasSuffix(artifact.Name, ".parquet") {
			if err := verifyLogicalRestoreArtifact(ctx, parquet.fd, artifact, nil, buffer); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyLogicalRestoredCatalog(ctx context.Context, path string, expected []logicalTable) error {
	return verifyLogicalRestoredObjects(ctx, path, expected, logicalObjects{})
}

func verifyLogicalRestoredObjects(ctx context.Context, path string, expected []logicalTable, objects logicalObjects) error {
	database, err := openNativeFile(path, "READ_ONLY")
	if err != nil {
		return errLogicalProof
	}
	defer db.Close(&database)
	var conn db.Connection
	if db.Connect(database, &conn) != db.StateSuccess {
		return errLogicalProof
	}
	defer db.Disconnect(&conn)
	actual, err := reviewedLogicalCatalog(ctx, conn)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual.objects, objects) || len(actual.tables) != len(expected) {
		return errLogicalProof
	}
	for i, table := range actual.tables {
		table.definition = ""
		input := expected[i]
		input.PrimaryKeyColumns = input.keyColumns()
		input.PrimaryKey = ""
		if !reflect.DeepEqual(table, input) {
			return errLogicalProof
		}
	}
	return nil
}

func publishLogicalRestoredFile(ctx context.Context, parentFD int, parent string, target *privateLogicalDir,
	base string, staged unix.Stat_t) error {
	if !sameDirectory(parentFD, parent) || !target.matchesPath() || !stagedBackupAt(target.fd, base, staged) ||
		!backupDestinationFree(parentFD, base) {
		return errLogicalRestoreDestination
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.RenameatxNp(target.fd, base, parentFD, base, unix.RENAME_EXCL); err != nil {
		if errors.Is(err, unix.EEXIST) || stagedBackupAt(target.fd, base, staged) {
			return errLogicalRestoreDestination
		}
		return errLogicalRestoreUnknown
	}
	if unix.Fsync(parentFD) != nil || !sameDirectory(parentFD, parent) ||
		!stagedBackupAt(parentFD, base, staged) || !backupSidecarsAbsent(parentFD, base) {
		return errLogicalRestoreUnknown
	}
	return nil
}
