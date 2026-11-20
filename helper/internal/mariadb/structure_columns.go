package mariadb

import (
	"errors"
	"strings"

	"dbeer/helper/internal/mysql"
	"dbeer/helper/internal/tableedit"
)

func mariaDBCheckGeneratedPrimaryKey(b tableedit.Baseline, d tableedit.Draft) error {
	generated := map[string]bool{}
	if b.Facts != nil {
		for _, column := range b.Facts.Table.Columns.Items {
			if value := column.Generated.Value; value != nil && value.Kind != "none" {
				generated[strings.ToLower(column.Ref.Name)] = true
			}
		}
	}
	for _, column := range d.Columns {
		if column.Generated != nil && column.Generated.Storage != "none" {
			generated[strings.ToLower(column.Name)] = true
		}
	}
	for _, change := range d.Changes {
		if change.RenameTo != nil && generated[strings.ToLower(change.Name)] {
			generated[strings.ToLower(*change.RenameTo)] = true
		}
	}
	for _, key := range d.Keys {
		if key.Kind != "primary" || key.Action == "drop" {
			continue
		}
		for _, name := range key.Columns {
			if generated[strings.ToLower(name)] {
				return errors.New("A MariaDB generated column cannot be part of a primary key.")
			}
		}
	}
	return nil
}

func mariaDBCheckNewGeneration(column tableedit.Column, create bool) error {
	generated := column.Generated
	if generated == nil || generated.Storage == "none" {
		return nil
	}
	if generated.Storage != "virtual" && !(create && generated.Storage == "stored") {
		return errors.New("MariaDB stored generated columns can be defined only when creating a new table in this workflow.")
	}
	if !column.Nullable {
		return errors.New("A new MariaDB generated column does not support explicit NOT NULL.")
	}
	return nil
}

func mariaDBAppendColumnSQL(table, definition string, column tableedit.Column) string {
	sql := "ALTER TABLE " + table + " ADD COLUMN " + definition
	if column.Generated != nil && column.Generated.Storage == "virtual" {
		sql += ", ALGORITHM=NOCOPY"
	}
	return sql + ";"
}

func mariaDBStructureColumn(column tableedit.Column) (string, error) {
	if column.Type.Kind == "numeric" && (column.Type.Precision > 65 || column.Type.Scale > 38) {
		return "", errors.New("MariaDB DECIMAL authoring supports at most 65 digits and scale 38.")
	}
	if column.Identity != nil && column.Identity.Kind != "none" && (column.Identity.Kind != "autoIncrement" || column.Nullable || column.Type.Kind != "integer" && column.Type.Kind != "bigint") {
		return "", errors.New("MariaDB AUTO_INCREMENT requires a reviewed non-null integer or bigint column and a supporting key.")
	}
	return mysql.ColumnDefinitionSQL(column)
}
