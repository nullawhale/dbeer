#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ "$(uname -s)" != Darwin || "$(uname -m)" != arm64 ]]; then
    printf 'The bundled DuckDB helper build requires Apple Silicon.\n' >&2
    exit 1
fi
if [[ "${1:-}" != build && "${1:-}" != test ]]; then
    printf 'Usage: scripts/duckdb-go.sh build|test [go arguments]\n' >&2
    exit 2
fi
command="$1"
shift

export GOCACHE="${GOCACHE:-$repo_root/build/.cache/go}"
export GOMODCACHE="${GOMODCACHE:-$repo_root/build/.cache/go-mod}"

# Keep the bundled notices aligned with the modules selected by helper/go.mod.
check_version() {
    local module="$1" expected="$2" version
    version="$(go list -mod=readonly -m -f '{{if not .Replace}}{{.Version}}{{end}}' "$module")"
    if [[ "$version" != "$expected" ]]; then
        printf 'Review the bundled DuckDB notices and static linkage for %s before building.\n' "$module" >&2
        exit 1
    fi
}

cd "$repo_root/helper"
native_module=go.duckdb.org/libduckdb/darwin-arm64
native_version=v0.20000.0
check_version github.com/duckdb/duckdb-go/v2 v2.20000.0
check_version github.com/duckdb/duckdb-go-bindings "$native_version"
check_version "$native_module" "$native_version"
check_version github.com/go-viper/mapstructure/v2 v2.5.0
check_version github.com/google/uuid v1.6.0
go mod download "$native_module@$native_version"
native_dir="$(go list -mod=readonly -m -f '{{.Dir}}' "$native_module")"
if [[ ! -f "$native_dir/duckdb_static_extension.h" ]]; then
    printf 'The pinned DuckDB archive is missing its static registration header.\n' >&2
    exit 1
fi

# Link only this set of archives. The upstream default loader also registers
# the two benchmark extensions, which have separate distribution terms.
archives=(duckdb_httplib duckdb_loadable_extensions autocomplete_extension
    core_functions_extension icu_extension json_extension parquet_extension)
link_flags=-ldbeer_duckdb_extension_loader
for archive in "${archives[@]}"; do
    if [[ ! -f "$native_dir/lib$archive.a" ]]; then
        printf 'The pinned DuckDB archive is missing lib%s.a.\n' "$archive" >&2
        exit 1
    fi
    link_flags+=" -l$archive"
done

loader_source="$repo_root/scripts/duckdb-static-extension-loader.c"
lock_source="$repo_root/scripts/duckdb-darwin-file-lock.c"
loader_checksum="$(cat "$loader_source" "$lock_source" "$repo_root/scripts/duckdb-go.sh" | shasum -a 256)"
loader_dir="$repo_root/build/.cache/duckdb/$native_version-${loader_checksum%% *}"
loader_library=libdbeer_duckdb_extension_loader.a
core_library=libdbeer_duckdb_static.a
mkdir -p "$loader_dir"
if [[ ! -f "$loader_dir/$loader_library" || ! -f "$loader_dir/$core_library" ]]; then
    (
        temp_dir="$(mktemp -d "$loader_dir/.build.XXXXXX")"
        trap 'rm -r -- "$temp_dir"' EXIT
        xcrun clang -arch arm64 -mmacosx-version-min=14.0 -std=c11 -Wall -Wextra -Werror \
            -I"$native_dir" -c "$loader_source" -o "$temp_dir/static_extension_loader.o"
        xcrun ar rcs "$temp_dir/$loader_library" "$temp_dir/static_extension_loader.o"

        # Bind the shim locally so open and fcntl elsewhere in the helper
        # still reach the system implementations.
        core="$temp_dir/$core_library"
        filesystem_object=ub_duckdb_common.cpp.o
        xcrun lipo -thin arm64 "$native_dir/libduckdb_static.a" -output "$core"
        chmod u+w "$core"
        callers="$(xcrun nm -A -u "$core" | awk '$NF == "_fcntl" {sub(/[[:space:]]+_fcntl$/, ""); print}')"
        if [[ "$callers" != "$core:$filesystem_object:" ]]; then
            printf 'Review the DuckDB filesystem linkage before applying Darwin file locks.\n' >&2
            exit 1
        fi
        xcrun ar -p "$core" "$filesystem_object" > "$temp_dir/original.o"
        if ! xcrun nm -u "$temp_dir/original.o" | awk '$NF == "_open" { found=1 } END {exit !found}'; then
            printf 'Review how DuckDB opens files before applying Darwin file locks.\n' >&2
            exit 1
        fi
        xcrun clang -arch arm64 -mmacosx-version-min=14.0 -std=c11 -D_DARWIN_C_SOURCE -Wall -Wextra -Werror \
            -c "$lock_source" -o "$temp_dir/file_lock.o"
        xcrun ld -r -arch arm64 -platform_version macos 14.0 14.0 -o "$temp_dir/$filesystem_object" \
            "$temp_dir/original.o" "$temp_dir/file_lock.o"
        if ! xcrun nm -m "$temp_dir/$filesystem_object" | awk '/non-external/ {localSymbol[$NF]=1} END {exit !(localSymbol["_open"] && localSymbol["_fcntl"])}'; then
            printf 'The DuckDB file lock shim must remain private to the filesystem object.\n' >&2
            exit 1
        fi
        xcrun ar -r "$core" "$temp_dir/$filesystem_object"
        xcrun ranlib "$core"
        mv -f "$core" "$loader_dir/$core_library"
        mv -f "$temp_dir/$loader_library" "$loader_dir/$loader_library"
    )
fi

MACOSX_DEPLOYMENT_TARGET=14.0 GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 \
    CGO_LDFLAGS="$link_flags -ldbeer_duckdb_static -lc++ \"-L$loader_dir\" \"-L$native_dir\"" \
    exec go "$command" -mod=readonly -tags=duckdb_use_static_lib,dbeer_duckdb_ofd "$@"
