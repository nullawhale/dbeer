package mariadb

import (
	"encoding/json"
	"strconv"
	"strings"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

const mariaDBRangeLayoutFact = "mariaDBRangeLayout"
const mariaDBRangePartitionLimit = 16

type mariaDBRangePartition struct {
	Name, UpperBound, Comment string
	Tablespace, NodeGroup     *string
}

type mariaDBRangeLayout struct {
	Column     string
	Partitions []mariaDBRangePartition
}

func (s *Session) readMariaDBRangeLayout(b tableedit.Baseline, count uint64) (mariaDBRangeLayout, error) {
	if count == 0 || count > mariaDBRangePartitionLimit || b.Facts == nil || !b.Facts.Proof ||
		!b.Facts.Table.Columns.Complete || !b.Facts.Table.Constraints.Complete || !b.Facts.Table.Indexes.Complete {
		return mariaDBRangeLayout{}, nil
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !MariaDBEditableKind(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" {
			return mariaDBRangeLayout{}, nil
		}
	}
	r, err := s.work.client.Execute(`SELECT PARTITION_NAME,PARTITION_ORDINAL_POSITION,PARTITION_METHOD,PARTITION_EXPRESSION,PARTITION_DESCRIPTION,
SUBPARTITION_NAME,SUBPARTITION_METHOD,TABLESPACE_NAME,NODEGROUP,PARTITION_COMMENT
FROM information_schema.PARTITIONS WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ? AND PARTITION_NAME IS NOT NULL
ORDER BY PARTITION_ORDINAL_POSITION LIMIT 17`, b.Target.Schema, b.Target.Table)
	if err != nil {
		return mariaDBRangeLayout{}, err
	}
	defer r.Close()
	if r.RowNumber() != int(count) || r.ColumnNumber() != 10 {
		return mariaDBRangeLayout{}, tableedit.ErrStale
	}
	rows := make([][]*string, r.RowNumber())
	for i := range rows {
		rows[i] = make([]*string, r.ColumnNumber())
		for j := range rows[i] {
			if r.Values[i][j].Type == wire.FieldValueTypeNull {
				continue
			}
			raw, err := r.GetString(i, j)
			if err != nil {
				return mariaDBRangeLayout{}, err
			}
			value := strings.Clone(raw)
			rows[i][j] = &value
		}
	}
	return mariaDBRangeLayoutForRows(b, rows), nil
}

func mariaDBRangeLayoutForRows(b tableedit.Baseline, rows [][]*string) mariaDBRangeLayout {
	if b.Facts == nil || len(rows) == 0 || len(rows) > mariaDBRangePartitionLimit || len(rows[0]) != 10 {
		return mariaDBRangeLayout{}
	}
	expr := rowText(rows[0], 3)
	layout := mariaDBRangeLayout{}
	for _, column := range b.Facts.Table.Columns.Items {
		name := column.Ref.Name
		if expr != name && expr != QuoteIdentifier(name) {
			continue
		}
		if column.Type.Value == nil {
			return mariaDBRangeLayout{}
		}
		t := column.Type.Value
		switch t.Ref.Name {
		case "tinyint", "smallint", "mediumint", "int", "bigint":
		default:
			return mariaDBRangeLayout{}
		}
		if t.Modifiers.Value == nil || t.Modifiers.Value.Unsigned {
			return mariaDBRangeLayout{}
		}
		layout.Column = name
		break
	}
	if layout.Column == "" {
		return mariaDBRangeLayout{}
	}
	names := map[string]bool{}
	var previous int64
	for i, row := range rows {
		if len(row) != 10 || rowText(row, 1) != strconv.Itoa(i+1) || rowText(row, 2) != "RANGE" ||
			rowText(row, 3) != expr || row[5] != nil || row[6] != nil || row[9] == nil {
			return mariaDBRangeLayout{}
		}
		name, bound := rowText(row, 0), rowText(row, 4)
		if !mariaDBNameValid(name) || names[name] {
			return mariaDBRangeLayout{}
		}
		names[name] = true
		if bound == "MAXVALUE" {
			if i != len(rows)-1 {
				return mariaDBRangeLayout{}
			}
		} else {
			n, err := strconv.ParseInt(bound, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != bound || i > 0 && n <= previous {
				return mariaDBRangeLayout{}
			}
			previous = n
		}
		layout.Partitions = append(layout.Partitions, mariaDBRangePartition{Name: name, UpperBound: bound, Comment: *row[9],
			Tablespace: row[7], NodeGroup: row[8]})
	}
	return layout
}

func retainedMariaDBRangeLayout(b tableedit.Baseline) (mariaDBRangeLayout, bool) {
	var layout mariaDBRangeLayout
	if b.Advanced == nil || len(b.Advanced.Kinds) != 1 || b.Advanced.Kinds[0] != "mariaDBPartitions" ||
		b.Facts == nil || b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" {
		return layout, false
	}
	for _, fact := range b.Facts.EngineContext {
		if fact.Name == mariaDBRangeLayoutFact && json.Unmarshal([]byte(fact.Value), &layout) == nil {
			return layout, layout.Column != "" && len(layout.Partitions) > 0 && len(layout.Partitions) <= mariaDBRangePartitionLimit
		}
	}
	return layout, false
}
