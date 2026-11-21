package dbtools

import (
	"path/filepath"
	"reflect"
	"testing"

	"dbeer/helper/internal/mariadb"
)

func TestMariaDBExtendedLayoutNativeRestoreLive(t *testing.T) {
	connection, bin, owner := mariaDBToolFixture(t)
	manager, err := New(mariadb.Open, Options{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	run := func(sql string) { mariaDBToolRun(t, owner, sql) }
	// The official fixture creates a disposable database. Nontransactional data
	// is quiescent for the entire dump since no other fixture writer uses it.
	for _, sql := range []string{
		"CREATE TABLE `layout_range` (`id` BIGINT NOT NULL, `amount` DECIMAL(65,38), `payload` VARBINARY(12), KEY `kept` (`amount`)) ENGINE=InnoDB PARTITION BY RANGE (`id`) (PARTITION `p0` VALUES LESS THAN (0), PARTITION `p1` VALUES LESS THAN (20))",
		"INSERT INTO `layout_range` VALUES (-9223372036854775808,0.12345678901234567890123456789012345678,X'0000FF'),(5,NULL,''),(5,NULL,''),(7,-0.12345678901234567890123456789012345678,NULL)",
		"ALTER TABLE `layout_range` ADD COLUMN `added` INT NULL, ALGORITHM=INSTANT, LOCK=NONE",
		"ALTER TABLE `layout_range` ADD PARTITION (PARTITION `p_tail` VALUES LESS THAN (50))",
		"CREATE TABLE `layout_aria` (`id` INT NOT NULL, `exact` BIGINT NULL) ENGINE=Aria PAGE_CHECKSUM=1 ROW_FORMAT=PAGE TRANSACTIONAL=1",
		"INSERT INTO `layout_aria` VALUES (-2147483648,9223372036854775807),(-2147483648,9223372036854775807),(0,NULL)",
		"ALTER TABLE `layout_aria` ADD COLUMN `added` INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE",
		"CREATE TABLE `layout_myisam` (`id` INT NOT NULL, `exact` BIGINT NULL) ENGINE=MyISAM ROW_FORMAT=FIXED",
		"INSERT INTO `layout_myisam` VALUES (2147483647,-9223372036854775808),(0,NULL)",
		"ALTER TABLE `layout_myisam` ADD COLUMN `added` INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE",
		"CREATE TABLE `layout_stored` (`id` INT NOT NULL PRIMARY KEY, `n` BIGINT NULL, `b` VARBINARY(8), `label` VARCHAR(40), `location` POINT NOT NULL) ENGINE=InnoDB",
		"INSERT INTO `layout_stored` VALUES (1,9007199254740993,X'00FF','canvas',POINT(1,2)),(2,NULL,'','',POINT(4,5)),(3,-7,NULL,NULL,POINT(-1,-2))",
		"ALTER TABLE `layout_stored` ADD COLUMN `computed` BIGINT GENERATED ALWAYS AS ((`id` * 2) + `n`) STORED, ALGORITHM=COPY, LOCK=EXCLUSIVE",
		"ALTER TABLE `layout_stored` ADD FULLTEXT INDEX `search_label` (`label`), ADD SPATIAL INDEX `search_location` (`location`)",
	} {
		run(sql)
	}
	const drop = "DROP TABLE IF EXISTS `layout_range`,`layout_aria`,`layout_myisam`,`layout_stored`"
	defer run(drop)
	queries := map[string]string{
		"range-definition":  "SHOW CREATE TABLE `layout_range`",
		"range-layout":      "SELECT PARTITION_NAME, PARTITION_DESCRIPTION, PARTITION_ORDINAL_POSITION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='layout_range' ORDER BY PARTITION_ORDINAL_POSITION",
		"range-rows":        "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload),added FROM `layout_range` ORDER BY id",
		"range-tail":        "SELECT COUNT(*) FROM `layout_range` PARTITION (p_tail)",
		"aria-definition":   "SHOW CREATE TABLE `layout_aria`",
		"aria-rows":         "SELECT id,CAST(exact AS CHAR),added FROM `layout_aria` ORDER BY id",
		"myisam-definition": "SHOW CREATE TABLE `layout_myisam`",
		"myisam-rows":       "SELECT id,CAST(exact AS CHAR),added FROM `layout_myisam` ORDER BY id",
		"stored-definition": "SHOW CREATE TABLE `layout_stored`",
		"stored-rows":       "SELECT id,CAST(n AS CHAR),HEX(b),label,HEX(ST_AsWKB(location)),CAST(computed AS CHAR) FROM `layout_stored` ORDER BY id",
		"stored-fulltext":   "SELECT id FROM `layout_stored` WHERE MATCH (`label`) AGAINST ('canvas' IN BOOLEAN MODE)",
	}
	capture := func() map[string][][]*string {
		result := make(map[string][][]*string, len(queries))
		for name, sql := range queries {
			result[name] = mariaDBToolRun(t, owner, sql).Rows
		}
		return result
	}
	before := capture()
	backup := filepath.Join(t.TempDir(), "native-layout.sql")
	dump := await(t, manager, start(t, manager, mariaDBToolPreview(t, manager, connection, bin, "dump", backup)))
	if dump.State != "completed" || !dump.OutputPublished {
		t.Fatalf("native dump failed with state %s", dump.State)
	}
	mariaDBToolCloseJob(manager, dump)
	run(drop)
	restore := await(t, manager, start(t, manager, mariaDBToolPreview(t, manager, connection, bin, "restore", backup)))
	if restore.State != "completed" {
		t.Fatalf("native restore failed with state %s", restore.State)
	}
	mariaDBToolCloseJob(manager, restore)
	after := capture()
	for name, expected := range before {
		if !reflect.DeepEqual(expected, after[name]) {
			t.Errorf("native restore changed %s", name)
		}
	}

	run("UPDATE `layout_stored` SET `n`=9 WHERE id=3")
	computed := mariaDBToolRun(t, owner, "SELECT CAST(computed AS CHAR) FROM `layout_stored` WHERE id=3").Rows
	if len(computed) != 1 || computed[0][0] == nil || *computed[0][0] != "15" {
		t.Fatal("restored STORED expression did not recompute on a subsequent write")
	}
}
