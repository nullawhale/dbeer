//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

const (
	parquetPreviewFileBytes   = 16 << 20
	parquetPreviewFooterBytes = 1 << 20
	parquetPreviewWireBytes   = protocol.DuckDBParquetPreviewResponseBytes
	parquetPreviewColumns     = protocol.DuckDBParquetPreviewColumns
	parquetPreviewRows        = protocol.DuckDBParquetPreviewRows
)

var (
	errParquetSelection = errors.New("The selected local Parquet file is unavailable or changed.")
	errParquetFormat    = errors.New("The selected file does not have a supported Parquet layout or value type.")
	errParquetLimit     = errors.New("The selected Parquet file exceeds the preview limits.")
	errParquetScratch   = errors.New("Cannot prepare the private Parquet preview copy.")
)

type parquetSelection struct {
	Path     string
	Identity fileIdentity
}

type parquetPreviewResult = protocol.DuckDBParquetPreviewResult

// PreviewParquet is only invoked by the one-request helper worker.
func PreviewParquet(ctx context.Context, request protocol.DuckDBParquetPreviewRequest, scratchParent string) (protocol.DuckDBParquetPreviewResult, error) {
	if !request.Valid() {
		return parquetPreviewResult{}, &adapter.ConnectionError{Category: "file", Message: errParquetSelection.Error()}
	}
	device, inode, _ := request.FileIdentity.Numbers()
	selection := parquetSelection{Path: request.Path, Identity: fileIdentity{device: int32(device), inode: inode}}
	result, err := previewSelectedParquet(ctx, selection, scratchParent)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return result, err
	}
	category, message := "format", errParquetFormat.Error()
	switch {
	case errors.Is(err, errParquetSelection):
		category, message = "file", errParquetSelection.Error()
	case errors.Is(err, errParquetScratch):
		category, message = "file", errParquetScratch.Error()
	case errors.Is(err, errParquetLimit):
		category, message = "limit", errParquetLimit.Error()
	}
	return parquetPreviewResult{}, &adapter.ConnectionError{Category: category, Message: message}
}

// This primitive runs in a fresh preview worker process with no existing
// DuckDB owners. Darwin can release a native owner's process-associated file
// lock when any descriptor for its inode closes, even after rejecting a file.
func previewSelectedParquet(ctx context.Context, choice parquetSelection, scratchParent string) (parquetPreviewResult, error) {
	return withSelectedParquet(ctx, choice, scratchParent, func(ctx context.Context, path string, _ backupSnapshotFile) (parquetPreviewResult, error) {
		return previewPrivateParquet(ctx, path)
	})
}

