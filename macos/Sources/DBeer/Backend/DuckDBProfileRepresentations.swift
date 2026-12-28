import Foundation

// These representations only contribute to distributions. Keep this gate
// separate from browse predicates, numeric aggregates and editing.
enum DuckDBProfileRepresentations {
    static let capability = "duckdbProfileRepresentationsV1"

    static func sampleKind(_ column: ResultColumn, capabilities: Set<String>) -> String? {
        let exact = DuckDBCatalogAdmission.supportsExact(capabilities)
        if let kind = DuckDBCatalogAdmission.sampleValueKind(column, extended: exact) { return kind }
        guard exact, capabilities.contains(capability), column.engine == .duckdb,
              DuckDBCatalogAdmission.validSampleIdentifier(column.name), column.typeIdentity == nil else { return nil }
        return representationKind(column.nativeType)
    }

    private static func representationKind(_ native: String) -> String? {
        switch native {
        case "FLOAT": "float32"
        case "DOUBLE": "float64"
        case "BIT", "INTERVAL", "TIME WITH TIME ZONE", "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ_NS": "native"
        default: nil
        }
    }

    static func valid(_ cell: NativeValue, column: ResultColumn, kind: String) -> Bool {
        guard DuckDBCatalogAdmission.validSampleValue(cell, column: column, kind: kind) else { return false }
        let type = column.nativeType
        guard let expected = representationKind(type) else { return true }
        guard expected == kind else { return false }
        if cell.kind == "null" { return true }
        guard let text = cell.value else { return false }
        switch type {
        case "FLOAT", "DOUBLE": return true // NativeValue.matches checks the exact IEEE bits.
        case "BIT": return !text.isEmpty && text.utf8.allSatisfy { $0 == 48 || $0 == 49 }
        case "INTERVAL":
            guard text.utf8.count <= 80 else { return false }
            let parts = text.split(separator: " ", omittingEmptySubsequences: false)
            guard parts.count == 6, let months = Int32(parts[0]), let days = Int32(parts[2]),
                  let micros = Int64(parts[4]) else { return false }
            return text == "\(months) months \(days) days \(micros) microseconds"
        case "TIME WITH TIME ZONE": return exactClock(text)
        case "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ_NS":
            if text == "infinity" || text == "-infinity" { return true }
            guard text.hasSuffix("+00") else { return false }
            let instant = String(text.dropLast(3))
            return DuckDBSearchPredicates.canonical(instant, as: type == "TIMESTAMPTZ_NS" ? "TIMESTAMP_NS" : "TIMESTAMP") == instant
        default: return false
        }
    }

    private static func exactClock(_ text: String) -> Bool {
        guard text.utf8.count <= 24, let sign = text.firstIndex(where: { $0 == "+" || $0 == "-" }) else { return false }
        let clock = String(text[..<sign])
        guard clock == "24:00:00" || DuckDBSearchPredicates.canonical(clock, as: "TIME") == clock else { return false }
        let offset = text[text.index(after: sign)...]
        let parts = offset.split(separator: ":", omittingEmptySubsequences: false)
        guard parts.count <= 3, offset != "00" || text[sign] == "+", parts.count == 1 || parts.last != "00" else { return false }
        for (index, field) in parts.enumerated() {
            guard field.utf8.count == 2, field.utf8.allSatisfy({ (48...57).contains($0) }),
                  let value = Int(field), value <= (index == 0 ? 15 : 59) else { return false }
        }
        return true
    }
}
