// Build with scripts/duckdb-go.sh to use the same DuckDB as the app helper.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/duckdb/duckdb-go/v2"
)

const syncTable = `CREATE TABLE items(stamp TIMESTAMP_NS, part UHUGEINT, note VARCHAR, raw BLOB, PRIMARY KEY(part, stamp));
	INSERT INTO items VALUES ('2024-02-29 12:00:00', 0, NULL, NULL); `

func pagedCatalogFixture() string {
	columns := make([]string, 1005)
	for i := range columns {
		columns[i] = fmt.Sprintf("c%04d INTEGER", len(columns)-1-i)
	}
	columns[199], columns[200] = `"é" VARCHAR DEFAULT 'NULL'`, `"é" VARCHAR`
	return "CREATE TABLE wide(" + strings.Join(columns, ",") + `);
		CREATE VIEW visible_view AS SELECT * FROM wide;
		CREATE UNIQUE INDEX idx_a ON wide(c1004);
		CREATE INDEX idx_b ON wide(c1003, c1002);
		COMMENT ON INDEX idx_b IS 'NULL';
		CREATE SCHEMA another;
		CREATE VIEW another.visible_view AS SELECT 1 AS single_value;`
}

var fixtures = []struct{ name, ddl string }{
	{"paged_catalog", pagedCatalogFixture()},
	{"raw_explain", `CREATE TABLE witness AS SELECT 'seed' AS label FROM system.main.range(250);`},
	{"enum_values", `
		CREATE TYPE exact_labels AS ENUM (
			SELECT * FROM (VALUES ('a' || chr(0) || 'b'), (''), ('a'), ('hé' || chr(0) || chr(92) || 'x41')) v
		);
		CREATE TABLE items(id BIGINT PRIMARY KEY, label exact_labels);
		INSERT INTO items VALUES (1,NULL),(2,''),(3,'a'),(4,'a' || chr(0) || 'b'),(5,'hé' || chr(0) || chr(92) || 'x41');`},
	{"sync_source", syncTable + `INSERT INTO items VALUES
		('2024-02-29 12:00:00.123456789', 1, 'NULL', from_hex('00ff')),
		('2024-02-29 12:00:00.000000001', '340282366920938463463374607431768211455', '', from_hex(''));`},
	{"sync_target", syncTable + `INSERT INTO items VALUES
		('2024-02-29 12:00:00.123456789', 1, NULL, NULL), ('2024-02-29 12:00:00.000000001', 2, 'extra', NULL);`},
	{"profile_repr", `CREATE TABLE sample_repr(id INTEGER PRIMARY KEY,f FLOAT,d DOUBLE,b BIT,span INTERVAL,
    clock TIMETZ,instant TIMESTAMPTZ,nanos TIMESTAMPTZ_NS);
INSERT INTO sample_repr VALUES
    (1,'-0'::FLOAT,'-0'::DOUBLE,'00101',INTERVAL '1 month -2 days 3 microseconds',TIMETZ '12:34:56.123456+05:45:39',
        TIMESTAMPTZ '2024-02-29 12:34:56.123456+05:30',TIMESTAMPTZ_NS '1970-01-01 05:44:59.999999999+05:45'),
    (2,0,0,'101',INTERVAL '28 days 3 microseconds',TIMETZ '24:00:00+00',TIMESTAMPTZ 'infinity', TIMESTAMPTZ_NS '-infinity'),
    (3,NULL,NULL,NULL,NULL,NULL,NULL,NULL);`},
	{"tuning_trial", `
        CREATE TABLE sample(id BIGINT PRIMARY KEY, label VARCHAR, lookup_key INTEGER);
        INSERT INTO sample SELECT i,'row-'||i,i*5 FROM system.main.range(800) t(i);
        CREATE INDEX label_lookup ON sample(label);`},
	{"tuning", `
		CREATE TABLE sample(id BIGINT,shard INTEGER,label VARCHAR,amount DECIMAL(38,9),
			payload BLOB,active BOOLEAN,lookup_key INTEGER,PRIMARY KEY(shard,id));
		INSERT INTO sample SELECT i,i%10,'entry-'||i,i+0.125,encode('entry-'||i),i%2=1,i*5
			FROM system.main.range(20000) t(i);
		CREATE INDEX by_lookup ON sample(shard,active);`},
	{"append", `
		CREATE TABLE ledger(id INTEGER PRIMARY KEY, amount DECIMAL(38,9) NOT NULL, payload BLOB, note VARCHAR, active BOOLEAN);
		INSERT INTO ledger VALUES (1, 1.25, from_hex('01'), 'original', true);`},
	{"writes", `
		CREATE TABLE managed_rows(id BIGINT PRIMARY KEY, value BIGINT);
		INSERT INTO managed_rows VALUES (1,7),(2,NULL);`},
	{"JOIN FIXTURE", `
		CREATE SCHEMA "JOIN FIXTURE";
		CREATE TABLE "JOIN FIXTURE"."JOIN FIXTURE"."Parent ""Keys"("Key ""A" BIGINT NOT NULL, "Key B" INTEGER NOT NULL,
			PRIMARY KEY("Key B","Key ""A"));
		CREATE TABLE "JOIN FIXTURE"."JOIN FIXTURE"."Child ""Keys"("Link A" BIGINT, "Link ""B" INTEGER, note VARCHAR,
			FOREIGN KEY("Link ""B","Link A") REFERENCES "Parent ""Keys"("Key B","Key ""A"));
		INSERT INTO "JOIN FIXTURE"."JOIN FIXTURE"."Parent ""Keys" VALUES (1,7),(2,7),(-9223372036854775808,8);
		INSERT INTO "JOIN FIXTURE"."JOIN FIXTURE"."Child ""Keys" VALUES (2,7,'right'),(-9223372036854775808,8,'other'),(NULL,7,'partial');`},
	{"multiple_keys", `
		CREATE TABLE parent(id BIGINT PRIMARY KEY);
		CREATE TABLE other(id INTEGER PRIMARY KEY, label VARCHAR, group_id INTEGER, UNIQUE(group_id, label));
		CREATE TABLE items(id INTEGER PRIMARY KEY, parent_id BIGINT, code VARCHAR, group_id INTEGER,
			FOREIGN KEY(parent_id) REFERENCES parent(id), UNIQUE(code, id),
			FOREIGN KEY(group_id, code) REFERENCES other(group_id, label));
		INSERT INTO parent VALUES (9),(10);
		INSERT INTO other VALUES (1,'one',6),(2,'two',7);
		INSERT INTO items VALUES (1,9,'one',6),(2,10,'two',7),(3,NULL,NULL,NULL);`},
	{"annotations", `CREATE TABLE annotations (
 id INTEGER PRIMARY KEY, label VARCHAR DEFAULT 'item',
 title VARCHAR GENERATED ALWAYS AS (upper(label)) VIRTUAL,
 qty INTEGER NOT NULL DEFAULT 3,
 total INTEGER GENERATED ALWAYS AS ((qty * 2)) VIRTUAL,
 amount DECIMAL(20,3) DEFAULT 1.250);
COMMENT ON TABLE annotations IS 'Owner''s table; SELECT text';
COMMENT ON COLUMN annotations.label IS 'A''s title';
COMMENT ON COLUMN annotations.total IS 'Derived';
CREATE INDEX note_qty ON annotations USING ART (qty,label);
CREATE UNIQUE INDEX normalized ON annotations USING ART ((system.main.lower("label")));
INSERT INTO annotations(id,label,qty) VALUES (1,'A',4),(2,'b',8);`},
	{"defined_rows", `
        CREATE TABLE related_parent(ext UBIGINT, tenant VARCHAR, label VARCHAR, PRIMARY KEY(tenant,ext));
		CREATE TABLE related_options(code INTEGER PRIMARY KEY);
		INSERT INTO related_parent VALUES (7,'blue','Alpha'),(18446744073709551615,'blue','Beta'),(7,'green','Gamma');
		INSERT INTO related_options VALUES (5),(8);
		CREATE TABLE related_rows(id INTEGER PRIMARY KEY, tenant VARCHAR, parent_id UBIGINT,
			choice INTEGER REFERENCES related_options(code), note VARCHAR DEFAULT '',
			display_name VARCHAR GENERATED ALWAYS AS (upper(note)) VIRTUAL, qty INTEGER NOT NULL DEFAULT 3,
			total INTEGER GENERATED ALWAYS AS ((qty * 2)) VIRTUAL, FOREIGN KEY(tenant,parent_id) REFERENCES related_parent(tenant,ext),
			UNIQUE(tenant,qty));
		CREATE INDEX by_note ON related_rows(note);
        INSERT INTO related_rows(id,tenant,parent_id,choice) VALUES (1,'blue',7,5);`},
	{"reconstruction_views", `
        CREATE TABLE composite_rows(code VARCHAR, qty INTEGER, shard INTEGER, PRIMARY KEY(shard,code));
        INSERT INTO composite_rows VALUES ('same',11,1),('same',22,2);
        CREATE VIEW bucket_ids AS SELECT code AS bucket, shard FROM main.composite_rows;
        COMMENT ON VIEW bucket_ids IS 'Stable projection';`},
	{"composite", `
		CREATE TABLE composite_rows(code VARCHAR, qty INTEGER, shard INTEGER, PRIMARY KEY(shard,code));
		INSERT INTO composite_rows VALUES ('same',11,1),('same',22,2);
		CREATE TABLE key_only(digest BLOB PRIMARY KEY);
		INSERT INTO key_only VALUES (from_hex('01'));`},
	{"duplicates", `
		CREATE TABLE witness(id BIGINT PRIMARY KEY, payload BIGINT NOT NULL);
		INSERT INTO witness VALUES (-9223372036854775808,7),(2,7),(9223372036854775807,-9);`},
	{"distinct_values", `
		CREATE TABLE witness(id BIGINT PRIMARY KEY, payload BIGINT NOT NULL);
		INSERT INTO witness VALUES (-9223372036854775808,7),(2,8),(9223372036854775807,-9);`},
	{"table_actions", `CREATE TABLE action_items (
 id BIGINT PRIMARY KEY, label VARCHAR DEFAULT 'item',
 title VARCHAR GENERATED ALWAYS AS (upper(label)) VIRTUAL,
 amount DECIMAL(20,3) DEFAULT 1.250, UNIQUE(label));
COMMENT ON TABLE action_items IS 'Reviewed objects';
COMMENT ON COLUMN action_items.label IS 'Display name';
INSERT INTO action_items(id,label,amount) VALUES (1,'A',34.125),(2,NULL,NULL);
CREATE TABLE action_queue(id INTEGER, label VARCHAR);
CREATE INDEX queue_label ON action_queue USING ART ((system.main.lower(label)));
INSERT INTO action_queue VALUES(1,'A'),(2,'A'),(2,'A');`},
	{"ordered_art", `
		CREATE TABLE ordered_items(id BIGINT,shard INTEGER,"part""no" VARCHAR,amount DECIMAL(38,9),
			payload BLOB,active BOOLEAN,PRIMARY KEY(shard,id));
		INSERT INTO ordered_items VALUES
			(1,1,'alpha',1.25,from_hex('00ff'),true),
			(2,1,'alpha',1.75,from_hex(''),true),
			(1,2,NULL,1.25,NULL,false),
			(2,2,NULL,1.25,NULL,NULL);
		CREATE INDEX by_blob ON ordered_items(payload,active);
		CREATE INDEX z_last ON ordered_items(shard);`},
	{"plan_source", `
		CREATE TABLE zparent(id BIGINT, category INTEGER NOT NULL, label VARCHAR, PRIMARY KEY(category,id), UNIQUE(label));
		CREATE TABLE achild(id BIGINT, category INTEGER, amount DECIMAL(38,4),
			FOREIGN KEY(category,id) REFERENCES zparent(category,id));
		CREATE TABLE unkeyed(item UUID NOT NULL, acquired_at TIMESTAMP_NS, size_value UBIGINT);`},
	{"plan_target", `CREATE TABLE occupied(id INTEGER);`},
	{"indexes", `
		CREATE TABLE main."Table""Name" (First BIGINT PRIMARY KEY, "Second,order" BIGINT, "Pay""load" BLOB, "x'y" VARCHAR);
		CREATE UNIQUE INDEX "By""Value" ON main."Table""Name" USING ART ("Second,order", first);
		COMMENT ON INDEX "By""Value" IS 'ordered ''entries''';
		CREATE INDEX by_binary ON main."Table""Name" ("Pay""load");
		CREATE INDEX by_quote ON main."Table""Name" ("x'y");`},
	{"exact_browse", `
		CREATE TABLE exact_rows(id UBIGINT PRIMARY KEY, large_value UHUGEINT, stamp TIMESTAMP_NS, enabled BOOLEAN);
		INSERT INTO exact_rows SELECT i, CASE WHEN i%2=0 THEN '340282366920938463463374607431768211455'::UHUGEINT END,
			CASE WHEN i%3=0 THEN '2024-02-29 12:00:00.000000001'::TIMESTAMP_NS ELSE '2024-02-29 12:00:00.000000002'::TIMESTAMP_NS END,
			CASE WHEN i%3=0 THEN true WHEN i%3=1 THEN false END FROM system.main.range(405) t(i);`},
	{"working_copy", `
		CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR);
		INSERT INTO witness SELECT i,'seed' FROM system.main.range(1,251) t(i);`},
	{"link_source", `
		CREATE TABLE source_rows(row_id BIGINT PRIMARY KEY, ref BIGINT, amount DECIMAL(38,9));
		INSERT INTO source_rows VALUES (1,7,12345678901234567890123456789.012345600),
			(2,NULL,12345678901234567890123456789.012345600);
		CREATE TABLE target_rows(id BIGINT, total DECIMAL(38,9), note VARCHAR, PRIMARY KEY(id,total));
		INSERT INTO target_rows VALUES (7,12345678901234567890123456789.012345600,'same profile');`},
	{"link_target", `
		CREATE TABLE target_rows(id BIGINT, total DECIMAL(38,9), note VARCHAR, PRIMARY KEY(id,total));
		INSERT INTO target_rows VALUES (7,12345678901234567890123456789.012345600,'linked profile'),
			(7,12345678901234567890123456789.012345601,'neighbor'),(8,12345678901234567890123456789.012345600,'other');`},
	{"relations_read", `
		CREATE TABLE parents(born DATE, region UTINYINT, UNIQUE(region,born));
		CREATE TABLE children(id INTEGER PRIMARY KEY, ref_day DATE, ref_region UTINYINT, payload VARCHAR,
			FOREIGN KEY(ref_region,ref_day) REFERENCES parents(region,born));
		INSERT INTO parents VALUES ('2024-02-29',1),('2024-02-29',2),(NULL,1);
		INSERT INTO children VALUES (10,'2024-02-29',1,'left'),(11,'2024-02-29',2,'right'),(12,NULL,1,'missing');
		CREATE VIEW child_view AS SELECT id, ref_day, ref_region, payload FROM children;`},
	{"predicates", `
		CREATE TABLE compound(payload VARCHAR, id DATE, PRIMARY KEY(id,payload));
		INSERT INTO compound VALUES ('only','2024-02-29'),('left','2024-03-01'),('right','2024-03-01');
		CREATE VIEW calendar AS SELECT id FROM compound;
		CREATE TABLE flags(payload VARCHAR, id BOOLEAN PRIMARY KEY);
		INSERT INTO flags VALUES ('on',true),('off',false);
		CREATE TABLE clock_keys(payload VARCHAR, id TIMESTAMP_NS PRIMARY KEY);
		INSERT INTO clock_keys VALUES ('before','1969-12-31 23:59:59.999999999'),('after','1970-01-01 00:00:00.000000001');
		CREATE TABLE days(payload VARCHAR, id DATE PRIMARY KEY);
		INSERT INTO days VALUES ('leap','2024-02-29'),('next','2024-03-01');
		CREATE TABLE clocks(payload VARCHAR, id TIME PRIMARY KEY);
		INSERT INTO clocks VALUES ('fraction','12:34:56.123400');
		CREATE TABLE wide(payload VARCHAR, id UHUGEINT PRIMARY KEY);
		INSERT INTO wide VALUES ('last','340282366920938463463374607431768211455'),('near','340282366920938463463374607431768211454');
		CREATE TABLE amounts(id DECIMAL(38,9));
		INSERT INTO amounts VALUES (-3.500000001),(-3.50),(1.25),(1.250000001),(NULL);
		CREATE TABLE labels(id VARCHAR COLLATE NOCASE);
		INSERT INTO labels VALUES ('a_%'),('a_%z'),('A_%'),('a_&'),('za_%'),(NULL);
		CREATE TABLE many(id UINTEGER, enabled BOOLEAN);
		INSERT INTO many SELECT i, CASE WHEN i = 250 THEN NULL ELSE true END FROM range(251) AS t(i);`},
	{"search", `
		CREATE TABLE decimal_keys(payload VARCHAR, id DECIMAL(38,9) PRIMARY KEY);
		INSERT INTO decimal_keys VALUES ('exact',12345678901234567890123456789.012345600),('near',12345678901234567890123456789.012345601);
		CREATE TABLE binary_keys(payload VARCHAR, id BLOB PRIMARY KEY);
		INSERT INTO binary_keys VALUES ('exact',from_hex('00ff')),('empty',from_hex(''));
		CREATE TABLE text_keys(payload VARCHAR, id VARCHAR PRIMARY KEY);
		INSERT INTO text_keys VALUES ('exact','é'),('decomposed','e'||chr(769)),('empty','');
		CREATE TABLE uuid_keys(payload VARCHAR, id UUID PRIMARY KEY);
		INSERT INTO uuid_keys VALUES ('exact','d3f0e2b9-c780-41fb-997d-a1aea7d6234c');
		CREATE TABLE small_keys(payload VARCHAR, id SMALLINT PRIMARY KEY);
		INSERT INTO small_keys VALUES ('exact',-32768);`},
	{"logical_extended", `
		CREATE TYPE status AS ENUM ('ready','closed');
		CREATE SEQUENCE invoice_id START 5 INCREMENT BY 2;
		CREATE TABLE facts(id BIGINT PRIMARY KEY DEFAULT nextval('invoice_id'), qty INTEGER DEFAULT 2,
			state status DEFAULT 'ready', total BIGINT GENERATED ALWAYS AS (id*2));
		INSERT INTO facts(qty) VALUES (10),(20);
		CREATE VIEW orders AS SELECT id, state, total AS amount FROM facts;`},
	{"logical", `
		CREATE TABLE parent(id BIGINT PRIMARY KEY, label VARCHAR, num INTEGER, UNIQUE(num,label));
		CREATE TABLE child(id BIGINT PRIMARY KEY, name VARCHAR, n INTEGER, FOREIGN KEY(n,name) REFERENCES parent(num,label));
		INSERT INTO parent VALUES (9,'text',1),(10,NULL,1);
		INSERT INTO child VALUES (7,'text',1),(8,NULL,NULL);
		CREATE TABLE events(day DATE, amount UBIGINT, label VARCHAR);
		INSERT INTO events VALUES ('2024-02-29',18446744073709551615,''),('2024-02-29',18446744073709551615,''),(NULL,NULL,NULL);
		CREATE INDEX by_day ON events(day,amount);
		COMMENT ON INDEX by_day IS 'Day and amount';`},
}

