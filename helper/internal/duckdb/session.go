//go:build cgo && darwin && arm64

// Package duckdb opens selected local DuckDB files using the native Go driver.
package duckdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

type fileIdentity struct {
	device int32
	inode  uint64
}

type localInstance struct {
	database               db.Database
	path                   string
	owners                 int
	activeReads            atomic.Int64
	managedOwners          int
	watchGeneration        uint64
	readWatchSources       map[string]bool
	backingUp              bool
	backupFiles            backupSourceHandles
	managedWrites          bool
	managedWriter          chan struct{}
	managedChangesIdentity string
	descriptorVerified     bool
	searchMatches          map[string]searchMatchLease
}

var instances = struct {
	sync.Mutex
	byFile map[fileIdentity]*localInstance
	byPath map[string]fileIdentity
}{byFile: make(map[fileIdentity]*localInstance), byPath: make(map[string]fileIdentity)}

type Session struct {
	checkpointReview       *checkpointReview
	conn                   db.Connection
	monitorInstance        *localInstance
	readWatchIdentity      string
	selected               string
	resolved               string
	identity               fileIdentity
	agentIdentityVerified  bool
	transferSourceVerified bool
	managedWrites          bool
	managedWriter          chan struct{}
	managedStructure       bool
	managedAtomicCreate    bool
	managedARTIndexPurpose string
	managedPayloadWiden    bool
	managedColumnAppend    bool
	managedColumnRename    bool
	managedReconstruction  bool
	managedTableActions    bool
	managedSequenceCreate  bool
	managedEnumCreate      bool
	managedChangesIdentity string
	readOnlyActive         bool
	valueSearch            bool
	captureSearchMatches   bool
	scalarSearchMatches    bool
	searchPredicates       bool
	searchRelations        bool
	searchPreview          bool
	searchPreviews         map[string]searchPreviewLease
	searchPreviewOrder     []string
	scalarParameters       bool
	searchMatchTokens      []string
	schemaWatch            *duckDBSchemaWatchLease
	changesReview          *reviewedChangeLease
	loadedBrowse           *loadedBrowseLease
	tuningEstimate         *duckDBTuningEstimate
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

func validateNativeFilePath(path string) error {
	// DuckDB reserves '?' and '#' in the native database path. Refuse those
	// paths before either the binding or the connector can interpret them.
	if strings.ContainsAny(path, "?#") {
		return errors.New("The DuckDB driver cannot open a filename containing ? or #.")
	}
	if _, err := url.Parse(path); err != nil {
		return errors.New("The DuckDB driver cannot represent the selected filename.")
	}
	return nil
}

func openReadOnly(path string) (db.Database, error) {
	return openNativeFile(path, "READ_ONLY")
}

func openNativeFile(path, mode string) (db.Database, error) {
	var database db.Database
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		return database, errors.New("Cannot prepare the native DuckDB configuration.")
	}
	defer db.DestroyConfig(&config)
	for _, option := range [][2]string{
		{"duckdb_api", "go"},
		{"access_mode", mode},
		{"allow_unsigned_extensions", "false"},
		{"allow_community_extensions", "false"},
		{"autoinstall_known_extensions", "false"},
		{"autoload_known_extensions", "false"},
		{"memory_limit", "256MB"},
		{"max_temp_directory_size", "0B"},
		{"threads", "2"},
		{"enable_external_access", "false"},
		{"lock_configuration", "true"},
	} {
		if db.SetConfig(config, option[0], option[1]) != db.StateSuccess {
			return database, errors.New("Cannot apply the native DuckDB access configuration.")
		}
	}
	var discardedMessage string
	if db.OpenExt(path, &database, config, &discardedMessage) != db.StateSuccess {
		db.Close(&database)
		return database, errors.New("Cannot open the selected DuckDB file with the requested access mode. Check the format, permissions and other processes using it.")
	}
	return database, nil
}

