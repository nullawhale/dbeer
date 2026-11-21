//go:build cgo && darwin && arm64

package duckdb

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func duckBrowseOperand(column, op, value string) protocol.CatalogFilter {
	return protocol.CatalogFilter{Column: column, Operator: op, Value: &value}
}

func browseFiltered(t *testing.T, owner *Session, table string, page int, filters ...protocol.CatalogFilter) protocol.Response {
	t.Helper()
	return owner.Catalog(t.Context(), protocol.Command{Type: "catalog", ResultValues: protocol.NativeResultValuesFormat,
		Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: table, ObjectKind: "table", Page: page, Filters: filters}})
}

func requireBrowseIDs(t *testing.T, result protocol.Response, expected ...string) {
	t.Helper()
	if result.Type != "query.result" || result.SQL != "" || len(result.NativeValues) != len(expected) || result.RowCount != int64(len(expected)) {
		t.Fatalf("unexpected filtered receipt: type=%s rows=%d category=%s message=%s", result.Type, result.RowCount, result.Category, result.Message)
	}
	for i, id := range expected {
		if result.NativeValues[i][0].Kind != "integer" || *result.NativeValues[i][0].Value != id {
			t.Fatal("filtered row lost its exact signed key")
		}
	}
}

func TestDuckDBFilteredBrowseRetainsExactTypedOperands(t *testing.T) {
	owner := open(t, fixedFixture(t, `CREATE TABLE typed(id BIGINT PRIMARY KEY, v VARCHAR COLLATE NOCASE, b BLOB, amount DECIMAL(38,4), uid UUID);
		INSERT INTO typed VALUES
		('-9223372036854775808', 'NULL', from_hex('00ff'), '-9007199254740993.0001', '018fb660-65b3-778e-a96b-dcdfcb72db01'),
		(0, '', from_hex(''), '0', NULL), (1, NULL, NULL, NULL, NULL),
		(2, 'null', from_hex('00fe'), '9007199254740993.1200', NULL),
		(3, 'a%_', from_hex('01'), '9007199254740993.1201', NULL),
		(4, 'ab', from_hex('01'), '9007199254740993.1202', NULL),
		(5, 'text'' OR 1=1 --', from_hex('01'), '9999999999999999999999999999999999.9999', NULL),
		('9223372036854775807', 'max', from_hex('01'), '9007199254740993.1203', NULL);
		CREATE MACRO main.instr(s,q) AS error('stored macro must not run');
		CREATE MACRO main.from_base64(s) AS error('stored macro must not run');`))
	for _, test := range []struct {
		condition protocol.CatalogFilter
		key       string
	}{
		{duckBrowseOperand("v", "eq", "NULL"), "-9223372036854775808"},
		{duckBrowseOperand("v", "eq", ""), "0"},
		{protocol.CatalogFilter{Column: "v", Operator: "isNull"}, "1"},
		{duckBrowseOperand("v", "contains", "%_"), "3"},
		{duckBrowseOperand("v", "eq", "text' OR 1=1 --"), "5"},
		{duckBrowseOperand("b", "eq", "AP8="), "-9223372036854775808"},
		{duckBrowseOperand("b", "eq", ""), "0"},
		{duckBrowseOperand("amount", "eq", "9007199254740993.1201"), "3"},
		{duckBrowseOperand("amount", "eq", "9999999999999999999999999999999999.9999"), "5"},
		{duckBrowseOperand("id", "eq", "9223372036854775807"), "9223372036854775807"},
		{duckBrowseOperand("uid", "eq", "018fb660-65b3-778e-a96b-dcdfcb72db01"), "-9223372036854775808"},
	} {
		t.Run(test.condition.Column+test.condition.Operator+test.key, func(t *testing.T) {
			requireBrowseIDs(t, browseFiltered(t, owner, "typed", 0, test.condition), test.key)
		})
	}
	minimum := duckBrowseOperand("amount", "gt", "9007199254740993.1200")
	maximum := duckBrowseOperand("amount", "lte", "9007199254740993.1202")
	requireBrowseIDs(t, browseFiltered(t, owner, "typed", 0, minimum, maximum), "3", "4")
	leaf := func(condition protocol.CatalogFilter) protocol.CatalogFilterExpression {
		return protocol.CatalogFilterExpression{Kind: "condition", Condition: &condition}
	}
	group := &protocol.CatalogFilterExpression{Kind: "and", Children: []protocol.CatalogFilterExpression{
		{Kind: "or", Children: []protocol.CatalogFilterExpression{leaf(duckBrowseOperand("v", "ne", "NULL")), leaf(protocol.CatalogFilter{Column: "v", Operator: "isNull"})}},
		leaf(duckBrowseOperand("id", "lte", "2")),
	}}
	result := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "typed", ObjectKind: "table", FilterExpression: group},
		ResultValues: protocol.NativeResultValuesFormat})
	requireBrowseIDs(t, result, "0", "1", "2")
}

