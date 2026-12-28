//go:build !cgo || !darwin || !arm64 || !dbeer_duckdb_ofd

package duckdb

func ReviewedForeignKeyAvailable() bool { return false }

func TypedReviewedRowsAvailable() bool { return false }

func ReconstructionAvailable() bool { return false }

func AtomicCreateAppendAvailable() bool { return false }