func acquire(ctx context.Context, path string, identity fileIdentity, attest, managedWrites bool) (db.Connection, *localInstance, error) {
	instances.Lock()
	defer instances.Unlock()
	var conn db.Connection
	if err := ctx.Err(); err != nil {
		return conn, nil, err
	}
	if original, ok := instances.byPath[path]; ok && original != identity {
		return conn, nil, errors.New("The selected DuckDB file changed. Disconnect its existing sessions and choose it again.")
	}
	instance := instances.byFile[identity]
	if instance != nil && instance.path != path {
		return conn, nil, errors.New("The selected DuckDB file moved. Disconnect its existing sessions and choose it again.")
	}
	if instance != nil && instance.backingUp {
		return conn, nil, errBackupOwner
	}
	if instance != nil && instance.managedWrites != managedWrites {
		return conn, nil, errors.New("Disconnect the other DuckDB sessions on this file before changing its access mode.")
	}
	if attest && instance != nil {
		return conn, nil, errors.New("File identity verification requires a fresh native DuckDB owner.")
	}
	verifyOpen := attest || managedWrites && instance == nil
	var before map[int32]duckDBRegularDescriptor
	if instance == nil {
		var err error
		before, err = captureDuckDBRegularDescriptors()
		if err != nil && verifyOpen {
			return conn, nil, errors.New("Cannot verify the selected DuckDB file descriptor.")
		}
	}
	if instance == nil {
		mode, nonce := "READ_ONLY", ""
		if managedWrites {
			mode = "READ_WRITE"
			var seed [32]byte
			if _, err := rand.Read(seed[:]); err != nil {
				return conn, nil, errors.New("Cannot identify the writable DuckDB instance.")
			}
			nonce = hex.EncodeToString(seed[:])
		}
		database, err := openNativeFile(path, mode)
		if err != nil {
			return conn, nil, err
		}
		instance = &localInstance{database: database, path: path, managedWrites: managedWrites, managedChangesIdentity: nonce}
		if managedWrites {
			instance.managedWriter = make(chan struct{}, 1)
		}
	}
	if db.Connect(instance.database, &conn) != db.StateSuccess {
		db.Disconnect(&conn)
		if instance.owners == 0 {
			db.Close(&instance.database)
		}
		return conn, nil, errors.New("Cannot start a session on the selected DuckDB file.")
	}
	if before != nil {
		after, err := captureDuckDBRegularDescriptors()
		instance.descriptorVerified = err == nil && attestDuckDBDescriptorMode(before, after, identity, managedWrites)
	}
	if verifyOpen && !instance.descriptorVerified {
		db.Disconnect(&conn)
		db.Close(&instance.database)
		return conn, nil, errors.New("Cannot verify the selected DuckDB file descriptor.")
	}
	instance.owners++
	if managedWrites {
		instance.managedOwners++
	}
	instances.byFile[identity] = instance
	instances.byPath[path] = identity
	return conn, instance, nil
}

func Open(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
	return openSelectedFile(ctx, settings, false)
}

func OpenTransferSource(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
	if settings.DatabaseEngine() != "duckdb" || settings.DuckDB == nil || settings.DuckDB.ReviewedWrites ||
		settings.DuckDBFileIdentity != nil || settings.SessionPurpose != "" || settings.Policy == nil || !settings.Policy.ReadOnly ||
		settings.DuckDBSearchMatches || settings.DuckDBSearchScalarMatches || settings.DuckDBSearchPredicates || settings.DuckDBSearchMatchOpen != "" {
		return nil, &adapter.ConnectionError{Category: "policy", Message: "DuckDB table transfer requires a dedicated read-only source."}
	}
	if err := checkTransferPairSource(ctx, settings.DuckDB.Path); err != nil {
		return nil, err
	}
	return openSelectedFile(ctx, settings, true)
}

