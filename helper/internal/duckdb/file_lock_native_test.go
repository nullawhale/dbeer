//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"dbeer/helper/internal/protocol"
	"golang.org/x/sys/unix"
)

func TestDuckDBManagedFileLockSurvivesOtherDescriptorClose(t *testing.T) {
	if path := os.Getenv("DBEER_TEST_DUCKDB_POSIX_WRITER_PATH"); path != "" {
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: unix.SEEK_SET}
		err = unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock)
		if os.Getenv("DBEER_TEST_DUCKDB_POSIX_WRITER_BLOCKED") == "1" {
			if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EACCES) {
				t.Fatalf("expected native lock to exclude the POSIX writer, got %v", err)
			}
		} else if err != nil {
			t.Fatalf("expected final native close to release the lock, got %v", err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "managed.duckdb")
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	owner, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	tryWriter := func(blocked string) {
		t.Helper()
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDuckDBManagedFileLockSurvivesOtherDescriptorClose$")
		child.Env = append(os.Environ(), "DBEER_TEST_DUCKDB_POSIX_WRITER_PATH="+path, "DBEER_TEST_DUCKDB_POSIX_WRITER_BLOCKED="+blocked)
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("independent POSIX writer failed: %v\n%s", err, output)
		}
	}
	tryWriter("1")
	alias := filepath.Join(t.TempDir(), "unrelated-input")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	// Other helper paths may open and close this inode while reading a selected file.
	if _, err := os.ReadFile(alias); err != nil {
		t.Fatal(err)
	}
	tryWriter("1")
	owner.Close()
	tryWriter("0")

	readOwner := open(t, path)
	tryWriter("1")
	child := exec.CommandContext(t.Context(), "/bin/cat")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = child.Wait()
	}()
	readOwner.Close()
	tryWriter("0")
}
