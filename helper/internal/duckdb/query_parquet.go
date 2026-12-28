//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/exportfile"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

const (
	parquetRunRows  = 100000
	parquetRunBytes = 64 << 20
)

var (
	errParquetRunShape = errors.New("Parquet Run to File requires 1–64 distinctly named scalar columns with an exact native round trip.")
	errParquetRunLimit = errors.New("The complete result exceeds the Parquet Run to File limit of 100,000 rows or 64 MiB of typed values.")
	errParquetRunWrite = errors.New("The complete typed Parquet file could not be verified.")
)

var parquetRunAvailable = sync.OnceValue(func() bool {
	file, _, err := openParquetScratch()
	if err == nil {
		_ = file.Close()
	}
	return err == nil
})

func ParquetRunToFileAvailable() bool { return parquetRunAvailable() }

func (s *Session) SupportsDuckDBParquetRunToFile() bool {
	return s.SupportsDuckDBRunToFile() && ParquetRunToFileAvailable()
}

func (s *Session) ExecuteToParquet(ctx context.Context, command protocol.Command, sink adapter.ResultSink) protocol.Response {
	if s.conn.Ptr == nil || !s.sameFile() {
		s.Close()
		return s.parquetFailure(ctx, command, errDuckDBFileChanged, true, false)
	}
	if !s.SupportsDuckDBParquetRunToFile() || command.Type != "execute" || command.Parameters != nil ||
		command.Export == nil || !command.Export.ValidForDuckDBParquet() || command.ResultValues != protocol.NativeResultValuesFormat || command.Authorization == "" {
		return s.parquetFailure(ctx, command, errRawAdmission, true, false)
	}
	destination, err := exportfile.NewDuckDBParquetWriter(*command.Export)
	if err != nil {
		return s.parquetFailure(ctx, command, exportfile.ErrIO, true, false)
	}
	defer destination.Abort()
	scratch, alias, err := openParquetScratch()
	if err != nil {
		return s.parquetFailure(ctx, command, errParquetRunWrite, true, false)
	}
	defer scratch.Close()
	var response protocol.Response
	err = withLogicalNativeOwner(ctx, nil, []string{alias}, func(encoder db.Connection) error {
		stage := parquetRunStage{conn: encoder, witness: sha256.New()}
		defer db.AppenderDestroy(&stage.appender)
		response = s.collectRead(ctx, command, sink, func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
			begin, receive := callbacks.Begin, callbacks.ReceiveChunk
			callbacks.Begin = func(columns []protocol.Column) error {
				if err := stage.begin(ctx, columns); err != nil {
					stage.failure = err
					return err
				}
				return begin(columns)
			}
			callbacks.ReceiveChunk = func(chunk rawChunk) error {
				if err := stage.append(ctx, chunk); err != nil {
					stage.failure = err
					return err
				}
				return receive(chunk)
			}
			return runRawRead(ctx, s.conn, command.SQL, callbacks)
		})
		if response.Type != "query.result" {
			if stage.failure != nil {
				response = s.parquetFailure(ctx, command, stage.failure, response.SQLNotExecuted, response.SQLCompleted)
			}
			return nil
		}
		if response.RowCount != int64(stage.rows) {
			return errParquetRunWrite
		}
		return stage.verify(ctx, alias)
	})
	if err != nil {
		return s.parquetFailure(ctx, command, errParquetRunWrite, response.Type == "", response.Type == "query.result")
	}
	if response.Type != "query.result" {
		response.ExportPublication = "notPublished"
		return response
	}
	info, err := scratch.Stat()
	if err != nil || info.Size() < 12 || info.Size() > parquetRunBytes {
		return s.parquetFailure(ctx, command, errParquetRunWrite, false, true)
	}
	_, err = backupDigest(ctx, scratch, info.Size(), destination, make([]byte, backupChunkSize))
	if err == nil {
		err = destination.Publish(ctx)
	}
	if err != nil {
		return s.parquetFailure(ctx, command, err, false, true)
	}
	response.ExportPath, response.ExportFormat, response.ExportRowCount = command.Export.Path, "parquet", response.RowCount
	return response
}

func (s *Session) parquetFailure(ctx context.Context, command protocol.Command, err error, notExecuted, completed bool) protocol.Response {
	message := errParquetRunWrite.Error()
	switch {
	case errors.Is(err, errParquetRunShape), errors.Is(err, errParquetRunLimit), errors.Is(err, errDuckDBFileChanged), errors.Is(err, errRawAdmission):
		message = err.Error()
	case notExecuted:
		message = "A private Parquet output could not be prepared. SQL was not executed."
	}
	r := s.failure(ctx, command, "export", message, !notExecuted)
	r.SQLCompleted, r.ExportPublication = completed, "notPublished"
	if errors.Is(err, exportfile.ErrPublicationUnknown) {
		r.Category, r.Message, r.ExportPublication = "export", exportfile.ErrPublicationUnknown.Error(), "unknown"
	}
	return r
}

