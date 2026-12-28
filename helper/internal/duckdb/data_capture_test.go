//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	tc "dbeer/helper/internal/tablecapture"
)

type comparisonRows func([]*string) error

func (rows comparisonRows) Row(row []*string) error { return rows(row) }

func TestDuckDBDataComparisonScalarKeysExactNativeOrdering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scalar keys.duckdb")
	seedTransferSource(t, path,
		`CREATE TABLE typed ("text,key" VARCHAR, part INTEGER, payload VARCHAR, amount DECIMAL(38,20),
			flag BOOLEAN, bytes BLOB, wide BIGINT, PRIMARY KEY(part,"text,key",amount,flag,bytes,wide))`,
		`INSERT INTO typed VALUES
			('a',0,NULL,0,false,system.main.from_hex(''),9223372036854775807),
			('é',0,'last',0,true,system.main.from_hex('00'),1),
			('é',-2147483648,'first','999999999999999999.12345678901234567890',true,system.main.from_hex('00ff'),-9223372036854775808),
			('A'||system.main.chr(0)||'z',0,'',0,true,system.main.from_hex('ff'),1),
			('A',0,'NULL',0,false,system.main.from_hex(''),1)`,
		`CREATE TABLE legacy_collation (id BIGINT PRIMARY KEY, label VARCHAR COLLATE NOCASE)`,
		`INSERT INTO legacy_collation VALUES (1,'É')`,
		`CREATE TABLE collated_key (label VARCHAR COLLATE NOCASE PRIMARY KEY)`,
		`CREATE TABLE unsupported (id INTEGER PRIMARY KEY, payload DOUBLE)`)
	before := snapshotBytes(t, path)
	owner := openTransferSource(t, path)
	defer owner.Close()
	table := tc.Table{Schema: "main", Name: "typed"}
	if _, err := owner.DescribeTable(t.Context(), table); !errors.Is(err, tc.ErrUnsupported) {
		t.Fatal("legacy mode admitted an ordered composite key", err)
	}
	descriptor, err := owner.DescribeTableScalarKeys(t.Context(), table)
	if err != nil || len(descriptor.Columns) != 7 {
		t.Fatal("native scalar-key descriptor failed", err)
	}
	if want := []int{2, 1, 0, 3, 4, 5, 6}; !reflect.DeepEqual([]int{descriptor.Columns[0].PrimaryKey, descriptor.Columns[1].PrimaryKey,
		descriptor.Columns[2].PrimaryKey, descriptor.Columns[3].PrimaryKey, descriptor.Columns[4].PrimaryKey,
		descriptor.Columns[5].PrimaryKey, descriptor.Columns[6].PrimaryKey}, want) ||
		!descriptor.Columns[1].Numeric || descriptor.Columns[4].Numeric || descriptor.Columns[5].Encoding != "base64" {
		t.Fatal("native scalar types or physical versus key ordinals were lost")
	}
	keyOrder := []string{"part", "text,key", "amount", "flag", "bytes", "wide"}
	spec := tc.Spec{Table: table, DescriptorDigest: descriptor.Digest, Columns: append([]string{"payload"}, keyOrder...), Keys: keyOrder, ReadLimit: 4}
	var rows [][]*string
	sink := comparisonRows(func(row []*string) error { rows = append(rows, row); return nil })
	_, outcome, err := owner.CaptureTableScalarKeys(t.Context(), spec, sink)
	str := func(value string) *string { return &value }
	want := [][]*string{
		{str("first"), str("-2147483648"), str("é"), str("999999999999999999.12345678901234567890"), str("true"), str("AP8="), str("-9223372036854775808")},
		{str("NULL"), str("0"), str("A"), str("0.00000000000000000000"), str("false"), str(""), str("1")},
		{str(""), str("0"), str("A\x00z"), str("0.00000000000000000000"), str("true"), str("/w=="), str("1")},
		{nil, str("0"), str("a"), str("0.00000000000000000000"), str("false"), str(""), str("9223372036854775807")},
	}
	if err != nil || !reflect.DeepEqual(rows, want) || outcome.StoredRows != 4 || outcome.ObservedAtLeast != 5 ||
		!reflect.DeepEqual(outcome.PartialReasons, []string{"readLimit"}) {
		t.Fatal("bounded core read did not preserve canonical values or exact UTF-8 key prefix", err)
	}
	rows = nil
	for _, keys := range [][]string{keyOrder[:5], {"text,key", "part", "amount", "flag", "bytes", "wide"}} {
		spec.Keys = keys
		if _, _, err := owner.CaptureTableScalarKeys(t.Context(), spec, sink); !errors.Is(err, tc.ErrUnsupported) || len(rows) != 0 {
			t.Fatal("a partial or permuted native key acquired a row snapshot", err)
		}
	}
	for _, name := range []string{"collated_key", "unsupported"} {
		if _, err := owner.DescribeTableScalarKeys(t.Context(), tc.Table{Schema: "main", Name: name}); !errors.Is(err, tc.ErrUnsupported) {
			t.Fatalf("selected %s entered extended exact comparison scope: %v", name, err)
		}
	}
	legacyTable := tc.Table{Schema: "main", Name: "legacy_collation"}
	legacy, err := owner.DescribeTable(t.Context(), legacyTable)
	if err != nil {
		t.Fatal(err)
	}
	fallback, err := owner.DescribeTableScalarKeys(t.Context(), legacyTable)
	if err != nil || fallback.Digest == legacy.Digest || !reflect.DeepEqual(fallback.Columns, legacy.Columns) {
		t.Fatal("legacy singleton BIGINT collation fallback changed its data or lost its own witness", err)
	}
	spec = tc.Spec{Table: legacyTable, DescriptorDigest: fallback.Digest, Columns: []string{"id", "label"}, Keys: []string{"id"}, ReadLimit: 2}
	if _, _, err := owner.CaptureTable(t.Context(), spec, sink); !errors.Is(err, tc.ErrChanged) {
		t.Fatal("legacy mode reused a scalar-key description", err)
	}
	if _, _, err := owner.CaptureTableScalarKeys(t.Context(), spec, sink); err != nil || !reflect.DeepEqual(rows, [][]*string{{str("1"), str("É")}}) {
		t.Fatal("typed route did not keep the legacy-compatible singleton data", err)
	}
	if !reflect.DeepEqual(before, snapshotBytes(t, path)) {
		t.Fatal("typed scalar comparison altered the selected file")
	}
}

