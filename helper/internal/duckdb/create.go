//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"dbeer/helper/internal/protocol"
	native "github.com/duckdb/duckdb-go/v2"
	"golang.org/x/sys/unix"
)

func sameDirectory(fd int, path string) bool {
	var open, current unix.Stat_t
	return unix.Fstat(fd, &open) == nil && unix.Stat(path, &current) == nil &&
		open.Dev == current.Dev && open.Ino == current.Ino && current.Mode&unix.S_IFMT == unix.S_IFDIR
}

// Create initializes a database in a private sibling directory and publishes
// the verified single file by a same-volume no-overwrite Darwin rename.
func Create(ctx context.Context, path string) error {
	settings := protocol.DuckDBSettings{Path: path}
	if !settings.Valid() || filepath.Clean(path) != path {
		return errors.New("Choose a new local DuckDB database file.")
	}
	selectedParent := filepath.Dir(path)
	parent, err := filepath.EvalSymlinks(selectedParent)
	if err != nil {
		return errors.New("The selected DuckDB destination directory is unavailable.")
	}
	parentFD, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("The selected DuckDB destination directory is unavailable.")
	}
	defer unix.Close(parentFD)
	var filesystem unix.Statfs_t
	if unix.Fstatfs(parentFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 {
		return errors.New("Choose a DuckDB destination on a local filesystem.")
	}
	if err := validateNativeFilePath(filepath.Join(parent, filepath.Base(path))); err != nil {
		return err
	}

	var random [16]byte
	rand.Read(random[:])
	stageName := fmt.Sprintf(".dbeer-duckdb-%x", random)
	if err := unix.Mkdirat(parentFD, stageName, 0700); err != nil {
		return errors.New("Cannot reserve a private DuckDB destination.")
	}
	defer unix.Unlinkat(parentFD, stageName, unix.AT_REMOVEDIR)
	stageFD, err := unix.Openat(parentFD, stageName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New("Cannot open the private DuckDB destination.")
	}
	defer unix.Close(stageFD)
	const stagedName = "empty.duckdb"
	defer unix.Unlinkat(stageFD, stagedName, 0)
	defer unix.Unlinkat(stageFD, stagedName+".wal", 0)

	stagePath := filepath.Join(parent, stageName)
	if !sameDirectory(parentFD, selectedParent) || !sameDirectory(stageFD, stagePath) {
		return errors.New("The selected DuckDB destination moved. Choose the destination again.")
	}
	stageFile := filepath.Join(stagePath, stagedName)
	if err := initializeEmpty(ctx, stageFile); err != nil {
		return err
	}
	staged, err := verifyStagedFile(stageFD, stagePath, stagedName)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !sameDirectory(parentFD, selectedParent) || !sameDirectory(stageFD, stagePath) {
		return errors.New("The selected DuckDB destination moved. Choose the destination again.")
	}
	base := filepath.Base(path)
	if err := unix.RenameatxNp(stageFD, stagedName, parentFD, base, unix.RENAME_EXCL); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errors.New("The selected DuckDB destination already exists.")
		}
		return errors.New("Cannot publish the new DuckDB file at the selected destination.")
	}
	var published unix.Stat_t
	if unix.Fsync(parentFD) != nil || !sameDirectory(parentFD, selectedParent) ||
		unix.Fstatat(parentFD, base, &published, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		published.Dev != staged.Dev || published.Ino != staged.Ino || published.Nlink != 1 {
		return ErrCreateOutcomeUnknown
	}
	return nil
}

func initializeEmpty(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const settings = "?enable_external_access=false&autoinstall_known_extensions=false&autoload_known_extensions=false&max_temp_directory_size=0B&threads=2"
	connector, err := native.NewConnector(path+settings, nil)
	if err != nil {
		return errors.New("Cannot initialize a new DuckDB database.")
	}
	conn, err := connector.Connect(ctx)
	if err != nil {
		_ = connector.Close()
		return errors.New("Cannot initialize a new DuckDB session.")
	}
	rows, checkpointErr := conn.Prepare("CHECKPOINT")
	if checkpointErr == nil {
		_, checkpointErr = rows.Exec(nil)
		checkpointErr = errors.Join(checkpointErr, rows.Close())
	}
	if errors.Join(checkpointErr, conn.Close(), connector.Close()) != nil {
		return errors.New("Cannot checkpoint and close the new DuckDB database.")
	}

	file := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}}
	verified, err := Open(ctx, file)
	if err != nil {
		return errors.New("Cannot reopen the new DuckDB database for verification.")
	}
	defer verified.Close()
	if r := verified.Execute(ctx, protocol.Command{Type: "execute", SQL: "SHOW TABLES"}); r.Type != "query.result" || r.RowCount != 0 {
		return errors.New("Cannot verify the new empty DuckDB database.")
	}
	return nil
}

func verifyStagedFile(stageFD int, stagePath, name string) (unix.Stat_t, error) {
	var staged unix.Stat_t
	// Read the held directory, not a newly resolved path.
	fd, err := unix.Openat(stageFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return staged, errors.New("Cannot inspect the new DuckDB database.")
	}
	directory := os.NewFile(uintptr(fd), stagePath)
	entries, readErr := directory.Readdirnames(2)
	closeErr := directory.Close()
	if (readErr != nil && readErr != io.EOF) || closeErr != nil || len(entries) != 1 || entries[0] != name {
		return staged, errors.New("The new DuckDB database has unexpected sidecar files.")
	}
	fd, err = unix.Openat(stageFD, name, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return staged, errors.New("Cannot inspect the new DuckDB database.")
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	var durable unix.Stat_t
	if err != nil || !info.Mode().IsRegular() || unix.Fstat(fd, &staged) != nil || staged.Nlink != 1 ||
		file.Chmod(0600) != nil || file.Sync() != nil || unix.Fstat(fd, &durable) != nil ||
		durable.Dev != staged.Dev || durable.Ino != staged.Ino || durable.Nlink != 1 ||
		durable.Mode&0o777 != 0o600 || durable.Size != staged.Size || durable.Mtim != staged.Mtim {
		return staged, errors.New("Cannot verify and sync the private DuckDB file.")
	}
	return durable, nil
}