func openParquetScratch() (*os.File, string, error) {
	file, err := os.CreateTemp("", ".dbeer-parquet-")
	if err != nil {
		return nil, "", err
	}
	fail := func() (*os.File, string, error) {
		_ = file.Close()
		return nil, "", errParquetRunWrite
	}
	original, err := file.Stat()
	current, pathErr := os.Lstat(file.Name())
	if err != nil || pathErr != nil || !os.SameFile(original, current) || os.Remove(file.Name()) != nil {
		return fail()
	}
	anon, err := file.Stat()
	if err != nil {
		return fail()
	}
	stat, ok := anon.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 0 || !anon.Mode().IsRegular() {
		return fail()
	}
	alias := "/dev/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
	held, err := os.OpenFile(alias, os.O_RDWR, 0)
	if err != nil {
		return fail()
	}
	aliasInfo, err := held.Stat()
	_ = held.Close()
	if err != nil || !os.SameFile(anon, aliasInfo) {
		return fail()
	}
	return file, alias, nil
}

type parquetRunStage struct {
	conn     db.Connection
	appender db.Appender
	columns  []protocol.Column
	selects  []string
	witness  hash.Hash
	rows     uint64
	bytes    int
	failure  error
}

func (s *parquetRunStage) begin(ctx context.Context, columns []protocol.Column) error {
	if len(columns) == 0 || len(columns) > 64 {
		return errParquetRunShape
	}
	var definitions []string
	seen := make(map[string]bool, len(columns))
	for i, c := range columns {
		name := foldCatalogIdentifier(c.Name)
		if c.Index != i || c.Engine != "duckdb" || !validTransferName(c.Name) || seen[name] || c.NativeType == "ENUM" || !logicalColumnType(c.NativeType) {
			return errParquetRunShape
		}
		seen[name] = true
		field := "c" + strconv.Itoa(i)
		definitions = append(definitions, field+" "+c.NativeType)
		s.selects = append(s.selects, field+" AS "+quoteCatalogIdentifier(c.Name))
	}
	s.columns = slices.Clone(columns)
	if err := logicalNativeExec(ctx, s.conn, "CREATE TABLE dbeer_parquet_stage("+strings.Join(definitions, ",")+")"); err != nil {
		return err
	}
	if db.AppenderCreate(s.conn, "main", "dbeer_parquet_stage", &s.appender) != db.StateSuccess {
		return errParquetRunWrite
	}
	return nil
}

func (s *parquetRunStage) append(ctx context.Context, chunk rawChunk) error {
	if s.rows+chunk.RowCount() > parquetRunRows {
		return errParquetRunLimit
	}
	if err := hashParquetRows(ctx, s.witness, chunk, &s.bytes); err != nil {
		return err
	}
	if db.AppendDataChunk(s.appender, chunk.chunk) != db.StateSuccess {
		return errParquetRunWrite
	}
	s.rows += chunk.RowCount()
	return nil
}

func (s *parquetRunStage) verify(ctx context.Context, alias string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if db.AppenderClose(s.appender) != db.StateSuccess {
		return errParquetRunWrite
	}
	path := logicalLiteral(alias)
	sql := "COPY (SELECT " + strings.Join(s.selects, ",") + " FROM main.dbeer_parquet_stage ORDER BY rowid) TO " +
		path + " (FORMAT parquet, USE_TMP_FILE false)"
	if err := logicalNativeExec(ctx, s.conn, sql); err != nil {
		return err
	}
	verified := sha256.New()
	var size int
	receipt, err := runRawSelect(ctx, s.conn, "SELECT * FROM system.main.read_parquet("+path+")", nil, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			if !slices.EqualFunc(columns, s.columns, func(a, b protocol.Column) bool {
				return a.Index == b.Index && a.Name == b.Name && a.Engine == b.Engine && a.NativeType == b.NativeType
			}) {
				return errParquetRunWrite
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error { return hashParquetRows(ctx, verified, chunk, &size) },
	})
	if err != nil || receipt.Terminal != rawTerminalEOF || receipt.Rows != s.rows || size != s.bytes ||
		!bytes.Equal(verified.Sum(nil), s.witness.Sum(nil)) {
		return errParquetRunWrite
	}
	return nil
}

func hashParquetRows(ctx context.Context, witness hash.Hash, chunk rawChunk, size *int) error {
	for i := uint64(0); i < chunk.RowCount(); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := chunk.Row(i)
		if err != nil {
			return err
		}
		canonical, err := json.Marshal(row)
		if err != nil {
			return err
		}
		*size += len(canonical) + 1
		if *size > parquetRunBytes {
			return errParquetRunLimit
		}
		_, _ = witness.Write(canonical)
		_, _ = witness.Write([]byte{'\n'})
	}
	return nil
}