func TestDuckDBDataComparisonNativeExactSnapshotAndLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture file.duckdb")
	// Put the key after another column and qualify the schema, table and key
	// with characters whose byte-preserving quotation is observable.
	seedTransferSource(t, path, `CREATE SCHEMA "quoted schema"`,
		`CREATE TABLE "quoted schema"."snap""shot" (amt DECIMAL(38,18), id BIGINT PRIMARY KEY, payload BLOB, note VARCHAR)`,
		`INSERT INTO "quoted schema"."snap""shot" VALUES
			('12345678901234567890.123456789012345678', -9223372036854775808, from_hex('0000FF'), 'NULL'),
			(NULL, 9223372036854775807, from_hex(''), ''),
			(NULL, 42, NULL, NULL)`,
		`CREATE TABLE no_key (id BIGINT)`,
		`CREATE TABLE composite_key (id BIGINT, other BIGINT, PRIMARY KEY(id,other))`,
		`CREATE TABLE other_type (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE unsupported_values (id BIGINT PRIMARY KEY, n DOUBLE)`,
		`CREATE VIEW as_view AS SELECT * FROM no_key`)
	table := tc.Table{Schema: "quoted schema", Name: "snap\"shot"}
	a := openTransferSource(t, path)
	d, err := a.DescribeTable(t.Context(), table)
	a.Close()
	if err != nil || len(d.Columns) != 4 || d.Columns[1].PrimaryKey != 1 || d.Columns[1].NativeType != "BIGINT" ||
		d.Columns[1].Nullable || d.Columns[0].NativeType != "DECIMAL(38,18)" || d.Columns[2].Encoding != "base64" {
		t.Fatal("did not load exact declared singleton BIGINT key and scalar metadata", err)
	}
	spec := tc.Spec{Table: table, DescriptorDigest: d.Digest, Columns: []string{"id", "amt", "payload", "note"}, Keys: []string{"id"}, ReadLimit: 3}
	actor := openTransferSource(t, path)
	var got [][]*string
	read := comparisonRows(func(row []*string) error { got = append(got, row); return nil })
	_, complete, err := actor.CaptureTable(t.Context(), spec, read)
	value := func(s string) *string { return &s }
	want := [][]*string{
		{value("-9223372036854775808"), value("12345678901234567890.123456789012345678"), value("AAD/"), value("NULL")},
		{value("42"), nil, nil, nil},
		{value("9223372036854775807"), nil, value(""), value("")},
	}
	if err != nil || !reflect.DeepEqual(got, want) || complete.StoredRows != 3 || complete.ObservedAtLeast != 3 ||
		len(complete.PartialReasons) != 0 || complete.Consistency != "repeatableRead" || complete.Rendering != "duckdbNativeScalarV1" {
		t.Fatalf("native capture lost exact values, order or complete receipt: %v %+v", err, complete)
	}
	spec.ReadLimit = 1
	got = nil
	_, partial, err := actor.CaptureTable(t.Context(), spec, read)
	if err != nil || !reflect.DeepEqual(got, want[:1]) || partial.StoredRows != 1 || partial.ObservedAtLeast != 2 ||
		!reflect.DeepEqual(partial.PartialReasons, []string{"readLimit"}) {
		t.Fatal("LIMIT+1 probe did not retain the exact sorted prefix and partial bound", err)
	}
	spec.Keys = []string{"amt"}
	if _, _, err := actor.CaptureTable(t.Context(), spec, read); !errors.Is(err, tc.ErrUnsupported) {
		t.Fatal("non-key mapping was accepted", err)
	}
	spec.Keys = []string{"id"}
	ctx, cancel := context.WithCancel(t.Context())
	stop := comparisonRows(func([]*string) error { cancel(); return nil })
	if _, _, err := actor.CaptureTable(ctx, spec, stop); !errors.Is(err, context.Canceled) {
		t.Fatal("native capture did not settle cancellation", err)
	}
	if after, err := actor.DescribeTable(t.Context(), table); err != nil || after.Digest != d.Digest {
		t.Fatal("cancelled native read did not restore the owner", err)
	}
	actor.Close()

	// Adding a row to a table of unchanged shape invalidates the file-backed
	// review even if the new data would be outside the comparison prefix.
	seedTransferSource(t, path, `INSERT INTO "quoted schema"."snap""shot" (id) VALUES (900)`)
	changed := openTransferSource(t, path)
	if _, _, err := changed.CaptureTable(t.Context(), spec, read); !errors.Is(err, tc.ErrChanged) {
		t.Fatal("old descriptor survived original file/WAL revision drift", err)
	}
	for _, name := range []string{"no_key", "composite_key", "other_type", "unsupported_values", "as_view"} {
		if _, err := changed.DescribeTable(t.Context(), tc.Table{Schema: "main", Name: name}); !errors.Is(err, tc.ErrUnsupported) {
			t.Fatalf("unreviewed native shape %s was admitted: %v", name, err)
		}
	}
	if _, err := os.Stat(path + ".wal"); !os.IsNotExist(err) {
		t.Fatal("read-only comparison left a WAL after the seeded file was checkpointed")
	}
}

func TestDuckDBDataComparisonNativeWALRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot-wal.duckdb")
	seedTransferSource(t, path,
		"CREATE TABLE items(id BIGINT PRIMARY KEY, amount DECIMAL(38,4), payload BLOB)",
		"INSERT INTO items VALUES (1,'9007199254740993.1200',NULL)", "CHECKPOINT")
	table := tc.Table{Schema: "main", Name: "items"}
	before := openTransferSource(t, path)
	d, err := before.DescribeTable(t.Context(), table)
	if err != nil {
		t.Fatal("primary metadata before WAL", err)
	}
	scalarBefore, err := before.DescribeTableScalarKeys(t.Context(), table)
	before.Close()
	if err != nil {
		t.Fatal("scalar key metadata before WAL", err)
	}
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDuckDBBackupWALChild$")
	command.Env = append(os.Environ(), "DBEER_TEST_FILE_BACKUP_CHILD="+path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("native fixture writer did not commit: %v %s", err, output)
	}
	main, wal := snapshotBytes(t, path), snapshotBytes(t, path+backupWAL)
	if len(wal) == 0 {
		t.Fatal("expected native committed WAL")
	}
	after := openTransferSource(t, path)
	spec := tc.Spec{Table: table, DescriptorDigest: d.Digest, Columns: []string{"id", "amount", "payload"}, Keys: []string{"id"}, ReadLimit: 2}
	var got [][]*string
	sink := comparisonRows(func(row []*string) error { got = append(got, row); return nil })
	if _, _, err := after.CaptureTable(t.Context(), spec, sink); !errors.Is(err, tc.ErrChanged) || len(got) != 0 {
		t.Fatal("old descriptor acquired rows from a new WAL", err)
	}
	scalarSpec := spec
	scalarSpec.DescriptorDigest = scalarBefore.Digest
	if _, _, err := after.CaptureTableScalarKeys(t.Context(), scalarSpec, sink); !errors.Is(err, tc.ErrChanged) || len(got) != 0 {
		t.Fatal("scalar key descriptor acquired rows from a new WAL", err)
	}
	fresh, err := after.DescribeTable(t.Context(), table)
	if err != nil || fresh.Digest == d.Digest {
		t.Fatal("new revision was not independently described", err)
	}
	spec.DescriptorDigest = fresh.Digest
	_, result, err := after.CaptureTable(t.Context(), spec, sink)
	after.Close()
	if err != nil || result.StoredRows != 2 || len(got) != 2 || got[1][0] == nil || *got[1][0] != "2" ||
		got[1][1] == nil || *got[1][1] != "-9007199254740993.0001" || got[1][2] == nil || *got[1][2] != "AP8=" {
		t.Fatal("reopened snapshot did not read committed WAL values exactly", err)
	}
	if !reflect.DeepEqual(main, snapshotBytes(t, path)) || !reflect.DeepEqual(wal, snapshotBytes(t, path+backupWAL)) {
		t.Fatal("comparison wrote or checkpointed the source")
	}
}
