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
		"CREATE TABLE `layout_hash` (`id` BIGINT PRIMARY KEY, `payload` VARBINARY(12), KEY `kept` (`payload`)) ENGINE=InnoDB",
		"INSERT INTO `layout_hash` VALUES (-9223372036854775808,X'00FF'),(-1,X''),(0,NULL),(1,X'FF00'),(9223372036854775807,X'0020')",
		"ALTER TABLE `layout_hash` ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY HASH (`id`) PARTITIONS 2",
		"ALTER TABLE `layout_hash` ADD PARTITION PARTITIONS 2",
		"CREATE TABLE `layout_key` (`id` BIGINT PRIMARY KEY, `payload` VARBINARY(12), KEY `kept` (`payload`)) ENGINE=InnoDB",
		"INSERT INTO `layout_key` VALUES (-9223372036854775808,X'00FF'),(-1,X''),(0,NULL),(1,X'FF00'),(9223372036854775807,X'0020')",
		"ALTER TABLE `layout_key` ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY KEY (`id`) PARTITIONS 3",
		"ALTER TABLE `layout_key` ADD PARTITION PARTITIONS 1",
		"ALTER TABLE `layout_key` COALESCE PARTITION 2",
		"CREATE TABLE `layout_list` (`id` BIGINT PRIMARY KEY, `amount` DECIMAL(65,38), `payload` VARBINARY(12)) ENGINE=InnoDB",
		"INSERT INTO `layout_list` VALUES (-9223372036854775808,0.12345678901234567890123456789012345678,X'FE00'),(0,-0.12345678901234567890123456789012345678,X''),(5,NULL,NULL),(9223372036854775807,0,X'00FF')",
		"ALTER TABLE `layout_list` ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST (`id`) (PARTITION `p_low` VALUES IN (-9223372036854775808,0), PARTITION `p_high` VALUES IN (5,9223372036854775807))",
		"ALTER TABLE `layout_list` ADD PARTITION (PARTITION `p_more` VALUES IN (11,12))",
		"SET SESSION time_zone='+00:00'",
		"CREATE TABLE `layout_history` (`id` INT PRIMARY KEY, `payload` VARBINARY(12)) ENGINE=InnoDB WITH SYSTEM VERSIONING",
		"SET timestamp=1700000000.123456",
		"INSERT INTO `layout_history` (`id`,`payload`) VALUES (1,X'0000FF'),(2,X'')",
		"SET timestamp=1700000010.234567",
		"UPDATE `layout_history` SET `payload`=NULL WHERE `id`=1",
		"SET timestamp=1700000020.345678",
		"DELETE FROM `layout_history` WHERE `id`=2",
		"SET timestamp=DEFAULT",
		"SET SESSION system_versioning_alter_history=KEEP",
		"ALTER TABLE `layout_history` ADD COLUMN `added` INT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE",
		"SET SESSION system_versioning_alter_history=DEFAULT",
	} {
		run(sql)
	}
	const drop = "DROP TABLE IF EXISTS `layout_range`,`layout_aria`,`layout_myisam`,`layout_stored`,`layout_hash`,`layout_key`,`layout_list`,`layout_history`"
	defer run(drop)
	queries := map[string]string{
		"range-definition":   "SHOW CREATE TABLE `layout_range`",
		"range-layout":       "SELECT PARTITION_NAME, PARTITION_DESCRIPTION, PARTITION_ORDINAL_POSITION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='layout_range' ORDER BY PARTITION_ORDINAL_POSITION",
		"range-rows":         "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload),added FROM `layout_range` ORDER BY id",
		"range-tail":         "SELECT COUNT(*) FROM `layout_range` PARTITION (p_tail)",
		"aria-definition":    "SHOW CREATE TABLE `layout_aria`",
		"aria-rows":          "SELECT id,CAST(exact AS CHAR),added FROM `layout_aria` ORDER BY id",
		"myisam-definition":  "SHOW CREATE TABLE `layout_myisam`",
		"myisam-rows":        "SELECT id,CAST(exact AS CHAR),added FROM `layout_myisam` ORDER BY id",
		"stored-definition":  "SHOW CREATE TABLE `layout_stored`",
		"stored-rows":        "SELECT id,CAST(n AS CHAR),HEX(b),label,HEX(ST_AsWKB(location)),CAST(computed AS CHAR) FROM `layout_stored` ORDER BY id",
		"stored-fulltext":    "SELECT id FROM `layout_stored` WHERE MATCH (`label`) AGAINST ('canvas' IN BOOLEAN MODE)",
		"hash-definition":    "SHOW CREATE TABLE `layout_hash`",
		"hash-layout":        "SELECT PARTITION_NAME, PARTITION_EXPRESSION, PARTITION_ORDINAL_POSITION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='layout_hash' ORDER BY PARTITION_ORDINAL_POSITION",
		"hash-even":          "SELECT CAST(id AS CHAR),HEX(payload) FROM `layout_hash` PARTITION (p0) ORDER BY id",
		"hash-odd":           "SELECT CAST(id AS CHAR),HEX(payload) FROM `layout_hash` PARTITION (p1,p3) ORDER BY id",
		"key-definition":     "SHOW CREATE TABLE `layout_key`",
		"key-layout":         "SELECT PARTITION_NAME, PARTITION_METHOD, PARTITION_EXPRESSION, PARTITION_ORDINAL_POSITION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='layout_key' ORDER BY PARTITION_ORDINAL_POSITION",
		"key-first":          "SELECT CAST(id AS CHAR),HEX(payload) FROM `layout_key` PARTITION (p0) ORDER BY id",
		"key-second":         "SELECT CAST(id AS CHAR),HEX(payload) FROM `layout_key` PARTITION (p1) ORDER BY id",
		"list-definition":    "SHOW CREATE TABLE `layout_list`",
		"list-layout":        "SELECT PARTITION_NAME, PARTITION_DESCRIPTION, PARTITION_ORDINAL_POSITION FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='layout_list' ORDER BY PARTITION_ORDINAL_POSITION",
		"list-low":           "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload) FROM `layout_list` PARTITION (p_low) ORDER BY id",
		"list-high":          "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload) FROM `layout_list` PARTITION (p_high) ORDER BY id",
		"list-appended":      "SELECT COUNT(*) FROM `layout_list` PARTITION (p_more)",
		"history-definition": "SHOW CREATE TABLE `layout_history`",
		"history-rows":       "SELECT id,HEX(payload),CAST(row_start AS CHAR),CAST(row_end AS CHAR),added FROM `layout_history` FOR SYSTEM_TIME ALL ORDER BY id,row_start,row_end",
	}
	capture := func() map[string][][]*string {
		result := make(map[string][][]*string, len(queries))
		for name, sql := range queries {
			result[name] = mariaDBToolRun(t, owner, sql).Rows
		}
		return result
	}
	before := capture()
	if len(before["history-rows"]) != 3 || len(before["hash-even"]) != 2 || len(before["hash-odd"]) != 3 ||
		len(before["key-first"])+len(before["key-second"]) != 5 ||
		len(before["list-low"]) != 2 || len(before["list-high"]) != 2 {
		t.Fatal("native fixture lost expected history or exact per-group rows before dump")
	}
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
	run("INSERT INTO `layout_list` VALUES (11,0,X'0200')")
	appended := mariaDBToolRun(t, owner, "SELECT CAST(id AS CHAR),HEX(payload) FROM `layout_list` PARTITION (p_more)").Rows
	if len(appended) != 1 || len(appended[0]) != 2 || appended[0][0] == nil || *appended[0][0] != "11" || appended[0][1] == nil || *appended[0][1] != "0200" {
		t.Fatal("restored LIST partition did not route the new exact value")
	}
}
