package mariadb

import (
	"errors"
	"strings"

	"dbeer/helper/internal/tableedit"
)

const mariaDBPartitionAppendTail = ", ALGORITHM=INSTANT, LOCK=NONE;"

func mariaDBPartitionAppendSQL(b tableedit.Baseline, d tableedit.Draft) (string, error) {
	layout, ok := retainedMariaDBRangeLayout(b)
	if !ok || b.Target.Create || !b.Advanced.Permits("addColumn") ||
		(!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES")) ||
		len(d.Columns) != 1 || len(d.Changes)+len(d.Keys)+len(d.Indexes) != 0 || d.RenameTable != nil ||
		d.NeedsAuthoringV4() || d.NeedsAuthoringV5() {
		return "", errors.New("Append requires one supported plain nullable INT column on a fully observed signed-integer RANGE partitioned InnoDB table.")
	}
	c := d.Columns[0]
	if c.Type != (tableedit.DataType{Kind: "integer"}) || !c.Nullable || c.Default.Kind != "none" || c.Generated != nil || c.Identity != nil {
		return "", tableedit.ErrUnsupported
	}
	for _, old := range b.Columns {
		if strings.EqualFold(old.Name, c.Name) {
			return "", tableedit.ErrInvalid
		}
	}
	if len(b.Columns) >= tableedit.MaxColumns || len(layout.Partitions) == 0 {
		return "", tableedit.ErrUnsupported
	}
	if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !ok {
		return "", tableedit.ErrUnsupported
	}
	definition, err := mariaDBStructureColumn(c)
	if err != nil {
		return "", err
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table) +
		" ADD COLUMN " + definition + mariaDBPartitionAppendTail, nil
}

func (s *Session) captureMariaDBPartitionRows(b tableedit.Baseline) (map[string]*mariaDBStructureRows, error) {
	layout, ok := retainedMariaDBRangeLayout(b)
	if !ok {
		return nil, tableedit.ErrUnsupported
	}
	retained := map[string]*mariaDBStructureRows{}
	for _, partition := range layout.Partitions {
		rows, err := s.captureMariaDBStructureRowsForPartition(b, partition.Name, 8192, 2<<20)
		if err != nil {
			return nil, err
		}
		retained[partition.Name] = rows
	}
	return retained, nil
}
