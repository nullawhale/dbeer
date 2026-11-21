package schemaimport

import (
	"context"
	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/syncplan"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestMariaDBDatabaseOptionsNativeBundleRoundTrip(t *testing.T) {
	ctx := context.Background()
	port, err := strconv.Atoi(os.Getenv("DBEER_TEST_MARIADB_PORT"))
	if err != nil || os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER") == "" {
		if os.Getenv("DBEER_REQUIRE_MARIADB") == "1" {
			t.Fatal("an owned MariaDB admin fixture is required")
		}
		t.Skip("owned MariaDB admin fixture not configured")
	}
	settings := protocol.Connection{Engine: "mariadb", Host: os.Getenv("DBEER_TEST_MARIADB_HOST"), Port: port, Database: os.Getenv("DBEER_TEST_MARIADB_DATABASE"),
		User: os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), Password: os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD"), SSLMode: "verify-full", SSLRootCert: os.Getenv("DBEER_TEST_MARIADB_CA_FILE")}
	owner, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("owned native schema probe unavailable")
	}
	defer owner.Close()
	run := func(sql string) protocol.Response {
		t.Helper()
		response := owner.Execute(ctx, protocol.Command{SQL: sql})
		if response.Type != "query.result" {
			t.Fatalf("owned native schema probe failed: %s %s", response.Category, response.SQLState)
		}
		return response
	}
	name := "root_defaults_" + strconv.Itoa(port)
	commented, plain, absent := name+"_comment", name+"_plain", name+"_absent"
	comment := "D2 é O'Brien"
	run("CREATE DATABASE " + mariadb.QuoteIdentifier(commented) + " DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin COMMENT 'D2 é O''Brien'")
	defer run("DROP DATABASE " + mariadb.QuoteIdentifier(commented))
	run("CREATE DATABASE " + mariadb.QuoteIdentifier(plain) + " DEFAULT CHARACTER SET latin1 COLLATE latin1_bin")
	defer run("DROP DATABASE " + mariadb.QuoteIdentifier(plain))
	readNative := func(schema string) [][]*string {
		return run("SELECT DEFAULT_CHARACTER_SET_NAME,DEFAULT_COLLATION_NAME,HEX(SCHEMA_COMMENT) FROM information_schema.SCHEMATA WHERE BINARY SCHEMA_NAME=BINARY '" + schema + "'").Rows
	}
	for _, want := range []struct{ schema, charset, collation, commentHex string }{{commented, "utf8mb4", "utf8mb4_bin", strings.ToUpper(hex.EncodeToString([]byte(comment)))}, {plain, "latin1", "latin1_bin", ""}} {
		native := readNative(want.schema)
		if len(native) != 1 || len(native[0]) != 3 || native[0][0] == nil || *native[0][0] != want.charset ||
			native[0][1] == nil || *native[0][1] != want.collation || native[0][2] == nil || *native[0][2] != want.commentHex {
			t.Fatal("the exact native default pair/comment or known empty comment was not observed")
		}
		show := run("SHOW CREATE DATABASE " + mariadb.QuoteIdentifier(want.schema)).Rows
		if len(show) != 1 || len(show[0]) != 2 || show[0][1] == nil || !strings.Contains(*show[0][1], want.charset) || !strings.Contains(*show[0][1], want.collation) || strings.Contains(*show[0][1], "COMMENT") != (want.commentHex != "") {
			t.Fatal("native database definition disagreed with SCHEMATA")
		}
	}
	if len(readNative(absent)) != 0 {
		t.Fatal("missing schema yielded native metadata")
	}
	t.Log("SCHEMATA and SHOW CREATE distinguish the exact native charset/collation, comment bytes and empty comment")
	reader := owner.(interface {
		ReadSchema(context.Context, sc.CaptureSpec, sc.Sink) error
	})
	capture := func(read interface {
		ReadSchema(context.Context, sc.CaptureSpec, sc.Sink) error
	}, schema string, opted bool) sc.Capture {
		t.Helper()
		limits := sc.DefaultLimits()
		collector := sc.NewCollector(ctx, limits)
		if err := read.ReadSchema(ctx, sc.CaptureSpec{Schemas: []string{schema}, Limits: limits, MariaDBDatabaseOptions: opted}, collector); err != nil {
			t.Fatalf("read-only DBeer schema capture failed: %v", err)
		}
		return collector.Capture
	}
	left, right := capture(reader, commented, true), capture(reader, plain, true)
	missing := capture(reader, absent, true)
	if len(left.Inventories) != 1 || left.Inventories[0].Existence != "present" || len(missing.Inventories) != 1 || missing.Inventories[0].Existence != "absent" || missing.Inventories[0].MariaDBDatabaseOptions != nil {
		t.Fatal("privileged capture lost its observed presence/absence boundary")
	}
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_USER"), os.Getenv("DBEER_TEST_MARIADB_PASSWORD")
	viewer, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("owned restricted schema probe unavailable")
	}
	defer viewer.Close()
	restricted := viewer.(interface {
		ReadSchema(context.Context, sc.CaptureSpec, sc.Sink) error
	})
	for _, schema := range []string{commented, absent} {
		observed := capture(restricted, schema, true)
		if len(observed.Inventories) != 1 || observed.Inventories[0].Existence != "unknown" || observed.Context.Visibility != "unknown" || observed.Inventories[0].MariaDBDatabaseOptions != nil {
			t.Fatal("restricted DBeer capture fabricated absence")
		}
	}
	t.Log("the dedicated capture marks a proven absent schema absent and hidden or unproved absence unknown")

	if options := left.Inventories[0].MariaDBDatabaseOptions; options == nil || *options != (sc.MariaDBDatabaseOptions{Charset: "utf8mb4", Collation: "utf8mb4_bin", Comment: comment}) {
		t.Fatal("opted capture lost exact database defaults or comment")
	}
	if options := right.Inventories[0].MariaDBDatabaseOptions; options == nil || *options != (sc.MariaDBDatabaseOptions{Charset: "latin1", Collation: "latin1_bin", Comment: ""}) {
		t.Fatal("opted capture lost the known empty comment")
	}
	legacy := capture(reader, commented, false)
	if legacy.Inventories[0].MariaDBDatabaseOptions != nil {
		t.Fatal("legacy capture received unrequested database options")
	}
	bundle := func(metadata sc.Capture) (string, schemabundle.Manifest) {
		t.Helper()
		dir := t.TempDir()
		built, err := schemabundle.Build(ctx, dir, metadata, []string{commented}, mariadb.RenderSchemaDefinition)
		if err != nil {
			t.Fatal("database-root bundle build failed")
		}
		defer built.Close()
		if built.Summary.FormatVersion != built.Manifest.FormatVersion {
			t.Fatal("wire receipt did not report the portable manifest version")
		}
		return dir, built.Manifest
	}
	rejectVersion := func(dir string, from, to int) {
		t.Helper()
		path := filepath.Join(dir, "manifest.json")
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		prefix := `"formatVersion": `
		altered := strings.Replace(string(original), prefix+strconv.Itoa(from), prefix+strconv.Itoa(to), 1)
		if altered == string(original) {
			t.Fatal("manifest version fixture was not changed")
		}
		if err := os.WriteFile(path, []byte(altered), 0600); err != nil {
			t.Fatal(err)
		}
		_, importErr := Read(ctx, schemabundle.Source{Path: dir}, t.TempDir(), mariadb.RenderSchemaDefinition)
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(importErr, ErrInvalid) {
			t.Fatal("the claimed version was accepted for a different portable capture shape")
		}
	}
	legacyDir, legacyManifest := bundle(legacy)
	if legacyManifest.FormatVersion != schemabundle.Version || len(legacyManifest.Objects) != 1 ||
		legacyManifest.Objects[0].State != "omitted" || legacyManifest.Complete {
		t.Fatal("legacy bundle changed its original omitted-root scope")
	}
	legacyCapture, err := os.ReadFile(filepath.Join(legacyDir, legacyManifest.Capture.Path))
	if err != nil || strings.Contains(string(legacyCapture), "mariaDBDatabaseOptions") {
		t.Fatal("legacy capture changed its portable v1 shape")
	}
	rejectVersion(legacyDir, schemabundle.Version, schemabundle.MariaDBDatabaseOptionsVersion)
	old, err := Read(ctx, schemabundle.Source{Path: legacyDir}, t.TempDir(), mariadb.RenderSchemaDefinition)
	if err != nil || !reflect.DeepEqual(old.Capture.Inventories, legacy.Inventories) {
		t.Fatal("legacy bundle inventory did not reopen")
	}
	dir, manifest := bundle(left)
	if manifest.FormatVersion != schemabundle.MariaDBDatabaseOptionsVersion || !manifest.Complete ||
		len(manifest.Objects) != 1 || manifest.Objects[0].State != "included" || manifest.Objects[0].Ref.Kind != "schema" {
		t.Fatal("a complete opted schema root was omitted")
	}
	rejectVersion(dir, schemabundle.MariaDBDatabaseOptionsVersion, schemabundle.Version)
	_, repeated := bundle(capture(reader, commented, true))
	if !reflect.DeepEqual(repeated, manifest) {
		t.Fatal("repeated observed database options changed canonical bundle bytes")
	}
	rootPath := filepath.Join(dir, manifest.Objects[0].File.Path)
	definition, err := os.ReadFile(rootPath)
	expected := "CREATE DATABASE " + mariadb.QuoteIdentifier(commented) + " DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin COMMENT 'D2 é O''Brien';\n"
	if err != nil || string(definition) != expected {
		t.Fatal("rendered schema-root defaults or comment differ from native evidence")
	}
	open, err := Read(ctx, schemabundle.Source{Path: dir}, t.TempDir(), mariadb.RenderSchemaDefinition)
	if err != nil {
		t.Fatalf("unchanged schema-root bundle failed to reopen: %v", err)
	}
	if !open.Summary.Complete || !reflect.DeepEqual(open.Capture.Inventories, left.Inventories) {
		t.Fatal("unchanged schema-root SQL and facts did not reopen")
	}
	mapRoots := sc.Mappings{Schemas: []sc.NamePair{{Source: commented, Target: plain}}, Tables: []sc.TablePair{}, Types: []sc.ObjectPair{}}
	compare := func(a, b sc.Capture, mappings sc.Mappings, opted bool) sc.Report {
		t.Helper()
		result, err := sc.BuildWithDatabaseOptions(ctx, t.TempDir(), a, b, mappings, opted)
		if err != nil {
			t.Fatal("mapped comparison failed")
		}
		defer result.Close()
		return result.Report
	}
	unchanged := compare(old.Capture, right, mapRoots, false)
	if !unchanged.Summary.FullEquality || len(unchanged.Differences) != 0 {
		t.Fatal("legacy comparison scope changed")
	}
	known := compare(open.Capture, right, mapRoots, true)
	if !known.Summary.Complete || known.Summary.FullEquality || len(known.Differences) != 3 {
		t.Fatal("mixed historical/live MariaDB root differences were incomplete")
	}
	for i, property := range []string{"databaseOptions.charset", "databaseOptions.collation", "databaseOptions.comment"} {
		difference := known.Differences[i]
		if difference.Property != property || difference.Planning != "manual" || difference.Kind != "changed" || difference.SourceRef.Name != commented || difference.TargetRef.Name != plain {
			t.Fatal("root evidence was lost, remapped incorrectly or became executable")
		}
	}
	if known.Differences[2].TargetPreview.Text != `""` {
		t.Fatal("known empty comment compared as unknown")
	}
	plan, err := syncplan.Schema(ctx, known, mariadb.RenderSynchronizationSchema)
	if err != nil || len(plan.Steps) != 1 || !plan.Steps[0].Manual || plan.Steps[0].SQL != "" {
		t.Fatal("database option comparison generated a mutation plan")
	}
	unknown := compare(old.Capture, right, mapRoots, true)
	if unknown.Summary.Complete || len(unknown.Differences) != 1 || unknown.Differences[0].Property != "databaseOptions" || unknown.Differences[0].Kind != "indeterminate" {
		t.Fatal("legacy unknown database defaults compared as known")
	}
	mapRoots.Schemas[0].Target = absent
	gone := compare(open.Capture, missing, mapRoots, true)
	if !gone.Summary.Complete || len(gone.Differences) != 1 || gone.Differences[0].Property != "existence" || gone.Differences[0].Kind != "changed" {
		t.Fatal("proven root absence was conflated with unknown settings")
	}
	if err = os.WriteFile(rootPath, append(definition, []byte("-- edited\n")...), 0600); err != nil {
		t.Fatal("could not edit private SQL fixture")
	}
	if _, err = Read(ctx, schemabundle.Source{Path: dir, AllowSQLChanges: true}, t.TempDir(), mariadb.RenderSchemaDefinition); !errors.Is(err, ErrUnsupported) {
		t.Fatal("edited schema-root importer acquired unsupported authority")
	}
}
