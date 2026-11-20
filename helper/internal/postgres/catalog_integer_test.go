package postgres

import (
	"math"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestCatalogOIDUint32Bounds(t *testing.T) {
	row, ok := pgPhysicalMap([]byte(`{"first":1000000,"last":4294967295,"overflow":4294967296,"zero":0,"fraction":1000000.5,"negative":-1}`))
	if !ok {
		t.Fatal("could not read catalog fixture")
	}
	for key, want := range map[string]string{"first": "1000000", "last": "4294967295", "overflow": "", "zero": "", "fraction": "", "negative": ""} {
		if got := pgPhysicalOID(row[key]); got != want {
			t.Errorf("OID %s = %q, want %q", key, got, want)
		}
	}
	if got := pgAdvancedRelation("relation/", &tableedit.AdvancedEvidence{Rows: map[string][]map[string]any{
		"relation/class": {{"oid": row["last"]}},
	}}).OID; got != math.MaxUint32 {
		t.Errorf("advanced relation OID = %d, want %d", got, uint32(math.MaxUint32))
	}
}

func TestCatalogIntegerExactStringAndUnsafeFloat(t *testing.T) {
	if got, ok := pgPhysicalNumber(float64(2147483647)); !ok || got != 2147483647 {
		t.Errorf("catalog int4 = %d, valid = %t", got, ok)
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), 1 << 53, -1 << 53, 1.5} {
		if got, ok := pgPhysicalNumber(value); ok {
			t.Errorf("unsafe catalog number %v accepted as %d", value, got)
		}
	}
	const sequenceLimit = "9223372036854775807"
	if got := pgCatalogIntegerText(sequenceLimit); got != sequenceLimit {
		t.Errorf("int8 text = %q, want %q", got, sequenceLimit)
	}
}

func TestCatalogHighOIDCopyPreservesRetainedObjects(t *testing.T) {
	before := pgCopyFixture(2_000_000, 2_200_000, []string{"id", "note"}, []string{"id", "note"})
	after := pgCopyFixture(3_000_000, 2_200_000, []string{"note", "id"}, []string{"id", "note"})
	before.AdvancedEvidence = tableedit.CloneAdvancedEvidence(before.AdvancedEvidence)
	after.AdvancedEvidence = tableedit.CloneAdvancedEvidence(after.AdvancedEvidence)
	orders := map[string][]string{before.Identity: {"note", "id"}, "2200000": {"id", "note"}}
	if err := pgAdvancedCopyPreservationError(before, after, orders, map[string]bool{before.Identity: true}); err != nil {
		t.Fatal(err)
	}
}
