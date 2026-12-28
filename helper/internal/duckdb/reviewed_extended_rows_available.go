//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

func ReviewedForeignKeyAvailable() bool { return true }

func TypedReviewedRowsAvailable() bool { return true }

func ReconstructionAvailable() bool { return true }

func AtomicCreateAppendAvailable() bool { return true }
