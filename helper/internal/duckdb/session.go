//go:build cgo && darwin && arm64

// Package duckdb opens selected local DuckDB files using the native Go driver.
package duckdb

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	native "github.com/duckdb/duckdb-go/v2"
	"golang.org/x/sys/unix"
)

type fileIdentity struct {
	device int32
	inode  uint64
}

type localInstance struct {
	connector *native.Connector
	path      string
	owners    int
}

var instances = struct {
	sync.Mutex
	byFile map[fileIdentity]*localInstance
	byPath map[string]fileIdentity
}{byFile: make(map[fileIdentity]*localInstance), byPath: make(map[string]fileIdentity)}

type Session struct {
	conn     *native.Conn
	selected string
	resolved string
	identity fileIdentity
}

func Available() bool { return true }

func inspectFile(path string) (string, fileIdentity, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", fileIdentity{}, errors.New("Choose an existing local DuckDB database file.")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fileIdentity{}, errors.New("The selected DuckDB file is missing or unavailable.")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", fileIdentity{}, errors.New("The selected DuckDB file is missing or unavailable.")
	}
	var filesystem unix.Statfs_t
	if unix.Statfs(resolved, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 {
		return "", fileIdentity{}, errors.New("Choose a DuckDB file on a local filesystem.")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		// DuckDB locates its WAL by filename. Multiple hard links can name
		// different WALs for the same main database file.
		return "", fileIdentity{}, errors.New("Choose a DuckDB file with one filesystem name.")
	}
	return resolved, fileIdentity{device: stat.Dev, inode: stat.Ino}, nil
}

func readonlyDSN(path string) (string, error) {
	// The driver's native filename is the raw DSN prefix before '?'. The
	// configuration is parsed as a URL, so a fragment can hide the options.
	if strings.ContainsAny(path, "?#") {
		return "", errors.New("The DuckDB driver cannot open a filename containing ? or #.")
	}
	options := url.Values{
		"access_mode":                  {"READ_ONLY"},
		"allow_community_extensions":   {"false"},
		"allow_unsigned_extensions":    {"false"},
		"autoinstall_known_extensions": {"false"},
		"autoload_known_extensions":    {"false"},
		"enable_external_access":       {"false"},
		"lock_configuration":           {"true"},
		"memory_limit":                 {"256MB"},
		"max_temp_directory_size":      {"0B"},
		"threads":                      {"2"},
	}
	dsn := path + "?" + options.Encode()
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.RawQuery != options.Encode() {
		return "", errors.New("The DuckDB driver cannot represent the selected filename.")
	}
	return dsn, nil
}

func acquire(ctx context.Context, path string, identity fileIdentity, dsn string) (*native.Conn, error) {
	instances.Lock()
	defer instances.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if original, ok := instances.byPath[path]; ok && original != identity {
		return nil, errors.New("The selected DuckDB file changed. Disconnect its existing sessions and choose it again.")
	}
	instance := instances.byFile[identity]
	if instance != nil && instance.path != path {
		return nil, errors.New("The selected DuckDB file moved. Disconnect its existing sessions and choose it again.")
	}
	if instance == nil {
		connector, err := native.NewConnector(dsn, nil)
		if err != nil {
			return nil, errors.New("Cannot open the selected file as a read-only DuckDB database. Check the format, read permissions and other processes using it.")
		}
		instance = &localInstance{connector: connector, path: path}
	}
	conn, err := instance.connector.Connect(ctx)
	if err != nil {
		if instance.owners == 0 {
			_ = instance.connector.Close()
		}
		return nil, errors.New("Cannot start a session on the selected DuckDB file.")
	}
	instance.owners++
	instances.byFile[identity] = instance
	instances.byPath[path] = identity
	return conn.(*native.Conn), nil
}

func Open(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
	if settings.DatabaseEngine() != "duckdb" || settings.DuckDB == nil || !settings.Valid() {
		return nil, &adapter.ConnectionError{Category: "connection", Message: "Choose an existing local DuckDB database file."}
	}
	selected := settings.DuckDB.Path
	path, identity, err := inspectFile(selected)
	if err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	dsn, err := readonlyDSN(path)
	if err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	conn, err := acquire(ctx, path, identity, dsn)
	if err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	session := &Session{conn: conn, selected: selected, resolved: path, identity: identity}
	if !session.sameFile() {
		session.Close()
		return nil, &adapter.ConnectionError{Category: "conflict", Message: "The selected DuckDB file changed while opening it."}
	}
	if err := session.SetReadOnly(ctx, true); err != nil {
		session.Close()
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	return session, nil
}

func (s *Session) sameFile() bool {
	path, identity, err := inspectFile(s.selected)
	return err == nil && path == s.resolved && identity == s.identity
}

func (s *Session) SetReadOnly(ctx context.Context, readOnly bool) error {
	if !readOnly || s.conn == nil {
		return errors.New("DuckDB sessions require native read-only access.")
	}
	rows, err := s.conn.QueryContext(ctx, `SELECT system.main.current_setting('access_mode') = 'read_only'
        AND NOT system.main.current_setting('enable_external_access') AND system.main.current_setting('lock_configuration')
        AND NOT system.main.current_setting('allow_unsigned_extensions') AND NOT system.main.current_setting('allow_community_extensions')
        AND NOT system.main.current_setting('autoinstall_known_extensions') AND NOT system.main.current_setting('autoload_known_extensions')
        AND system.main.current_setting('max_temp_directory_size') = '0 bytes'`, nil)
	if err == nil {
		defer rows.Close()
		values := make([]driver.Value, 1)
		if rows.Next(values) == nil && values[0] == true {
			return nil
		}
	}
	return errors.New("Cannot verify the DuckDB read-only and external-access settings.")
}

func (s *Session) TransactionStatus() string { return "idle" }

func (s *Session) Close() {
	if s.conn == nil {
		return
	}
	_ = s.conn.Close()
	s.conn = nil
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[s.identity]
	instance.owners--
	if instance.owners == 0 {
		_ = instance.connector.Close()
		delete(instances.byFile, s.identity)
		delete(instances.byPath, instance.path)
	}
}
