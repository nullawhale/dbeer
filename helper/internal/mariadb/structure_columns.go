package mariadb

import (
	"errors"

	"dbeer/helper/internal/mysql"
	"dbeer/helper/internal/tableedit"
)

func mariaDBCheckNewGeneration(column tableedit.Column) error {
	generated := column.Generated
	if generated == nil || generated.Storage == "none" {
		return nil
	}
	if generated.Storage != "virtual" {
		return errors.New("MariaDB stored generated-column authoring is deferred; use separately reviewed native SQL.")
	}
	if !column.Nullable {
		return errors.New("A new MariaDB virtual generated column does not support explicit NOT NULL.")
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
