package protocol

import (
	"strings"
	"unicode/utf8"
)

// Database is a database name for relational engines and the optional default
// keyspace for Cassandra. Empty legacy engines retain PostgreSQL semantics.
func (connection Connection) CassandraConsistency() string {
	if connection.Consistency == "" {
		return "LOCAL_QUORUM"
	}
	return connection.Consistency
}

const DuckDBLogicalLinkCapability = "duckdbLogicalLinkV1"

func (connection Connection) Valid() bool {
	if connection.DuckDBScalarParameters && (connection.DatabaseEngine() != "duckdb" || connection.DuckDB == nil ||
		connection.DuckDB.ReviewedWrites || connection.Policy == nil || !connection.Policy.ReadOnly ||
		connection.SessionPurpose != "" || connection.DuckDBFileIdentity != nil || connection.DuckDBSearchMatchOpen != "" ||
		connection.DuckDBLinkOwner != "" || connection.DuckDBSchemaWatchSource != "") {
		return false
	}
	if connection.DuckDBLinkOwner != "" && (!ValidID(connection.DuckDBLinkOwner) || connection.DatabaseEngine() != "duckdb" ||
		connection.DuckDB == nil || connection.DuckDB.ReviewedWrites || connection.Policy == nil || !connection.Policy.ReadOnly ||
		connection.SessionPurpose != "" || connection.DuckDBFileIdentity != nil || connection.DuckDBSearchMatchOpen != "") {
		return false
	}
	if connection.DuckDBSearchPreview && !connection.DuckDBSearchRelations ||
		connection.DuckDBSearchRelations && !connection.DuckDBSearchPredicates ||
		connection.DuckDBSearchPredicates && !connection.DuckDBSearchScalarMatches ||
		connection.DuckDBSearchScalarMatches && !connection.DuckDBSearchMatches {
		return false
	}
	if connection.DuckDBSearchMatches || connection.DuckDBSearchMatchOpen != "" {
		if connection.DatabaseEngine() != "duckdb" || connection.DuckDB == nil || connection.DuckDB.ReviewedWrites ||
			connection.DuckDBFileIdentity != nil || connection.Policy == nil || !connection.Policy.ReadOnly {
			return false
		}
		if connection.DuckDBSearchMatches {
			if connection.SessionPurpose != DuckDBValueSearchPurpose || connection.DuckDBSearchMatchOpen != "" {
				return false
			}
		} else if connection.SessionPurpose != "" || !ValidDuckDBSearchMatchReceipt(connection.DuckDBSearchMatchOpen) {
			return false
		}
	}
	if connection.SessionPurpose == DuckDBSchemaWatchPurpose {
		if connection.DatabaseEngine() != "duckdb" || !ValidID(connection.DuckDBSchemaWatchSource) {
			return false
		}
	} else if connection.DuckDBSchemaWatchSource != "" {
		return false
	}
	if identity := connection.DuckDBFileIdentity; identity != nil {
		_, _, valid := identity.Numbers()
		if !valid || connection.DatabaseEngine() != "duckdb" || connection.Policy == nil || !connection.Policy.ReadOnly {
			return false
		}
	}
	if connection.DatabaseEngine() == "duckdb" {
		return connection.DuckDB != nil && connection.DuckDB.Valid() && connection.SQLite == nil && connection.MongoDB == nil &&
			connection.Host == "" && connection.Port == 0 && connection.Database == "" && connection.User == "" &&
			connection.Password == "" && connection.PasswordCommand == nil && connection.SSH == nil &&
			connection.SSLRootCert == "" && connection.SSLMode == "disable" && len(connection.ContactPoints) == 0 &&
			connection.LocalDatacenter == "" && connection.Consistency == "" &&
			(connection.SessionPurpose == "" || (connection.SessionPurpose == "structure" || connection.SessionPurpose == DuckDBARTIndexPurpose || connection.SessionPurpose == DuckDBARTIndexDropPurpose || connection.SessionPurpose == DuckDBPayloadWidenPurpose || connection.SessionPurpose == DuckDBAtomicCreateMigrationPurpose || connection.SessionPurpose == DuckDBColumnAppendPurpose || connection.SessionPurpose == DuckDBColumnRenamePurpose || connection.SessionPurpose == DuckDBReconstructionPurpose || connection.SessionPurpose == DuckDBTableActionsPurpose || connection.SessionPurpose == DuckDBSequenceCreatePurpose || connection.SessionPurpose == DuckDBEnumCreatePurpose) && connection.DuckDB.ReviewedWrites ||
				(connection.SessionPurpose == DuckDBValueSearchPurpose || connection.SessionPurpose == DuckDBSchemaWatchPurpose) &&
					connection.Policy != nil && connection.Policy.ReadOnly && connection.DuckDBFileIdentity == nil && !connection.DuckDB.ReviewedWrites) &&
			(connection.Policy == nil || connection.Policy.Valid()) &&
			(!connection.DuckDB.ReviewedWrites || connection.DuckDBFileIdentity == nil && connection.Policy != nil && !connection.Policy.ReadOnly)
	}
	if connection.DuckDB != nil {
		return false
	}
	if connection.DatabaseEngine() == "sqlite" {
		return connection.SQLite != nil && connection.SQLite.Valid() && connection.Host == "" && connection.Port == 0 && connection.Database == "" && connection.User == "" && connection.Password == "" && connection.PasswordCommand == nil && connection.SSH == nil && connection.MongoDB == nil && connection.SSLRootCert == "" && (connection.SSLMode == "disable" || connection.SSLMode == "") && len(connection.ContactPoints) == 0 && connection.LocalDatacenter == "" && connection.Consistency == "" && (connection.SessionPurpose == "" || connection.SessionPurpose == "structure" || connection.SessionPurpose == "import")
	}
	if connection.SQLite != nil {
		return false
	}
	if connection.SessionPurpose != "" && (connection.SessionPurpose != "structure" && connection.SessionPurpose != "import" && connection.SessionPurpose != "monitor" || connection.DatabaseEngine() != "postgresql" && connection.DatabaseEngine() != "mysql" && connection.DatabaseEngine() != "mariadb") {
		return false
	}
	if connection.PasswordCommand != nil && (!connection.PasswordCommand.Valid() || connection.Password != "" || connection.User == "") {
		return false
	}
	if connection.SSH != nil && !connection.SSH.Valid() {
		return false
	}
	if connection.Port < 1 || connection.Port > 65535 {
		return false
	}
	engine := connection.DatabaseEngine()
	if engine == "mongodb" {
		return connection.validMongoDB()
	}
	if connection.MongoDB != nil {
		return false
	}
	if engine != "cassandra" {
		return (engine == "postgresql" || engine == "mysql" || engine == "mariadb") && connection.Host != "" && connection.Database != "" && connection.User != "" &&
			len(connection.ContactPoints) == 0 && connection.LocalDatacenter == "" && connection.Consistency == ""
	}
	if len(connection.ContactPoints) > 32 || (connection.Host == "" && len(connection.ContactPoints) == 0) ||
		(connection.User == "" && connection.Password != "") || (connection.SSLMode != "disable" && connection.SSLMode != "verify-full") {
		return false
	}
	for _, value := range append([]string{connection.Host, connection.Database, connection.LocalDatacenter, connection.User}, connection.ContactPoints...) {
		if !utf8.ValidString(value) || len(value) > 1024 || strings.ContainsRune(value, 0) {
			return false
		}
	}
	for _, host := range connection.ContactPoints {
		if strings.TrimSpace(host) == "" {
			return false
		}
	}
	switch connection.CassandraConsistency() {
	case "ONE", "TWO", "THREE", "QUORUM", "ALL", "LOCAL_QUORUM", "EACH_QUORUM", "LOCAL_ONE":
		return true
	default:
		return false
	}
}
