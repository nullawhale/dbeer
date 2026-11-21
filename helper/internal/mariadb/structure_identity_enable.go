package mariadb

import (
	"math"
	"strconv"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/tableedit"
)

func (s *Session) mariaDBIdentityUnitAllocation() error {
	result, err := s.work.client.Execute("SELECT @@SESSION.auto_increment_increment,@@SESSION.auto_increment_offset,@@GLOBAL.auto_increment_increment,@@GLOBAL.auto_increment_offset,@@SESSION.insert_id")
	if err != nil {
		return err
	}
	defer result.Close()
	unproven := &adapter.ConnectionError{Category: "validation", Message: "AUTO_INCREMENT requires unit increment and offset on the owner and server defaults, with no pending forced session insert ID."}
	if result.RowNumber() != 1 || result.ColumnNumber() != 5 || result.Warnings != 0 {
		return unproven
	}
	for i, want := range []string{"1", "1", "1", "1", "0"} {
		value, err := result.GetString(0, i)
		if err != nil || value != want {
			return unproven
		}
	}
	return nil
}

// The caller already holds the original table's WRITE lock. Both probes use
// the proven single-column PRIMARY KEY without scanning the table.
func (s *Session) mariaDBIdentityEnableNext(b tableedit.Baseline, column string) (string, error) {
	if err := s.mariaDBIdentityUnitAllocation(); err != nil {
		return "", err
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	key := QuoteIdentifier(column)
	if !mariaDBStructureModeHas(b, "NO_AUTO_VALUE_ON_ZERO") {
		result, err := s.work.client.Execute("SELECT 1 FROM " + target + " WHERE " + key + "=0 LIMIT 1")
		if err != nil {
			return "", err
		}
		ok := result.ColumnNumber() == 1 && result.RowNumber() == 0 && result.Warnings == 0
		result.Close()
		if !ok {
			return "", &adapter.ConnectionError{Category: "validation", Message: "A stored zero key requires NO_AUTO_VALUE_ON_ZERO already active. No native DDL was sent."}
		}
	}
	result, err := s.work.client.Execute("SELECT CAST(" + key + " AS CHAR) FROM " + target + " ORDER BY " + key + " DESC LIMIT 1")
	if err != nil {
		return "", err
	}
	defer result.Close()
	if result.ColumnNumber() != 1 || result.RowNumber() > 1 || result.Warnings != 0 {
		return "", tableedit.ErrUnsupported
	}
	var highest int64
	if result.RowNumber() == 1 {
		value, readErr := result.GetString(0, 0)
		highest, err = strconv.ParseInt(value, 10, 64)
		if readErr != nil || err != nil || strconv.FormatInt(highest, 10) != value {
			return "", tableedit.ErrUnsupported
		}
	}
	fact, ok := tableedit.FindColumn(b, column)
	if !ok || fact.Type.Value == nil {
		return "", tableedit.ErrUnsupported
	}
	switch fact.Type.Value.Ref.Name {
	case "int":
		if highest >= math.MaxInt32 {
			return "", mariaDBIdentityExhausted
		}
	case "bigint":
		if highest >= math.MaxInt64 {
			return "", mariaDBIdentityExhausted
		}
	default:
		return "", tableedit.ErrUnsupported
	}
	return strconv.FormatInt(max(highest, 0)+1, 10), nil
}

var mariaDBIdentityExhausted = &adapter.ConnectionError{Category: "validation", Message: "The signed primary key has no representable next automatic value. No native DDL was sent."}

func mariaDBIdentityEnableCounterMatches(b tableedit.Baseline, expected string) bool {
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	if !ok {
		return false
	}
	for i, token := range native.suffix {
		if mariaDBNativeWord(token, "AUTO_INCREMENT") {
			return i+2 < len(native.suffix) && native.suffix[i+1].value == "=" && native.suffix[i+2].value == expected
		}
	}
	// SHOW CREATE normally omits the counter when its value is one.
	return expected == "1"
}
