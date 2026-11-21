package duckdb

import "errors"

var ErrCreateOutcomeUnknown = errors.New("The DuckDB file was created, but publication at the selected path could not be verified. Inspect the destination before trying again.")
