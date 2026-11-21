package mariadb

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/tableedit"
)

const mariaDBRangeTailSplitLimitation = "Split the final finite RANGE partition into two new partitions at an interior integer boundary. Apply verifies exact rows and all remaining native partition identities under the exclusive write lock."

func mariaDBRangeTailOperation(kind string) bool {
	return kind == tableedit.MariaDBRangeTailOperation || kind == tableedit.MariaDBRangeTailDropOperation ||
		kind == tableedit.MariaDBRangeTailSplitOperation || kind == tableedit.MariaDBRangeTruncateOperation ||
		kind == tableedit.MariaDBRangeInteriorDropOperation
}

func mariaDBRangeTailSplitBounds(b tableedit.Baseline, layout mariaDBRangeLayout) (int64, int64, bool) {
	if !mariaDBRangeTailCanDrop(b, layout) || len(layout.Partitions) >= mariaDBRangePartitionLimit {
		return 0, 0, false
	}
	minimum, minErr := strconv.ParseInt(layout.Partitions[len(layout.Partitions)-2].UpperBound, 10, 64)
	maximum, maxErr := strconv.ParseInt(layout.Partitions[len(layout.Partitions)-1].UpperBound, 10, 64)
	return minimum, maximum, minErr == nil && maxErr == nil && minimum < maximum && minimum+1 < maximum
}

func mariaDBRangeTailSplitPartitions(b tableedit.Baseline, layout mariaDBRangeLayout, intent tableedit.PhysicalIntent) ([2]mariaDBRangePartition, error) {
	var result [2]mariaDBRangePartition
	minimum, maximum, validBounds := mariaDBRangeTailSplitBounds(b, layout)
	if !intent.Valid() || intent.Kind != tableedit.MariaDBRangeTailSplitOperation || !validBounds {
		return result, tableedit.ErrUnsupported
	}
	tail := layout.Partitions[len(layout.Partitions)-1]
	first, second := intent.Definitions[0], intent.Definitions[1]
	cut, cutErr := strconv.ParseInt(*first.Bound.To[0].Value, 10, 64)
	if intent.Partitions[0] != tail.Name || cutErr != nil || !(minimum < cut && cut < maximum) ||
		*second.Bound.To[0].Value != tail.UpperBound || strings.EqualFold(first.Name, second.Name) ||
		slices.ContainsFunc(layout.Partitions, func(p mariaDBRangePartition) bool {
			return strings.EqualFold(p.Name, first.Name) || strings.EqualFold(p.Name, second.Name)
		}) {
		return result, errors.New("Choose the exact final finite RANGE partition, two new names and one strictly interior integer boundary. The second bound stays equal to the original tail.")
	}
	group := "default"
	return [2]mariaDBRangePartition{
		{Name: first.Name, UpperBound: *first.Bound.To[0].Value, NodeGroup: &group},
		{Name: second.Name, UpperBound: tail.UpperBound, NodeGroup: &group},
	}, nil
}

func mariaDBRangeTailRowsForSplit(source *mariaDBStructureRows, column, boundary string) ([2]*mariaDBStructureRows, error) {
	var result [2]*mariaDBStructureRows
	if source == nil {
		return result, tableedit.ErrStale
	}
	i := slices.Index(source.names, column)
	cut, err := strconv.ParseInt(boundary, 10, 64)
	if i < 0 || err != nil {
		return result, tableedit.ErrUnsupported
	}
	for index := range result {
		copy := *source
		copy.rows = map[string]int{}
		result[index] = &copy
	}
	for key, count := range source.rows {
		var fields []*string
		if err := json.Unmarshal([]byte(key), &fields); err != nil || i >= len(fields) || fields[i] == nil {
			return result, tableedit.ErrUnsupported
		}
		raw, err := hex.DecodeString(*fields[i])
		if err != nil {
			return result, tableedit.ErrUnsupported
		}
		value, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || strconv.FormatInt(value, 10) != string(raw) {
			return result, tableedit.ErrUnsupported
		}
		destination := 0
		if value >= cut {
			destination = 1
		}
		result[destination].rows[key] = count
	}
	return result, nil
}

func mariaDBRangeTailSplitPreserved(
	before, after tableedit.Baseline, old, current mariaDBRangeLayout, tail mariaDBRangePartition, children [2]mariaDBRangePartition,
	oldIDs, currentIDs map[string]mariaDBPartitionIdentity, oldRows, currentRows map[string]*mariaDBStructureRows, childRows [2]*mariaDBStructureRows,
) bool {
	prefix := old.Partitions[:len(old.Partitions)-1]
	expected := append(slices.Clone(prefix), children[:]...)
	if !reflect.DeepEqual(current.Partitions, expected) || !mariaDBRangePhysicalDefinitionPreserved(before, after, old, current) ||
		len(currentIDs) != len(oldIDs)+1 || len(currentRows) != len(oldRows)+1 || currentIDs[tail.Name].TableID != 0 {
		return false
	}
	oldID := oldIDs[tail.Name].TableID
	for i, child := range children {
		id := currentIDs[child.Name].TableID
		if id == 0 || id == oldID || !childRows[i].preserved(currentRows[child.Name]) {
			return false
		}
	}
	for _, partition := range prefix {
		if currentIDs[partition.Name] != oldIDs[partition.Name] || !oldRows[partition.Name].preserved(currentRows[partition.Name]) {
			return false
		}
	}
	return true
}