func withSelectedParquet[T any](ctx context.Context, choice parquetSelection, scratchParent string,
	read func(context.Context, string, backupSnapshotFile) (T, error)) (T, error) {
	var empty T
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if !(protocol.DuckDBSettings{Path: choice.Path}).Valid() || filepath.Clean(choice.Path) != choice.Path ||
		!strings.EqualFold(filepath.Ext(choice.Path), ".parquet") || choice.Identity.inode == 0 {
		return empty, errParquetSelection
	}
	selectedParent, base := filepath.Dir(choice.Path), filepath.Base(choice.Path)
	parent, err := filepath.EvalSymlinks(selectedParent)
	if err != nil {
		return empty, errParquetSelection
	}
	directory, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return empty, errParquetSelection
	}
	defer unix.Close(directory)
	fileFD, err := unix.Openat(directory, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return empty, errParquetSelection
	}
	file := os.NewFile(uintptr(fileFD), base)
	defer file.Close()
	original := backupSnapshotFile{file: file}
	var filesystem unix.Statfs_t
	if unix.Fstat(fileFD, &original.stat) != nil || unix.Fstatfs(fileFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 ||
		original.stat.Mode&unix.S_IFMT != unix.S_IFREG || original.stat.Nlink != 1 ||
		original.stat.Dev != choice.Identity.device || original.stat.Ino != choice.Identity.inode ||
		!sameDirectory(directory, selectedParent) || !original.samePath(directory, base) {
		return empty, errParquetSelection
	}
	if err := admitParquetFooter(original); err != nil {
		return empty, err
	}
	canonicalScratch, err := filepath.EvalSymlinks(scratchParent)
	if err != nil || !filepath.IsAbs(canonicalScratch) || strings.ContainsAny(canonicalScratch, `*?[]\`) {
		return empty, errParquetScratch
	}
	scratchFD, err := unix.Open(canonicalScratch, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return empty, errParquetScratch
	}
	defer unix.Close(scratchFD)
	if unix.Fstatfs(scratchFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 || !sameDirectory(scratchFD, scratchParent) {
		return empty, errParquetScratch
	}
	stage, err := makePrivateLogicalDir(scratchFD, canonicalScratch, "")
	if err != nil {
		return empty, errParquetScratch
	}
	const copyName = "selected.parquet"
	defer stage.close(copyName)
	buffer := make([]byte, backupChunkSize)
	if err := original.copy(ctx, stage.fd, copyName, buffer); err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, errParquetScratch
	}
	if !stage.matchesPath() || !original.sameCopy(stage.fd, copyName) || !original.samePath(directory, base) || !sameDirectory(directory, selectedParent) {
		return empty, errParquetSelection
	}
	result, err := read(ctx, filepath.Join(stage.path, copyName), original)
	if err != nil {
		return empty, err
	}
	repeated, err := backupDigest(ctx, file, original.stat.Size, nil, buffer)
	if err != nil && ctx.Err() != nil {
		return empty, ctx.Err()
	}
	if err != nil || repeated != original.sum || !original.samePath(directory, base) || !sameDirectory(directory, selectedParent) ||
		!stage.matchesPath() || !original.sameCopy(stage.fd, copyName) {
		return empty, errParquetSelection
	}
	return result, nil
}

func admitParquetFooter(original backupSnapshotFile) error {
	size := original.stat.Size
	if size > parquetPreviewFileBytes {
		return errParquetLimit
	}
	if size < 13 {
		return errParquetFormat
	}
	var header [4]byte
	var tail [8]byte
	if _, err := original.file.ReadAt(header[:], 0); err != nil || string(header[:]) != "PAR1" {
		return errParquetFormat
	}
	if _, err := original.file.ReadAt(tail[:], size-8); err != nil || string(tail[4:]) != "PAR1" {
		return errParquetFormat
	}
	footer := int64(binary.LittleEndian.Uint32(tail[:4]))
	if footer > parquetPreviewFooterBytes {
		return errParquetLimit
	}
	if footer <= 0 || footer > size-12 {
		return errParquetFormat
	}
	return nil
}

func previewPrivateParquet(ctx context.Context, path string) (parquetPreviewResult, error) {
	var preview parquetPreviewResult
	err := withLogicalNativeOwner(ctx, nil, []string{path}, func(conn db.Connection) error {
		if err := logicalNativeExec(ctx, conn, "BEGIN TRANSACTION READ ONLY"); err != nil {
			return err
		}
		// The file's footer determines its schema. Use the exact private path,
		// which has no caller-supplied filename and no glob syntax.
		literal := logicalLiteral(path)
		if err := admitParquetNativeMetadata(ctx, conn, literal); err != nil {
			return err
		}
		var budget protocol.NativeMatrixBudget
		wireBytes := 1024
		preview.Rows, preview.NativeValues = [][]*string{}, [][]protocol.NativeValue{}
		sql := "SELECT * FROM system.main.read_parquet(" + literal + ") LIMIT 101"
		receipt, err := runRawSelect(ctx, conn, sql, nil, rawReadCallbacks{
			Begin: func(columns []protocol.Column) error {
				if len(columns) > parquetPreviewColumns {
					return errParquetLimit
				}
				for _, column := range columns {
					if len(column.Name) == 0 || len(column.Name) > 256 || len(column.NativeType) > 2048 {
						return errParquetLimit
					}
				}
				encoded, err := json.Marshal(columns)
				if err != nil {
					return errParquetFormat
				}
				wireBytes += len(encoded)
				preview.Columns = columns
				return nil
			},
			ReceiveChunk: func(chunk rawChunk) error {
				for i := uint64(0); i < chunk.RowCount(); i++ {
					if err := ctx.Err(); err != nil {
						return err
					}
					if len(preview.Rows) == parquetPreviewRows {
						preview.HasMore = true
						return nil
					}
					row, err := chunk.Row(i)
					if err != nil {
						return err
					}
					if !budget.Append(row, len(preview.Columns)) {
						return errParquetLimit
					}
					display := make([]*string, len(row))
					for col, value := range row {
						if value.Kind != "null" {
							text := displayRawValue(value, false)
							display[col] = &text
						}
					}
					encoded, err := json.Marshal(row)
					if err != nil {
						return errParquetFormat
					}
					displayJSON, err := json.Marshal(display)
					if err != nil || len(encoded)+len(displayJSON)+2 > parquetPreviewWireBytes-wireBytes {
						return errParquetLimit
					}
					wireBytes += len(encoded) + len(displayJSON) + 2
					preview.Rows = append(preview.Rows, display)
					preview.NativeValues = append(preview.NativeValues, row)
				}
				return nil
			},
		})
		if err != nil {
			return err
		}
		if receipt.Terminal != rawTerminalEOF || receipt.Rows > parquetPreviewRows+1 ||
			len(preview.Rows) != min(int(receipt.Rows), parquetPreviewRows) || preview.HasMore != (receipt.Rows > parquetPreviewRows) {
			return errParquetFormat
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return parquetPreviewResult{}, ctx.Err()
		}
		if errors.Is(err, errRawLimit) || errors.Is(err, errParquetLimit) {
			return parquetPreviewResult{}, errParquetLimit
		}
		return parquetPreviewResult{}, errParquetFormat
	}
	return preview, nil
}

func admitParquetNativeMetadata(ctx context.Context, conn db.Connection, literal string) error {
	owner := &Session{conn: conn}
	_, facts, err := owner.catalogQuery(ctx, `SELECT num_rows BETWEEN 0 AND 250000 AND num_row_groups BETWEEN 0 AND 64
		FROM system.main.parquet_file_metadata(`+literal+`)`)
	if err != nil {
		return err
	}
	if len(facts) != 1 || facts[0][0] != true {
		return errParquetLimit
	}
	_, sizes, err := owner.catalogQuery(ctx, `SELECT count(*) <= 4096
		AND coalesce(sum(total_uncompressed_size), 0) <= 67108864
		AND coalesce(bool_and(total_uncompressed_size BETWEEN 0 AND 33554432 AND
			row_group_bytes BETWEEN 0 AND 33554432 AND row_group_num_columns BETWEEN 1 AND 64), true)
		FROM system.main.parquet_metadata(`+literal+`)`)
	if err != nil {
		return err
	}
	if len(sizes) != 1 || sizes[0][0] != true {
		return errParquetLimit
	}
	return nil
}
