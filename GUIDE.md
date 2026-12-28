# DBeer guide

[← Back to README](README.md) · [Installation](INSTALL.md) · [Changelog](CHANGELOG.md)

This guide describes DBeer 0.5.0/build 14, including the limits of partial MariaDB
support. For changes in each release, see the [changelog](CHANGELOG.md).

A native database client for macOS 14+ on Apple Silicon, built with SwiftUI/AppKit and a bundled Go helper. Supports PostgreSQL 16/17/18, MySQL 8.0/8.4, Apache Cassandra 4.1/5.0, MongoDB 8.0, local SQLite files, and partial MariaDB 10.11.9+/11.4.3+ workflows.

The current macOS release is **0.5.0, build 14**. Download the signed application
ZIP and SHA256 from [GitHub Releases](https://github.com/nullawhale/dbeer/releases/tag/v0.5.0)
and follow [the installation instructions](INSTALL.md). This release adds SQLite,
partial MariaDB support, multi-profile ER diagrams, reviewed structure and
migration workflows, Explain/Analyze and tuning, schema bundles, table transfers,
backup/restore, data search and profiling, and exact native-value artifacts.
Earlier release and prerelease archives remain unchanged.
Homebrew installation is not available.

Multiple profiles can run simultaneously. Each SQL tab gets its own connection on first execution and retains its transaction, SET state, and temporary tables until disconnected. The catalog and data tabs use separate sessions. Stop cancels the selected execution; Disconnect closes one profile's sessions.

## DuckDB read-only preview

Development builds on Apple Silicon include DuckDB 2.0.0. In **New Connection**,
choose DuckDB, then use **Choose File** to select an existing database on a local
filesystem. **Create Database** creates an empty database at a new path, selects
the file for the profile, and leaves the profile disconnected. Existing files
are preserved. Open a SQL tab and run one read query such as `SELECT * FROM my_table`.
Tabs use independent native connections to the same file. Stop interrupts execution
on the selected tab. Preparing a complex statement can delay cancellation.
Restored tabs stay disconnected. Profile exports contain the
filename, and importing a profile requires choosing the local file again.

The preview supports `SELECT`, `VALUES`, read-only CTEs and simple `SHOW` and
`DESCRIBE` statements. Native streaming retains exact integers and decimals,
binary values, original JSON text, ordered maps, lists, fixed arrays, structs and
unions within its decoding limits. Dates and times retain their native precision,
including nanosecond timestamps and temporal infinity. Zoned timestamps display
in UTC. Times with a stored offset retain it, including offset seconds.
Ordinary read-only SQL captures up to four ENUM fields, including fields
inside lists, arrays, structs, unions and maps. Each field can have up to
128 labels of at most 512 UTF-8 bytes each. The same limits apply when the
query uses typed parameters. For an unsupported result, select the fields
you need or explicitly cast the value to a supported representation.

On an ordinary read-only tab, named inputs also support signed 8-, 16-
and 32-bit integers, unsigned and 128-bit values, and exact decimals with
up to 38 digits. Use an explicit UTC offset for zoned times and timestamps.
An interval keeps its months, days and microseconds separate. The same
typed values can be used for Estimate and Analyze. Select individual
queries in a script to review each read and its own parameter values.
The grid retains up to 1,000 rows within its result
size limits. DuckDB runs with read-only
file access, external data reads and extension loading disabled, and no disk
spill. The preview accepts single read statements. Ordinary read-only tabs
can bind typed named parameters for text, signed and unsigned integers
including HUGEINT and UHUGEINT, DECIMAL, Boolean, dates, times, timestamps
at supported precisions, UUID, BLOB and SQL NULL. Enter BLOB bytes as Base64, including an
empty value for a zero-length BLOB. The parameter form is `:name`. The
catalog lists persistent tables and views in the selected database's root schemas.
Inspect a relation to see column metadata, keys and its definition. The data
grid displays up to 200 rows per page. Tables with an eligible primary key can
open additional pages. Views and keyless tables display their first page.
Use the grid filters on an ordinary read-only table to combine supported
conditions with AND or OR. Supported predicates include NULL checks,
exact integer and DECIMAL comparisons, Boolean and temporal values, literal
text matching and BLOB and UUID equality. Choose up to eight supported sort
columns. DBeer orders text by UTF-8 bytes, places NULL last and uses the
primary key to break ties. Eligible reads continue from the last key on the
same connection. A new search or changed order starts a fresh page sequence.
A full page can be followed by an empty page.
Follow a declared foreign key from a loaded row to open matching rows on the
same table tab and connection. Use **Incoming Relations** on a loaded primary
key row to find eligible tables that reference it. Matching rows use the
original connection. The list flags partial discovery when a reference lacks
an exact supported key or stable paging order. Use **New Local Relationship** to map supported
columns of the same type on two tables in the same read-only profile. Follow a
confirmed mapping from **Local Links** in the grid or see it in the ER diagram.
Expand **Indexes** under a stored table to see explicitly created secondary
indexes and the database's recorded SQL definitions. On read-only profiles,
table lists and column metadata are read in bounded pages.

Open **ER Diagram** from a connected DuckDB schema or table to build a diagram
from declared foreign keys. The table picker searches the selected schema.
Each source is bound to its saved local file and must be confirmed after a
profile change.
Use relationship discovery to add neighbors or inspect the wider schema.
ER observation checks selected tables and their incoming relationships on
the original connected file in either access mode. If an observed table
changes, the diagram marks its metadata stale. Use **Build** to refresh it.

In a read-only DuckDB diagram, select an eligible declared key or confirmed
Local Link between tables in the same file. Choose **Open JOIN SQL** to draft
a SELECT with the exact table, column and catalog names. DBeer checks the
current key columns on the original connection. The new SQL tab waits for
you to run the draft. The SQL editor can also suggest joins for eligible
declared or confirmed same-file relationships. A link between selected
profiles supports navigation between files. It does not attach another
database to the SQL tab.

Use **Explain** on an ordinary read-only DuckDB query to see its estimated
plan, including queries with supported typed parameters. **Analyze** asks for
confirmation before running the query with the reviewed values on that same
tab. Its elapsed time and accumulated operator time are separate measurements.
For an executed operator on a fully consumed read, the tree and graph
compare total output rows with the estimated cardinality. A scan can read
more rows than it returns. DBeer excludes scanned rows from the ratio and
leaves it out when a limit, join or unknown execution scope makes the two
counts hard to compare.

In **Flame**, switch between operator time, output rows, rows scanned and
estimated cardinality. The three highest measured operator times below the
root link to the corresponding nodes. Parallel work can exceed elapsed time.
When DuckDB completes a query without returning an operator profile, **Raw
Plan** shows the native response and DBeer leaves the timing fields empty.
The **DuckDB Raw Plan** menu offers native Text, DOT, HTML, Mermaid and YAML
for Estimate or Analyze. DBeer displays and saves each format as plain text.

For a direct `INSERT INTO`, `UPDATE` or `DELETE FROM`, open
**Explain on Working Copy** or **Analyze on Working Copy** from the Query menu
on the connected read-only SQL tab. Review the exact statement and any typed parameters. DBeer copies
the selected file and its WAL to a private temporary copy. Analyze executes
the statement there, then rolls back and removes the copy. The operation
allows up to 256 MiB for the file and WAL and runs with a 30-second deadline.
Saved plans identify the statement as working-copy evidence.
The same commands accept eligible single data-changing CTEs with a
RETURNING result. One supported shape is
`WITH name AS (INSERT INTO main.table_name VALUES (...) RETURNING *) SELECT * FROM name`.

On an ordinary read-only DuckDB SQL tab, use **Run to File** to save every
row from one query as CSV, JSON or Parquet. Choose a new local path with the
corresponding extension. For Parquet, use an unparameterized query with up to
64 distinctly named columns. Supported types include Boolean, standard
signed and unsigned integer widths through 64 bits, DECIMAL, FLOAT, DOUBLE,
VARCHAR, BLOB, UUID, DATE, TIME, TIMESTAMP, TIMESTAMP_NS and TIMESTAMP WITH
TIME ZONE. The Parquet limit is 100,000 rows or 64 MiB of typed values.
The result grid still shows its bounded preview. DBeer publishes the file
after the query and export finish successfully. If the destination is occupied
or changes before publication, choose a different path and run again.

Use **File › Preview Parquet** to inspect one selected regular local Parquet
file. The isolated preview accepts up to 16 MiB and displays up to 100 rows
with typed values. The helper reads a verified private copy and leaves the
original file intact. Use **Stop** to cancel the preview.

To edit eligible DuckDB rows, enable **Allow Reviewed Changes** on the local
profile. Disconnect other profiles and tabs on that file if changing its access
mode. Eligible tables have an immutable primary key of one or more columns
and at most 16 columns. Supported types include signed and unsigned integers
through 128 bits, BOOLEAN, VARCHAR, BLOB, DECIMAL, UUID, DATE, TIME, TIME_NS,
and unzoned TIMESTAMP at second, millisecond, microsecond or nanosecond
precision. Tables containing only primary key columns support insert and delete.

Use **Insert Row** to supply key values and set the other fields. A declared
default, SQL NULL, the text `NULL` and an empty value have distinct meanings.
BLOB cells accept Base64. DBeer omits generated columns when inserting rows
and refreshes the calculated values after commit. Eligible tables in `main`
can have verified defaults, generated columns, simple ART indexes, unique
keys and foreign keys. Unrecognized expressions, triggers, collations and
unsupported constraints can prevent editing.

**Preview** and **Apply** check the file, table definition and original values
for up to 32 pending rows and 1 MiB of values. A stale original or a rejected
constraint cancels the transaction. An uncertain commit requires an independent
check before further editing. The SQL tabs still run reads.

Use **Choose Related Record** on a cell with an eligible foreign key.
Search by an exact key value or select a stored text column such as a name.
Text search is case-sensitive and treats the percent sign and underscore
literally. Turn on **Exact Match** to require the complete text. Select a row
to stage all columns of its key together, then review the pending change.

On a connected profile with **Allow Reviewed Changes**, open **Create Table**
under `main`. Define up to 16 columns. Choose **Allow NULL** separately for
each non-key column. The primary key is optional. A table without a primary
key can contain duplicate rows and is read-only in the grid. Set the key
order explicitly for composite keys. **Add unique key** and **Add foreign
key** accept ordered lists of columns. A reference must match the complete
primary or unique key of a different table in `main`, in the same order and
with matching native types. For a default, choose SQL NULL, a typed constant
or a supported date or timestamp function. A generated column can copy an
ordinary column of the same type, change the case of text, or apply a supported
integer operation. Preview shows the complete SQL. Apply checks the
new table and its constraints in a native transaction.

Use **Save Draft** in the structure editor to keep a typed intent for this
file. Open the draft in the same operation on the same table. **Load Structure** checks
the current file and table definition before you can review a new plan.
A draft cannot authorize a change. It contains neither connection credentials
nor a copy of the database. Treat literal values in drafts as private.

On the `main` schema, use **Compose Migration** to review two to eight SQL
statements. Start each table with CREATE or add a nullable column to an
eligible existing table. Each entry can include further nullable columns.
The limit applies to all statements together. Under **Prerequisites and
definition**, select the changes that must finish before the current one.
If a referenced table is new, select its CREATE entry as a prerequisite.
A prerequisite alone orders the work. Define a foreign key separately to
enforce the relationship. Preview takes the first ready entry in list order
and rejects cycles, missing prerequisites and mismatched keys. Changing
the plan requires a new preview and confirmation. Apply runs the group in
one transaction. Check the execution report and inspect the current tables
after an uncertain outcome. Reopen the execution report to inspect the
current definitions after reconnecting. This inspection retains the original
receipt, even when the new definitions match the plan. Avoid replaying an
unconfirmed migration.

To generate consecutive values, choose **Create Table with Sequence…**.
Choose a new sequence name in `main` starting with a lowercase letter.
Use up to 63 lowercase letters, digits or underscores. Select a BIGINT
column without another default. Review the sequence and the table together.
The sequence starts at 1 and advances by 1. DBeer creates the pair in one
transaction and checks both definitions.

Use **Rename or Drop Table…** for a supported table. Review the existing
definition, row count and any listed indexes. Update external queries after
a rename. A drop permanently removes the data and the table's indexes.
DBeer refuses unexpected dependencies and rechecks the table and every
row in the transaction before changing it.

Use **Rebuild Table** from the catalog or a bound ER card to rebuild an
eligible `main` table. **Rebuild this table** offers **Change column order**.
**Edit columns** lets you review several renames, additions, nullability
changes, numeric conversions and removals together. Renaming a column
updates its local key references. A key column must be removed from its
constraints before you can drop it or convert its type. Dropping a column
permanently deletes its values. A new NOT NULL requirement fails if an
existing row contains NULL.

Rebuild accepts up to 16 supported scalar columns, 16 unique or foreign
keys in addition to the optional primary key, 1,000 rows and an 8 MiB
proof. DBeer checks every row before applying a change, including the
multiplicity of duplicates. It compares the staging table and the final
table to the approved projection. It retains table and column comments,
supported defaults, virtual columns and eligible ART indexes. A column
rename also updates supported generated expressions and index keys.
Removing an indexed column requires reviewing the index separately.
**Preserved view projections** lists the simple views that DBeer can
verify without executing their SQL. Each view must select named columns
from one physical table in `main`. Aliases are allowed. A reorder can keep
the view intact if every source column keeps its name, type, definition
and original identity. Change or remove the view separately before changing
one of those columns. Wildcards, joins, filters, computed projections,
incoming references and unrecognized dependencies can prevent a rebuild.

When a preview includes **Validate Data…**, review the generated read-only
checks and run them separately before applying. They count numeric overflow
or rounding, NULL values in newly required columns, values a drop would
discard, rows in duplicate key groups and complete references with missing
parents. Validation is optional. It leaves the plan intact. Apply still asks
for approval and rechecks the table and constraints.

Choose **Change an existing key** to replace or remove one constraint.
Other keys remain in effect. Adding or replacing a primary key requires
non-nullable columns. Removing it preserves their NOT NULL requirements.
Use **Add a foreign key** in the editor or **Add Foreign Key** from the ER
card to define a relationship. A duplicate value in a new unique key or an
orphaned reference rolls back the transaction.

Enable **Add a required column** to fill a new scalar column. Choose a constant
or an existing column of the same type under **Fill from**. When copying a
column, enter a fallback for SQL NULL. DBeer generates a typed `COALESCE`
expression and checks each result. Empty text and an empty BLOB are valid
values. Later inserts must supply the new column explicitly.

Under **Edit columns**, choose **Change numeric type** to convert a non-key
INTEGER, BIGINT or DECIMAL column to another of these types. Check the target precision and
scale in Preview. A conversion can permanently round stored values. Apply
evaluates the reviewed cast on the original rows inside the transaction
and checks both the staged and final rows. Overflow rolls back the rebuild.
Reload open grids after the table identity changes. For an uncertain result,
retain the report and inspect the current table before retrying.

Use **Create ART Index** on an eligible `main` table in an opted-in DuckDB
file. Select the input columns in key order. Eligible scalar tables support
up to 16 indexes. Choose **Require unique values** to reject duplicates.
Supported computed keys use LOWER, UPPER, TRIM, LENGTH or YEAR on a matching
column. Preview the expression and review how it treats existing and future
values. Use **Remove ART Index** to remove a selected index. Removing a unique
index allows future duplicates. DBeer checks the table, its rows and the exact
index before applying the change.

Use **Append Column…** from the catalog or a current, bound ER table card in an
opted-in DuckDB profile. Eligible tables have a BIGINT primary key, one nullable
BIGINT value column, no dependencies, and up to 1,000 rows. Choose a supported scalar type and review the exact statement before
Apply. The transaction preserves the original rows and leaves the new column
NULL for each existing row. An ER card refreshes after the new definition is
confirmed on its original connection. Append and Widen require a database
with no triggers.

Use **Rename Payload Column…** from the catalog or a current, bound ER card
to rename the nullable BIGINT value column on an eligible plain two-column
table in `main`. Review the exact name and statement before Apply. DBeer
checks the original table and retained row values inside the transaction.

Use **Widen BIGINT to DECIMAL** on an eligible table in an opted-in DuckDB
file. The table has a BIGINT primary key, one nullable BIGINT value column,
and up to 1,000 rows. Preview the conversion to DECIMAL(38,0) and review it
before Apply. DBeer verifies the original table and exact row values after
commit. The converted table can be edited through the typed grid when its
current structure qualifies.

Compare the schema of two ordinary read-only DuckDB profiles in **Schema
Comparison**. Supported columns include numeric types, BOOLEAN, uncollated
VARCHAR, BLOB, BIT, UUID, INTERVAL and native date and time types. The
comparison preserves time precision, time zone type and column order in
primary, unique and same-schema foreign keys. DBeer also compares and exports
ordinary and unique ART indexes on named columns, including key order and
index comments. Supported `main` objects also include ENUM definitions,
sequences and simple views. Unsupported expressions, extra options, tags and
custom types can make the report partial.

Use **Export Schema Bundle** on a read-only DuckDB profile to save supported
definitions and typed metadata for version control. Exported child tables
record their referenced tables as manifest dependencies. In **Schema
Comparison**, compare a compatible export or a live source with a read-only
target. Review the proposed CREATE statements for eligible missing objects.
A migration document carries typed intent. Reopen it against the destination
and request a fresh preview and approval before any write.

Use **Compare Table Data** with two distinct DuckDB files. Map complete primary
keys in their declared order. The files and their WAL must still match the
metadata read before the comparison. A table with more rows than the read
limit produces a partial capture.

To synchronize eligible tables, use a read-only source and enable **Allow
Reviewed Changes** on the target. Both tables must have the same columns,
types and primary key. Use **Review Target Changes…** on a complete comparison
and review the exact inserts, updates and deletions. The operation supports
up to 16 columns, 32 changes and 1 MiB of values. DBeer checks both files
again before applying the target transaction. A partial comparison cannot
authorize changes. After an uncertain result, compare the files again before
deciding whether further changes are needed.

On a managed file with committed changes in the write-ahead log, use **Review
Checkpoint…** to see how much data is pending. Close other connections to
this file and finish any current operation. Apply only after reviewing the
file and log. A checkpoint writes changes into the main database file and
does not create a backup.

On a connected DuckDB profile, use **Backup Database** to save a standalone
database file at a new path. Close other tabs or profiles connected to that
file first. DBeer retains the source lock, copies the database and any WAL,
then checkpoints and verifies the private copy before publishing it. You can
open the resulting standalone file with a new DuckDB profile. Stop cancels
the backup before publication when possible. If publication cannot be verified,
inspect the destination before retrying.

Use **Export Logical Backup** to save an eligible DuckDB database as a new
folder containing Parquet files, portable schema and load scripts, and a typed
manifest. Export supports up to eight ordinary `main` tables, 16 columns
per table and 10,000 rows across the database. Use lowercase ASCII names
of up to 63 characters starting with a letter and containing only letters,
digits and underscores for tables, columns and indexes. Supported types
include signed and unsigned integers through 64 bits, BOOLEAN, DECIMAL,
VARCHAR, BLOB, UUID, DATE, TIME, TIMESTAMP and TIMESTAMP_NS.

DBeer preserves ordered primary keys. For tables without a primary key it
checks the exact values and number of copies of each row. Each table can have
up to 16 additional UNIQUE or FOREIGN KEY constraints and 16 ordinary or
unique ART indexes on named columns. Table, column and index comments are
preserved. Foreign keys must reference a complete primary or unique key in
the same order, with matching types. DBeer loads parent tables first and
keeps the manifest sorted by table name.

Manifest v4 adds FLOAT, DOUBLE, TIMESTAMP WITH TIME ZONE and ordered
ENUM dictionaries. It also supports simple projections from one table,
sequences with their next value, typed defaults and virtual columns derived
from an ordinary column. Examples include an uppercase copy of a text
column and integer arithmetic with a constant. Each package can include up
to 16 sequences, 16 named ENUM types with up to 32 labels each and 16 views.
The helper still reads and writes v1 through v3 when the older format
describes the entire database.

Before publishing a folder, DBeer verifies a private import against the
original schema and exact row values. Self-references, cycles, expression
indexes, triggers and definitions outside the supported forms prevent
export. Close other tabs or profiles connected to the source file first.
For a database outside these limits, use **Backup Database** to retain its
native objects.

Choose **Restore DuckDB Logical Backup** from the Connections menu to restore
one of those folders to a new database file. Review the manifest and table
row counts before choosing the new path. DBeer uses verified Parquet files
and typed definitions from the manifest. It regenerates the restore commands
and never runs SQL supplied in the folder. Select the resulting file when
you create a profile.

Use **Copy Table to Connection** on an ordinary read-only DuckDB profile to
copy a persistent table to a new PostgreSQL, MySQL, or MariaDB table. The
reviewed transfer supports integers, exact decimals, Boolean, binary and
text values, dates and supported timestamps within destination limits.
Smaller integers can widen to BIGINT. UBIGINT maps to DECIMAL(20,0).
HUGEINT and UHUGEINT need DECIMAL(39,0). UUID, TIME, TIME_NS and
TIMESTAMP_NS travel as text to preserve their values. SQL NULL stays
distinct from an empty string. Preview freezes the reviewed values.
Check the destination column mappings and omissions before applying.

With **Allow Reviewed Changes** enabled, use **Create Table from CSV** on a
DuckDB profile or choose that profile as the destination for a server-table
copy. Disconnect other sessions and use a checkpointed local file. The new
table goes in `main` and can contain up to 16 mapped columns. Depending
on the source, choose signed or unsigned integers through 128 bits, exact
decimals, text, binary values, UUID, dates, times or timestamps. Review the
timestamp precision and any time zone before applying. PostgreSQL Boolean
values map automatically. For
CSV or MySQL and MariaDB integer flags, choose the Boolean mapping explicitly
and review the values. Preview stages up to 10,000 rows and 8 MiB of mapped values.
Apply creates the table and checks its exact rows within one native
transaction.

Choose **Parquet file** in the transfer window to import a selected local
file. For eligible CSV, Parquet and server sources, choose **Append to
existing** and enter the destination table in `main`. Use **Read Columns**
and map every destination column. Preview checks the source, target definition
and existing rows. A key conflict cancels the entire append.

You can also share a DuckDB profile with a connected MCP client. DBeer limits
the grant to the approved file and allows single read-only SQL queries and
bounded schema, table and column metadata. The helper verifies that it opened
the same native file before returning data. If the file is replaced, share a
new profile or approve the current file again. Agent access requires a fresh
native owner and can refuse files with an active WAL or other file descriptors
it cannot attribute to the approved database.

Disconnect before moving or replacing an open file. Choose a regular file with
one filesystem name. DuckDB reserves `?` and `#` in connection paths. If another application holds
a write lock, close it before opening the database in DBeer.

## MariaDB partial support

MariaDB uses a separate, partial Go adapter in the native macOS client. The
supported server lines are 10.11.9+ and 11.4.3+. The live checks used 10.11.19
and 11.4.13. The changelog lists the features included in each release.

Create a MariaDB profile with the native engine identity and default port 3306.
Passwords remain in Keychain and are excluded from profile transfers; exported
profiles exclude private keys. Restored documents remain disconnected. Use
`verify-full` with your CA for database certificate/hostname verification. The
existing verified-host SSH transport also supports MariaDB, including separate
SQL/control owners and native TLS to the database beyond the bastion.

The implemented subset includes independent SQL-tab sessions and transactions,
parameterized queries, streaming and cancellation, native catalog and table browse,
typed filters, explicit table-grid Preview/Apply, and frozen CSV import. SQL NULL,
empty values, text `NULL`, exact numeric strings and binary values stay distinct.
MariaDB JSON is text-backed: original whitespace and duplicate keys are retained.
Native DECIMAL supports precision 65 and scale 38. ENUM/SET storage ordinals,
TIMESTAMP instants and other storage-sensitive edits require their captured native
witness. Historical system-versioned row contexts and coercing `ORACLE` or
`EMPTY_STRING_IS_NULL` editing contexts refuse without changing session settings.

Eligible single-table SELECT results from an idle SQL tab can stage cell updates.
Include every source column exactly once, with a complete primary key and native
read and update privileges. Aliases and result column order are preserved. The
reviewed changes connection verifies the source server identity and checks the
original row under lock. A key-only projection can open its source row. For
types that need additional storage evidence, use the table grid.

[Visual execution plans](#visual-execution-plans) use native MariaDB JSON.
See [data-changing Analyze](#data-changing-explain-and-analyze) for write
effects and [advanced metrics](#advanced-plan-metrics) for timing and counters.
Monitoring uses a separate owner. Tuning keeps the ordinary-table
complete-visibility guard and can review a SELECT-only
`SET STATEMENT optimizer_switch` trial with exact original context and
restoration checks.

Ordinary permanent InnoDB V1/V2/V3 table authoring includes create/append,
defaults, nullability, guarded lossless widening, and supported keys/indexes.
Existing generated columns and AUTO_INCREMENT values remain captured and supported
by the separate table-grid workflow. Structure Preview reads metadata and never
evaluates authored expressions or scans existing rows. Apply may scan/rebuild rows
and run reviewed expressions; MariaDB DDL commits implicitly. A later error or Stop
cannot undo earlier acknowledged work. Lost acknowledgements require reconciliation,
without automatic retry or replay. Bounded metadata observations cannot close every
concurrent DDL/DML race.

Structure Preview supports nullable virtual and stored generated columns on new
tables. Append supports virtual generation with `ALGORITHM=NOCOPY`. A new InnoDB
table can create one `AUTO_INCREMENT` integer together with its explicit
single-column primary key in the same reviewed statement. MariaDB rejects a
generated column as a primary key and an `AUTO_INCREMENT` reference in a stored
generation expression.

To append one nullable signed INT or BIGINT STORED column to an ordinary
InnoDB table, enter an arithmetic expression in the new column editor. Use
decimal integers, backtick-quoted signed INT or BIGINT source columns,
parentheses, and `+`, `-` or `*`. Preview shows the exact COPY with an
exclusive write lock. Apply checks existing values for overflow and verifies
the rebuilt dictionary identity, bounded original rows, and computed values
while holding the lock. The original table must have complete dependency
metadata, `PROCESS` access, and `LOCK TABLES` permission.

Change VIRTUAL Expression reviews replacing the arithmetic expression of one
visible, uncommented signed INT or BIGINT VIRTUAL column on an ordinary,
dependency-free InnoDB table. The column keeps its type and VIRTUAL storage.
Use decimal integers, backtick-quoted source INT or BIGINT column names,
parentheses, and the operators `+`, `-`, and `*`. Apply checks the new
expression against the existing integer range and uses `ALGORITHM=INSTANT,
LOCK=NONE` under an exclusive table write lock. The workflow requires
`PROCESS` for InnoDB dictionary access and `LOCK TABLES` on the source. It
checks the original table identity and compares up to 100,000 rows and 32 MiB
of the other retained values before and after the change.

Widen VARCHAR reviews one independent nullable `utf8mb4 VARCHAR` with an
explicit collation and a SQL NULL default. The new length must stay in the
same native byte-length class. The plan uses `ALGORITHM=INSTANT, LOCK=NONE`
under a bounded write lock and verifies the original dictionary identity
and exact retained values.

Change Collation reviews one independent nullable `utf8mb4 VARCHAR` column
between `utf8mb4_bin` and `utf8mb4_unicode_ci`. It requires an uncommented
column with an explicit collation and a SQL NULL default. The reviewed change
affects string comparisons and sort order. Apply holds a bounded table write
lock and verifies the original InnoDB dictionary identity, charset, and exact
row bytes before and after the `ALGORITHM=INSTANT, LOCK=NONE` change.

The Online Indexes action reviews creation or removal of a plain non-unique
index on an ordinary InnoDB table with strict SQL mode and complete catalog
visibility. Both actions use `ALGORITHM=INPLACE LOCK=NONE`. MariaDB still takes
metadata locks and may scan the table to build the index. Removal requires an
independent index and complete evidence that no foreign key or dependent object
needs it.

On an ordinary InnoDB table, the index editor can create, inspect, and drop
reviewed FULLTEXT and SPATIAL indexes. FULLTEXT uses direct text columns and
SPATIAL uses an eligible non-null geometry column. These index methods do
not have sort-direction or null-order settings.

MariaDB schema bundles can capture the selected database's default character
set, collation and comment. A bundle with these captured properties uses
portable format v2 and requires a reader that supports v2. Bundles without
these properties retain format v1. The current reader supports both formats.
Mixed live and bundle comparisons show database-level differences for manual
review. An edited database-level SQL file requires separate review.

For reviewed MariaDB BTREE indexes, select direct column terms. The index
editor retains native prefix lengths, direction, comments and IGNORED state
through review and saved evidence. An expression-based index can reference an
explicit generated column.

Structure Preview supports removing one independent ordinary column from an
InnoDB table with complete catalog visibility. Apply requires a standalone
server and `LOCK TABLES` permission. It checks dependencies and retained values
under an exclusive table lock (up to 100,000 rows and 32 MiB of retained values)
before and after removing the column with `ALGORITHM=INSTANT, LOCK=NONE`.
The Migration Composer can review
selected same-schema foreign-key repairs around a column rename on existing
ordinary InnoDB tables. It requires retained supporting indexes.

For independent ordinary InnoDB objects, Migration Composer can review one
nullable INT or BIGINT append and a separately authored table rename in order.
The append uses INSTANT with native write locking and checks retained data and
the original dictionary identity. Rename requires no table- or column-specific
grants on either name and verifies the same table identity and rows after
locking the destination. A previously acknowledged append keeps its own receipt
if a later rename cannot be performed.

A standalone MariaDB migration can create one empty ordinary InnoDB table
with plain signed INT or BIGINT columns and a single explicit primary key.
The original receipt records the server acknowledgement. Explicit
reconciliation reads the current catalog and retains the original receipt.

MariaDB commits
each statement independently. The composer retains acknowledgements and stops
before the next step if the new source or related metadata differs from the
reviewed transition.

When an explicitly selected replacement foreign key needs a new supporting
index, stage one plain non-unique single-column BTREE addition as its own
table step. The composer verifies that the index exists with the reviewed
definition before restoring the foreign key.

The structure editor can review removal of one ordinary InnoDB table with
complete dependency visibility. Its schema and table names use basic Latin
letters, digits or underscores for exact InnoDB dictionary lookup. Apply
requires `PROCESS`, `LOCK TABLES` and permission to drop the table. The
original owner takes an exclusive lock and checks the saved native table ID
and dependencies. Acknowledgement confirms removal of the reviewed table
and its rows. If the name is recreated, open the replacement as a new target.

For an InnoDB table with up to 16 RANGE partitions on one signed integer
column, Structure Preview can append a plain nullable `INT` column. Apply
requires `ALGORITHM=INSTANT, LOCK=NONE` and checks the retained values in each
partition. The row proof is limited to 8,192 rows and 2 MiB per partition.
MariaDB can use a tablespace format that older servers cannot import.

The Physical Operations workspace can add one empty tail partition to an
eligible standalone InnoDB RANGE table with a finite upper bound. Choose a new
partition name and a higher finite signed integer bound. Apply holds an
exclusive write lock during the bounded comparison and uses MariaDB's native
algorithm and lock defaults for the ALTER. The check requires complete catalog
and InnoDB partition dictionary visibility. It verifies the existing partition
identities, indexes and retained values before reporting the result.

Remove Empty Final RANGE Partition applies to the same finite RANGE layout
with at least two partitions. The last partition must still be empty when the
dedicated owner takes the write lock. MariaDB uses its native defaults. Apply
verifies the remaining boundaries, InnoDB dictionary identities, indexes and
exact rows before releasing the lock. The original execution receipt retains
that observation. Removing the tail lowers the exclusive upper bound for
future inserts.

Split Final RANGE Partition replaces one eligible final partition with two
new names at a strictly interior integer boundary. The existing upper bound
stays the same. Apply uses MariaDB's native ALTER defaults and an exclusive
table write lock. It checks every original row against the expected destination
partition and preserves the other partitions' native identities and indexes.

Required-column backfill supports one new signed `INT` or `BIGINT` column on
an ordinary InnoDB table. The reviewed expression uses integer literals, exact
quoted column names, parentheses, and `+`, `-` or `*`. The workflow requires
strict SQL mode, complete dependency visibility, stable direct global `TRIGGER`
privilege and permission to `LOCK TABLES` on the target. Active Galera servers
and tables with triggers, CHECK expressions, generated or identity columns, or
automatic `ON UPDATE` behavior are outside this workflow.

Apply reviews a nullable append, an update, and final `NOT NULL` enforcement
as independent statements. Each phase holds its own native write lock and
validates retained values. The update requires the new column to still contain
only SQL NULL. Final enforcement can rebuild the table. A later refusal retains
earlier acknowledgements for reconciliation.

Structure Preview can also review a signed/unsigned change to one independent
`INT` or `BIGINT` column on an ordinary InnoDB table. The selected column
must have no dependencies and no non-NULL default. The optional validation
scans for out-of-range values under a read lock. Apply repeats the range check
under an exclusive write lock and uses `ALGORITHM=COPY, LOCK=EXCLUSIVE` to
rebuild the table. It checks the retained column definitions and exact values
before reporting the outcome. Both actions require `LOCK TABLES` permission,
strict mode, and stable catalog visibility, and Apply limits the retained-row
comparison to 100,000 rows and 32 MiB.

Narrow BIGINT to INT reviews one independent signed `BIGINT` on an ordinary
InnoDB table. The `INT` range is −2147483648 through 2147483647. Validate
checks the range under a read lock. Apply rechecks it and the original native
table identity under an exclusive write lock before `ALGORITHM=COPY,
LOCK=EXCLUSIVE`. SQL NULL stays SQL NULL. The verified receipt includes only
the result observed under the lock.

For a new MariaDB InnoDB table, **Keep row history** adds an implicit
microsecond timestamp period. This review supports signed `INT` and `BIGINT`
columns and one required primary-key column. Updates and deletes retain
previous row versions and can increase storage usage. Apply reviews one native
CREATE statement. Check the execution status on its original owner, or load the
current structure explicitly. Successful read-only reconciliation verifies the
implicit timestamp period and keeps the original execution receipt.

For an independent MariaDB InnoDB table with an implicit `TIMESTAMP(6)`
history period, **Add Nullable INT Column** reviews one appended column with
`DEFAULT NULL`. The dedicated structure session must already have
`system_versioning_alter_history=KEEP` effective when it loads the table.
Apply uses `ALGORITHM=INSTANT, LOCK=NONE` under an exclusive table write lock.
It verifies the original InnoDB dictionary identity, exact retained values
and microsecond period endpoints across up to 8,192 rows and 2 MiB of retained
values. Queries for past versions show the new column with NULL in existing
rows. Check Status on the original owner. If the acknowledgement is
uncertain, load the current structure separately and review the retained
receipt before another change.

For a new MariaDB table, the storage picker also supports explicit MyISAM
or Aria creation with plain signed `INT` or `BIGINT` columns. Preview requires
`NO_ENGINE_SUBSTITUTION` and reviews one exact statement. MyISAM uses fixed row
format. Aria uses checksummed PAGE format with statement crash protection.
Writes on both engines survive SQL rollback. The dedicated review can reconcile
the created table without enabling editing of its advanced storage kind.

For an existing plain Aria PAGE or MyISAM FIXED table with signed integer
columns, the editor can review appending one nullable `INT DEFAULT NULL`.
Apply uses `ALGORITHM=COPY, LOCK=EXCLUSIVE` under an exclusive write lock,
with strict mode, `NO_ENGINE_SUBSTITUTION` and complete dependency visibility.
It compares the retained table options, definitions and exact values while
holding the lock and verifies that the appended column starts as SQL NULL.
The reviewed storage target is identified by its qualified name and captured
native definition.

The **Create finite RANGE partitions** physical operation copies an eligible
ordinary MariaDB InnoDB table into two to four named partitions. The partition
key is the table's signed `INT` or `BIGINT` primary key. Enter strictly increasing
exclusive bounds. Apply checks every existing row under the original owner's
write lock before running one `ALGORITHM=COPY, LOCK=EXCLUSIVE` statement. Keys at
or above the last bound are rejected. The copy replaces the native table
identity and can require extra disk space. The retained receipt records the
verified new partition identities and exact row placement. An explicit catalog
read after a lost acknowledgment leaves the original outcome unknown.

To clear one reviewed finite RANGE partition, select it by exact name in
Physical Structure. Truncate permanently deletes the rows in that partition.
Apply retains its name and boundaries, verifies the other partitions and
their bounded exact rows under the original write lock, and keeps the original
execution receipt.

Drop a populated interior RANGE partition through its own reviewed action.
The selected rows are deleted permanently. The next partition accepts future
keys in the vacated interval, and the final cutoff stays fixed. Apply checks
the exact selected rows, every remaining boundary and native identity under
the original write lock.

Physical Structure can also exchange one reviewed finite RANGE partition with
a separately selected ordinary InnoDB table in the same schema. The tables need
matching columns, indexes and storage options.
Apply locks both tables and checks the staging keys against the selected
partition. It verifies the exact row swap and native identities under the
original locks and retains both objects in one execution receipt.

Choose **Create default HASH partitions** in Physical Structure to copy an
eligible ordinary InnoDB table into two through eight partitions on its single
signed `INT` or `BIGINT` primary key. The reviewed COPY holds an exclusive
write lock, replaces the ordinary table identity, and verifies exact row
placement. An unknown acknowledgement remains unknown on later inspection.

In Physical Structure, choose **Resize HASH partitions** and select a different
total of two through eight partitions. The source needs default HASH partitions
on a single signed-integer InnoDB primary key. MariaDB redistributes the rows
and replaces the original partition identities. Apply holds a write lock and
verifies exact row placement within the 8,192-row and 2 MiB proof limits.
After a lost acknowledgement, an explicit catalog read on the original owner
can show the current layout while preserving the original outcome.

**Create default KEY partitions** copies an eligible ordinary InnoDB table
using one signed `INT` or `BIGINT` primary key and two through eight partitions.
**Resize KEY partitions** changes an existing default KEY layout to a different
count within that range. MariaDB chooses individual row placement. The reviewed
operation verifies the exact retained rows across all partitions and checks the
replacement dictionary identities under the write lock. The same 8,192-row and
2 MiB proof limits apply. Later catalog observation preserves the original
execution outcome.

Choose **Create finite LIST partitions** for an eligible ordinary InnoDB table
with a single signed `INT` or `BIGINT` primary key. Supply two through four
named partitions with at most eight distinct integer keys per partition. Each
existing row must match its reviewed group before COPY. **Add empty LIST partition**
adds one disjoint group within the same limits. Apply holds an exclusive write
lock and checks the exact row groups and native identities. Adding a group keeps
the original partition identities and leaves the new partition empty.

The structure editor can move one visible non-primary numeric column within
an eligible ordinary InnoDB table containing numeric columns. The plan uses
the column's captured definition and an explicit `FORCE, ALGORITHM=INPLACE`
rebuild. Apply holds an exclusive table lock and checks the original native
table identity, exact retained values, and final column order and properties.
The table needs complete dependency visibility and a single-column primary key.

Force Table Rebuild reviews an explicit InnoDB `FORCE, ALGORITHM=INPLACE,
LOCK=NONE` rebuild of an eligible ordinary numeric table. The owner holds an
exclusive write lock through checks of the original and rebuilt native table
identities, exact rows and complete column definitions. Apply preserves column
order and indexes. The operation may block other sessions and needs extra disk
space for the rebuild.

Force mixed-type table rebuild applies the same explicit `FORCE,
ALGORITHM=INPLACE, LOCK=NONE` review to an eligible DYNAMIC InnoDB table
containing supported text, binary or decimal columns. It verifies original
text bytes, binary values and exact decimals under the write lock and keeps
the original execution receipt. The table needs complete dependency metadata,
native dictionary access and supported column and index properties.

Reorder a binary column moves one visible, unindexed `VARBINARY` column in
an eligible mixed InnoDB table. Preview shows its existing definition and
exact destination. Apply holds the write lock through the native rebuild and
checks the new native identity, target order, retained definitions and exact rows.

Narrow DECIMAL reviews one independent nullable signed DECIMAL with
`DEFAULT NULL` on an eligible, explicitly DYNAMIC InnoDB table. Reduce the
integral range or fractional scale without widening either limit. MariaDB can
round even in strict mode. A separately approved read-only check counts values
that would exceed the target range or require rounding. Apply repeats the
check under the original owner's write lock before sending COPY, then verifies
the rebuilt table and exact retained values. The rebuild can block other
readers and writers. Future writes follow the reviewed precision and scale.

Shorten VARCHAR reviews one independent `utf8mb4_bin` column with `DEFAULT NULL`
on eligible DYNAMIC InnoDB. The original declared length must be between 2 and
63. A separate read-only validation counts values beyond the new character
limit, including trailing spaces. Apply repeats the check under its write lock
before strict COPY and verifies the retained bytes and rebuilt identity.

Remove AUTO_INCREMENT reviews one existing signed `INT` or `BIGINT` primary
key on an eligible ordinary InnoDB table. Apply requires a dedicated write
lock and complete InnoDB dictionary visibility. It uses `ALGORITHM=INSTANT,
LOCK=NONE` and verifies the original table identity, retained values and
`LAST_INSERT_ID()` on the owner. Future inserts must supply the key value.

Enable AUTO_INCREMENT reviews the same class of existing signed integer key
without an identity. Apply uses `ALGORITHM=COPY, LOCK=EXCLUSIVE` and verifies
the new InnoDB dictionary identity, original rows and owner's
`LAST_INSERT_ID()`. The server and owner must use increment and offset 1 with
no pending forced insert ID. Apply checks the locked values and verifies the
next counter is one greater than the greatest stored positive key, or 1 when
there is no positive key. A stored zero requires an already active
`NO_AUTO_VALUE_ON_ZERO`. An exhausted key range refuses before COPY.

Other changes to existing generated or AUTO_INCREMENT columns, other physical reordering or reconstruction,
other type or encoding conversions, further MyISAM/Aria table authoring,
further changes to existing history tables, and further partition and physical operations
remain outside the native review workflow.

Schema comparison, guarded synchronization drafts, selected metadata observation,
offline schema bundles and data comparison/transfer use captured facts and dedicated
owners. Drafts never execute themselves. Unknown properties and unsupported
transformations remain explicit manual steps. Current MariaDB schema bundles can
capture database default character set, default collation and comment. A schema
bundle may still mark other unavailable root facts incomplete while its supported
table roots remain usable. Transfer of current system-versioned values
explicitly omits history. Portable transfer can disclose omitted domains, indexes,
defaults and native geometry representation rather than promising a complete clone.

Backup/restore uses the actual `mariadb-dump` and `mariadb` utilities, SQL format
only. Encrypted operations require native clients 11.4.3+ and a fingerprint bound
to the reviewed peer, including encryption-only `require`; older 10.11 encrypted
clients refuse. Current 11.4 clients were tested against both server lines. Native
`--dump-history` preserves timestamp history; transaction-precise BIGINT history
refuses because the utility does not port its transaction registry. Durable native
sequence high-water/configuration can be backed up; unused CACHE reservations and
session PREVIOUS VALUE state are not logical backup state. Empirically lossy
binary/wide ENUM/SET labels and supplementary-text defaults refuse before export.
Exact VARBINARY defaults remain supported. Backup/restore retains the usual review,
path, overwrite, cancellation, credential and acknowledgement safeguards.

This work reuses the already bundled MIT-licensed `go-mysql-org/go-mysql` transport;
no additional driver or native client library is bundled. Database command-line
utilities are separately installed user tools. No UI/window or installed-archive
acceptance was run for this increment; completed native checks are explicitly
headless. Earlier release archives, including 0.4.0/build 13, are unchanged.

## Using the application

- The narrow strip on the left opens **Connections** (**⌘1**), **Files** (**⌘2**),
  **SQL Library** (**⌘3**) and **Investigations** (**⌘4**) as separate resizable
  panels. Click the active section or press its shortcut again to hide it.
  Change or clear each binding in **Settings → Shortcuts → Sidebar Panels**;
  the strip shows icons and names, with current bindings in tooltips. The commands are
  also in the **View** menu. With editor focus, **⌘F** opens local Find;
  with grid focus it searches loaded result cells. **Find in Connections** is a
  separate menu command with a configurable shortcut.
- **⌘N** creates a PostgreSQL, MySQL, Cassandra, or MongoDB profile. The wider editor separates General, SSH, TLS and Options. Test Connection checks unsaved settings and closes its temporary session; Stop Test cancels the check. Save stores the settings; Save and Connect opens a connection. Passwords use macOS Keychain by default; a local CLI can supply dynamic passwords. Settings live in `~/Library/Application Support/DBeer/connections.json`.
- In **General**, paste a `postgresql://`, `postgres://`, `mysql://` or JDBC-prefixed address into **URL** and choose **Use URL**. Single-host URLs support an explicit database, optional user/password, port, IPv6 and encoded values. PostgreSQL accepts `sslmode` and `sslrootcert`; MySQL accepts `ssl-mode` (or JDBC `sslMode`) and `ssl-ca`. Unsupported options and TLS modes are rejected. Omitted credentials and TLS options keep their current field values. The URL preview excludes passwords; imported passwords move into the Password field and use Keychain on Save. Apply or reset a pending URL before saving or testing.
- **⌘T** creates a SQL tab. **⌘Return** executes the selection or the statement at the cursor; **⇧⌘Return** runs the entire script sequentially until the first error or Stop. The editor supports highlighting, line numbers, undo, completion, and navigation to PostgreSQL error positions. After connecting, user table, view, schema, function, and column names load automatically for completion without expanding the tree; columns respect tables and aliases in the current query. Suggestions appear while typing and with **⌃Space**; profile Refresh updates metadata.
- The tree loads on demand and provides search, Refresh, structure, definitions, Copy Name, and Generate SELECT. Double-click a table to select an existing data view or load its first 200 rows; Open in New Tab creates an independent view. Filtering and sorting run on the server; pagination uses the primary key for stable ordering without automatic COUNT queries.
- Double-clicking an editable cell creates a local change. Insert Row, Delete Selected, Preview SQL, Apply, and Discard manage the batch. Apply uses a separate transaction and checks original rows under locks. A conflict or constraint error rolls back the entire batch. An unknown COMMIT outcome blocks another Apply until the outcome is checked and data is reloaded.
- Supported single-table SELECT results can open their source row by the complete primary key. Results containing every source column exactly once can stage cell updates through Preview/Apply; aliases and column order are preserved. JOIN, CTE, aggregate, UNION, computed or ambiguous results, views, and tables without a primary key stay read-only with a reason. MySQL editing requires InnoDB.
- Copy cells, rows, and ranges with **⌘C** or the context menu. Export Loaded saves rows already received. The separate **Run to File** action executes one statement once and publishes the complete file only after successful completion.
- **⌘O**, **⌘S**, and **⇧⌘S** open and save UTF-8 `.sql` files. Workspace changes are saved after one second of inactivity. History is enabled by default: 1,000 entries retained for 30 days. Query → SQL History can disable or clear history, or clear restored documents. Restoration never connects to a database or executes SQL.
- Connections → Import/Export Connections transfers profiles without passwords or private keys. Import shows a preview, creates new UUIDs, and requires selecting any missing or foreign CA while preserving the TLS mode. Portable files accept POSIX, Windows drive and UNC CA hints; foreign hints require explicit local remapping.
- Closing a tab, profile, or the application offers to complete transactions and apply/discard changes; Cancel keeps the window open. DBeer → Settings (**⌘,**) selects System/Lager/Porter.

SQL NULL, empty strings, the text NULL, and DEFAULT remain distinct. Column order and duplicate names are preserved. JSON uses metadata and value arrays, exact numbers are strings, and binary values use Base64. CSV uses UTF-8 and a selected NULL marker; a collision requires choosing another marker. Display is limited to 1,000 rows and 8 MiB with an explicit truncation notice; complete Run to File exports have no such limit. Statement timeout is 30 seconds.

The script splitter handles strings, comments, PostgreSQL dollar quoting/BEGIN ATOMIC, MySQL DELIMITER, and CQL batches and `$$` function bodies. SSH tunneling and local MCP agent access are supported. psql/mysql/cqlsh client commands, COPY streams, LOAD DATA LOCAL, and arbitrary application plugins are unsupported.

## Catalog metadata

PostgreSQL, MySQL and SQLite catalog browsing, object search, structure inspection
and ER loading collect metadata beyond the ordinary result display limit. Each
paged collection retains one immutable observation. Composite foreign keys keep
every ordered column pair together. PostgreSQL uses a read-only repeatable-read
capture; MySQL rechecks its observation, and SQLite checks its schema version.
Access failures, concurrent changes and server metadata warnings remain explicit.

Captures allow up to 100,000 rows per collection and 64 MiB of private temporary
storage per service session. Engine-specific lower limits can apply. Reaching a
limit leaves an incomplete observation and requires narrowing the scope. Loading
finishes by releasing its temporary observation; expiry and disconnect also clean
it up. Existing ER selection and layout limits still apply. Workspace restoration
keeps metadata unloaded until an explicit action.

## Choosing referenced records

Open an editable foreign-key cell and choose **Choose Related Record…** in its
editor or context menu. Declared PostgreSQL, MySQL and SQLite foreign keys support
this picker, including composite keys. Eligible PostgreSQL/MySQL SQL results use
the same [source-row editing rules](#sql-result-source-rows-and-editing): a complete,
verified single-table projection and an idle source session. Aliases and shuffled
result columns retain their verified source-column mappings.

On an opted-in DuckDB profile, select a declared relationship on an eligible
`main` table. The picker reads through the original managed table tab. For
a composite relationship, choose a referenced key column to search. Enter an
exact value of its native type. Selecting a record stages all the mapped key
parts together. Use Preview and Apply to write the row.

Choose a search column and descriptive **Display Columns**. Text searches can
match part of a value; **Exact Match** supports exact text, numbers, UUIDs and
Base64 binary keys. For SQLite exact searches, explicitly choose Text, Integer,
Real or BLOB storage to match the stored value, including heterogeneous `ANY` and
typeless keys. Key values are always shown, with the complete selected key
available for inspection. Results load in pages of 200, up to 10,000 per search;
permission failures and incomplete results remain visible. Narrow the search
when a limit is reached, or use **Stop** to cancel its current read.

**Stage Related Key** places all composite-key components into one local row
draft while preserving the original values. Review **Preview SQL**, then
explicitly **Apply** to save it. Selection checks the captured source row,
result, profile and session, and rejects protected columns. Search reads remain
separate from SQL-tab transactions; opening restored documents never connects
or starts a picker search.

## Finding data across tables

Choose **Find Data…** in a connection's context menu to search PostgreSQL,
MySQL, MariaDB or SQLite table and view values, or persistent table values in
an existing read-only DuckDB file. Load schemas, select objects and choose
column types. Loading another schema adds its objects to the scope.
This workflow currently reports its client coverage limits for MongoDB and
Cassandra instead of searching their fields or partitions.

**Exact value** uses the existing typed table-filter predicates, with database
equality and collation rules. Choose Text, Exact number, Binary (Base64) or
SQL NULL; empty text and the text `NULL` remain distinct from SQL NULL. Exact
numbers retain their decimal text. SQLite exact searches require explicit Text,
INTEGER, REAL or BLOB storage. The separate **Contains text** mode searches
declared textual columns. Unsupported types and denied reads remain visible in
the column report.

DuckDB searches stored signed and unsigned integers, DECIMAL, Boolean,
temporal, VARCHAR, BLOB and UUID values. Each numeric operand must fit the
column's native precision and scale. Exact text, prefix and substring matches
use literal UTF-8 bytes. Ranges include both endpoints. The report includes
tables without a primary key. **Open Filtered Table** opens an eligible single
exact primary-key match in a new read-only tab on the same native file.
Partial results, substring searches and matches on one part of a composite
key remain observations. Run Find Data again after closing the search or
changing the selected file.

Search shows object progress and per-column observations, with at most 200
matching rows returned per column. A `200+` observation is a lower bound;
these output limits do not bound how much data the server may scan. Select up
to 100 objects, with at most 2,000 column checks per search, and choose a deadline
from 15 to 300 seconds. **Stop** cancels this search's current read. Completed
observations remain available, and the report distinguishes checked, skipped,
failed, stopped and unstarted scope.

For PostgreSQL, MySQL, MariaDB and SQLite, **Open Filtered Table** opens a new
data tab using the captured column predicate and original profile, even after
the search settings change. Search uses its own
read-only session, leaving SQL-tab transactions independent. Closing Find Data
or accepting Disconnect for its profile closes that session. Cancelling a close
decision or closing an unrelated profile preserves the search. Restoration does
not reconnect or replay a search; after helper failure, a fresh load or search
requires an explicit action.

## Data profiles

Select loaded grid cells to see their count, SQL NULL count and exact numeric
sum. **Profile Selection…** opens the frozen capture; the grid context menu's
**Profile Visible Column…** profiles that column across locally visible rows.
The matching-row filter retains original source indices. Profiles cover only
captured loaded rows and exclude database rows outside that scope. Apply or
discard pending edits and reload stale or uncertain results before profiling.

Integer and decimal sums, averages and extrema retain all supported base-ten
digits. Repeating averages appear as exact fractions. Arithmetic is bounded to
4,096 input digits/exponent magnitude and a work budget; profiles allow at most
100,000 cells and 8 MiB of captured values. Native floating-point, unsupported
or mixed storage types show a reason instead of silently converting values.
Frequency distributions preserve original bytes and value/storage kinds,
including SQL NULL, text `NULL`, empty text, binary Base64 and SQLite native
values. The report displays the 20 most frequent representations with bounded
value previews and the remaining observed count.

On an actual PostgreSQL/MySQL/SQLite table profile, **Capture First-N Server
Sample…** offers an explicit fresh sample on a dedicated read-only connection.
Choose up to 10,000 rows and a 15–300 second deadline; **Stop** cancels that
capture's current read. Sampling uses the adapter's default table-browser order,
ignores the tab's filters, relationship restrictions and custom sorting, and
reads committed data independently
from SQL-tab transactions. It is best effort across pages, with explicit bounds,
partial coverage and capture times. It does not imply whole-table aggregates or
a representative sample. Pending
workspace close decisions preserve active captures. Accepting a close of the
source tab or Disconnect for its profile closes its owned sampler; unrelated
accepted closes and cancelled decisions preserve it.

On a DuckDB table, capture a fresh sample of one supported scalar column
through the connection that loaded the table. The read-only snapshot allows
up to 1,000 rows and 4 MiB, ordered by primary key when available. Choose a
15- or 30-second deadline and use **Stop** to cancel the sample. The sample
reads the full table scope independently of the tab's filters and sorting.
Reload the table when DBeer reports that the source has changed.

**Copy Report** copies rendered Markdown with scope and coverage. **Attach to
Investigation…** saves that frozen report in a new, saved or unsaved Investigation;
a failed save can retry the same block. Reopening a report never connects to a
database or repeats sampling.

## Repeatable data transfers

Choose **Create Table from CSV…** or **Copy Table to Connection…** in a
PostgreSQL/MySQL connection's context menu. CSV creation reads UTF-8 CSV/TSV,
suggests column names, types and nullability, and checks every input row. Review
or change the proposed types, exclude columns, then choose **Preview** and
**Apply**. Header-only files can create an empty table with explicitly reviewed
columns. Existing tables are never replaced. The existing table-level import
continues to append rows to an existing table.

**Saved mappings** retains parser options and column mappings for later use.
Mappings match source headers exactly and remain separate from file contents,
file locations, connection credentials and workspace restoration. Loading a
mapping always requires a fresh preview; it never starts a transfer. The append
import also offers this mapping library.

Table copying supports PostgreSQL/MySQL sources and destinations, including
transfers between the two engines. Describe the source, choose the destination
connection, schema and a new table name, then review the mapped column types.
Preview captures a consistent source snapshot into a private temporary workspace
and validates all mapped values before creating the destination. Apply uses this
immutable snapshot; subsequent source changes do not change the reviewed input.
Copying has no display-row or primary-key requirement. The workspace is limited
to 4 GiB, individual rows to 16 MiB and each operation to 15 minutes; limits stop
the operation explicitly. CSV creation allows an 8 MiB input file, 10,000 rows,
256 columns, 100,000 cells and 4 MiB of field values sent for validation.

The destination contains the reviewed columns and data. Source keys, indexes,
foreign keys, defaults, identity/sequence behavior, generated expressions,
triggers and grants are not cloned. These omissions appear in the preview.
MySQL receives portable JSON as validated text to preserve exact numeric and
text representation; timezone-aware timestamps become explicitly UTC
`DATETIME(6)`. Both engines reject timestamps beyond microsecond precision or
their supported year ranges. PostgreSQL uses native reviewed types.
Unsupported conversions require an explicit mapping
change rather than silent truncation.
PostgreSQL user-defined source types and non-InnoDB MySQL source tables are
rejected. Some other built-in source types use a TEXT proposal with a preview
notice; this workflow copies portable columns and values.

PostgreSQL creates and loads the table in one transaction. MySQL DDL commits
independently: an import failure can leave a newly created empty table, and the
result reports this explicitly. Stop only cancels this transfer's connections.
An uncertain commit blocks replay and requires inspecting the destination.

## Database dump and restore

Choose **Backup Database…** or **Restore Database…** in a PostgreSQL/MySQL
connection's context menu. Select the database, format, file and absolute path
to a compatible local utility. PostgreSQL supports plain SQL, custom and tar
archives with `pg_dump`, `psql` and `pg_restore`; MySQL uses SQL files with
`mysqldump` and `mysql`. Utilities are selected explicitly and are not installed
or downloaded by DBeer.

**Preview** checks the selected utility and server versions and freezes restore
input. PostgreSQL utility major versions must match supported servers 16/17/18;
plain SQL restoration additionally needs restricted-client support in psql
16.10+, 17.6+ or 18. MySQL utilities must match the server's 8.0 or 8.4 series.
Changing the utility, file, database or profile requires another preview.

Start shows the phase, available byte progress, completion state and exit result.
Archive restore can have indeterminate progress; DBeer does not invent a
percentage. Dump output is published only after successful completion and a
fresh destination identity check. Failed or cancelled dumps do not publish a
partial final file. Restore always requires confirmation: represented existing
objects can be replaced. DBeer does not create or drop the selected database.
Cancellation or connection loss during restore can leave an uncertain or partial
database result, which is reported without automatic reconnect or replay.

Credentials use private temporary client configuration instead of command-line
passwords. Client startup configuration and local file commands are restricted;
utility diagnostics are drained without recording SQL, results or credentials.
SSH forwarding retains the original PostgreSQL TLS verification identity.
PostgreSQL utility connections using `verify-ca` or `verify-full` require an
explicit PEM CA file in the connection profile. Preview privately retains the
reviewed CA bytes because utility startup uses an isolated home directory.
MySQL's verify-identity mode cannot be preserved by its command-line client over
the local SSH endpoint and requires a direct verified connection; verification
is never downgraded. Closing the operation cleans its private workspace and
terminates only its own child process group.

## Sessions and blocking

Open **Session Monitor…** from a PostgreSQL or MySQL connection's context menu.
Its separate window leaves SQL tabs available. Use **Refresh** to collect a new
observation, or enable the optional five-second refresh interval; automatic
refresh is off initially. **Stop** cancels the monitor's own collection.
Sort by session ID, query or transaction duration, or reported blocking counts.
Unavailable durations remain last in either direction. **Waiting only** also
keeps reported waits whose blocker cannot be identified. Click a session in a
blocking relationship to reveal it in the session list; endpoints outside the
visible observation remain explicitly unavailable.
The monitor uses a separate, read-only connection so a running query or open
transaction in a SQL tab does not prevent refreshing it. Observations include
visible sessions, current or last query text, reported durations and wait
dependencies. Monitoring never runs user SQL or terminates other sessions.
Closing the monitor releases its connection; observations are not saved or
restored. Helper failure keeps the previous observation visibly stale and pauses
automatic refresh. Use **Refresh** explicitly to reconnect.

Each refresh is a bounded, best-effort observation rather than an atomic server
snapshot. The monitor collects at most 500 sessions and 2,000 wait relationships;
query text is bounded to 4 KiB and may already be limited by the server. Missing
details and dependencies outside the visible session list remain explicit.

PostgreSQL uses `pg_stat_activity` and `pg_blocking_pids`, including lock holders
and sessions ahead in a conflicting wait queue. Server privileges determine
which other sessions' details are visible; `pg_read_all_stats` or `pg_monitor`
can provide broader visibility. MySQL uses Performance Schema process and lock
information. Query and transaction durations come from enabled, timed current
events and are converted from picoseconds to integer milliseconds. Completed,
unmatched, nested or uninstrumented events remain unavailable; process-list
state time is never substituted for query duration. The monitor does not change
server instrumentation.

MySQL reports InnoDB data-lock dependencies and confirmed metadata holder
conflicts involving an EXCLUSIVE table lock. Compatible holders are not labelled
as blockers. Other metadata lock modes, non-table objects and queue-priority
dependencies can remain unresolved, with pending sessions and coverage notices
retained. Access to Performance Schema tables and the `PROCESS` privilege
determine visibility. A successful process-list query is not treated as proof of
full server visibility. Collection limits, disabled instrumentation and restricted
visibility appear as notices. See the [PostgreSQL monitoring documentation](https://www.postgresql.org/docs/18/monitoring-stats.html)
and [MySQL process information documentation](https://dev.mysql.com/doc/refman/8.4/en/processlist-access.html)
for server-side visibility rules.

## SQLite

Choose **SQLite** in the connection editor, then **Choose File…** for an existing
local database or **Create Database…** for a new file. Creation is explicit and
never overwrites an existing file. Test Connection and Connect never create a
missing file. Profiles have no host, credentials, SSH or TLS settings. Portable
profiles contain only a filename hint and require selecting a local file after
import. Restored documents remain disconnected.

Each SQL tab owns a physical SQLite connection and its transaction, savepoints,
temporary objects and attachments. Run, Run Script, Run to File, saved query
parameters, history and the existing local execution policy are available.
Opening a database preserves its journal mode; new databases use SQLite's default
rollback journal. Foreign keys are enabled. Busy waits are bounded to 100 ms
without automatic retries, and Stop interrupts both queries and lock waits. Replacing the main or an attached file
requires disconnecting and explicitly reconnecting.

`ATTACH DATABASE '/synthetic/extra.sqlite' AS extra` opens an existing local file
only in the current SQL tab. `DETACH` removes it from that session. Attachments
are not restored or shared with the profile's catalog, comparisons or other tabs;
open a separate profile for those tools. Readonly profiles can attach existing
files for reading; each additional file is opened with SQLite's readonly mode.
ATTACH cannot create a missing file or enable writing through that connection. URI filenames, implicit creation through
ATTACH, network filesystems, SQLCipher, extension loading and user in-memory
profiles are unsupported. Transactions spanning attached files do not promise
crash atomicity when WAL is involved. MCP uses approved SQLite profiles and does
not permit attaching additional files or creating files through VACUUM.

After explicit SQL execution in autocommit mode, editor suggestions load tables,
views and columns from that tab's currently open main, TEMP and ATTACH schemas.
Unqualified duplicate names follow SQLite's TEMP/main/attachment lookup order;
quoted identifiers retain SQLite's ASCII case-insensitive matching. The tab keeps
its ordinary results. Open transactions reuse cached suggestions: automatic
metadata reads never start a deferred read snapshot. Schema-changing SQL or
ROLLBACK invalidates that cache. Use profile Refresh explicitly to inspect the
current transaction; completing the transaction refreshes suggestions normally.
Typing or restoring a document never connects or fetches metadata.
Disconnecting, changing the profile or running a new batch invalidates the prior
session cache; failed or limited refreshes show a notice. Metadata is bounded to
10,000 objects and remains a best-effort observation outside an open transaction.

The catalog shows main tables, views, columns, declared foreign keys, indexes,
triggers and definitions. Filters, sorting and saved views reuse the native table
browser. Ordinary, STRICT and WITHOUT ROWID tables with a complete, non-null
primary key support grid Insert/Update/Delete through Preview SQL and Apply.
Apply takes a dedicated write transaction and compares original typed values;
conflicts roll back the batch. Views, virtual tables, unsuitable keys and SQL
query result grids remain read-only. A missing exact-value capture blocks editing.

SQLite storage classes are retained per cell: NULL, INTEGER, REAL, TEXT and BLOB
remain distinct even within one column. Integer strings and binary64 REAL values
retain their stored precision; text bytes and blobs remain separate. The inspector,
clipboard, SQLite INSERT copying, JSON exports, snapshots and comparisons retain
these types. CSV cannot represent invalid UTF-8 text and refuses it explicitly.
SQLite's own type affinity and constraint rules still apply when writing values.

Create Table and Edit Structure use the existing draft and Preview/Apply workflow.
Supported changes use direct DDL or an explicitly reviewed transactional rebuild.
Rebuilds preserve supported columns, primary keys, rowids, AUTOINCREMENT sequence,
indexes and triggers, then check foreign keys. Ordinary column changes preserve
untouched CHECK/UNIQUE/FK clauses, collations, named constraints, generated
expressions and type aliases from the original definition. Generated values are
recomputed rather than explicitly inserted. Changes to referenced/generated
columns, key changes on complex definitions and view dependencies can still
require manual SQL. STRICT/WITHOUT ROWID properties remain intact.

Exact-value verification streams a sorted multiset of typed row hashes using
bounded memory and private temporary files, with a 256 MiB workspace limit.
Tables are not limited to the displayed row count or the earlier capture size;
quota or cancellation failures stop the transaction without truncating input.
The SQLite column editor offers native type choices; Apply refuses conversions
that change stored values or storage classes.

ER diagrams show declared relationships. CSV/TSV import appends to existing tables
with the current mapping, NULL rules and limits. SQLite-to-SQLite schema/data
comparisons retain independent capture intervals and exact storage classes.
Schema reports conservatively retain original definitions, so formatting and
mapped-name differences can remain visible. Synchronization creates supported SQL;
complex alterations remain manual steps. Nonzero REAL originals, including
infinities, use exact numeric guards together with storage-class checks; zero
REAL originals remain manual because SQL equality cannot distinguish signed zero.
REAL source assignments and copied INSERT values use exact binary64 SQL expressions,
including subnormal and infinite values; unpreservable payloads are rejected.
**Explain** shows EXPLAIN QUERY PLAN without fabricated costs or timing;
**Explain Analyze** is unavailable for SQLite.

## Local relationships

Open **Local Relationships…** from the catalog or a table's relationship actions.
Choose saved PostgreSQL, MySQL or SQLite profiles and exact table/view names,
then **Load Columns**. Add ordered column pairs for a composite mapping. **Suggest
by Name/Type** only creates an unconfirmed draft; inspect every pair, choose
**Validate Mapping**, then **Confirm and Save**. This reads the selected profiles'
current column metadata explicitly. It never creates a database constraint.

Confirmed mappings live in a private local library, separately from declared
foreign keys. Profile bindings exclude credentials and private keys. Opening or
restoring the library never connects. Changed or missing profiles, columns and
incomplete metadata require fresh validation; a profile name change alone does
not rebind a mapping. Delete removes only the local mapping.

From a stored row, choose a confirmed relationship to navigate exact captured
key values into an independent target tab. Every composite component retains its
native representation; NULL/DEFAULT keys and values with unavailable lossless
representations do not start a target read. The target database supplies equality,
affinity and collation. Cross-engine mappings involving SQLite require an explicit
bound storage choice. **Stop** cancels the owned read while retaining the source
and its draft. Unrelated navigation and cancelled close decisions preserve it.

ER diagrams show these mappings as distinct local links, with profile-qualified
external endpoints and visible stale/unverified notices. An external endpoint
does not claim its metadata was loaded. ER exports retain the local relationship
kind, original names and validation notice.

Same-profile SQL JOIN completion uses only confirmed mappings whose exact current
column declarations and comparison metadata match. Local suggestions are labelled
**Local confirmed relationship**, separately from server foreign keys. Common
PostgreSQL/MySQL text joins require compatible built-in types and the same verified
character set and collation. Custom/unproven comparisons keep a visible unavailable
reason in the library; navigation and ER remain available. SQLite local JOINs use
`target.column = +source.column`, retaining the target's actual affinity and
collation while removing source affinity, like a captured bound operand. Ordered
metadata preserves distinct NFC/NFD identifiers. Cross-profile mappings never
generate cross-server JOIN SQL. PostgreSQL/MySQL logical JOINs require schema-qualified source tables because the offline completion service cannot prove the current search path or default database; MySQL names must match exact case. Refresh the connected catalog explicitly to
refresh suggestions; completion itself cannot connect or read row values.

## ER diagrams

Choose **Open ER Diagram…** on a PostgreSQL, MySQL or SQLite table or schema in
the catalog. Use **Add Profile** and the **Profile** selector to combine saved
relational profiles in one diagram. Add tables by schema-filtered search or by
separate exact schema and table names, then choose **Build Source / Update Source**
or **Connect and Build** for that source. Selecting an area is a local draft;
opening or restoring the diagram never connects or loads metadata. Multiple
visible schemas/databases on the same profile may participate; each saved
connection's database context remains fixed.

Each source retains its own progress, errors, completeness, Stop and schema
observation. Loading or disconnecting one source retains the other sources'
facts and manual positions. Cards, inspectors and PNG/PDF/SVG exports identify
the owning profile, including equal schema/table names from different profiles.
The limits of 16 profiles, 100 tables, 10,000 columns and 1,000 relationships apply
to the whole diagram.

Legacy diagrams require **Review Current Binding…** before their first metadata
load. Changed or missing saved profiles remain visible and never fall back to
another connection. To move an object, select its destination profile and exact
schema/table, choose **Rebind Selected Table…**, then review the old and new
ownership. Rebinding preserves placement and clears incompatible metadata for
an explicit Build; existing destinations are not merged. **Remove Source…**
removes only that source's diagram tables. Saved profiles, databases and confirmed
local mappings are retained. Removing the original source leaves remaining
sources independently loadable and exportable after disconnected restoration.

Cards preserve catalog column order, native types, nullability and explicit PK
positions. One arrow represents one declared FK, directed toward its referenced
table. Relationship details retain every ordered pair in a composite key;
self-references, parallel keys and cross-schema targets stay separate. References
to tables outside the area offer **Add to Diagram**. Build loads outgoing FKs
for the selected source; cardinality and PK membership are not inferred. Declared
FKs stay within their actual profile. Cross-profile confirmed mappings keep their
distinct local-link style and do not generate cross-server SQL.

For an explicitly connected source, use a card's **Edit Structure…** or **Add
Foreign Key…** action, or **Create Table…** in Add Tables, to open the shared
structure editor. The exact profile, database context and table identifiers are
captured before opening; changing the diagram selection cannot redirect the
draft. Removing or rebinding a source or endpoint retires its structure draft,
even if you add the same identifiers again while confirmation is pending.
Metadata refresh and cosmetic profile-label changes retain the binding.
Loading a structure draft, **Preview**, data validation where available,
and **Apply** remain separate explicit steps. Preview and Apply use the same
fresh baseline, dependency checks, execution policy and SQL review as
catalog-initiated drafts. Apply requests any additional confirmation required by
that policy. Opening or restoring a diagram never connects for these actions.

A current confirmed local link between two tables on the same saved profile
offers **Create Foreign Key…**. It copies the ordered exact column mapping into
a new foreign-key intent; choose a new constraint name and review Preview.
The local mapping is retained. Same-profile cross-schema references remain
subject to the shared adapter's key, type, visibility and privilege checks.
Cross-profile links, views and stale or unverified endpoints display the reason
they cannot propose a database constraint. SQLite admits bounded reconstruction
for simple tables; retained CHECK constraints and other definitions requiring manual reconstruction are refused by
the shared editor's Preview.

After a known terminal structure acknowledgement, matching already-connected
diagram sources refresh their facts while retaining manual positions, collapsed
cards and other profiles' metadata. A completed table creation adds its card to
the originating diagram; a fully acknowledged rename retains the original
card's presentation under its exact new name. Partial results keep their
execution report and require explicit review of remaining changes. Unknown or
in-progress outcomes leave facts stale for explicit inspection and reconciliation;
DBeer never repeats a DDL step automatically. An acknowledged table removal keeps
its local card with unavailable metadata until you remove it from the diagram.

For a connected profile, **Find Neighbours** explicitly discovers a selected
table's declared incoming and outgoing relationships. Sources with the same
constraint name remain separate, including self-references and cross-schema
references. Add chosen neighbours to the draft, then **Build / Update** to load
the expanded area. Discovery never adds tables or rebuilds the graph automatically.

In **Add Tables**, **Discover Schema** lists table names in the exact schema or
database; **Discover All Visible** walks the visible schemas/databases on the
current connection. Names appear progressively with a scope report. Name discovery
retains at most 256 schemas and 10,000 table names and has a 120-second deadline.
Neighbour discovery retains at most 1,000 source tables and 1,000 relationships.
**Stop** cancels the owned metadata request and keeps a partial observation.
Denied, missing, incomplete and stale metadata remain explicit; unavailable
sources are not treated as proof of no relationships.

These are client observation limits. The helper may finish an initial immutable
metadata capture before the first page reaches the client, so page progress and
retained-name bounds do not bound server catalog scan cost. Permissions determine
visibility. Opening or restoring a diagram never starts this discovery; choose
candidates, **Add** them to the draft, then **Build** explicitly. The selected
area still has a separate 100-table limit.

Drag cards to preserve manual positions, drag or scroll the background to pan,
and pinch, Option-scroll or use the toolbar to zoom. **Fit All**, **Focus** and
**Auto Layout** help navigate the graph; **Reset Layout** clears manual placement.
Arrangement runs in a cancellable background task over captured graph facts.
Manual positions survive ordinary Auto Layout; moving a card or changing the
selected area retires an obsolete arrangement before it can replace newer work.

The diagram's **Export** menu saves PNG, PDF or SVG. Choose **All Tables in
Diagram** or **Selected Table**, Light/Dark appearance and a 1×, 2× or 3× PNG
scale. Selection, manual positions, collapsed cards and loaded facts are captured
when Export is chosen, before selecting the destination. Export works with a
disconnected diagram and uses its captured metadata; unloaded, partial, stale and
unavailable facts remain visible in the legend. It never reads table rows or
connects to fill missing facts.

The exported area includes relationship routes, external profile labels and a
coverage legend. Declared foreign keys and confirmed local relationships retain
their distinct styles and validation notices. Long labels use an explicit **…**;
control characters and backslashes use reversible escapes. Original UTF-8 names,
ordered key mappings, column details, metadata states and positions are embedded
in each format's metadata. These notices also describe columns hidden by collapsed
cards and relationships outside the selected area.

Choose a new filename; existing files are kept. Rendering and file verification
run in the background with **Stop Export** and guarded publication. Cancelled
close decisions and unrelated tab navigation preserve active exports. Accepted
closure or Disconnect of their source and application shutdown wait for owned
cleanup. Captured external local-link endpoints also retain their source owner.
During a profile Disconnect decision, existing exports keep running; new exports
wait only for decisions involving their captured owners. Changed source identities
stop an outdated export; concurrent destination
changes are preserved. Confirmed exports remain saved, and the menu becomes
available again after failed or cancelled work finishes cleanup.

Exports allow at most 16 MiB of text/metadata and 64 MiB of encoded output. PNG
images are limited to 16,384 pixels per side and 32 million pixels in total.
Very large vector arrangements are also bounded. Select fewer tables, collapse
cards or reduce the PNG scale when an export exceeds these limits.

The table list and relationship details provide keyboard-accessible navigation.
**Open Data**, **Open Data in New Tab** and **Show Structure** reuse the existing
catalog actions; diagram loading itself never reads table rows.

The bell menu offers **Observe Schema Changes** for a connected PostgreSQL or
MySQL diagram. Enable it explicitly, then Build to refresh the diagram baseline.
Observation uses its own readonly connection. Changes mark metadata stale;
**Build / Update** explicitly refreshes the graph. **Stop Schema Observation**
releases that connection. A changed profile or selected area, connection failure
or incomplete observation stops collection and leaves a notice. Observation is
session-only; reopen a saved diagram and enable it explicitly when needed.
Pending or cancelled close decisions preserve active Build, search, discovery and
observation. Accepted closure or disconnection of their source ends that work.

For PostgreSQL, **Review Notification Installation SQL…** opens the exact setup
script in an ordinary SQL tab. Review it and use **Run Script** through the normal
execution policy. Installation requires a PostgreSQL superuser and creates the
`dbeer_schema_watch_v1` schema, function and database-wide DDL event trigger.
Committed DDL notifications are collected on the observer's connection. The
expected function, schema marker and unfiltered trigger identity are checked;
an altered or tag-filtered installation requires explicit inspection.
**Review Notification Removal SQL…** opens guarded removal SQL for the same
review and execution flow. The installed server objects remain until removal.

MySQL checks fingerprints of the selected tables' columns, foreign keys and
indexes every five seconds. Collections are bounded, separate best-effort reads.
Permission gaps, server warnings and changing or limited metadata remain visible;
these observations require a fresh explicit Build before relying on the graph.

Diagrams retain at most 100 selected tables, 10,000 columns, 1,000 complete FKs
and 16 MiB of normalized metadata. Existing per-response catalog limits still
apply. Missing, denied, truncated and stale metadata remain visible limitations;
failed collections never become an assertion of no relationships. Metadata is a
best-effort read rather than a transactionally consistent schema snapshot.
The workspace saves table selections, placement, collapse and viewport state with
private migration backups. Live metadata and session identifiers are not saved;
restored diagrams require an explicit rebuild. Diagrams do not edit structure or
relationships and cannot run SQL, edit result grids or export query results.

## Visual execution plans

In a PostgreSQL, Oracle MySQL or MariaDB SQL tab, choose **Query → Explain** for
the selection or current statement. **Query → Explain Analyze…** is a separate
action that executes the reviewed SQL on the selected session and can have side
effects. DBeer keeps the session's transaction context for that execution.
Supported servers are PostgreSQL 14+ and recognized Oracle MySQL 5.7+ for
estimated plans and 8.0.18+ for Analyze. MariaDB uses native JSON on verified
10.11 sessions from 10.11.9 and 11.4 sessions from 11.4.3. Unknown vendors and
unsupported versions show a reason.

**Execution Plan** keeps an expandable tree, selected-operation details, up to
three expensive operations and copyable **Raw Output** alongside the last
ordinary query result. Ranking uses the reported inclusive total time, or
per-invocation timing multiplied by loops. An estimated-cost fallback is
labelled when available. Inclusive parent and child work can overlap. Missing
metrics and never-executed operations remain explicit. A source or profile change marks the retained plan
as belonging to an earlier query. Viewing a plan never runs SQL.

Each request accepts one unwrapped SELECT, INSERT, UPDATE, DELETE or supported
CTE with explicit typed parameters. Select multiple fragments through the
existing batch chooser; each statement and setup command retains its separate
review. Locking reads and client commands remain unavailable; unknown read
functions still follow readonly/confirmation policy. Resolve pending grid edits
before Explain. The tab retains its physical session, temporary tables and
transaction; Stop waits for terminal recovery. Raw-only/limited results preserve
confirmed SQL completion, and a lost completion is never retried. The current
plan is held by its SQL tab. **Save Plan…** explicitly creates a local artifact.

### Data-changing Explain and Analyze

Estimated Explain plans INSERT, UPDATE and DELETE without executing the outer
DML. Planning can still evaluate routines. MySQL derived-table optimization can
invoke stored functions that change other data. Unknown or known-side-effect
routines retain exact review and read-only rejection, including in development
profiles. A read-only MariaDB session can refuse estimated INSERT with SQLSTATE
`25006`. DBeer reports the refusal and preserves the original SQL and the
session's read-only state.
PostgreSQL also supports data-modifying WITH bodies, including a SELECT whose
CTE changes data. SQLite offers estimated EQP only and may report no scan
operations for simple writes. MySQL and SQLite refuse data-modifying CTE bodies.

Actual DML Analyze requires write access and a separate confirmation, even in a
development profile. The review binds the exact diagnostic and typed values to
the source selection, target document, profile and session, options and current
transaction state. A changed state requires another review. PostgreSQL 14+
executes the target INSERT, UPDATE, DELETE or data-changing CTE. The supported
MariaDB series execute the target INSERT, UPDATE and DELETE once. A read CTE may
follow the INSERT INTO target as the source of INSERT SELECT, or appear in a
read subquery. Both supported series refuse a leading WITH before a top-level
write and CTE bodies that perform writes.
Oracle MySQL 8.0.18+ supports runtime iterator Analyze only for explicit multi-table
UPDATE and DELETE forms; the server suppresses their target row modifications.
It can still execute predicates/routines, acquire locks or cause external effects,
so a write-capable owner and exact confirmation remain required. INSERT and
single-table DML remain estimated only. The server behavior is explicit in its
[UPDATE iterator](https://github.com/mysql/mysql-server/blob/mysql-8.4.13/sql/sql_update.cc#L2248-L2252)
and [DELETE iterator](https://github.com/mysql/mysql-server/blob/mysql-8.4.13/sql/sql_delete.cc#L973-L977). DBeer never
rewrites a single-table statement to obtain Analyze support. SQLite has no actual
DML Analyze. See the [PostgreSQL EXPLAIN reference](https://www.postgresql.org/docs/14/sql-explain.html),
[MySQL EXPLAIN reference](https://dev.mysql.com/doc/refman/8.0/en/explain.html) and
[SQLite EQP reference](https://www.sqlite.org/eqp.html).

The only disposition is **current session**. DBeer adds no BEGIN, COMMIT,
ROLLBACK, savepoint or session-setting change. In an existing transaction,
transactional row changes remain pending for the user's explicit commit or
rollback. With autocommit, an acknowledged completed transaction is committed.
An idle MySQL session with autocommit disabled can start a transaction during
Analyze. Its target-row persistence stays **not executed** because target writes
are suppressed; the separate returned transaction state records the session
boundary. This does not promise that routines or external effects were absent.
Sequences, nontransactional tables, triggers and external effects may persist
even after a user rollback. DBeer does not promise that rollback undoes every
effect. An error can also leave a transaction failed, requiring user recovery.

The plan reports execution completion and persistence separately. A confirmed
statement stays completed if later connection cleanup fails. If the final
transaction acknowledgement is missing, persistence remains unknown. If the
execution acknowledgement itself is lost, the execution outcome stays unknown
and calls for a separate database check before another write. Analyze runs once
and retains the original evidence through any later observation. Plan-node output
rows, including ModifyTable output, describe the plan nodes. DML affected rows
remain unreported.

### Advanced plan metrics

Use **Graph** for a selectable parent/input diagram and **Flame** for operation
lanes by depth. Flame can show **Inclusive time**, **Estimated cost** or
**Proven exclusive time**. The lanes show each operation's own reported basis;
they are not a timeline or a partition of query wall time. Parent/child and
parallel observations can overlap. A missing selected metric stays unavailable
rather than silently changing to another measurement. **Tree** and **Raw Output**
retain the complete captured evidence. SQLite has a structural Graph, without
invented execution-time or cost lanes.

Row-estimate discrepancies compare estimated and actual output per invocation
only when their bases and measured loops are compatible. Zero rows and zero
time remain measured zeros; a zero denominator does not become an infinite
ratio. Parallel plans and potentially partial inputs beneath LIMIT, merge joins
or early-stopping joins are labelled explicitly and do not receive a confident
row-estimate error badge. MySQL JSON v1 logical/access estimates retain their original basis.

MariaDB reports actual rows per invocation, loop counts and inclusive total time
across loops when those values are available. Use the total directly in
**Inclusive time**. Select a table operation to see InnoDB page access, update,
read and prefetch counts, read time and old row versions read when the server
reports engine statistics. MariaDB omits zero members from a reported
`r_engine_stats` object, so those members display as zero. An absent object
leaves these counters unavailable. Logical nodes and unproven row comparisons
stay labelled separately. The current native capture leaves exclusive time and
worker or JIT breakdowns unavailable.

PostgreSQL details show reported buffer blocks, I/O time, WAL, planned/launched
workers and individual worker observations. Buffer counts and I/O time include
child work and all loops: do not add ancestors or multiply these counters by
loops. Blocks are not bytes, and buffer hits/reads are not distinct blocks.
Worker observations overlap the node totals. **Query JIT** includes the server's
aggregate across leader and workers; worker JIT remains separate, and Deform is
already included in Generation. These aggregates are not a query wall-clock
breakdown. Missing, disabled and unexecuted measurements keep their own states.

New PostgreSQL captures request VERBOSE in the same reviewed Explain statement,
including output expressions and per-worker evidence when the server reports
it. TIMING off still retains rows, buffers and whole-query time while node and
worker timing is explicitly disabled. Older helpers and saved captures remain
readable; absent advanced evidence is unavailable until another explicit
capture. Viewing an older plan never reruns it.

Exclusive time is exposed only for a recognized serial leaf with measured loops
and timing, where its inclusive time has no reported child work. Other nodes
show why exclusive time cannot be proved. DBeer does not subtract rounded,
parallel, materialization or otherwise overlapping child measurements from a
parent.

### Explain collection options

MariaDB uses its native JSON format for Explain and Analyze. If the helper
cannot normalize the response, **Raw Output** retains the captured JSON within
the response limits and keeps the original execution status.

After choosing the target SQL tab, review collection options supported by that
physical server. PostgreSQL 14+ offers BUFFERS and SETTINGS for estimated and
actual plans, plus WAL and TIMING for Analyze. PostgreSQL 17+ adds planning
MEMORY and Analyze SERIALIZE (none, text or binary). TIMING off still collects
actual rows/loops and whole-statement execution time; disabled node timing,
reported zero and an unreported measurement remain distinct. Options are bound
to the same single-use review as SQL, parameters, plan kind and target context.
See the [PostgreSQL 14](https://www.postgresql.org/docs/14/sql-explain.html) and
[PostgreSQL 17](https://www.postgresql.org/docs/17/sql-explain.html) references.

MySQL offers Automatic, TREE and JSON formats when the selected mode supports
them. Automatic chooses JSON on 5.7 and older 8.0, and TREE from 8.0.16. Analyze
starts at 8.0.18 and uses implicit TREE syntax through 8.0.20; explicit TREE
syntax starts at 8.0.21. JSON v1 preserves logical query blocks and table access
information; it is not an iterator tree, and join-prefix costs/counts are kept
as native evidence rather than invented per-iterator metrics. JSON v2 preserves
iterator structure and per-loop actual metrics. Unknown counts stay unavailable.
MySQL 8.0.18 does not evaluate SELECT-list expressions during Analyze (fixed
in 8.0.19), so its measurements exclude that work. MySQL 8.0.18–19 cannot stop
Analyze with KILL QUERY; cancellation may retire the connection after recovery
and keep an unacknowledged outcome unknown. These server limitations appear with
the options and remain in saved evidence. See the
[MySQL 8.0 reference](https://dev.mysql.com/doc/refman/8.0/en/explain.html) and
[Oracle bug 97296](https://bugs.mysql.com/bug.php?id=97296).

JSON Analyze requires MySQL 8.3+ and the existing target session's
`explain_json_format_version` to be 2. A cancellable read-only preflight checks
that setting before the analyzed SQL is sent. DBeer does not change it; choose
TREE or configure the session explicitly when JSON v1 is selected. The
[Oracle optimizer format description](https://dev.mysql.com/blog-archive/new-json-format-for-explain/)
and [8.3 implementation](https://github.com/mysql/mysql-server/blob/mysql-8.3.0/sql/opt_explain.cc)
document the JSON v2 Analyze path. Format is selected before execution. The
captured response is decoded in place. An unfamiliar or oversized response
retains captured **Raw Output** and the known completion state from the same
Analyze execution.
Saved plans preserve requested options and the observed format for offline use.

### Engine diagnostics

MongoDB tabs use the existing JSON find/aggregate request format. Choose
**Query → Query Planner** for optimizer evidence, or **Execution Statistics…**
for a separately reviewed execution of the read. The latter runs the winning
operation to completion. Output pipelines (`$out`, `$merge`), unknown commands,
JavaScript and bound parameters are rejected. Canonical Extended JSON retains
BSON types and document order in the captured output. MongoDB Explain ignores
the plan cache; stage estimates and document/key counters retain their native
scope and are not relational cost or exclusive wall time. Unsupported output
shapes remain visible in the captured evidence without rerunning the request.

Cassandra provides **Query → Trace Read…**, rather than an estimated relational
plan. Review the exact current/selected read and first-page scope before
execution. DBeer traces one server page of up to 200 rows using that tab's
physical session and saved read consistency. Later pages are not fetched.
Preparation and execution can produce separate trace sessions. A bounded,
cancellable collection reads `system_traces` at consistency ONE for at most
two seconds, retaining up to four sessions, 1,000 events and 1 MiB of event data.
Trace writes are asynchronous: missing permissions, expired traces and late
information remain unavailable or partial, even when coordinator duration is
present. Each source node's elapsed microseconds and coordinator duration are
different measurements; do not add them or derive exclusive/global timing.
Collection failure preserves the confirmed page outcome and never replays CQL.
Writes, batches, setup statements, unbound markers and unknown functions cannot
be traced through this read-only action.

SQLite's existing estimated EQP tree also shows its exact node, parent and
auxiliary fields, reported scan/search/sort strategy and original description.
The auxiliary integer is unused by SQLite. This adapter does not expose actual
scan statistics, planner costs, measured rows or execution timing; their absence
is explicit and **Explain Analyze** stays unavailable.

Engine diagnostics use distinct presentations and metric definitions. Explicit
private saves retain the original query and captured evidence in plan artifact
version 5; version 1–4 readers remain supported. Runtime execution grants,
application session/profile handles and connection/server settings stay out of
portable files. Opening or comparing saved evidence stays offline. A different
engine/diagnostic kind has no relational tree comparison; missing measurements
never become zero. Trace session IDs identify captured trace evidence rather
than live application sessions.

### DuckDB table storage

Open **Session Monitor…** on a connected DuckDB profile to refresh aggregate
memory, storage and WAL counters for the local instance. These figures
describe resources allocated by DuckDB. They can change during collection
and do not represent total process memory.

With either a read-only or a managed connection, use **Inspect Storage…** on a
persistent table. The report lists row groups, columns and physical segments
with their local row offsets, entry counts, compression and persistence.
The report reads the original connection and marks results beyond 200 segments
as partial. It omits stored values and leaves WAL data as it is.

To persist pending WAL pages, use **Review Checkpoint…** on an idle
connection with **Allow Reviewed Changes**. Close other owners first.
Review the selected file and outstanding WAL, then explicitly confirm
the checkpoint. Inspect storage again to see the new segment layout.

### Tuning recommendations and experiments

Tuning inspection uses a captured plan, its original SQL and typed bindings, and
fresh metadata for one explicitly qualified PostgreSQL14+ or Oracle MySQL8.0.30+ table.
A supplied or imported capture is evidence for discussion, never execution
permission. A complete supported numeric equality scan can suggest one
nonunique B-tree index; existing leading indexes and key ownership suppress
redundant advice. Incomplete catalogs, custom index/operator semantics and
ambiguous scans remain explicit limitations. MySQL uses the existing structure
editor's complete global SELECT/TRIGGER metadata visibility proof. No latency,
selectivity threshold or performance gain is invented from node counters.

For DuckDB, **Tuning…** inspects the latest eligible JSON Estimate on its
original read-only query tab. It checks a supported single-column projection
with up to sixteen equality predicates joined by AND against current table
and index metadata. For an eligible nonkey column with no
existing index, it can show one ART index suggestion with the estimated row
count from the plan. Inspection performs no changes and predicts no speedup.

Choose **Review Private ART Trial…** to compare the original SELECT
with and without the proposed index on a private copy. Review the actual
scans and result comparison. To test the proposal against a writable copy,
choose **Keep ART Draft in Workspace** when available. Connect to the
matching table with **Allow Reviewed Changes** and select **Review Tested
ART Index…**. DBeer checks the table content and definition again. The
trial gives no permission to create an index. Review the new SQL and
confirm Apply separately.

Repeated numeric equalities on the same column can propose an IN-list variant.
The original SQL and typed bindings remain intact. A proposal is unvalidated;
the optimizer may already produce the same plan. Adopting or editing a variant
does not execute it. Index changes open a new dedicated structure-editor
baseline and follow its fresh SQL preview and reviewed apply workflow.

Result validation is a separate, freshly reviewed operation. It accepts only
bounded simple column-projection reads from an idle session of one ordinary qualified table with
proven built-in types and operators. Functions, CTEs, joins, views, temporary
tables, locking, ORDER BY and LIMIT are outside this validator. It compares two
sequential observations in the same physical session, retaining exact native
SQL NULL, empty/text NULL distinctions, numeric spelling, binary bytes and
duplicate multiplicity while ignoring row order. Column/type changes differ.
An observed match proves only those captured observations, not logical
equivalence, a shared snapshot or improved performance. Open user transactions, uncommitted context and temporary tables are refused;
session state and concurrent changes remain relevant. Errors, incomplete
acknowledgements, cancellation or a row/byte/deadline bound are inconclusive.
Limits are at most 10,000 rows per observation, 4 MiB combined encoded native
rows and a 30-second execution deadline; adapter cancellation recovery can extend
the response interval. E2 metadata may use its own internal read-only observation transaction. No
transaction wraps the compared SELECTs, and there is no reconnect or retry.

PostgreSQL work_mem experiments require an already open transaction and an
exact reviewed SET LOCAL operation. A separate fixed read observes the current
work_mem inside that transaction without loading structure metadata or changing
transaction boundaries. The current value is rechecked before the
change. Values are explicit KiB within 64...1,048,576; they are per sort/hash
operation and worker, not a total query memory cap. Restoring the captured prior
value is another freshly reviewed operation. COMMIT/ROLLBACK ends the local
value, and rollback to an earlier savepoint can revert it. No automatic restore
or transaction commands are issued; a lost acknowledgement stays uncertain.
Other engine settings remain unavailable through this controlled experiment.

Saved-baseline comparison remains offline and labels incompatible request,
format, unit, invocation, partial-input, worker and parallel scopes. A plan
shape alone does not establish comparable timing or a result match. Background
collection requires explicit opt-in with bounded interval, executions, runtime,
retention and storage. Saved configuration restores stopped and disconnected;
starting binds the current profile, physical owner, exact SQL, typed values and
options. Editing that scope, stopping, deleting it or closing the workspace
retires collection and fences late replies. Default collection uses estimated
read-only admitted sources; it cannot reuse a blanket Analyze confirmation,
collect DML, change settings or connect on restoration. Captured files do not
carry live grants or credential/connection settings. SQL and query results are
not logged for the collector.

### Saved execution plans

Choose **Query → Saved Execution Plans…** to open the local plan library. Search
titles and baseline names, filter by Explain or Explain Analyze, and use
**Name / Baseline…** to label a saved observation. Select a second plan in
**Compare with** to inspect changes in shape, native details and reported metrics.
Duplicate matching candidates stay ambiguous. Identifiers and literal evidence
are compared by their exact UTF-8 bytes. Different engine, version, format, mode
or metric definitions are labelled so their values can be read independently.
Raw-only and limited captures retain their availability and completeness labels.

**Export…** and **Import…** transfer versioned `.dbeerplan` files containing the
original captured SQL, server output, normalized nodes and exact metric strings.
Recorded provenance includes the connection name, environment and an earlier-query
marker when applicable. Imports receive a fresh local identity. Saving, opening,
importing and comparing artifacts use local files. Plans share a local quota of up to 4,096 artifacts and 256 MiB with saved
operation evidence. Plans have a 16 MiB per-file limit; deletion is explicit.

An investigation's add-block menu offers **Saved Execution Plan…**, which inserts
a local Markdown reference. Open that link inside DBeer to read the artifact.
A result snapshot's **Plans…** button attaches or detaches saved plans through
separate link metadata. Plan deletion checks saved and unsaved investigations
and snapshot links; remove those references first and save the edited
investigation. The library also lists snapshot attachments with **Remove Link**. Unreadable reference metadata blocks
deletion until it can be checked. A confirmed file publication remains saved
when a later library refresh fails, and the library displays the refresh warning.

## Saved operation evidence

Use **Save Outcome Evidence** in a retained structure report or **Save Evidence**
in Session Monitor to copy the current observation into the local library.
Choose **Query → Saved Operation Evidence…** to search, open, import or export
versioned `.dbeerevidence` files. Saving is explicit and includes the reviewed
SQL or visible diagnostic SQL. Artifacts retain original step acknowledgements,
unknown outcomes, observation times and incomplete/stale notices. Opening a
saved report never refreshes live status, connects, reconciles or executes SQL.

Files contain the recorded engine, profile name and environment, with no
connection settings, credentials, session handles or execution grants. Imported
files receive a fresh local identity. Each file is limited to 8 MiB and shares
the saved-plan quota. Artifacts are immutable; later live changes do not rewrite
them. A known failed or rolled-back operation remains failed or rolled back.

A snapshot's **Evidence…** button attaches local evidence through separate link
metadata. An investigation's **Saved Operation Evidence…** block action inserts
a local reference that opens inside DBeer. Deletion checks snapshot links and
saved, unopened and unsaved investigation references. Remove the links and save
the affected investigation before deleting its evidence.

## Multi-object migrations

Choose **Compose Migration…** from a connected catalog to open **Multi-object
Migration**. Use **Load & Edit Object…** and **Stage Object Intent** for each
table. Each object keeps its exact target and existing typed structure draft.
The planner orders new referenced keys before foreign keys and dependent table
drops before referenced table drops; explicit `after` edges retain additional
user-selected ordering. Cycles require a separately reviewed phase.

External repairs are individual choices. **Load Owner** reads the selected
foreign-key owner; **Select repair for…** chooses that exact constraint for
a permanent removal or an explicitly authored replacement. Specify replacement
source columns, target table and target columns, including the reviewed new
names after table/column renames. The owner's own reviewed table rename carries
its stable object identity forward. No SQL text or replacement mapping is
rewritten automatically. PostgreSQL schemas and MySQL databases may differ only
within the same captured server/profile session. SQL for another profile is not
executable in this workflow.

Choose **Preview Migration SQL**, review every ordered unit, its exact SQL,
consequences and expected intermediate structures, then choose **Apply Reviewed
Migration…**. Expected structures bind each captured identity and fingerprint to
the exact prior reviewed transitions; server-generated fingerprints are observed
after acknowledgement. Every captured table is checked before dispatch. The
whole migration is not atomic. PostgreSQL copy reconstruction and each SQLite
reconstruction retain their proven transaction boundary; MySQL DDL commits
independently. Removing a foreign key creates a referential-integrity gap.
Concurrent writes can make its replacement fail, leaving earlier acknowledged
steps and the selected removal in effect.

**Check Execution Status** reads retained evidence from the original owner.
Failed, unstarted, cancelled and unknown intent remains visible. After partial
or uncertain execution, reconcile explicitly through **Reconcile Current
Structures**, then separately choose **Review Retained Intent for a New Plan…**.
Reconciliation observes the schema; it does not retry steps or reinterpret a
lost acknowledgement as success. An unknown physical connection is retired;
only its local retained status can be read. A new connection requires a fresh
explicit load, review and preview, with no automatic replay.

The **Migration** menu opens/saves portable `.dbeermigration` intent and exports
reviewed SQL. Portable files contain typed intent only, strip destructive consent,
and restore disconnected without credentials, session handles, plans or grants.
A fresh connected preview and confirmation are required. Exported SQL is a
manual script: it lacks the helper's freshness checks, preservation verification
and outcome tracking. Independently saved `.dbeermigrationreport` files retain
immutable reviewed steps and execution evidence; opening one never executes or
reconciles it.

Version 1 accepts at most 16 authored objects, 16 individually selected foreign-key
repairs and 32 captured tables, including incoming owners, referenced tables and
verified destinations. It bounds ordered units at 96, typed intent and generated
SQL at 1 MiB each, and the review at 6 MiB. Existing ordinary-table and server
limits still apply (PostgreSQL 14+, Oracle MySQL 8.0.30+, and SQLite `main`).
Repairs require complete native constraint evidence and preserve only ordinary,
validated, enforced, nondeferred foreign keys with default MATCH semantics.
Views, routines, expression dependencies, unsupported constraints or incomplete
metadata remain named prerequisites. Migration orchestration does not execute
arbitrary repair SQL, add hidden CASCADE, disable constraint checks, evaluate
expressions during Preview or inspect user rows. Existing SQLite reconstruction
keeps its disclosed dedicated-session settings wrapper and restoration checks.

## Table structure drafts

In a connected PostgreSQL, MySQL or SQLite catalog, use **Create Table…** on a
schema or **Edit Structure…** on a table. Prepare a local draft, choose
**Preview SQL**, then explicitly **Apply** the reviewed plan. Readonly profiles
can inspect and preview; the helper rejects Apply. Production writes, explicit
key/index removals or replacements, authored expressions and custom types require
confirmation of the exact plan. Enabling MySQL AUTO_INCREMENT on an existing
column also requires confirmation because it can change stored zero values.

The editor's **Draft** menu saves local typed changes in a versioned
`.dbeerstructure` file through **Save Draft** or **Save Draft As…**. Incomplete
fields, including expressions and qualified type references, can be saved for
later editing. Files contain engine, exact target names and typed intent with a
1 MiB limit. The current writer uses version 5 and reads versions 1–5. Save
checks the previous file version and preserves concurrent external changes.

Use **Open Draft…** in **Create Table…** for a matching schema or in
**Edit Structure…** for the exact existing table and engine. Replacing current
edits requires confirmation. Opening a file is local; explicitly choose
**Load Structure**, review the restored changes, then prepare a fresh
**Preview SQL** before Apply. Destructive choices require fresh selection.
Execution evidence is kept separately for the workspace session.

**Export Reviewed SQL…** saves the current preview or retained execution plan
with ordered steps and warnings. The file represents the captured plan; review
the current destination before executing it through the SQL editor.

Supported operations include ordinary permanent table creation, multiple
appended columns, explicit table/column renames, literal and expression defaults,
generated columns and identity options where the server supports them. Existing
columns offer **Keep existing** for untouched properties. PostgreSQL can resolve
an existing type by its exact schema and name, with fresh identity, definition
and USAGE checks before execution. Identity sequences retain exact start,
increment, minimum, maximum, cache and cycle settings. PostgreSQL generated
expression replacement requires version 17+; virtual generation requires 18+.

The structure editor also reports explicit operation capabilities for PostgreSQL
14–18 inheritance, declarative partitions, RLS/FORCE, typed and unlogged tables,
and Oracle MySQL 8.0.30+/8.4 partitioned InnoDB and MyISAM tables. The advanced
facts show the complete connected family, parents, native persistence/engine,
type binding, and policy names, commands and roles. A displayed capability is
observation; a fresh exact Preview and the existing Apply authorization are
still required. Imported/restored intent remains disconnected and carries no
catalog or execution authority.

PostgreSQL table renames, literal defaults, applicable nullability changes,
lossless integer/varchar widening and native index/key operations retain raw
policies, FORCE, ACLs, roles, type bindings and all unaffected native properties.
Local column/default operations name `ONLY`. Recursive parent column edits show
every affected descendant; inherited child columns must be altered through their
declaring parent. Partition parent normal indexes and primary/unique keys show
native child creation or attachment and exact removal effects. A partitioned
unique key must include every direct partition key in the affected tree; an
expression partition key cannot meet that requirement. Concurrent parent-index
creation remains unavailable in PostgreSQL; use the separate physical workflow
for supported concurrent leaf/ordinary indexes and partition management.

Advanced PostgreSQL foreign keys retain exact source/reference column mappings,
backing indexes, native cloned constraints and RI trigger bindings, including
partitioned and self references. Traditional-inheritance foreign keys are local
to the selected relation. A policy dependency can prevent column type/removal
changes; policies are never rewritten or disabled implicitly. Policy-filtered
SELECT results are not proof of whole-table representability or NULL absence.
The server validates reviewed DDL before transactional preservation checks and
COMMIT. Typed-table shape belongs to its composite type; the editor never emits
an implicit ALTER TYPE affecting other bound tables.

MySQL advanced edits retain the complete native partition/table suffix,
unaffected full column definitions, constraints/indexes, triggers and engine
properties. Applicable table/column rename, nullable append, literal defaults,
nullability, widening, indexes and primary/unique keys still need concrete
engine and partition-key checks. Already strict SQL mode is required; a rebuild
of existing AUTO_INCREMENT rows also requires already-present
NO_AUTO_VALUE_ON_ZERO. MySQL DDL implicitly commits, and MyISAM row writes are
nontransactional. The helper never changes SQL mode, silently removes a foreign
key, changes an engine or repartitions a table as a side effect of an ordinary
edit. Oracle MySQL partitioned InnoDB and MyISAM do not support foreign keys.

UNLOGGED persistence is retained explicitly: its data is not WAL-logged, can be
truncated after an unclean shutdown and is not replicated to standbys. Temporary
tables remain with their original physical SQL-tab session; the dedicated
structure connection cannot attach to another tab's temporary relation. Run
explicit SQL in the original tab when that session-local scope is needed.
Tuning inspection and result validation retain their stricter ordinary-table
boundary even when the structure editor can safely author an advanced kind.

Index drafts can use ordered column or expression terms. PostgreSQL supports
expression and partial indexes, INCLUDE columns, qualified collations and
operator classes with parameters, direction and NULL placement, and storage
options for BTREE, HASH, GiST, SP-GiST, GIN and BRIN. Installed access methods can
be selected when their bounded catalog metadata is available. Uniqueness uses
BTREE; NULLS NOT DISTINCT requires PostgreSQL 15+. Preview checks method-specific
constraints and binds referenced method/operator-class/collation metadata before
Apply. Preview does not evaluate authored index expressions. Legitimate native
planning and introspection callbacks remain supported.

For ordinary InnoDB tables, MySQL supports BTREE prefixes, ASC/DESC order,
functional terms, visibility and exact index comments, plus FULLTEXT and SPATIAL
indexes with their applicable column restrictions. HASH is rejected because
InnoDB normalizes it to BTREE. Use key operations for MySQL uniqueness so the
constraint and backing index remain one unit. Constraint-owned indexes cannot be
removed or replaced independently.
MySQL functional-index expressions retain their exact catalog text, but their
unresolved dependencies keep schema comparison indeterminate and require manual
review even when two captured expressions are identical.

Indexes with properties outside the exposed definition remain read-only with a
concrete prerequisite. This includes PostgreSQL index comments, non-default
tablespaces, cluster/replica-identity flags and custom statistics, and MySQL
FULLTEXT parsers, engine attributes or unrecognized index syntax. Their raw
metadata stays bound to the baseline; eligible additive operations preserve it.
No hidden property is silently discarded during replacement. Changing a draft
invalidates its Preview; imported index intent requires fresh loading, capability
checks and exact-plan confirmation before Apply.

Supported primary/unique/foreign keys can be added, explicitly removed or replaced. Foreign keys preserve composite order,
require a supported referenced primary/unique key and matching types/collations,
and show any required MySQL supporting index as an explicit step. MySQL
AUTO_INCREMENT likewise requires an explicitly selected leading key. Before
replacing its only supporting key, add an alternative leading index in a
separate reviewed plan. Enabling AUTO_INCREMENT on existing data may replace
stored zeros unless the captured SQL mode includes NO_AUTO_VALUE_ON_ZERO; DBeer
does not scan values or change SQL mode during Preview.

SQLite supports creation with expression defaults, generated columns and an
explicit single INTEGER primary key for AUTO_INCREMENT. Native ADD COLUMN can
append eligible nullable columns and virtual generated columns. Stored generated
columns, expression defaults or identity added to an existing table, and changes
requiring table reconstruction, are rejected with a prerequisite reason. Review
SQLite renames separately from other edits; modern dependency handling requires
legacy_alter_table=OFF. DBeer does not silently change that setting.

Preview reads catalog metadata and checks expression boundaries; it never runs
DDL, evaluates authored expressions or calls custom type input/output or typmod
support routines. Expressions must fit one balanced slot; comments, parameters
and backslash escapes are rejected. Expression text is never rewritten to repair
references. PostgreSQL metadata that would need custom support code retains raw
catalog evidence and is explicitly unavailable for affected changes. Ordinary
safe enum/domain types remain eligible. MySQL catalog literal escaping is decoded
only for comparison. Some MySQL 8 NO_BACKSLASH_ESCAPES expressions with doubled
apostrophes are rejected because of a reproduced server parser limitation.

PostgreSQL editing requires 14+ and Oracle MySQL editing requires 8.0.30+.
Unsupported properties or incomplete dependency visibility block the affected
operation. MySQL rename/type dependency proof requires direct global SELECT and
TRIGGER metadata visibility without active roles or partial revokes; narrower
accounts retain eligible additive and narrow column operations. A proven
unrelated direct column reference can permit a rename while an uncertain or
dependent expression still requires an explicit reviewed migration. Catalogs
cannot prove the absence of dynamic SQL dependencies. Backfills and physical
reordering use the separate reviewed workflow described below.

Destructive drafts can explicitly remove a table or column and convert ordinary
built-in columns. Review each named dependency and data-loss consequence before
confirming the exact current plan. Dependent keys and indexes must be removed
explicitly; external foreign keys, views, triggers and unproven expression
dependencies block affected operations. No CASCADE removal or disabled checks
are generated. PostgreSQL supports narrowing, a separately authored USING
expression and exact qualified collations. USING is not evaluated by Preview;
it can run user code and change every value during Apply. Drop an existing
DEFAULT in a separate plan before conversion. Custom storage/compression policy
and custom-type conversions require an explicit reviewed migration. PostgreSQL
database encoding cannot be changed with ALTER COLUMN.

MySQL supports narrowing, signed/unsigned integer or decimal conversions and
exact column character-set/collation changes. A charset change requires the
matching target collation; DBeer does not choose an implicit default or change
SQL mode. Review truncation, rounding, range, character replacement and changed
comparison semantics. Strict mode can reject a conversion; permissive mode may
coerce stored values. PostgreSQL USING is unavailable for MySQL.

SQLite supports native DROP TABLE and DROP COLUMN on ordinary tables, with
DROP COLUMN requiring SQLite 3.35+. Incoming foreign keys and retained schema
references block deletion. Existing indexes must be explicitly removed before
dropping their columns, and primary/unique/reference clauses require a separate
reconstruction. The remaining exact native values are verified during Apply.
Direct type, USING, signedness and per-column encoding conversions are not
provided by SQLite ALTER TABLE and require a separate reconstruction plan.

Backfill, physical column order and explicit reconstruction use an exact reviewed
plan with separate destructive permission and confirmation, including in a
development profile. Review the full SQL, locks, copy costs and consequences.
Preview reads catalog metadata only; it never scans data, evaluates backfill
expressions or invokes custom type support code. A required appended ordinary
built-in column can have an explicit backfill expression, without DEFAULT,
generation or identity. Set a persistent DEFAULT in a separate plan. Every
required appended column needs its own backfill. Reordering lists every retained
and appended column exactly once and is reviewed separately from unrelated edits.

PostgreSQL and MySQL backfill displays independent ADD-nullable, UPDATE-NULL-rows
and NOT NULL enforcement steps. Each acknowledged step survives later failure or
Stop. Concurrent inserts can make final enforcement fail; functions and UPDATE
triggers can modify other values or external state. Such effects are part of the
explicitly reviewed write and may not roll back. MySQL requires an already strict
session SQL mode and does not change it. A separate validation request does not
evaluate arbitrary backfill code: the report marks expression acceptance and
side effects unavailable. It cannot authorize Apply or guarantee success.

MySQL physical reordering uses full captured column definitions and native
FIRST/AFTER in one ALTER TABLE with ALGORITHM=INPLACE and LOCK=EXCLUSIVE.
Explicit reconstruction includes native FORCE with the same algorithm and lock,
even with unchanged column order or when only virtual columns move. Moving a
virtual generated column on MySQL before 8.4 requires a separate COPY migration;
Preview rejects that native INPLACE limitation with a prerequisite.
Captured defaults, generation, identity, character sets, collations, visibility,
comments, keys, indexes and dependent metadata remain guarded and are checked
after acknowledgement. Unsupported attributes block Preview; the helper does not
discard them. The operation can rebuild the table and block other users. MySQL
metadata checks remain best effort against concurrent DDL, and lost acknowledgement
remains unknown. See the [MySQL ALTER TABLE reference](https://dev.mysql.com/doc/refman/8.0/en/alter-table.html).

PostgreSQL has no direct ALTER COLUMN position. Eligible ordinary tables use
transactional CREATE, INSERT SELECT, binary-value/multiplicity verification,
DROP RESTRICT, RENAME and exact retained primary/unique key and plain btree-index
recreation. Every retained catalog fact and ordinary column attribute is verified
before COMMIT. The relation OID and physical row locations change. This deliberately
bounded path requires ordinary built-in columns, default storage and privileges,
and no generation, identity, default expressions, owned sequences, incoming
foreign keys or other dependent objects. Custom permissions, statistics, comments,
security labels, publications, policies, triggers and unproven properties require
an explicit migration that preserves them. No CASCADE repair is generated.
See the [PostgreSQL column-position guidance](https://wiki.postgresql.org/wiki/Alter_column_position).

SQLite uses its established source-definition reconstruction: retained column and
constraint clauses keep their original text, backfill expressions appear in the
reviewed INSERT SELECT, and original indexes and triggers are recreated after the
copy. Copying does not fire those retained triggers. STRICT/WITHOUT ROWID behavior,
hidden rowids, INTEGER PRIMARY KEY alias behavior and AUTOINCREMENT high-water
marks are preserved. Apply verifies the complete retained schema and dependent
objects, exact typed values with duplicate multiplicity, requested order, sequence
counters and foreign keys before COMMIT. Views or definitions that cannot be
proven safe block reconstruction with a prerequisite. Foreign-key enforcement is
suspended only on the dedicated physical structure session, outside the
transaction, and its captured setting is restored and verified. Unknown COMMIT,
rollback or restoration state retires that connection; SQL-tab sessions are
independent. See the [SQLite generalized ALTER TABLE procedure](https://www.sqlite.org/lang_altertable.html#otheralter).

A failed or cancelled atomic reconstruction rolls back its executed statements;
later statements remain not started. Historical partial/unknown outcomes are
retained and never implicitly replayed. An older helper without the dedicated
reconstruction capability cannot receive a silently downgraded intent. Portable
drafts retain backfill text, exact order and reconstruction intent in writer
version 5 (readers 1–5), while saved evidence uses writer version 4 (readers 1–4).
Restoring either artifact remains disconnected and grants no execution authority.

**Validate Data** is a separate, explicitly confirmed read operation against
the exact preview ID and digest. Its displayed SQL, costs and limitations are
reviewed before scanning stored values. Checks use a read-only snapshot, are
cancellable and retain only exact counts, without row samples. Checks may read
the whole table and incur server CPU, I/O or lock waits. Arbitrary USING, custom
conversion routines and unsupported conversion semantics remain visibly
unavailable; they are never evaluated to guess safety. A passing historical
check does not prove future values, authorize Apply or guarantee DDL success.
Changing the draft requires a new Preview and fresh validation evidence.
Destructive authoring and validation require the helper capability advertised
for that engine; an older helper does not receive a silently downgraded intent.
The explicit Apply confirmation shows the plan ID, digest, SQL and consequences;
cancelling it sends no DDL. Saved structure evidence uses writer version 4, reads
versions 1–4, and retains historical consequences and validation reports
offline without a runtime session or execution grant.

An acknowledged DROP TABLE retains its review and execution history without
trying to reload the removed table. An unknown acknowledgement remains unknown;
explicit reconciliation can observe whether the original target is present or
absent, but never promotes observation into proof of execution or replays DROP.

Apply uses a dedicated session and bounded lock waits. PostgreSQL/MySQL statements
are independent execution units, and MySQL DDL can implicitly commit. SQLite
uses an atomic transaction for its plan and retains known rollback evidence.
Stop and Discard do not undo acknowledged changes. A later independent-step
failure retains earlier applied steps and leaves later steps unstarted. Lost
acknowledgements stay unknown even when a subsequent read finds matching schema;
DBeer never retries them automatically. Rename reviews retain the original target
and execution identity alongside the resulting target for explicit reconciliation.

**Check Execution Status** reads retained acknowledgements from the original
helper session. Recovered evidence must match the exact execution, reviewed
plan and SQL step count, and preserves any already acknowledged steps. The
lookup keeps the original session binding. An unavailable helper or missing
report leaves the outcome unresolved; matching schema alone cannot confirm an
uncertain execution.

**Reconcile** explicitly loads current structure before another preview. If the
original database connection is unusable, it waits for acknowledged session
closure or confirmed helper exit, then opens a fresh dedicated connection.
Execution reports and reviewed intent stay available through closure,
connection and loading failures. A successful load keeps those reports in
Execution History while the next draft receives a new baseline and preview.

Reviewed drafts, SQL and execution/observation reports remain in memory for the
workspace session, including after reconciliation or reopening a table. Closing
the application warns before forgetting unresolved evidence. Schema changes mark
loaded data and completion metadata stale without replaying queries or discarding
staged row edits.

## Table filters, sorting and saved views

Right-click a loaded table cell and choose **Add Filter Condition** to show only
that value, hide it, include the selected values in that column, or match SQL
NULL/non-NULL values. These actions add to the current filter draft. Use
**Apply View** to read matching data. Hiding a non-NULL value keeps NULL rows;
selected values keep SQL NULL separate from empty strings and the text `NULL`.
Existing AND/OR groups retain their meaning. Unavailable actions explain type,
engine or filter-size restrictions in their tooltips.

SQLite cell filters retain the loaded storage class and bytes for bound
operands. The filter editor labels these operands and offers **Edit as Text**
for an explicit text operand instead. Saved views and restored table documents
retain typed operands and require a compatible connected helper before Apply.
SQLite uses its normal comparison and column-affinity rules. Incoming-FK
navigation uses a separate, visible relationship restriction so matching child
rows follow the referenced parent's affinity and collation. Ordinary child-column
conditions remain additional filters. **Remove Relationship Restriction** stages
its removal in a loaded view; use **Apply View** to read the resulting rows.
A restored or failed view also shows the saved parent/key restriction and offers
removal without connecting or reading; **Load Data** remains a separate action.
Changing the selected profile preserves the restriction. An incompatible engine
or helper remains blocked until it supports the restriction or you remove it
explicitly.

Open **Filter** above a loaded table to prepare conditions and sorting
without reading the database. **Apply** starts one read from the first page;
**Reset** restores the last applied settings. Header clicks edit the sort draft,
and multiple sort columns show their priority and direction. Apply or reset a
draft before changing pages or following a relationship.

PostgreSQL, MySQL and MongoDB support nested **All (AND)** and **Any (OR)** groups,
up to 32 conditions and four expression levels. Sort columns can be reordered and
given independent directions. MongoDB values use JSON/Extended JSON; BSON null
and missing fields retain their existing distinct behavior. Cassandra accepts
AND only, with the existing scalar key/index filters and one eligible clustering
sort column; it never adds `ALLOW FILTERING`.

**Saved Views** stores named filter/sort configurations for one connection profile
and exact table, view or collection. Select a view to fill the draft, then Apply
explicitly. Save New, Update Selected, Rename and Delete manage local entries;
missing fields remain visible for correction. Views are private local data under
`~/Library/Application Support/DBeer/TableViews/`, with no profile transfer or
cross-connection copying. Applied settings, including relationship restrictions,
survive workspace restoration in format v13; saved-view libraries use format v2.
Older application versions reject these formats instead of silently losing a
restriction. Unapplied drafts last until the tab closes and are not restored.
Restoration never connects or reads data. Rows retained after a failed changed
view are identified as belonging to the previous read.

## SQL result source rows and editing

For supported PostgreSQL/MySQL SELECT results, select one row and choose **Open
Source Row** to load its complete row in a new, independent table tab. The helper
verifies the table and column origins using server metadata and requires every
primary-key column, including composite and binary keys. Display aliases never
identify a source table or column. A projection containing the complete key can
open its source row even when it omits other columns. Server support and current
source metadata determine availability. Editing also respects the connection's
readonly policy. Incomplete source metadata keeps the affected action unavailable.

A direct SELECT containing every table column exactly once can edit supported
cells through the existing **Preview SQL**, **Apply**, and **Discard** controls.
The original column order is reconstructed for conflict detection; NULL, empty
text, exact numbers and binary retain their existing representations. SQL result
editing supports cell updates; insert and delete remain table-tab operations.
Apply uses a separate transaction with the existing locks, original-row checks
and execution policy. It never reruns the captured SELECT. After success the
result is marked stale; use Run explicitly to refresh. A conflict or unknown
commit keeps local changes and blocks another Apply until they are discarded and
a fresh result is loaded. Discard alone never executes SQL. Pin and export are
unavailable while edits are pending or the result is stale.

This first slice requires an idle source session and exact, roundtrippable
original values. Temporary tables, PostgreSQL inherited/partitioned tables,
missing or ambiguous keys, and unsupported query forms remain read-only. Types
whose SQL output requires extra storage evidence (including contextual or lossy
representations) use **Open Source Row** when their key is exact, then the table's
existing safe editing workflow. An active SQL transaction is never reused or
implicitly committed for these actions. Restored documents and offline snapshots
do not retain source-row permissions or editing state.

## MongoDB

MongoDB uses the [official Go driver](https://www.mongodb.com/docs/drivers/go/current/).
Choose MongoDB when creating a profile. General accepts comma-separated seed
hosts with one shared port; the database and user are optional. Options includes
the authentication database (default `admin`), automatic/SCRAM-SHA-256/SCRAM-SHA-1
authentication, replica set and direct connection. Passwords stay in Keychain or
the local password command. TLS supports `disable` and `verify-full`, including
a custom CA. SSH requires a direct connection to a single logical host.

The editor accepts one JSON request, with an optional `database` override:

```json
{
  "database": "demo",
  "collection": "orders",
  "find": {"price": {"$gte": {"$numberDecimal": "10.00"}}},
  "sort": {"createdAt": -1},
  "limit": 200
}
```

Use `"aggregate": [{"$match": {}}, {"$group": {"_id": "$region", "count": {"$sum": 1}}}]`
instead of `find` for aggregation. `find` also accepts `projection`; sort order
follows JSON key order. JavaScript, mongosh syntax and arbitrary database commands
are rejected. `$out` and `$merge` are output stages and pass the same execution
policy as other writes. Production requires confirmation; local readonly blocks
them. Driver retries are disabled, and interrupted output operations disclose
uncertain outcomes when applicable. MongoDB roles provide server-side protection.
SQL transaction commands and document grid editing are unsupported.

Collections open as complete BSON documents in a `document` column. The inspector,
loaded exports, snapshots and Run to File retain Canonical Extended JSON, including
ObjectId, int32/int64, Decimal128, dates, binary subtypes, timestamps, nested values
and legacy BSON types. BSON null, missing fields, empty strings and `"NULL"` remain
distinct. Field metadata and suggestions are sampled from at most 32 documents;
they are not a schema. Completion supports collection names, sampled field paths,
query/aggregation operators and Extended JSON type wrappers, while typing or with
**⌃Space**. Editing or completion never executes the script.

Collection browsing uses 200-document sequential cursors, bound to the tab,
collection, filter and sort, with a five-minute client expiry. Filter values use
JSON/Extended JSON, including quoted strings. **Sort Documents** in the filter
panel chooses a sampled field and direction; JSON scripts support compound sorts.
Pages do not provide snapshot isolation. Interactive scripts retain at most 1,000
documents or 3 MiB of encoded rows; larger documents require Run to File. Run to
File streams the full result, subject to an explicit query limit and timeout.
Restored tabs remain disconnected and restart from their first page on explicit
Load Data. MongoDB schema and live table-data comparison are not supported;
saved BSON results can use exact snapshot comparison.

## Workspace restoration

DBeer restores SQL, table/view, snapshot and investigation tabs in their saved
panes and order, with each pane's selection, titles, SQL text and original
connection bindings. Table tabs keep their schema/table reference, page, server
filters and sort order. They initially show this context with an explicit
**Load Data** action. SQL tabs remain
disconnected until Run; table tabs remain disconnected until Load Data or Refresh.
A missing connection stays unavailable until you explicitly choose a replacement.
PostgreSQL/MySQL reopen the saved page on loading; Cassandra and MongoDB start
from the first page because their server cursors cannot survive a session restart.

Sessions, transactions, running operations, live results, cursor tokens and pending
grid changes are excluded. Snapshot and investigation tabs retain local artifact
references.
A recovered tab cannot resume an old Apply or repeat
SQL automatically. Text and browsing changes autosave without fetching table data.

SQL file bindings retain the last accepted file-content fingerprint and the draft
text independently. Local file observation resumes after restoration; clean
buffers adopt external changes, while changed drafts retain both versions for
review. Missing or unreadable files keep their editable drafts. Bindings without
a known fingerprint require **Save As**. No file operation connects to a database.

Workspace storage is v15, with exact private backups before migrating
v0 through v14. Formats before v8 start with their tabs in the left
pane; v8/v9 retain their saved pane layout. Nested horizontal and vertical splits
and each divider's position are preserved. V11 stores grouped applied filters and
migrates legacy filters as AND groups; unapplied browsing drafts are not restored.
V12 adds ER presentation, v13 relationship scopes, v14 native-value filter operands
and v15 multi-profile ER sources. Restored ER sources require explicit load.
Folder attachments and shared file identities are saved alongside
the views; each view retains its own connection binding. Existing history,
favorites and retention preferences are preserved.
Unknown document kinds, malformed state and future workspace versions are left
unchanged.

**File → Reopen Closed Tab** (**⇧⌘T**) returns the most recently closed SQL,
table/view, snapshot or investigation tab, including when no tabs remain open.
Up to 20 successfully closed tabs are kept in memory for the current application run.
Repeated reopening returns them in reverse closing order, in their former pane
and position where possible, and selects each reopened tab. Cancelled or rejected
closes are excluded.

Reopened tabs have fresh document identities and no session, transaction, live
result, cursor or pending edits. Snapshot and investigation tabs read their local
artifacts. SQL, connection reference, file binding and table browsing settings are restored
without reconnecting or executing SQL. Reopening
a view of an already open file uses its current shared buffer. Run or Load Data
opens a new session explicitly. Missing connections
require choosing a replacement. Rebind or clear the shortcut in **Settings →
Shortcuts**. The closed-tab list is cleared on application exit and by a successful
**Clear Drafts** action; it is never written to workspace storage.

## Split working panes

The workspace starts with one pane. A tab's context menu offers **Split Left**,
**Split Right**, **Split Up** and **Split Down**. A fresh SQL tab opens in a new
pane on that side, using the source tab's connection profile and focusing its
editor. The source tab stays in place; splitting never connects automatically.
Any pane can be split again. Each divider
can be resized independently. **Unsplit Current** moves the current pane's tabs
into its nearest sibling pane and removes only that split. **Unsplit All** brings
every tab back into one pane, keeping the active tab selected. Neither action
closes documents or database sessions.
Closing the last tab in a split pane removes that pane automatically. Closing
the final tab in the workspace leaves one empty pane.

The six commands are also in the Window menu and **Settings → Shortcuts**:

| Command | Default shortcut |
| --- | --- |
| Split Right | Command-Backslash |
| Split Left | Option-Command-Backslash |
| Split Up | Control-Command-Backslash |
| Split Down | Control-Shift-Command-Backslash |
| Unsplit Current | Option-Shift-Command-Backslash |
| Unsplit All | Shift-Command-Backslash |

Shortcuts are grouped by connections, sidebar panels, tabs/navigation, split panes, SQL files,
query execution, results/copying and history. Search by command or group name,
the assigned shortcut's symbols, or modifier names such as `Cmd+Shift+Backslash`.
Search follows current assignments, including cleared shortcuts (`unassigned`).

Each pane keeps its own selected tab. Drag tabs between pane tab bars or use
**Move to Pane** in a tab's context menu;
**Move Tab Left/Right** changes the order within a pane.
Moving a tab keeps the same document, session, transaction, running query, grid
draft and editor state. Opening a new independent table view retains its existing
separate-session behavior.

Editor and grid focus activate their pane. Run, Stop, Copy and Save resolve that
document, and toolbar actions address the pane containing the clicked control.
Previous/Next Tab cycles within the active pane. Pane placement, selections,
active pane and divider width survive restart without reconnecting to a server.

## Investigation documents

Open **Investigations** from the left strip (**⌘4** by default) to create or
reopen a local document in its own sidebar panel.
Give it a title, add Markdown, SQL or snapshot blocks, and use the table of
contents to select and reorder them. Markdown has editable source and a rendered
preview. The editor displays one selected block at a time.

Every SQL block has an explicit connection profile and its own working session,
including when several blocks use the same profile. **Run Block** executes only
the selected block through the normal SQL preview and execution policy.
**Run Statement** addresses its current statement. Choosing another block or
moving the parent tab retains existing sessions and transactions. An unbound or
missing profile requires an explicit choice before execution.

**Save** from a block writes the complete investigation, including all current
Markdown, SQL, profile references and block order. Closing a tab keeps its
document in the local library. Reopening creates fresh disconnected blocks;
restoration never retrieves credentials, connects or executes SQL. Live results,
sessions and transactions are excluded from saved content.

Snapshot blocks retain an artifact reference and editable explanation, and read
local pages only. Missing or damaged artifacts show an unavailable state while
keeping that explanation. Snapshot deletion checks saved investigations even
when closed, plus unsaved open changes; an unreadable library blocks deletion
until its references can be checked.

Storage accepts up to 4,096 documents and 4,096 blocks per document, with at most
16 MiB of text per block, 64 MiB per document and a 256 MiB encoded library.
SQL execution retains the normal query-size checks. Failed writes preserve the
previous library and leave current edits available for retry.

## PostgreSQL types

Expand a connected PostgreSQL profile's schema to find separate **Enums** and
**User-defined Types** groups. Open a type there or from search, or choose
**Inspect Type…** from its context menu, without finding a table or row that uses it.
The inspector shows **Definition**, server-ordered **Enum Values** and incoming
and outgoing **Dependencies**, together with the limitations of available
operations. Empty enum labels remain distinct from missing values. Partial or
unavailable metadata is shown explicitly; dependency lists describe direct
catalog references and cannot account for dynamic SQL. Shared cluster references,
such as role ownership, are outside the dependency list. Enum CREATE definitions
are reconstructed from ordered labels. Domain and composite definitions identify
their reconstruction limits; range, multirange and base types show their
properties when a complete CREATE definition is unavailable.

Under **Generate DDL**, choose a supported type rename, an enum value appended
at the end, or an enum value rename, then choose **Preview DDL** (**⌘Return**).
The preview shows the exact operation, source connection and destination pane
without changing the database.
**Open SQL Tab** creates a draft bound to the captured connection; ordinary Run
then applies the existing readonly, environment and confirmation policy.
**Back to Type** or **Cancel Preview** discards the preview; **Stop** cancels
its request. Viewing
and previewing remain available for readonly connections. PostgreSQL permissions
and type restrictions still determine whether execution can succeed.

The inspector uses the connected catalog session. Refresh, closing the inspector
or changing its connection invalidates pending responses. Review the generated
SQL before execution and refresh metadata afterward. A newly added enum value
cannot be used until its transaction commits. Enum value deletion and reordering
are not generated; extension-owned or derived types can have further limits.

## SQL folders and files

**Attach Folder…** in the SQL Folders sidebar adds an existing local folder.
Directories load as expanded and show `.sql` files; search matches names,
contents or both without opening database sessions. Search skips symlinks,
`.git`, build products and dependency directories, with explicit notices when
scan limits or unreadable files make results incomplete. Up to 32 folders can
be attached, and detaching a folder keeps its open files.

Opening the same path selects its existing view. **Open in New Tab** creates a
view of the same editable text with its own selection, connection and SQL
session. Edits synchronize across these views. Files preserve exact UTF-8 bytes,
including an existing BOM and line endings. Separate hard-link paths remain
separate file bindings because an atomic save can make their contents diverge.

DBeer observes edits, renames, deletion and atomic replacements such as Git
checkout. A clean buffer follows the disk version. A dirty buffer keeps the
local text and external version for **Compare Versions…**. Choose **Use External
Version**, explicitly **Replace External Version**, or **Keep Local Copy…** to
save the current view to another path. Other views keep their original binding
when one view uses Save As. A deleted file leaves an editable draft for Save As.

Every save checks the current disk version immediately before publication.
Replacement requires the exact version reviewed; a changed or newly appeared
destination stops the save. A failed race recovery reports any preserved
external file and offers to open its bytes as a separate draft. These references
survive workspace restoration. Cancelling or failing a save keeps the draft.

## Shared SQL library

Choose **Library** beside **Files** in the SQL sidebar to index an existing
`.sql` file. **Add to SQL Library…** is also available on file rows and in an
open file's details. Add tags and an optional logical folder, then choose its
scope: all connections, one connection, or a named connection group. Search and
connection/folder/tag filters find indexed files. Library folders organize
references without moving files. Removing an entry leaves its file on disk.

**Manage connection groups** creates simple named groups of saved connections.
The index stores file references and metadata, including opaque connection IDs;
the actual SQL stays in its original file. There is no cloud synchronization.
Missing or deleted groups and connections remain unavailable until explicitly
replaced; they never turn a scoped query into a global one.

Opening a library entry creates a fresh view of its shared file buffer with no
connection selected. Choose a specific connection in that view and review its
environment and readonly policy before Run, Run Script or Run to File. Other
views retain independent connections, sessions and transactions, so the same
file can be used in development and production without copying the query.
Scope is checked again after asynchronous connection and confirmation work and
before each script statement. A changed scope stops pending execution.

Edits and safe saves use the same file model as SQL folders. Observed file
renames update the index reference; Save As to another path detaches only that
view. Workspace restoration keeps the index, groups and view bindings disconnected,
with an exact private backup before migrating v5. Restoring or editing library
metadata does not connect or execute SQL.

### Saved query parameters

In **SQL Library → Edit Library Details…**, add names and types under
**Parameters**. Use `:name` placeholders for values in the SQL file, for example:

```sql
SELECT * FROM orders
WHERE customer_id = :customer_id AND created_at >= :since;
```

Define `customer_id` as **Integer** and `since` as **Timestamp**. **Run**,
**Run Script**, and **Run to File** ask for values before connecting or executing
SQL. Each row has a separate **NULL** checkbox; an empty Text value is an empty
string. The driver binds values separately from the SQL text. Names are
case-sensitive ASCII identifiers, up to 64 characters, with at
most 128 definitions. Placeholders represent values, not table or column names.
Repeated placeholders reuse the entered value; definitions unused by a selected
statement are allowed. Native `$1` and `?` placeholders cannot be mixed with named
parameters. Quoted strings, identifiers and comments do not contain placeholders.

Supported types are **Text**, signed 64-bit **Integer**, exact **Decimal** without
an exponent, **Boolean** (`true` or `false`), **Date** (`YYYY-MM-DD`), and
**Timestamp** (`YYYY-MM-DD HH:mm:ss` with up to six fractional digits and no time
zone). MySQL decimals support at most 65 total digits and 30 fractional digits.
Entered values must total at most 1 MiB and cannot contain NUL characters.

Values last for one run only. History retains the original SQL and definitions,
and reopening it asks for fresh values. Restored tabs remain disconnected and
never retain entered values. Snapshots retain the template with an explicit note
that parameter values were omitted. Production and destructive-operation previews
show SQL and bound values separately; changing the SQL, connection or parameter
definitions invalidates a pending run. Parameterized query results currently
remain read-only. Support depends on the selected engine and action. DuckDB
supports its six parameter types in eligible ordinary read-only queries and
Explain actions on the original tab.

## Independent table views

**Open Data** selects an already open view of that table without resetting its
filters, page or pending changes. **Open in New Tab**, available in the catalog
and a table tab's context menu, opens a separate view with its own session and
clean browsing settings. Opening one view does not copy another view's edits.

Select one loaded row and use **Related Rows** to follow a declared PostgreSQL,
MySQL or SQLite foreign key in the current view or a new tab. **Find Incoming
Relations…** explicitly discovers child tables referencing the current table.
Select a stored parent row, then choose **Open Child Rows in New Tab** or **Open
in This Tab** in the incoming-relations list. Discovery shows source progress,
Stop and incomplete-metadata reports; its rows use server-resolved table names
and complete constraint mappings.

Composite keys use every mapped column in constraint order. Exact numeric text,
empty strings and binary values retain their transport representation; SQLite
retains the parent's storage values and comparison rules through a visible
[relationship restriction](#table-filters-sorting-and-saved-views). A NULL or
unresolved DEFAULT cannot identify a related row. Incomplete metadata and
unavailable, changed or denied targets show an explicit message.

**Back** and **Forward** restore a view's table, page, filters, relationship
restriction and sorting.
Navigation in the current view with pending edits offers the existing
Apply/Discard/Cancel review; Apply still previews and confirms the generated
changes. Opening related rows in a new tab uses confirmed source values and
preserves unrelated pending edits; changed key bytes require Apply or Discard
first, including visually identical Unicode text with a different representation. A failed relationship load preserves the source view. Other table views
keep their own context and drafts. Autosave keeps the last confirmed location
while a transition loads and excludes temporary related tabs until they load
successfully. Navigation history stays in memory; workspace restoration saves the
current location and remains disconnected until explicit Load Data. Cassandra
supports independent views but has no foreign keys.

## CSV/TSV table import

On a connected PostgreSQL or MySQL table, choose **Import CSV/TSV…** in the catalog
context menu, or **Import…** in its table toolbar. Choose a UTF-8 CSV/TSV file
(an optional UTF-8 BOM is accepted), select comma or tab, and choose whether the
first record contains headers. Quoted fields support doubled quotes and embedded
line breaks. Whitespace and exact numeric text are preserved; malformed quoting,
inconsistent field counts and exceeded limits are rejected without truncation.

Map source columns to existing destination columns or skip them. Exact, unique
header matches are proposed automatically; duplicate headers remain separate
source positions. Generated columns cannot be mapped. Unmapped destination
columns use their server defaults or NULL where permitted; missing required
values fail the import. Binary destinations require canonical Base64 text.

The default unquoted NULL marker is `\N`; a quoted `"\N"` remains text. An empty
field remains an empty string unless **Empty fields are NULL** is explicitly
enabled, and quoted empty text remains an empty string. The text `NULL` is an
ordinary value unless selected as the marker. Disable the marker to import all
unquoted values as text.

The local preview shows sample rows, the destination mapping and the total row
count. **Preview SQL** reads metadata and prepares a bound INSERT template without
inserting rows. Changing the file, format, NULL rules or mapping requires a new
preview. Server conversion and constraint checks occur during **Apply**.

**Apply** appends the captured rows in one dedicated transaction, using bound
values and rechecking the target identity and column metadata under locks. PostgreSQL tables do not
need a primary key; MySQL requires InnoDB. A row failure rolls back the batch and
identifies the source row when available. Stop waits for the final outcome;
an uncertain COMMIT blocks another Apply until the outcome is reviewed. Successful
imports cannot be applied again from the same draft. Existing table data is
refreshed only on an explicit reload, preserving independent SQL sessions and
pending grid changes. Imported files and rows are not stored in the workspace or
SQL history, and restoration never imports automatically.

This first version accepts at most 8 MiB of UTF-8 input, 10,000 data rows,
256 source columns, 100,000 data cells, and 4 MiB of mapped text/Base64 values.
Mapped PostgreSQL columns currently support built-in scalar and `bytea` types;
user-defined, enum and array columns must be skipped. MySQL spatial/vector
columns are also outside the mapped type set.
It appends to existing tables only; table creation, upsert, duplicate skipping,
other encodings, views, Cassandra and MongoDB are outside this workflow.

## Table data comparison

Use **Connections → Compare Table Data…** to select one source and target table
on saved PostgreSQL, MySQL or Cassandra profiles with the same engine. Enter exact schema
and table names, then explicitly **Read Table Metadata**. Opening or configuring
the sheet never connects. Map columns one-to-one and select at least one key;
primary keys are labelled as suggestions and are never selected automatically.
Configure each side's filters and read limit independently: 10,000 rows by
default, up to 100,000. NULL predicates are separate from the text `NULL`.

**Compare** opens two new physical read-only sessions, including when both sides
use the same profile. Each side rechecks its typed table descriptor and reads in
a repeatable-read transaction on PostgreSQL/MySQL. Cassandra reads have no
transactional snapshot and always remain partial, even when the configured scope
is exhausted. SQL tabs and their transactions remain independent.
Capture intervals are recorded separately: there is no common atomic snapshot
across servers. Database sessions close before the local comparison begins.

Matching uses exact typed keys and values, preserving numeric strings, NULL,
empty strings, literal `NULL` and Base64 binary. Duplicate keys are ambiguous;
row order never establishes correspondence. Source-only and target-only labels
express ownership, not database actions. Inspect paged differences, wide-row
column pages and bounded exact value chunks. Limited captures report observed
differences only: a missing row in a partial sample does not establish absence
from the table. Samples may differ because server ordering and collations differ.

Each capture reads at most one row beyond its configured limit. That sentinel
marks the scope partial without being retained or establishing a total count;
exactly the configured limit is complete only after a successful end of result.
Temporary captures and comparison files share a 256 MiB budget. Storage limits
can produce a partial-prefix report or an explicit failure, never full equality.
All original columns are retained privately by default, including columns excluded
from comparison. **Mapped columns only** omits excluded originals. This setting,
filters, capture intervals and exclusions remain visible in the captured context.

The initial scope supports PostgreSQL 14+ ordinary tables without row-level
security, inheritance or partitions, and MySQL 8.0.30+ ordinary InnoDB tables.
MySQL requires conservative direct SELECT-grant visibility, no active roles and
partial revokes disabled;
unsupported or hidden metadata fails explicitly. Descriptors include exact type
identity, modifiers and relevant definitions; schema changes invalidate capture.
Cassandra supports tables and materialized views with its configured consistency
level; filters must satisfy Cassandra's supported key/index rules. Cross-engine
comparison and unsupported table kinds are unavailable.

**Stop**, closing or resetting the comparison removes its private temporary data;
the application also cleans its owned directory after forced helper termination.
Captures are transient and are not saved result snapshots. Comparison performs
no database writes. PostgreSQL/MySQL captures can produce an explicitly requested
synchronization SQL plan as described below.

## Schema bundles for Git

Choose **Export Schema Bundle…** in a PostgreSQL, MySQL, SQLite or read-only
DuckDB connection's menu. Enter the exact schemas and start **Capture Schema**.
Capture uses a separate read-only connection with a deadline and Stop. Opening
the sheet or restoring a workspace does not connect.

Export into a new directory name. The bundle contains stable SQL files, a typed
metadata snapshot and a manifest with dependencies, SHA-256 checksums and every
included, omitted or incomplete object. Unsupported or incomplete definitions
contain only a comment; review the reasons before using the files. Selected
schema/database names and exact identifiers are retained, while clocks,
connection provenance, statistics and changing sequence/AUTO_INCREMENT counters
are excluded. PostgreSQL/MySQL views, routines, triggers, privileges and stored
rows are outside this scope. SQLite retains table/index/trigger SQL together
when its dependencies can be proved by preparation without executing programs.
References to excluded views, unavailable functions and ambiguous trigger/view
names remain explicit omissions or incomplete coverage.

DBeer verifies every file in the background, with Stop available during final
checks, and publishes the new directory atomically without replacing existing
files or directories. Cancellation before confirmation removes only owned
uncommitted files; a completed, acknowledged export remains saved. Captures stay
bound to the original profile and close after accepted matching-profile Disconnect or workspace
shutdown. Bundle files are source artifacts; they are not automatically applied.
See [the v1 format](protocol/fixtures/schema-bundle-v1.md) for limits and coverage.

## Schema comparison

Use **Connections → Compare Schema Structure…**, choose each side as a
**Connection** or **Schema Bundle**, and map schema names within the same engine.
Opening or configuring the comparison never connects. **Compare** opens one
independent read-only session for each selected live side, including when the
same profile is selected twice. SQL tabs and their transactions remain independent.
**Stop** cancels the captures. Two bundle sides require no database connection or
credentials.

For a PostgreSQL/MySQL/SQLite bundle folder, **Inspect Bundle…** validates the
manifest, checksums, file membership and SQL against the typed capture. Inspection
is an explicit files-only operation with Stop. Every comparison rechecks the exact
inspected manifest and current-content identities; editing or replacing files
requires another inspection. Hashes identify bytes and do not certify a trusted
producer. Symlinks, unexpected files, malformed JSON/Unicode and unsupported SQL
are rejected; Git metadata and README files may accompany a bundle.

Choose **Import Modified SQL… → Choose Bundle with Supported SQL Edits…** to
admit supported changes to object SQL files, including added or removed files.
Keep the original manifest and capture unchanged. PostgreSQL/MySQL support a
bounded DDL subset: ordinary tables, supported explicit column types and scalar
NULL/string/exact-number defaults, simple keys/indexes and PostgreSQL enum,
sequence and column-comment definitions. Unsupported edited expressions or table
options reject the import. Unchanged definitions that cannot be independently
proved remain visible for manual review; unknown facts never establish equality.
SQLite reconstructs admitted table/index/trigger definitions in a restricted,
empty in-memory database, with no attachments, extension loading or data import.
Imported SQL is never executed on a live database.

Historical sources show their original manifest and current-content digests,
edited-file count and manual-review coverage. Portable bundles have no captured
server version, database identity or capture clock; reports retain that absence
instead of presenting them as current server observations. A SQL plan can be
reviewed and saved for an offline target, but opening it in a live SQL editor
requires a fresh comparison against the explicit live target. Generating or
saving a plan never applies its SQL.

Table, column, constraint, index and type name overrides declare correspondence.
Explicit pairs consume their endpoints before remaining exact-name matching;
names are case-sensitive, and renames are never inferred from similar content.
PostgreSQL local OIDs are resolved to qualified semantic references. Defaults,
generated/identity columns, exact type modifiers, keys, index properties and
referenced enum/domain/composite/range/multirange/base-type/sequence definitions come from adapter metadata,
without parsing displayed DDL or converting numeric values through floating point.

The report shows property differences, incomplete observations, capture intervals
and source → target. Values are available in bounded UTF-8 chunks. **Export JSON
Report…** streams a versioned report containing both typed captures, mappings,
dependencies, differences, issues and a semantic digest to an atomic local file
replacement. Reports exclude connection settings and credentials. They can contain
schema definitions, comments and defaults; choose an appropriate local destination.

This scope covers mapped table structure and referenced types/sequences, excluding
views, routines, triggers, privileges, statistics, stored data and sequence or
AUTO_INCREMENT counters. PostgreSQL 14+ captures use a dedicated repeatable-read
read-only transaction. MySQL 8.0.30+ captures use structured Information Schema
metadata, conservative direct-grant visibility proof and a best-effort recheck for
concurrent DDL; they do not promise an atomic snapshot shared by two servers.
Cassandra captures keyspace options, ordered UDT fields, nested type arguments,
partition/clustering/static columns, indexes and materialized-view structure.
Schema agreement and version checks detect concurrent DDL; metadata remains
best effort and never promises a shared snapshot.

Unsupported table kinds/index options and unresolved expression dependencies
require manual review and
prevent full equality. Unknown metadata on both sides is never equality. Large
captures fail explicitly at bounded node/member/scalar/storage limits. Only a
complete comparison can say **Selected table structure matches**. SQL planning is
a separate explicit action; comparison never applies migration SQL.

## Physical table operations

Open **Partitions, Storage & Online DDL…** from a table's catalog menu.
Physical operations use a dedicated idle connection and a fresh review of the
selected table. Inspection and Preview read bounded catalogs only. They never
scan table data, evaluate expressions, run user functions, or start background
maintenance. Saved drafts contain typed intent; reopening a draft stays
disconnected until you explicitly connect and inspect it. Catalog evidence,
plan digests, execution grants, passwords and connection settings are not part
of portable physical drafts. Save portable typed intent as `.dbeerphysical` and
historical exact reviews/execution reports as `.dbeerphysicalreport`. Opening
either file stays disconnected and supplies no connection, execution grant,
status access or replay authority; future work requires explicit Inspect/Preview.

PostgreSQL 14–18 supports reviewed RANGE, LIST and HASH partition creation and
attachment, ordinary or concurrent detach, explicit finalization of an observed
interrupted detach, and explicit partition DROP/TRUNCATE. New partitions use
native parent inheritance. ATTACH can scan the candidate and default partition
and create or attach inherited indexes or triggers. Ordinary operations use a
transaction and bounded, ordered exclusive locks. Concurrent detach runs outside
a user transaction, uses PostgreSQL's two internal transactions, and is unavailable
when a default partition exists. Exact generated bound-CHECK proof additionally
requires a root partitioned parent with direct built-in-type key columns; ordinary
reviewed detach remains available for richer partition keys. Cancellation can
leave `inhdetachpending`; only
a fresh explicit FINALIZE review can complete it. DROP uses RESTRICT and deletes
the partition and all its rows. TRUNCATE uses RESTRICT without restarting sequences.

Concurrent PostgreSQL index creation/removal uses the existing typed index
editor on ordinary tables or leaf partitions, outside a user transaction. A
failed or cancelled CREATE can leave an INVALID index which can still impose
write or uniqueness overhead. Validity, readiness and liveness are observations,
separate from execution acknowledgement. The application never drops, replaces,
retries or cleans up such an index automatically. Constraint-owned, inherited,
replica-identity and clustered indexes require their own prerequisite changes.

Oracle MySQL 8.0.30+ in the 8.0 series and 8.4 LTS supports explicit initial
RANGE/LIST/HASH/KEY partitioning and removal, RANGE/LIST ADD/DROP/REORGANIZE,
HASH/KEY ADD/COALESCE, partition TRUNCATE and validated EXCHANGE with an ordinary
InnoDB table. COLUMNS bounds retain exact text, empty strings, SQL NULL and
integer strings. Subpartitioned tables require a separate subpartition-aware
migration so subordinate bounds and properties are not omitted. DROP/TRUNCATE
permanently delete selected rows. EXCHANGE swaps row ownership and always uses
WITH VALIDATION. Partition key, unique key, row-bound and engine restrictions are
enforced by MySQL during Apply; catalog-only Preview cannot prove data acceptance.

Every MySQL operation carries explicit ALGORITHM and LOCK choices. Unsupported
combinations fail without server fallback. COPY requires SHARED or EXCLUSIVE;
REORGANIZE/COALESCE use INPLACE with SHARED or EXCLUSIVE. LOCK=NONE still needs
brief metadata locks. DDL implicitly commits and can rebuild or redistribute the
entire table. Complete native column definitions are retained for reordering,
including generated columns on the explicit COPY path. COPY or engine conversion
on an AUTO_INCREMENT table requires NO_AUTO_VALUE_ON_ZERO already in the session;
the helper never changes SQL mode or replaces stored zeros implicitly.

Storage conversion explicitly selects active InnoDB or MyISAM on an ordinary
nonpartitioned table with compatible retained properties. Foreign-key repairs
must be reviewed first. MyISAM loses transactions, foreign-key enforcement,
MVCC and InnoDB crash recovery and uses table locks. Unrecognized engine options,
engine-specific row formats and unproven physical index properties require an
explicit property migration; no column declaration, default, comment or index
option is silently discarded. Strict SQL mode and NO_ENGINE_SUBSTITUTION are
prerequisites. MariaDB, Percona and unproven MySQL version series are unavailable.

Apply always requires confirmation of the exact current SQL and its loss,
locking and dependency consequences, including in development. Retained progress
reports metadata rechecking, running and acknowledged steps with elapsed time;
it does not invent a server percentage. Stop uses the running operation's own
cancellation handle. Acknowledged changes survive later Stop or observation
failure; lost acknowledgement remains unknown even when a later catalog snapshot
resembles the intended result. Explicit reconciliation reads current metadata and
keeps that distinction. A preservation mismatch retains the report and requires
reconciliation. There is no automatic reconnect, replay, cleanup, CASCADE,
constraint disabling, or claim that several physical operations are atomic.

## Synchronization SQL plans

After a PostgreSQL or MySQL schema or table-data comparison finishes, choose
**Generate SQL Plan**. Review the captured source → target direction, operation
dependencies and SQL preview. Select operations individually; destructive changes
start unselected. Object paths and primary-key summaries identify each operation.
Every prerequisite must be selected before dependent SQL can be
saved or opened. Unsupported transformations appear as manual steps with reasons.
Planning uses the retained comparison captures and never reads or changes either
server. Closing or resetting the comparison invalidates its plan.

Structural plans support ordinary table and column additions, primary/unique/
foreign-key constraints and standalone indexes. PostgreSQL also supports
independent enum and schema creation. Supported nullability, literal-default and
column-comment changes require explicit selection. Type conversions, expressions,
identity/sequence changes, existing-object replacement and removals that need
dependency information outside the captured scope remain manual. A manual
prerequisite also makes its dependent operations manual.

Data plans require complete captures, all original columns, compatible exact
types, an unambiguous comparison key and the complete target primary key.
Explicit column mappings, renames and exclusions define the synchronization
scope. Excluded target originals still participate in stale-row guards; inserts
require all supported target values.
Source-only rows produce INSERTs; target-only rows produce DELETEs; changed rows
produce UPDATEs for mapped values. UPDATE and DELETE start unselected and compare
every captured target original before changing a row. A concurrently changed row
is skipped, so inspect affected row counts. A concurrent insert can cause a
primary-key conflict. NULL, empty text, literal `NULL`, exact numeric strings and
binary values retain their distinctions. Unavailable originals, generated inserts
and representations the dialect cannot preserve remain manual. Filters restrict
the plan to the captured scope. Foreign keys, triggers and other target constraints
may require manual ordering. Plans are limited to 2,000 operations and 4 MiB;
an oversized data plan produces a manual explanation instead of a SQL prefix.

**Save .sql…** saves the selected SQL with private file permissions.
Command-S opens the native save dialog. Changing the selection while that dialog
is open requires reviewing and saving the SQL again. Escape returns to the
comparison; Return opens the selected SQL in the target editor.
**Open in Target Editor** creates a new disconnected SQL tab bound to the captured
target profile. Changed target connection settings require a fresh comparison.
Run the reviewed SQL explicitly through the ordinary editor and execution policy.
Captures are historical; concurrent changes can invalidate a plan. Execution can
finish partially, and DDL has no portable global rollback.

## Type coverage

Type support is checked separately for metadata, value capture and writes:

| Engine | Schema and table-data comparison |
| --- | --- |
| PostgreSQL | Built-in scalar types, exact modifiers, true arrays, enums, domains, nested composites, ranges, multiranges and custom base/extension type catalog definitions. Type references and function signatures use qualified names rather than server-local OIDs. |
| MySQL | Numeric widths/precision/scale, unsigned/zerofill, temporal precision, text/binary lengths, JSON, BIT, ordered ENUM/SET labels including binary labels, spatial types with SRID, and VECTOR metadata where the server provides it. |
| Cassandra | Scalars, counters, duration, blobs, frozen/nested collections, maps, tuples, UDTs and vectors where available. Custom Java types preserve binary values and class identity; unavailable implementation identity blocks schema equality. |

Live type checks cover PostgreSQL 16/17/18, MySQL 8.0/8.4 and Cassandra 4.1/5.0.
MySQL VECTOR metadata has unit coverage; no MySQL 9 live run is claimed.

SQL definition previews use frozen typed facts, including literal escaping and
type dependencies. They do not run migration SQL. Missing permissions, malformed
server metadata, unsupported properties and exhausted limits stay explicit;
matching unknown facts never prove equality.

An arbitrary extension's text output is not assumed to distinguish every stored
value. Such values remain readable, but their comparisons are marked uncertain
unless a lossless representation is established. PostgreSQL row-version evidence
still permits safe Preview/Apply without trusting an extension's text output.

MySQL table-data capture retains ENUM's stored index and exact label bytes so
the historical error value at index zero differs from a declared empty label.
Both still display as empty text in ordinary SQL results. Table browsing retains
private row storage evidence through Preview/Apply, including ENUM/SET masks and
PostgreSQL row versions. It distinguishes hidden stored-value changes even when
displayed text is identical. An old or arbitrary original row without required
evidence cannot pass Apply's conflict check. These tokens are not exported or
saved in offline result artifacts. Arbitrary MySQL
query results do not expose every ENUM/SET label or spatial/vector definition;
their unresolved type identities cannot establish full snapshot equality.
Ordinary MySQL FLOAT, fixed-decimal DOUBLE, TIMESTAMP and text without utf8mb4 or
binary result metadata also retain uncertain value identity. Table
captures use UTC, UTF-8 and roundtrip floating-point projections; table browsing
keeps exact floating-point and timestamp evidence for conflict detection.

PostgreSQL query results retain structural type fingerprints for custom types
and exact result modifiers. Type discovery uses Parse/Describe on the owning
session before executing SQL once; it sees that session's temporary and
uncommitted types. Saved results preserve these identities across offline reopen.
Old snapshots remain readable; only context-independent, parameterless built-in
scalar identities can be recovered from their names. Missing modifiers or custom definitions remain
uncertain, and matching local OIDs never establish equality. MySQL and Cassandra results also retain stable type metadata
available in their result protocols.
Ordinary PostgreSQL SQL can change its own rendering settings while executing.
Date/time, floating-point, geometric, monetary and symbolic object-reference
output therefore remains uncertain in saved-result comparisons, including nested
values. Table-data capture uses its separate, controlled rendering context.
When PostgreSQL reports a domain expression as its base result type, the result
keeps that reported type; table-data/schema comparison retains the full domain
definition from catalog metadata.

PostgreSQL arrays, composites, enum/domain/range values and custom server text
types use the existing Preview/Apply path with full original-row comparison.
Additional MySQL JSON, ENUM/SET, BIT, floating-point and spatial/vector values use
typed bindings and retain exact binary data. Conversion warnings roll back Apply.
Generated columns, missing keys and permissions retain their existing limits.
Cassandra conditional grid editing retains its scalar, single-partition limits;
complex values, counters and durations remain available through explicit CQL.

## Find in loaded results

Focus a table, SQL-result or snapshot grid and press **⌘F**. Search is
case-insensitive and covers **All columns** or the columns selected when choosing
**Selected columns**. The arrows and Return move between matching cells;
**⌘G** and **⇧⌘G** navigate while the grid has focus. **Matches only** temporarily
shows matching loaded rows. The search bar reports the number of loaded rows
searched and highlights matching cells. Search runs locally over the displayed
values and sends no SQL.

Closing search or clearing its filter restores the previous selection if another
cell or row has not been chosen. Replacing the result retires that selection
bookmark. Filtered cells retain their original row numbers and editing, copying
and inspection target their source rows. Pending changes keep the normal
Preview/Apply workflow.

## Value inspector

SQL results and table grids include a resizable **Value Inspector** beside the
grid. Select a cell and use the arrow keys to inspect adjacent values without
opening a dialog. The panel shows the column, row, native type and exact source
text; SQL NULL, DEFAULT, empty strings and Base64 binary values have distinct
labels. Text remains selectable and read only. **Wrap** changes line wrapping,
and **Find in value** searches the displayed text with previous/next navigation.
**Row Details** uses the same sidebar; closing it returns to the value inspector.

JSON and XML have syntax highlighting. **Format JSON** changes only the preview:
numbers retain their exact spelling, and key order, duplicate keys and escapes
are preserved. Turning formatting off restores the original text. XML never
loads external entities; DTD/entity declarations are displayed as plain text.
Parsing and search run in cancellable background tasks. Structured previews have
size, depth and token limits; invalid or oversized values retain their complete
source text. Search highlights up to 10,000 matches. Inspection never executes
SQL, connects to a server or changes pending grid edits; use the existing cell
editor and Preview/Apply workflow to make changes.

## Captured native values

Results retain typed evidence separately from their displayed text. Exact
integer/decimal strings, SQL NULL, binary bytes and floating-point width/bits
remain distinct. MongoDB BSON objects and Cassandra collections retain captured
entry order and duplicate elements or keys. Inspection, JSON copying, exports,
snapshots and agent results preserve these records. Opaque values retain their
bytes and type labels without implying semantic equality. MySQL floating-point
text remains labelled native text when original IEEE bits are unavailable;
non-roundtrippable Cassandra scalar text retains its original opaque bytes.

Editing, filtering and key navigation require a proven lossless binding to the
target. An unsupported original value makes its affected row read only; other
proven rows remain editable. Profiles aggregate eligible exact integers and
decimals, while floating-point and unsupported arithmetic show their limits.
Native representation frequencies do not imply database semantic equality.

One loaded result retains up to 100,000 native nodes, depth 32 and 4 MiB of typed
evidence, including encoding overhead. A complete **Run to File** JSON export
applies the native budget per row and can exceed the loaded-result limit.

## Result copying

Copy cells, rows or ranges as TSV, CSV, JSON, Markdown or SQL INSERT. Ordinary
**⌘C** defaults to TSV without headers; **Settings → Copying** changes the default
format and whether TSV, CSV and Markdown include column headers. Inspection
grids without an INSERT target chooser keep TSV when SQL INSERT is the default.
The context menu provides every format. The Edit menu also has direct **Copy as
JSON**, **Copy as Markdown** and **Copy as SQL INSERT** commands, initially bound
to **⌥⌘J**, **⌥⌘M** and **⌥⌘I**. Rebind or clear them in **Settings → Shortcuts**.
These commands act only on a focused result grid with a selection; SQL and cell
editors retain their native text shortcuts.

Every format preserves the same internal typed clipboard payload. TSV and CSV
use unquoted `\N` for NULL, `<DEFAULT>` for DEFAULT, and `<BINARY:base64>` for
binary. Empty strings and text matching these markers are quoted; quotes and
embedded line breaks are escaped. JSON keeps column metadata and typed value
arrays, including duplicate names and exact numeric strings. Markdown text cells
use JSON string notation with escaped line breaks and Markdown entities; without
headers, its required header row is blank.

SQL INSERT asks for the PostgreSQL or MySQL target dialect, optional schema or
database, table and target column names. Rename duplicate source column names in
this mapping. The helper formats loaded values offline without connecting or
executing SQL. Text and exact numbers become string literals for the destination
table to interpret; NULL, DEFAULT and binary remain distinct. MySQL text literals
are hexadecimal UTF-8 expressions independent of SQL mode. PostgreSQL rejects
text containing a zero byte. INSERT copy is limited to 1,000 rows, 4,096 columns,
100,000 cells and 8 MiB of input or generated SQL. Copying never fetches additional
rows or reruns a query. Delayed work preserves a newer copy or external clipboard
change.

## SQL history

Query → SQL History records each executed statement once after it finishes,
including individual script statements. Skipped statements and commands rejected
before execution do not create entries. Entries distinguish completed, failed,
cancelled, timed-out and unknown outcomes, with start and finish times, duration,
SQLSTATE when reported, and a safe error description.

Loaded, affected and exported row counts are shown separately. Missing counts
remain unavailable rather than becoming zero; truncation and partial counts are
explicit, and loaded rows do not imply the complete result size. Each entry keeps
the profile name, engine, endpoint, database or keyspace, user and execution policy
from the time the statement started, even after the profile is renamed or deleted.
Credentials, SSH settings, certificate paths and result values are excluded.

Search matches fragments anywhere in the complete SQL text, including long
statements and Unicode. By default it searches all connections. Combine the
search with connection, period and outcome filters; custom dates include both
selected calendar days, using the execution's finish date. Older entries with
unavailable outcome details are included under **Unknown / unavailable**.

**Open in SQL Tab** creates a new disconnected draft with the original SQL and
never executes it. If its connection has been deleted or is unavailable, choose
a connection in the new tab before running the SQL.

Mark an execution as a favorite to keep it outside automatic history limits.
**Favorites only** combines with the SQL search and the other filters.
**Storage Settings** controls the maximum ordinary entries (1–100,000) and their
retention period (1–3,650 days); defaults remain 1,000 entries and 30 days.
Applying settings trims ordinary entries immediately. Removing a favorite star
also makes that entry subject to the current limits.

Delete individual entries, or clear the current matches or the complete history.
Clear confirmations show how many ordinary and favorite entries are selected;
favorites are preserved unless explicitly included. The selection is captured
when the confirmation opens, so new executions are kept. Disabling recording
stops new history entries and keeps existing history and favorites.

History uses versioned workspace storage, currently v15. Existing v0 through v14 files
receive exact backups before migration; older entries retain their original
outcome text and show unavailable execution details rather than inferred values.

JSON result export version 2 pairs each displayed row with its captured native
values and any SQLite storage evidence. Version 1 remains readable. **Import
JSON…** in Result Snapshots imports a local export as disconnected snapshots,
with unknown original SQL/execution outcome and the import time recorded.
Imports accept files up to 64 MiB and the native budget per result stated above;
large complete exports remain intact when they exceed local snapshot limits.

## Result snapshot storage

Use **Pin Result** on a completed result to retain the selected result set and
its original SQL, capture time, profile, environment and outcome. Partial or
truncated data remains marked. Local grid edits are excluded. Pinned results
open as read-only, paged offline tabs, including after closing a tab or restarting
the app. Workspace files retain artifact references rather than copying rows.

Opening a snapshot reads local data and never runs SQL against a database.
**Open SQL in New Tab** creates a separate draft; choose a connection before
running it. Missing or damaged artifacts remain visibly unavailable.

Table snapshots retain the filtered, sorted read query and loaded page. Cassandra
cursor pages remain partial; their captured CQL starts a fresh read because a
cursor is not part of the SQL text. Source SQL has an 8 MiB metadata limit and
must also fit the helper's response frame. An oversized browse source is reported
without discarding the loaded rows.

**Query → Result Snapshots…** opens the local snapshot manager. It lists capture
times, row counts and stored sizes, shows total usage, and lets you change the
storage limit in MiB. The default quota is **1 GiB**. Lowering a quota does not
delete existing snapshots; no automatic capture or eviction is enabled.

Artifacts use private versioned metadata and positional JSONL rows to preserve
column order, duplicate names, SQL NULL, empty text, exact numbers, binary values
and truncation. A snapshot is published only after its actual written size fits
the quota. Failed or interrupted writes leave earlier snapshots intact; Refresh
cleans incomplete temporary writes. Deletion requires confirmation, including
notice of any investigation documents using the artifact. Credentials and
connection secrets are excluded from snapshot metadata.

## Result comparison

In **Query → Result Snapshots…**, choose **Compare Snapshots** and select two
saved artifacts. Explicitly choose a key or saved row order, then map the columns
to compare. Column positions distinguish duplicate names; omitted columns are
excluded and recorded in the report. Saved row order compares the captured
positions and does not establish a database ordering guarantee.

Comparison preserves the engine, native type, encoding, SQL NULL and exact saved
value. Decimal and integer strings are never rounded through floating point.
Duplicate keys are reported as ambiguous without arbitrary pairing. Unresolved
PostgreSQL type OIDs remain uncertain. Partial or truncated inputs, uncertainty
and excluded columns prevent a conclusion of full-artifact equality.

Added, deleted, changed, ambiguous and uncertain rows are paged. Wide rows also
page their mapped columns. Cell previews are bounded; the value inspector reads
exact saved text in byte chunks, including the original Base64 text for binary
values. The helper reads private artifact references rather than receiving both
result sets in a protocol message. No database session or SQL execution is used.

Comparisons stream inputs and spill sorting and reports to private temporary
files. Each job has an **8 GiB** temporary limit; at most two jobs can be retained
by a helper. Stop, closing the comparison and helper shutdown release temporary
files. Disk or quota failures leave saved snapshots intact.

## Dynamic database passwords

In **General → Authentication**, choose **CLI command** as the password source.
Enter an absolute executable path and its arguments as a JSON array of strings,
for example `/usr/local/bin/database-token` with
`["issue", "--host", "db.example.test", "--user", "reader"]`.
Arguments are passed exactly as entered. There is no implicit shell, quoting
parser, variable expansion, pipeline or `~` expansion. Keep secrets in the CLI's
own credential store rather than in these locally saved arguments.

The command receives no stdin and must exit successfully within **15 seconds**.
Stdout is limited to **64 KiB**, including any trailing newline. Return one
nonempty UTF-8 password, optionally followed by one LF or CRLF. Other whitespace
is preserved; embedded line breaks and NUL bytes are rejected. Stderr is
discarded. Output is never logged, returned to the app, or saved in Keychain or
profile files. Cancellation terminates the command's process group.

Each new authenticated database connection obtains a fresh value: independent
SQL tabs, catalog/service sessions, Preview/Apply sessions and MySQL's Stop
connection. Existing database sessions keep their current authentication.
PostgreSQL cancellation uses its server-issued cancellation key. SSH
authentication remains separate. A command or authentication failure stops that
connection attempt without falling back to an old token or replaying user SQL.
Reconnect explicitly after fixing the provider.

Save, duplicate, profile import and workspace restoration never run commands.
Commands run when connecting, running a query, testing a connection or opening
a Preview/Apply session. An already-connected Cassandra profile also obtains
fresh values for driver control/node connections and reconnects.
Portable profile export omits the executable and arguments;
imported profiles use Keychain until a local CLI is configured again. Existing
profiles continue using Keychain. Connection-library v5 preserves private
migration backups and prevents older clients from silently dropping CLI settings.

## SSH tunnels

Enable **SSH Tunnel** in a connection profile and enter the bastion host, SSH
port and SSH user. Choose **SSH Agent**, **Private Key**, or **Password**. Select
the local private key file for key authentication, including encrypted keys.
The database host and port describe the destination as seen from the bastion;
for a database running on that server, the database host can be `127.0.0.1`.

SSH passwords and private-key passphrases can be remembered separately in macOS
Keychain. Private keys remain in their selected files. A first connection asks
you to verify the SSH server's SHA256 fingerprint before trusting it. A changed
or revoked key blocks ordinary connection; review a replacement independently.
Trust records stay local and are excluded from profile transfer.
Accepted DBeer keys are scoped to the profile. Existing user/system
`known_hosts` records are consulted read-only; conflicting or revoked records
must be reviewed there. DBeer-owned keys can be replaced only through the
separate replacement confirmation. SSH host certificate authorities are not
supported in this first connection mode.

The helper manages system OpenSSH and shares a tunnel among a profile's active
sessions. Each tab keeps its own database session and transaction state. Closing
one tab leaves other sessions connected; profile disconnect releases its
tunnel. PostgreSQL and MySQL cancellation connections also use SSH. A broken
tunnel invalidates its sessions, and DBeer never automatically repeats SQL or
an Apply operation after a transport failure.

Database TLS remains independent of SSH. `verify-full` checks the original
database identity, and its trusted CA settings continue to apply. PostgreSQL
and MySQL destination names resolve from the bastion. For Cassandra, enter
numeric IP contact points: the driver resolves names before its transport hook.
Discovered node connections also go through SSH, and every advertised node
address must be reachable from the bastion.
Use a stable database endpoint for cancellation: a hostname resolving to
different servers on successive connections can route a cancellation connection
to another server. Failed recovery closes the affected session and preserves
uncertain outcomes without repeating the query.

Portable profiles retain SSH settings while excluding passwords, passphrases,
private keys and trust decisions. Imported key profiles require selecting a local
private key. Saving, importing or restoring profiles does not start SSH.

Choose **OpenSSH Configuration** for aliases and multi-hop routes. Enter the
`Host` alias in **SSH server**; OpenSSH reads the hostname, port, user, identities,
`Include`, `ProxyJump` and `ProxyCommand` from this Mac's configuration. Leave
**Configuration file** empty for the default user/system configuration, or select
a local file. Multiple comma-separated jump hosts and nested includes use native
[OpenSSH configuration semantics](https://man.openbsd.org/ssh_config).
Authentication must work without interactive password or MFA prompts, using an
available agent, unencrypted key or the local OpenSSH key configuration.

DBeer reviews each native ProxyJump host and the final server before
authenticating it. A probe can authenticate already trusted jump hosts to reach
the next server, but stops before final-server authentication. Keys remain
profile scoped, including resolved hostnames and ports. The default user/system
known-hosts files are consulted read-only. DBeer's own verification replaces
configured known-hosts commands/files and DNS trust; configured forwarding,
remote/local commands, persistent masters, agent and X11 forwarding are disabled.
Only DBeer's loopback forwarding listener is installed. Routes support up to 16
distinct SSH endpoints and retain bounded startup/cancellation.

`ProxyCommand` and `Match exec` can execute local programs during an explicit
connection or Test Connection. A custom proxy program controls any SSH clients
it starts internally; DBeer verifies the final server and directly managed
ProxyJump hosts. The helper supervises the SSH process group, including proxy
children, and reaps it on cancellation, disconnect or helper loss. Changing a
configuration file takes effect after disconnecting the profile and reconnecting.
Profile export omits the local configuration path and all configuration contents;
an imported alias uses the receiving Mac's local configuration only after an
explicit connection. Saving, importing and restoring do not evaluate that config.

The native app uses its matching protocol v6 helper (`sshConfigV1` is required
for configuration mode); Windows/Linux GPUI SSH support is deferred.

## Execution commands and safety

The Query menu, execution buttons, and keyboard share a command registry for the active document. Default shortcuts are preserved: **⌘Return** runs the selection or current statement, and **⇧⌘Return** runs the entire script. The Run fragment is highlighted inside the editor and updates with cursor or selection changes. A cursor immediately after `;` still belongs to the completed statement.

DBeer → Settings → Shortcuts configures connection creation, import/export and search; SQL tabs, files and folders; SQL history; execution; and Copy as commands. **⇧⌘[** and **⇧⌘]** select the previous and next tab, wrapping at either end. Existing New/Open/Save defaults are preserved. Close Tab, history, folder actions and connection import/export are initially unassigned; Close Tab uses the usual transaction and pending-edit review. Assignments can be cleared or restored and persist between launches; conflicts and protected editing shortcuts are rejected. Commands respect focus and the active tab; settings windows, dialogs, and typing in other text fields never launch SQL.

Profiles support unset, development, staging, and production environments and a separate readonly setting. The environment appears as text and color in the profile, SQL tab, and confirmation. The profile editor first routes open sessions through normal transaction completion; Cancel preserves the previous context.

Execute, scripts, Run to File, and Apply share one helper policy: destructive and unrecognized commands require confirmation in every environment, and production confirms every write. Multi-statement runs, including editor selections, show the entire batch before the first statement. Approval is tied to the exact SQL or typed changes and the current session; edits, errors, Stop, and reconnection prevent reusing any remaining approval.

Readonly rejects writes and unknown constructs before reaching the adapter and disables grid editing. PostgreSQL/MySQL also enable server-side read-only mode; Cassandra uses local CQL assessment and relies on server role permissions for an enforced write prohibition. The classifier structurally accounts for strings, comments, CTEs, and dialect; unsupported syntax and unknown functions are not classified as reads. Use a separate database user with restricted permissions for a strict write prohibition: server modes have exceptions, including temporary tables, and do not replace access controls. See [PostgreSQL SET TRANSACTION](https://www.postgresql.org/docs/18/sql-set-transaction.html) and [MySQL SET TRANSACTION](https://dev.mysql.com/doc/refman/8.4/en/set-transaction.html).

Assessment follows SQL structure and a limited list of built-in functions for each engine. Production confirmation applies to operations classified as writes or unknown commands. Views, custom overloads of built-in names, casts, and operators can hide side effects; the client does not fully resolve server objects and types. Server-side readonly blocks ordinary writes to permanent tables, but database permissions must restrict server-allowed temporary-table exceptions and function execution.

## Editor tools

The **Editor** menu collects editing, formatting and navigation commands;
**Settings → Shortcuts** can change or clear their bindings. **Settings → Editor**
controls the font and size, line wrapping, invisible characters, tabs/spaces,
indent width, automatic indentation, matching brackets/quotes and formatter
keyword case. Changes apply to open editors while retaining text and Undo.

**⌘W** runs **Extend Selection**: repeated presses grow each selection through
words, quoted text, nested brackets/blocks, function calls, statements and the
whole document. Strings and comments keep their own boundaries. Change or clear
the binding in **Settings → Shortcuts → Editor**; **⌃W** is also available for
this command. **⌘Z** undoes an edit and **⇧⌘Z** redoes it; **⌃Z** and **⌃⇧Z**
are supported too. Each document keeps its own history, including multi-cursor
edits and their selections.

With focus in an editor, **⌘F** opens local Find; **⌥⌘F** opens Find and Replace.
Search supports case sensitivity, whole identifiers, regular expressions and
selected ranges. **⌘G** and **⇧⌘G** move through matches. Regular-expression
replacement supports capture references such as `$1`. Replace All is one Undo
operation. Matching runs in the background with a work limit; an invalid or
expensive expression leaves the source unchanged. **Find in Connections** remains
an explicit menu command.

Use **⌥Click** for another cursor, **⌘D** for the next occurrence, **⌃⌘G** for all
occurrences, and **⌃⇧↑/↓** for cursors above or below. A document supports up to
4,096 cursors, with a visible notice when that limit is reached. Input and line operations
apply to all selected ranges. Escape first dismisses assistance, then keeps the
primary cursor. IME composition uses one cursor. Completion and signature help
are suspended while multiple cursors are active. Run Current and Run to File
require one cursor; Run Script retains the ordinary full-document review.

The Editor menu provides line indentation, duplication, deletion and movement,
SQL/CQL line and block comments, formatting for the selection/current statement/
whole document, Go to Line, statement navigation, Document Outline, symbol
information, Go to Definition and collapse/expand commands. MongoDB uses strict
JSON, so comment commands are unavailable. Its outline follows objects and
arrays; SQL and CQL outlines follow statements and nested blocks.

Formatting is offline and explicit, with a 2 MiB language-tool limit. SQL/CQL
formatting requires fewer than 200,000 tokens and preserves literals, quoted
identifiers and comments; routine/trigger definitions, custom `DELIMITER` scripts
and incomplete or unsafe fragments return an explanation without edits.
MongoDB JSON formatting preserves
field order, duplicate keys, exact numeric spelling and Extended JSON. Formatting
is applied atomically and is one Undo operation.

Go to Definition resolves local aliases/CTEs or uses the already loaded catalog;
ambiguous matches offer a choice. Catalog targets appear under **From Editor** in
Connections without connecting or refreshing. Their ordinary context-menu actions
remain explicit. Column information retains native PostgreSQL/MySQL type modifiers
and Cassandra collection/UDT type spellings. MongoDB shows observed BSON type
unions from its bounded field samples, which are descriptive, not a schema
guarantee. Information and navigation use cached metadata without fetching data;
missing catalog metadata requires an explicit Connect/Refresh.

Collapsing code only changes its display: saving, execution, diagnostics and
search retain the complete source. Fold markers show the hidden line count and
an indicator for hidden errors. Find, Go to Line and error navigation reveal
their targets. Editing expands folds before changing the source. Cursor and fold
state survive tab/theme changes during the current process; reopening the
application restores a single primary cursor with all code expanded.

## SQL editor and completion

Completion search matches parts of a name: `oi` finds `order_items` and `OrderItems`, while `items` matches the second word. Minor typos are tolerated: `ordres` finds `orders`. Among candidates of comparable match quality, columns in the current query and CTEs rank above general functions and keywords. Exact names take priority, and typo corrections follow ordinary matches. Typo correction is disabled for queries of one or two letters.

Matching parts of each name are highlighted with bold text and theme colors: for `oi`, the `o` and `i` in `order_items` are highlighted. Highlighting follows the actual match, including typo alignment, and updates when the selected row or theme changes.

The editor has increased internal padding and line spacing, current-line highlighting, and line numbers with an active-line indicator. Syntax, cursor, and selection colors adapt to light and dark themes; execution highlighting is preserved.

A green checkmark beside the first line number marks a successfully executed SQL statement. Scripts mark every completed statement; errors, cancellation, and unknown outcomes are not marked. Editing text, changing the connection profile, or starting another run clears previous marks.

The bundled local language server suggests PostgreSQL/MySQL keywords and functions, tables, columns, and aliases according to the current SQL clause. It understands CTEs and subqueries, projected column aliases and stars, correlated queries, and LATERAL sources. ORDER BY/GROUP BY include SELECT aliases; MySQL also offers them in HAVING. Ambiguous columns are qualified with their source alias. After JOIN, foreign keys provide a table, a free alias, and the ON condition; after an existing ON, they provide the condition alone. Composite keys use AND, and reverse/self joins are supported. Completion appears while typing, including after clause whitespace; **⌃Space** invokes it explicitly. **↑/↓** selects an item, **Tab/Return** inserts it, and **Escape** closes the popup. Standard Undo reverses insertion. Switching profiles or dialects updates the context; responses for earlier text are discarded.

Function signatures appear above the caret while typing inside a call, with parameter names/types, the return type, and the current argument highlighted. Nested calls, PostgreSQL named arguments, defaults, variadic arguments, and overloads are supported; moving the caret updates the active parameter. The panel preserves editor focus and Undo, follows the editor theme, and closes with **Escape**. Common built-ins are available offline; user-function signatures load with the connected profile metadata and refresh through profile Refresh. Overloads are ranked by arity and argument names, without inferring expression types; polymorphic return types remain descriptive.

**Settings → Appearance** separates the application appearance from the SQL editor scheme. The application supports System, Lager (light), Porter (dark), and every scheme in the shared library: DBeer Light/Dark, VS Code Light+/Dark+, Solarized Light/Dark, JetBrains Light, Darcula, and imported schemes. Application and editor choices are saved independently: for example, the application can use Solarized Light while the editor uses Darcula. Application colors apply to backgrounds, the sidebar, tabs, controls, and result tables; the Dock icon follows the scheme's light or dark appearance. In **Follow App Appearance** mode, the editor inherits the application scheme. The preview and open SQL tabs update immediately while preserving text, cursor position, scrolling, and Undo.

**Import Theme…** accepts standard VS Code `.json`/`.jsonc`, TextMate `.tmTheme`, and JetBrains `.icls` color schemes. Export a JetBrains scheme through **Editor → Color Scheme → Export → IntelliJ IDEA color scheme (.icls)**. Supported settings include editor, selection, cursor, and line-number colors, basic SQL token classes, and available text styles. JetBrains UI `.theme.json` files, JAR plugins, TextMate grammars, and semantic-token rules are not loaded. `.icls` supports Default/Darcula inheritance; an unknown parent produces a clear error.

JSONC can contain comments and trailing commas. Local `include` files and `tokenColors` references to `.tmTheme` resolve within the selected scheme's directory and its subdirectories. Import saves a standalone local copy in `~/Library/Application Support/DBeer/EditorThemes/themes.json`; source files are no longer needed. Available VS Code UI colors style the application, with missing colors derived from the editor palette for readability. **Remove Theme** removes only imported schemes and returns the editor to automatic selection; if the scheme is selected for the application, it returns to the previous System/Lager/Porter appearance. Built-in schemes cannot be removed. Importing and switching themes never executes SQL or connects to a database. Format references: [VS Code](https://code.visualstudio.com/api/extension-guides/color-theme), [TextMate](https://www.sublimetext.com/docs/color_schemes_tmtheme.html), [JetBrains](https://www.jetbrains.com/help/idea/configuring-colors-and-fonts.html).

After an explicit connection, a separate service session loads table, view, function, column, foreign-key, and function-signature metadata in background batches; tree expansion is optional. Profile Refresh replaces stale metadata. The completion engine never connects to a database or executes SQL; restored tabs remain disconnected. All SQL completion rules live in [`helper/internal/sqlcomplete`](helper/internal/sqlcomplete/README.md), while LSP transport and native presentation remain separate. Complex expression outputs need explicit aliases; completion does not infer types or foreign keys through arbitrary derived expressions. The helper ships with the application and needs no third-party tools. Diagnostics identify unclosed strings, comments, and parentheses; they do not replace server-side SQL validation. If the language server is unavailable, normal editing, execution, and basic completion remain available.

## Apache Cassandra

Cassandra support currently targets the native macOS client and shared Go helper.
Enter one or more contact points, port `9042`, an optional default keyspace and
local datacenter. Authentication may be omitted for an unsecured development
cluster; passwords for authenticated profiles stay in Keychain. TLS verifies the
certificate and hostname by default. Each SQL tab owns a separate driver session
and its own `USE` keyspace. `LOCAL_QUORUM` is the default consistency level; the
selected consistency is shown in the workspace and affects availability and the
values observed during replica failures.

For a connected profile, **Cluster Nodes** in the sidebar or profile context menu
shows discovered node addresses, driver UP/DOWN status, datacenters, racks and
host IDs. Refresh reads the service session's latest driver observations without
probing nodes or running CQL. The snapshot time is shown; this is the client's
view of connectivity, not a cluster-wide health assessment.

The editor runs CQL statements and scripts, retaining `BEGIN ... BATCH ... APPLY
BATCH` as one statement. Scripts stop at the first error and keep completed
results. The catalog includes keyspaces, tables, materialized views, indexes and
user-defined types, with partition keys, clustering columns and static columns.
Language assistance includes CQL schema and authorization keywords, native and
user-defined types in declarations, existing objects in ALTER/DROP/TRUNCATE,
INSERT column lists, DELETE selectors and ANN ordering. Column suggestions retain
partition/clustering/static roles. Connected completion snapshots also load UDF
and aggregate declarations, including overloads, parameter types and return types,
without fetching their source bodies or executing them. Unqualified calls use
the target table's keyspace when available, falling back to the tab's current
keyspace while the statement is incomplete; qualified calls can address another
keyspace. UDT declaration suggestions stay within the declaration's keyspace.

Offline function completion and signature help cover conversions, JSON, time,
aggregates and Cassandra 5.0 math, collection, masking and vector functions.
Nested map, set, list, tuple and UDT literals retain the correct active argument.
Functions introduced in 5.0 remain visible offline; the connected server determines
availability. Diagnostics cover incomplete strings, delimiters and unsupported
cqlsh directives; server-side validation determines semantic correctness. The
bundled language server also accepts the `cql` document language identifier.
See Apache's [CQL functions](https://cassandra.apache.org/doc/stable/cassandra/developing/cql/functions.html)
and [JSON support](https://cassandra.apache.org/doc/stable/cassandra/developing/cql/json.html).

Table browsing uses sequential opaque cursors; changing query conditions or
reconnecting resets navigation. Generated queries never silently add `ALLOW
FILTERING`, global sorting or automatic row counts. Cassandra requires queries
that fit the table's partition/clustering keys and available indexes.
Generated filters support scalar values within those key/index rules. Collection,
tuple, UDT and vector predicates require explicit CQL. Generated CREATE statements
are partial definitions: inspect TTL/options, indexes and grants separately;
they are not schema backups. A successful DDL acknowledgement does not guarantee
that an unavailable peer has received the schema change.

Cassandra grid editing supports conditional updates to multiple existing rows per
Apply. Pinned colored labels (`P1`, `P2`, etc.) identify partitions in the loaded
page; hover over a label to inspect its partition-key values, or click it to select
all loaded rows in that partition, including rows outside the visible area. These labels are
presentation only and are not copied or exported. The status beside Apply counts
partitions in pending edits, independently of row selection. Edits spanning
partitions or missing a complete partition key disable Apply.
Changes use the usual preview and confirmation workflow. Every edited row must
belong to the same complete partition key. Multi-row Apply sends one conditional
CQL batch: all original-value checks must match for any row to be updated. A
known rejection saves no rows and retains every pending edit. Requests spanning
different partitions are rejected before writing, since Cassandra does not offer
cross-partition conditional transactions. A timeout or lost acknowledgement can
leave the outcome of the whole batch unknown; DBeer blocks further editing until
the data is reviewed and reloaded and never automatically retries the batch. Scalar tables are
supported; primary keys and static columns are read only. Tables containing
counters, durations, collections, tuples, UDTs or vectors require explicit CQL,
as do inserts, deletes and rows with only NULL regular values. Apply checks the
original non-key values and rejects a changed or deleted row. Updated cells use
the table's default TTL; an existing cell TTL is not preserved. SQL transaction
controls remain unavailable. CQL `UPDATE`
is an upsert, batches do not offer interactive SQL transactions, and Stop cannot
undo an already sent write. A write timeout or lost response may leave an unknown
outcome; DBeer reports this explicitly and does not repeat the command. A known
server acknowledgement remains known if result decoding, display delivery or
export publication subsequently fails; the remaining script is stopped. Readonly
is a local client restriction for Cassandra, so use a restricted server role
when write prevention must be enforced by the database.
Unqualified function calls can resolve to keyspace UDF overloads, so ambiguous
calls require confirmation and are blocked by local readonly. Completion uses
`system.` for ordinary native functions; `COUNT(*)`, `TTL`, `WRITETIME`, `MAXWRITETIME` and
`CAST(... AS ...)` retain their dedicated CQL selector syntax.
Local readonly assessment recognizes metadata reads (`LIST`, `DESCRIBE`/`DESC`),
tuple and TOKEN relations, collection/UDT selectors and system-qualified native
functions. User-defined calls, including calls nested in literals, still require
the existing execution policy.

Large interactive results stop requesting additional pages at display limits.
Run to File intentionally reads all pages with bounded streaming. Exact
`decimal`/`varint` values remain strings, blobs use Base64, and collections,
tuples, UDTs and vectors use CQL value notation. NULL, empty text and the text
`NULL` remain distinct. ScyllaDB, cloud services and other compatible products
have not been certified. TTL, counters, static columns and collections need
separate preview/apply rules before future grid editing can be enabled.

## Building

Requires macOS 14+ on Apple Silicon, Swift 6 with Swift Testing, and the Go version specified in `helper/go.mod`. Verified locally with Swift 6.4 and Go 1.27.1. Full Xcode is not required for application builds or component tests. Go downloads dependencies on the first build.

```sh
./scripts/build-app.sh
open build/DBeer.app
```

The output is `build/DBeer.app`, using the release configuration by default. For debug, run `CONFIGURATION=debug ./scripts/build-app.sh`. The packaged application includes the helper; Go, Swift, and source code are not needed to run it.

VERSION and BUILD_NUMBER define the application version and build number. The application and helper use a persistent **Apple Development** certificate from the login Keychain. If multiple certificates are available, set DBEER_SIGNING_IDENTITY to the SHA-1 shown by `security find-identity -v -p codesigning`. Use DBEER_SIGNING_KEYCHAIN for a different Keychain. The script never falls back to ad hoc signing. macOS may request codesign access to the key on first use.

Application icons are in `macos/Resources`; after editing SVG files, run `./scripts/build-icon.sh` to regenerate PNG/ICNS files. CI uses a separate temporary signing certificate and marks builds with DBeerBuildKind=ci; these builds are not used as team updates.

## Windows/Linux GPUI client — contributions welcome

Contributions to the experimental Windows and Linux clients are welcome.
Current feature development and verification target macOS only. Windows/Linux
clients are outside the v0.2.0 roadmap and release scope, with no release date
announced. The existing Rust/GPUI prototype and the following instructions
provide a starting point for contributors; platform development, paired builds,
protocol compatibility and native acceptance need contributor ownership.

The [GPUI Kit client](prototypes/gpui/README.md) is the experimental Windows/Linux
frontend, using the existing Go helper for PostgreSQL and MySQL. CI builds native
Windows x64 and Ubuntu 24.04 x64 candidates with an exact matching helper and
isolated unmarked headless tests. The supported acceptance targets are Windows 11
x64 and Ubuntu 24.04 x64 Wayland/X11; their native desktop gates remain pending.
Native wrappers compile the pair by default; `--test --package` / `-Test -Package`
also verifies and prepares immutable unsigned candidates under `build/gpui/candidates/`.
Fresh startup opens empty SQL without demo connections. Product display identity
is DBeer / `app.dbeer.DBeer`, while original private GPUI data and credential
namespaces stay unchanged. See [native build details](prototypes/gpui/BUILD_INTEGRATION.md)
and [installation/update instructions](prototypes/gpui/packaging/INSTALL.md).

The macOS product remains the SwiftUI/AppKit application, built with
`./scripts/build-app.sh`; its CI, packaging, profiles, and Keychain service stay
independent. For local GPUI development on Mac, use `./scripts/gpui-prototype.sh`
or `./scripts/build-gpui-app.sh` (macOS 15+, Rust, and Go). GPUI uses separate
profiles and the operating system's credential store on each platform. See the
client guide for platform builds, dependencies, checks, and limitations.

To reclaim local GPUI build space, stop GPUI builds and test runs, then preview
and apply cleanup (Python 3.9+):

```sh
./scripts/clean-gpui.sh           # preview only; --verbose lists every path
./scripts/clean-gpui.sh --apply   # remove the selected outputs
```

Cleanup is limited to `build/gpui/`, including nested review build directories.
It removes compiled binaries and recognized Rust/Swift/Go/Python caches while
retaining reports, logs, screenshots, document and archive formats even inside
output directories. Candidates, release/archive directories, source snapshots
outside caches, fixture directories, installed toolchains, and the PowerShell
runtime are kept intact.
Some compiler JSON metadata and dependency documentation may remain to preserve
possible evidence. Symlinks are retained and never followed. Native Swift
outputs, shared `build/.cache/` caches, and `build/releases/` are outside its
scope. Applied runs record their selected paths in
`build/maintenance/gpui-cleanup-*.json`; subsequent runs can reclaim new outputs.

## Verification

```sh
./scripts/test.sh --filter SQLScriptParserTests
./scripts/test.sh --filter 'SQLEditorTests/executionHighlight'
./scripts/test.sh --all
./scripts/test-postgres.sh
./scripts/test-mysql.sh
./scripts/test-tls.sh
./scripts/test-mongodb.sh  # MongoDB 8.0, authenticated plain/TLS and replica set
./scripts/test-cassandra.sh  # Cassandra 4.1/5.0, plain and authentication/TLS
./scripts/test-cassandra.sh --version 5.0 --mode tls --multi-node  # replica failure profile
```

The opt-in `./scripts/test-mongodb-ui.sh plain` and
`./scripts/test-mongodb-ui.sh tls` runners open native macOS windows against a
disposable MongoDB 8.0 server. They check the connection editor, document browsing,
paging, filters, sort, aggregation and BSON inspection in light and dark
appearances, plus automatic completion and keyboard acceptance in a native editor.
They use isolated credentials and synthetic documents;
screenshots are written to `build/mongodb-ui/`. These checks require an interactive
macOS session and Screen Recording access; run them only when UI verification is
requested. They are not part of the default helper integration run.

The opt-in `./scripts/test-table-browse-ui.sh` runner checks draft filters,
AND/OR groups, ordered sorting and saved-view actions against disposable
PostgreSQL 17, MySQL 8.4, Cassandra 5.0 and MongoDB 8.0 servers in both appearances.
It verifies explicit Apply, Cassandra restrictions, long nested configurations,
and SQL-result headers, using private profiles and saved-view storage. Docker and
an interactive macOS session are required; run it only when UI verification is
requested. Logs and owned-window captures go to `build/table-browse-ui/`.

The opt-in `./scripts/test-r22-ui.sh` runner checks SQL result source rows and
editing in native windows against disposable PostgreSQL and MySQL servers. It
exercises Run, inline cell editing, SQL preview, Apply, conflict handling and
source-row navigation in both appearances, with exact typed fixture values.
It requires explicitly requested UI verification, Docker and an interactive
macOS session; screenshots are written to `build/r22-ui/`. Profiles, credentials,
workspace state and database tables are isolated from normal application data.

The opt-in `./scripts/test-r27-ui.sh` runner checks synchronization plans in native
windows with disposable PostgreSQL/MySQL profiles. It covers light/dark appearances,
operation selection and dependencies, manual/empty plans, native Save dialogs,
keyboard actions and new disconnected target editor drafts. It requires explicit
UI verification, Docker and an interactive macOS session; screenshots go to
`build/r27-ui/`. The source session and target data remain unchanged by planning.
Completing the system Save dialog also requires existing Accessibility access;
that scenario is skipped without it. The runner does not request or change
privacy permissions.
Optional `--filter` arguments select focused scenarios through the same fixture
runner.

For small changes, select affected Swift suites or methods with `--filter` (a regular expression; the flag can be repeated). This mode skips Go tests. Theme and UI checks run only when selected by the filter. A complete Go race and Swift Testing run requires explicit `--all`; use it for cross-cutting changes and final verification. Without a mode, the script prints usage and exits without building or testing. CI runs the full suite.

Both `test.sh` modes build the application and run Swift Testing in a temporary test Keychain. An empty test selection is a failure. Database-dependent checks are skipped when no database is available. The test-postgres.sh and test-mysql.sh scripts start isolated Docker databases with random passwords; a missing required database is a failure.

The native host also receives a private Foundation data home under ignored
`build/`, so default workspace, investigation and snapshot stores do not read or
rewrite normal application data. The caller's `HOME`, signing identity and
Keychain setup remain unchanged. The private Foundation data is removed after
successful and failed native runs.

To run the complete native scenario with both engines:

```sh
DBEER_QA_OUTPUT_DIR="$PWD/build/qa" ./scripts/test-postgres.sh ./scripts/test-mysql.sh ./scripts/test.sh --all --require-postgres
```

Select versions with DBEER_TEST_POSTGRES_IMAGE=postgres:18 and DBEER_TEST_MYSQL_IMAGE=mysql:8.0. `test-tls.sh` creates a temporary CA and checks trust, hostname mismatch, and an untrusted certificate against a real PostgreSQL server. MySQL TLS is covered by test-mysql.sh. Containers and keys are removed after verification; diagnostic logs never contain SQL, results, or passwords. Cassandra checks run both target versions in plain and authenticated TLS modes; `--udf` enables a harmless overloaded-function safety regression in the isolated fixture. Structured per-test evidence is retained under `build/cassandra/`; missing or skipped required live scenarios fail the runner. The optional three-node profile runs schema checks while all replicas are healthy, then stops one node and verifies quorum availability and `ALL` failure against an existing schema.

Use DBEER_TEST_DSN for an existing isolated PostgreSQL test database; add `--require-postgres` to the selected mode to require it. For helper-only tests, including Linux, run `./scripts/test-go.sh`. Caches and reports live in the ignored build/ directory.

`./scripts/test-ssh-config.sh` runs transport-only OpenSSH configuration checks
against temporary loopback sshd servers, including aliases, Include, two jumps,
ProxyCommand, key review and process cleanup on cancellation or helper loss.
It creates only fixture keys and does not change the system SSH service.
For database/TLS/cancellation coverage, run
`./scripts/test-ssh.sh --engine postgresql` or
`./scripts/test-ssh.sh --engine mysql`; these use isolated Docker fixtures. None
of these SSH runners launches the application or performs UI checks.

A separate synchronous Swift Testing host runs native tests: it keeps the main run loop alive after AppKit callbacks and works around the [Swift async-main issue](https://github.com/swiftlang/swift/issues/91716). The runner requires a completed Swift Testing summary; an early exit with code 0 is a failure.

GitHub Actions covers Linux Go race tests, required PostgreSQL 16/17/18 and MySQL 8.0/8.4 with TLS, MongoDB 8.0 with TLS and a replica set, and macOS arm64 with Swift, native windows, fixtures, application builds, and a temporary Keychain.

Reproduce the separate packaged-archive acceptance run from build 5 to build 6 using Apple XCTest UI Testing:

```sh
./scripts/test-install-update.sh > build/install-update-acceptance.log 2>&1
```

Only this UI runner requires full Xcode and control of a separate application; Docker and both archives with SHA256 files are also required. Any other DBeer instance must be quit normally. The run uses isolated profiles and new test UUIDs in the regular Keychain. **October 18, 2026 — PASS**, five phases and cleanup, actual exit code 0: two-profile import, PostgreSQL/MySQL `SELECT 1` before and after updating, Cancel/Stop and Continue during a long query, UUID/draft/Keychain preservation, and normal shutdown. Native/model matrices are checked separately.

The same runner can verify an existing archive against a current signed app
without creating a release ZIP:

```sh
./scripts/test-install-update.sh \
  --baseline-archive "$PWD/build/releases/DBeer-0.1.0-6-macos-arm64.zip" \
  --candidate-app "$PWD/build/DBeer.app"
```

Repeat with the existing `DBeer-0.2.0-8-macos-arm64.zip` baseline. This mode checks
the immutable archive checksum, persistent app/helper signatures, exact migration
backups, disconnected restoration and PostgreSQL/MySQL reconnection using the
baseline's Keychain credentials. Candidate identity includes full bundle hashes
even when version/build metadata match. It uses isolated data and new fixture
credentials; it does not update the owner's installed app or certify a future
release ZIP. See [acceptance details](macos/AcceptanceTests/README.md).

## Local MCP agent access

To connect Codex, keep DBeer running and register its local MCP server:

```sh
codex mcp add dbeer -- /Applications/DBeer.app/Contents/Helpers/dbeer-core --mcp
```

Restart Codex, then ask: “Through DBeer, show the available connections.” Approve
the profiles in DBeer; access defaults to read-only, with write permission selected
separately. Revoke access in **Settings → Agents**. Adjust the application path if
DBeer is installed elsewhere. Codex desktop and CLI share this configuration.

DBeer uses the official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)
over stdio. For other MCP clients, configure this executable and argument:

```json
{
  "mcpServers": {
    "dbeer": {
      "command": "/Applications/DBeer.app/Contents/Helpers/dbeer-core",
      "args": ["--mcp"]
    }
  }
}
```

The first tool call asks for permission inside DBeer. Select individual
PostgreSQL, MySQL, Cassandra or MongoDB profiles; all start unselected. Reading is the default. Each
profile has a separate write checkbox, and a profile's existing readonly policy
cannot be relaxed by an agent grant. Client names are self-reported labels.
The dialog identifies each profile's server, database, account, environment and
stable identifier. Return/Escape deny access, and another prompt cannot be nested
inside an existing permission or operation review.
Grants last for the current client connection and application session. Review
active clients or revoke access in **Settings → Agents**. Restarting a client
requires fresh approval; restored documents never establish an agent grant.

The tools are `dbeer_connections` (approved profile identifiers, engine, query
language and readonly enforcement), `dbeer_catalog`, `dbeer_query`,
`dbeer_cancel` and the separate `dbeer_command` foundation. All current engines
reject native commands; a Redis implementation remains future work.
PostgreSQL/MySQL/SQLite accept SQL, Cassandra accepts CQL, and MongoDB
accepts the same single JSON find/aggregation request as the editor, all through
the query tool's `sql` string argument. MongoDB writes are limited to supported
`$out`/`$merge` aggregation stages; JavaScript, arbitrary CRUD and administrative
commands are not exposed.

`dbeer_command` accepts a command name and ordered text or canonical-Base64
binary arguments, with the same explicit grants, cancellation and uncertain
write handling. The existing five engines currently return an unsupported
command reason; this contract does not add a Redis connection or command
adapter. The query tool keeps its existing `sql` argument. Native typed replies
use an additive matrix and preserve ordered entries and original scalar bytes.

Catalog kinds `schemas`, `tables` and `columns` remain available for every engine.
Cassandra also accepts `keyspaces`; MongoDB accepts `databases`, `collections` and
`fields`. Supply the SQL schema, Cassandra keyspace or MongoDB database in `schema`,
and the table/collection in `object`. MongoDB fields are sampled from at most 32
documents, rather than an exhaustive schema; `displayNotice` retains that warning.
An explicit `affectedRowCountKnown: false` means that an affected count is unknown,
including Cassandra writes. MongoDB documents retain Canonical Extended JSON.
Queries use a fresh client-chosen `queryId` UUID so a concurrent cancel call can
target them. Cancellation retires that identifier in the current client's
namespace even if the query is still queued, preventing late execution. Repeated
cancellation succeeds and reveals nothing about other clients' operations.
Each operation opens an independent database session and closes it
after completion; GUI tabs and their transactions are independent. Queries
accept one assessed SQL/CQL statement or MongoDB JSON request, return at most
1,000 rows (default 100), use a 1–60 second deadline (default 30), and cap the encoded native broker payload at
1 MiB. The MCP envelope also includes the SDK's text fallback and structured
content, so its total encoded size is larger. Query text is limited to 96 KiB,
subject to the 128 KiB encoded request limit. SQL NULL,
empty strings, text `NULL`, exact numeric strings and base64 binary cells remain
distinct. Omitted rows are marked truncated; individual cell values are never
shortened. Catalog listings are bounded and do not offer arbitrary helper calls.

Write grants retain the existing execution policy: dangerous/unknown operations
and production writes require an exact operation preview and confirmation inside
DBeer. Revocation rejects new work, cancels active operations and closes owned
sessions. Cancellation or a lost connection can leave a submitted write with an
unknown outcome; check it before retrying. Database permissions remain the strict
boundary for hidden side effects and temporary objects, as with ordinary readonly
profiles. Cassandra and MongoDB enforce readonly locally, as reported by
`readOnlyEnforcement`; restricted database roles remain the server boundary.
Cassandra keeps the profile's consistency level, does not add `ALLOW FILTERING`,
and never retries uncertain writes. Each operation has its own session, so `USE`
does not persist between calls and SQL transactions are unavailable on these
engines. A grant selects a profile/credential context; server roles determine
which databases or keyspaces that account can access. Cancellation stops waiting
and reading; it does not guarantee that the server stopped an already sent write.

The private owner-only Unix socket accepts only the same local user. MCP exposes
no credentials, arbitrary filesystem access, exports, CLI providers or password
commands. Configure SSH passwords/passphrases in DBeer first; agent operations do
not prompt for missing secrets. **Settings → Agents** keeps the latest 200 session
activity entries with client/profile identifiers, time, permission, outcome and
response size. This in-memory journal resets on quit and contains no SQL, results
or credentials. An app that is closed or unavailable produces a clear tool error.

Explicit native UI acceptance with disposable PostgreSQL, MySQL, Cassandra and
MongoDB fixtures runs via
`./scripts/test-r04-ui.sh`. It exercises production permission/confirmation dialogs
and Settings controls in both appearances, real stdio MCP cancellation/revocation
under blocked output, and focused agent regressions. The runner opens and captures
only its own test windows and requires the usual persistent signing identity.

## Releases

The current release is **0.5.0, build 14**, available with its checksum from
[GitHub Releases](https://github.com/nullawhale/dbeer/releases/tag/v0.5.0).
It contains the native macOS SwiftUI/AppKit client and bundled Go helper.
Windows/Linux GPUI candidates are outside this release. Earlier prereleases,
including [0.2.0/build 8](https://github.com/nullawhale/dbeer/releases/tag/v0.2.0-build.8),
retain their original tags, archives and checksums.

After verification on the owner's machine, `./scripts/package-release.sh` builds
with the persistent signing identity, verifies signatures, and creates
`build/releases/DBeer-<version>-<build>-macos-arm64.zip` and `.zip.sha256`. The ZIP
includes the [license](LICENSE), changelog and [installation instructions](INSTALL.md).
The script creates local files; publishing a GitHub release is a separate step.
Existing archives are never overwritten and temporary CI signatures are rejected.

The previous **0.1.0** internal release passed installation and update acceptance
from build 5 to build 6 on the current Mac. On October 18, 2026, the owner waived
that release's required second-Mac check. These historical results do not certify
the new build 14 archive. No new installed-archive acceptance was run for 0.5.0.
Finder/Gatekeeper and installation on a clean second
device have not been verified. An Apple Development signature is not notarization.

Windows/Linux contributions are welcome outside the release roadmap. Public overview sources:
[dbeer-landing](https://github.com/nullawhale/dbeer-landing).

## License

DBeer is licensed under the [GNU General Public License, version 3 only](LICENSE)
(`SPDX-License-Identifier: GPL-3.0-only`).

DBeer is distributed without any warranty, including the implied warranties of
merchantability or fitness for a particular purpose. See [LICENSE](LICENSE) for
the full terms.

Third-party code and resources retain their respective licenses and notices.
