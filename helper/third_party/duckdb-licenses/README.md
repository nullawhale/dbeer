# Bundled DuckDB licenses

The native macOS helper links the DuckDB v2.0.0 Darwin arm64 static
archives from [go.duckdb.org/libduckdb/darwin-arm64 v0.20000.0](https://go.duckdb.org/libduckdb/darwin-arm64).
The module's provenance identifies the [DuckDB v2.0.0 source and official assets](https://github.com/duckdb/duckdb/releases/tag/v2.0.0)
at commit `d54cbbe3df17e8e5ce68312f483b4155836112aa`.

- [DuckDB Go driver v2.20000.0](https://github.com/duckdb/duckdb-go/tree/v2.20000.0)
  corresponds to `LICENSE-duckdb-go.txt`.
- [DuckDB Go bindings v0.20000.0](https://github.com/duckdb/duckdb-go-bindings/tree/v0.20000.0),
  the native module, and DuckDB v2.0.0 use the identical text in
  `LICENSE-duckdb-bindings-and-core.txt`.
- [Mapstructure v2.5.0](https://github.com/go-viper/mapstructure/tree/v2.5.0)
  and [Google UUID v1.6.0](https://github.com/google/uuid/tree/v1.6.0)
  correspond to `LICENSE-mapstructure.txt` and `LICENSE-google-uuid.txt`.
- `NOTICE-duckdb-native-third-party.txt` includes third-party notices
  from the native core and linked extensions. It records the source of each
  notice. The Apache 2.0 option applies to the dual-licensed Mbed TLS code.

The helper registers autocomplete, core_functions, ICU, JSON and Parquet.
The loader links the native HTTP and loadable-extension support libraries.
For local database files on Darwin, `scripts/duckdb-go.sh` links
`scripts/duckdb-darwin-file-lock.c` into the pinned filesystem object to use
open file description locks. The remaining native objects are linked as supplied.
The TPC-H and TPC-DS benchmark extensions and their archives are excluded
from this build. Optional Go Apache Arrow integration is disabled.

The app build copies these files into `Contents/Resources/DuckDB-Licenses`.