func main() {
	if len(os.Args) != 2 || os.Mkdir(os.Args[1], 0700) != nil {
		fmt.Fprintln(os.Stderr, "Expected a new DuckDB fixture directory.")
		os.Exit(1)
	}
	for _, fixture := range fixtures {
		db, err := sql.Open("duckdb", filepath.Join(os.Args[1], fixture.name+".duckdb"))
		if err == nil {
			_, err = db.Exec(fixture.ddl + " CHECKPOINT;")
			if err == nil && fixture.name == "append" {
				path := strings.ReplaceAll(filepath.Join(os.Args[1], "import.parquet"), "'", "''")
				_, err = db.Exec(`COPY (SELECT (i+2)::INTEGER AS id, (12345678901234567890123456789.012345600)::DECIMAL(38,9) AS amount,
					CASE WHEN i=0 THEN from_hex('00ff') WHEN i=1 THEN from_hex('') ELSE NULL END AS payload,
					CASE WHEN i=0 THEN 'NULL' WHEN i=1 THEN '' ELSE NULL END AS note,
					CASE WHEN i=0 THEN true WHEN i=1 THEN false ELSE NULL END AS active
					FROM system.main.range(123) t(i)) TO '` + path + `' (FORMAT parquet)`)
			}
			if closeErr := db.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Could not create DuckDB fixture:", fixture.name)
			os.Exit(1)
		}
	}
}