func openSelectedFile(ctx context.Context, settings protocol.Connection, transferSource bool) (adapter.Session, error) {
	if settings.DatabaseEngine() != "duckdb" || settings.DuckDB == nil || !settings.Valid() || settings.DuckDBLinkOwner != "" {
		return nil, &adapter.ConnectionError{Category: "connection", Message: "Choose an existing local DuckDB database file."}
	}
	selected := settings.DuckDB.Path
	path, identity, err := inspectFile(selected)
	if err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	if err := validateNativeFilePath(path); err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	if settings.DuckDBSearchMatchOpen != "" {
		return openSelectedSearchMatch(ctx, selected, path, identity, settings.DuckDBSearchMatchOpen)
	}
	if settings.SessionPurpose == protocol.DuckDBSchemaWatchPurpose {
		return attachDuckDBSchemaWatch(ctx, selected, path, identity, settings.DuckDBSchemaWatchIdentity)
	}
	attest := settings.DuckDBFileIdentity != nil
	if attest {
		device, inode, valid := settings.DuckDBFileIdentity.Numbers()
		if !valid || device != uint32(identity.device) || inode != identity.inode {
			return nil, &adapter.ConnectionError{Category: "conflict", Message: "The DuckDB file approved for agent access changed."}
		}
	}
	managedWrites := settings.DuckDB.ReviewedWrites
	conn, instance, err := acquire(ctx, path, identity, attest || transferSource, managedWrites)
	if err != nil {
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	session := &Session{conn: conn, selected: selected, resolved: path, identity: identity, agentIdentityVerified: attest,
		transferSourceVerified: transferSource, managedWrites: managedWrites, managedWriter: instance.managedWriter,
		managedStructure:       settings.SessionPurpose == "structure",
		managedAtomicCreate:    settings.SessionPurpose == protocol.DuckDBAtomicCreateMigrationPurpose,
		managedPayloadWiden:    settings.SessionPurpose == protocol.DuckDBPayloadWidenPurpose,
		managedColumnAppend:    settings.SessionPurpose == protocol.DuckDBColumnAppendPurpose,
		managedColumnRename:    settings.SessionPurpose == protocol.DuckDBColumnRenamePurpose,
		managedReconstruction:  settings.SessionPurpose == protocol.DuckDBReconstructionPurpose,
		managedTableActions:    settings.SessionPurpose == protocol.DuckDBTableActionsPurpose,
		managedEnumCreate:      settings.SessionPurpose == protocol.DuckDBEnumCreatePurpose,
		managedSequenceCreate:  settings.SessionPurpose == protocol.DuckDBSequenceCreatePurpose,
		managedChangesIdentity: instance.managedChangesIdentity,
		valueSearch:            settings.SessionPurpose == protocol.DuckDBValueSearchPurpose,
		scalarParameters:       settings.DuckDBScalarParameters,
		captureSearchMatches:   settings.DuckDBSearchMatches,
		scalarSearchMatches:    settings.DuckDBSearchScalarMatches, searchPredicates: settings.DuckDBSearchPredicates,
		searchRelations: settings.DuckDBSearchRelations, searchPreview: settings.DuckDBSearchPreview}
	if settings.SessionPurpose == "" && !attest && !transferSource && instance.descriptorVerified {
		session.monitorInstance = instance
	}
	if !session.sameFile() {
		session.Close()
		return nil, &adapter.ConnectionError{Category: "conflict", Message: "The selected DuckDB file changed while opening it."}
	}
	if err := session.proveAccessMode(ctx); err != nil {
		session.Close()
		return nil, &adapter.ConnectionError{Category: "connection", Message: err.Error()}
	}
	if settings.SessionPurpose == protocol.DuckDBARTIndexPurpose || settings.SessionPurpose == protocol.DuckDBARTIndexDropPurpose {
		session.managedARTIndexPurpose = settings.SessionPurpose
		return duckDBARTIndexOwner{session}, nil
	}
	if session.managedPayloadWiden {
		return duckDBPayloadWidenOwner{session}, nil
	}
	if session.managedColumnAppend {
		return duckDBColumnAppendOwner{session}, nil
	}
	if session.managedColumnRename {
		return duckDBColumnRenameOwner{session}, nil
	}
	if session.managedTableActions {
		return duckDBTableActionsOwner{session}, nil
	}
	if session.managedEnumCreate {
		return duckDBEnumOwner{session}, nil
	}
	if session.managedSequenceCreate {
		return duckDBSequenceOwner{session}, nil
	}
	if session.managedReconstruction {
		return duckDBReconstructionOwner{session}, nil
	}
	return session, nil
}

func (s *Session) sameFile() bool {
	path, identity, err := inspectFile(s.selected)
	return err == nil && path == s.resolved && identity == s.identity
}

func (s *Session) SetReadOnly(ctx context.Context, readOnly bool) error {
	if readOnly && s.schemaWatch != nil {
		return s.proveDuckDBSchemaWatch(ctx)
	}
	if !readOnly || s.managedWrites {
		return errors.New("DuckDB sessions require native read-only access.")
	}
	return s.proveAccessMode(ctx)
}

func (s *Session) proveAccessMode(ctx context.Context) error {
	if s.conn.Ptr == nil {
		return errors.New("The DuckDB session is closed.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := interruptRawRead(ctx, s.conn)
	defer stop()
	mode := "read_only"
	if s.managedWrites || s.schemaWatch != nil && s.schemaWatch.instance.managedWrites {
		mode = "read_write"
	}
	if !proveRawAccessMode(s.conn, mode) {
		return errors.New("Cannot verify the DuckDB access mode and external-access settings.")
	}
	return ctx.Err()
}

func (s *Session) AgentFileIdentityVerified() bool {
	return s.conn.Ptr != nil && s.agentIdentityVerified
}

func (s *Session) TransactionStatus() string {
	if s.SupportsRetainedStructureStatus() && s.conn.Ptr == nil {
		return "unknown"
	}
	return "idle"
}

func (s *Session) Close() {
	s.checkpointReview = nil
	s.changesReview = nil
	s.loadedBrowse = nil
	s.tuningEstimate = nil
	if s.conn.Ptr == nil {
		return
	}
	db.Disconnect(&s.conn)
	instances.Lock()
	defer instances.Unlock()
	instance := instances.byFile[s.identity]
	for _, token := range s.searchMatchTokens {
		delete(instance.searchMatches, token)
	}
	s.searchMatchTokens = nil
	s.searchPreviews = nil
	s.searchPreviewOrder = nil
	if s.readWatchIdentity != "" {
		delete(instance.readWatchSources, s.readWatchIdentity)
		s.readWatchIdentity = ""
	}
	instance.owners--
	if s.managedWrites {
		instance.managedOwners--
		if instance.managedOwners == 0 {
			instance.watchGeneration++
		}
	}
	if instance.owners == 0 {
		db.Close(&instance.database)
		instance.backupFiles.close()
		delete(instances.byFile, s.identity)
		delete(instances.byPath, instance.path)
	}
}
