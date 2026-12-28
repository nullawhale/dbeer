import Foundation

extension QueryParameterType {
    var duckDBScalarType: String? {
        switch self {
        case .duckDBTinyInt: "TINYINT"
        case .duckDBSmallInt: "SMALLINT"
        case .duckDBInt32: "INTEGER"
        case .duckDBTimeTZ: "TIME WITH TIME ZONE"
        case .duckDBTimestampTZ: "TIMESTAMP WITH TIME ZONE"
        case .duckDBInterval: "INTERVAL"
        default: nil
        }
    }

    func acceptsDuckDBScalar(_ value: String) -> Bool {
        guard value.utf8.count <= 69, value.utf8.allSatisfy({ $0 < 128 }) else { return false }
        switch self {
        case .duckDBTinyInt: return Int8(value).map { String($0) == value } == true
        case .duckDBSmallInt: return Int16(value).map { String($0) == value } == true
        case .duckDBInt32: return Int32(value).map { String($0) == value } == true
        case .duckDBInterval:
            let parts = value.split(separator: " ", omittingEmptySubsequences: false)
            guard parts.count == 6, parts[1] == "months", parts[3] == "days", parts[5] == "microseconds",
                  let months = Int32(parts[0]), let days = Int32(parts[2]), let micros = Int64(parts[4]) else { return false }
            return String(months) == parts[0] && String(days) == parts[2] && String(micros) == parts[4]
        case .duckDBTimeTZ, .duckDBTimestampTZ: return acceptsZonedScalar(value)
        default: return false
        }
    }

    private func acceptsZonedScalar(_ value: String) -> Bool {
        let timestamp = self == .duckDBTimestampTZ
        let start = timestamp ? 19 : 8
        guard let suffix = value.dropFirst(start).firstIndex(where: { "+-Z".contains($0) }) else { return false }
        let wall = String(value[..<suffix])
        guard (timestamp ? QueryParameterType.timestamp : .time).accepts(wall) else { return false }
        let zone = value[suffix...]
        if zone == "Z" { return true }
        guard zone.first == "+" || zone.first == "-" else { return false }
        let components = zone.dropFirst().split(separator: ":", omittingEmptySubsequences: false)
        guard (1...3).contains(components.count) else { return false }
        var offset = 0
        for (index, part) in components.enumerated() {
            guard part.utf8.count == 2, part.utf8.allSatisfy({ (48...57).contains($0) }),
                  let number = Int(part), number < (index == 0 ? 16 : 60) else { return false }
            offset += number * [3600, 60, 1][index]
        }
        guard timestamp else { return true }
        if zone.first == "-" { offset = -offset }
        let clock = wall.dropFirst(11).prefix(8).split(separator: ":")
        guard clock.count == 3, let h = Int(clock[0]), let m = Int(clock[1]), let s = Int(clock[2]) else { return false }
        let utc = h * 3600 + m * 60 + s - offset
        return !(wall.hasPrefix("0001-01-01 ") && utc < 0 || wall.hasPrefix("9999-12-31 ") && utc >= 86_400)
    }
}

extension DuckDBQueryParameters {
    static let scalarCapability = "duckdbScalarParametersV1"

    static func needsScalarOwner(_ parameters: [QueryParameterBinding]) -> Bool {
        parameters.contains { parameter in
            if parameter.type.duckDBScalarType != nil { return true }
            guard parameter.type == .decimal, let value = parameter.value else { return false }
            return decimalShape(value).expanded
        }
    }

    // Keep old shapes stable. For a full-scale DECIMAL(38,38) the mandatory
    // textual zero before the decimal point consumes no coefficient digits.
    static func decimalShape(_ value: String) -> (precision: Int, scale: Int, expanded: Bool) {
        let digits = value.utf8.drop(while: { $0 == 43 || $0 == 45 })
        let integer = digits.prefix(while: { $0 != 46 })
        let scale = max(0, digits.count - integer.count - 1)
        let width = integer.count + scale
        if width <= 38 { return (width, scale, false) }
        return (max(1, integer.drop(while: { $0 == 48 }).count + scale), scale, true)
    }
}