func TestDuckDBFilteredBrowseWithheldFromAttestedAgentOwner(t *testing.T) {
	path := fixedFixture(t, `CREATE TABLE selected(id BIGINT PRIMARY KEY); INSERT INTO selected VALUES (1);`)
	_, identity, err := inspectFile(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}
	settings.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{Device: strconv.FormatUint(uint64(uint32(identity.device)), 10), Inode: strconv.FormatUint(identity.inode, 10)}
	physical, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(physical.Close)
	owner := physical.(*Session)
	refused := browseFiltered(t, owner, "selected", 0, duckBrowseOperand("id", "eq", "1"))
	if owner.SupportsDuckDBBrowseFilters() || refused.Type != "error" || refused.Category != "capability" || refused.OutcomeUnknown || !refused.SQLNotExecuted {
		t.Fatal("attested agent owner admitted a bound table filter")
	}
	if reply := mustRead(t, owner, "SELECT id FROM selected"); reply.RowCount != 1 {
		t.Fatal("existing attested agent reads failed after filter refusal")
	}
}

func TestDuckDBFilteredBrowseUsesStablePrimaryKeyPaging(t *testing.T) {
	owner := open(t, fixedFixture(t, `CREATE TABLE pages(id BIGINT PRIMARY KEY, value VARCHAR);
		INSERT INTO pages SELECT id, CASE WHEN id % 2 = 0 THEN 'pick' ELSE 'drop' END FROM range(450) tbl(id) ORDER BY id DESC;`))
	for page, count := range []int{200, 25} {
		keys := make([]string, count)
		for row := range keys {
			keys[row] = fmt.Sprint((page*200 + row) * 2)
		}
		requireBrowseIDs(t, browseFiltered(t, owner, "pages", page, duckBrowseOperand("value", "eq", "pick")), keys...)
	}
}

func TestDuckDBFilteredBrowseRefusesUnsupportedShapesBeforeDataSQL(t *testing.T) {
	owner := open(t, fixedFixture(t, `CREATE TABLE closed(id BIGINT PRIMARY KEY, text VARCHAR, number DECIMAL(4,2), b BLOB, list INTEGER[], g BIGINT GENERATED ALWAYS AS (id + 1));
		CREATE VIEW projected AS SELECT id FROM closed;`))
	for _, condition := range []protocol.CatalogFilter{
		duckBrowseOperand(`text"; DROP TABLE closed;--`, "eq", "x"), duckBrowseOperand("TEXT", "eq", "x"),
		duckBrowseOperand("id", "eq", "9223372036854775808"), duckBrowseOperand("id", "eq", "01"),
		duckBrowseOperand("number", "eq", "9.999"), duckBrowseOperand("number", "eq", "100"), duckBrowseOperand("number", "eq", "1e2"),
		duckBrowseOperand("b", "eq", "AP8"), duckBrowseOperand("b", "contains", "AP8="),
		duckBrowseOperand("list", "eq", "[]"), duckBrowseOperand("g", "eq", "1"),
	} {
		result := browseFiltered(t, owner, "closed", 0, condition)
		if result.Type != "error" || result.Category != "validation" || !result.Connected || !result.SQLNotExecuted || result.OutcomeUnknown {
			t.Fatalf("unsupported %s/%s reached the data SQL: %s/%s", condition.Column, condition.Operator, result.Type, result.Category)
		}
	}
	guarded := browseFiltered(t, owner, "closed", 0, duckBrowseOperand("text", "eq", strings.Repeat("a", 600<<10)), duckBrowseOperand("text", "ne", strings.Repeat("b", 600<<10)))
	if guarded.Category != "validation" || !guarded.SQLNotExecuted {
		t.Fatal("aggregate condition budget was not enforced")
	}
	view := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "projected", ObjectKind: "view", Filters: []protocol.CatalogFilter{duckBrowseOperand("id", "eq", "1")}}})
	if view.Type != "error" || view.Category != "capability" || !view.SQLNotExecuted {
		t.Fatal("filtered browse reached a view")
	}
}
