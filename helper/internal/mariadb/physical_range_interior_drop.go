package mariadb

import (
	"context"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

const mariaDBRangeInteriorDropLimitation = "Drop one populated interior finite RANGE partition. Its successor takes over the removed interval for future writes. Apply verifies which partition was removed and preserves the remaining ordered boundaries, dictionary identities and exact bounded rows."

func mariaDBRangeInteriorDropEligible(b tableedit.Baseline, layout mariaDBRangeLayout) bool {
	if b.Facts == nil || len(layout.Partitions) < 3 || !mariaDBRangeTailCanDrop(b, layout) ||
		layout.Partitions[len(layout.Partitions)-1].UpperBound == strconv.FormatInt(math.MaxInt64, 10) ||
		!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "ownedTriggerCount", Value: "0"}) {
		return false
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Identity.Value == nil || column.Identity.Value.Kind != "none" {
			return false
		}
	}
	return true
}

func mariaDBRangeInteriorDropIndex(b tableedit.Baseline, layout mariaDBRangeLayout, name string) int {
	if !mariaDBRangeInteriorDropEligible(b, layout) {
		return -1
	}
	i := slices.IndexFunc(layout.Partitions, func(p mariaDBRangePartition) bool { return p.Name == name })
	if i <= 0 || i >= len(layout.Partitions)-1 {
		return -1
	}
	return i
}

func mariaDBRangeInteriorDropPreserved(before, after tableedit.Baseline, original, observed mariaDBRangeLayout, name string) bool {
	i := mariaDBRangeInteriorDropIndex(before, original, name)
	return i >= 0 &&
		reflect.DeepEqual(slices.Delete(slices.Clone(original.Partitions), i, i+1), observed.Partitions) &&
		mariaDBRangePhysicalDefinitionPreserved(before, after, original, observed)
}

func (s *Session) observeMariaDBRangeInteriorDrop(ctx context.Context, p tableedit.PhysicalPlan, b tableedit.Baseline, layout mariaDBRangeLayout) ([]tableedit.PhysicalObject, error) {
	e, ok := p.Evidence.(mariaDBRangeTailEvidence)
	if !ok || p.Engine != "mariadb" || !p.Draft.Valid() || p.Draft.Target != b.Target || e.Baseline.Target != b.Target || p.EvidenceDigest != tableedit.Fingerprint(e) {
		return nil, tableedit.ErrStale
	}
	original, ok := mariaDBPhysicalRangeLayout(e.Baseline)
	if !ok {
		return nil, tableedit.ErrStale
	}
	selected := p.Draft.Intent.Partitions[0]
	expected := e.Physical
	if b.Fingerprint != e.Baseline.Fingerprint {
		if !mariaDBRangeInteriorDropPreserved(e.Baseline, b, original, layout, selected) {
			return nil, tableedit.ErrStale
		}
		expected = maps.Clone(expected)
		delete(expected, selected)
	}
	ids, err := s.rangeTailInspection(ctx, b, layout)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(expected, ids) {
		return nil, tableedit.ErrStale
	}
	object := mariaDBRangeTailObject(b, layout)
	object.Identity = tableedit.Fingerprint(ids)
	object.Limitations = []string{"Current catalog observation only. It does not verify which rows were removed during the original ALTER."}
	return []tableedit.PhysicalObject{object}, nil
}
