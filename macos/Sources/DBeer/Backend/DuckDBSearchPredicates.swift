import Foundation

/// Extra predicates belong to the negotiated search owner. A reopened table
/// may replay its exact primary key without inheriting interval searches.
enum DuckDBSearchPredicates {
    static let capability = "duckdbSearchPredicatesV1"
    private static let integerLimits = [
        "UTINYINT": "255", "USMALLINT": "65535", "UINTEGER": "4294967295", "UBIGINT": "18446744073709551615",
        "HUGEINT": "170141183460469231731687303715884105727", "UHUGEINT": "340282366920938463463374607431768211455"
    ]
    private static let fractionalDigits = [
        "TIME": 6, "TIME_NS": 9, "TIMESTAMP_S": 0, "TIMESTAMP_MS": 3, "TIMESTAMP": 6, "TIMESTAMP_NS": 9
    ]

    static func kind(_ type: String) -> String? {
        if type == "BOOLEAN" { return "boolean" }
        if integerLimits[type] != nil { return "integer" }
        if type == "DATE" || fractionalDigits[type] != nil { return "native" }
        return nil
    }

    static func canonical(_ input: String, as type: String) -> String? {
        if type == "BOOLEAN" { return input == "true" || input == "false" ? input : nil }
        if var limit = integerLimits[type] {
            var digits = input[...]
            if type == "HUGEINT", digits.first == "-" {
                limit = "170141183460469231731687303715884105728"
                digits.removeFirst()
            }
            guard !digits.isEmpty, digits.first != "0" || input == "0",
                  digits.utf8.allSatisfy({ (48...57).contains($0) }),
                  digits.utf8.count < limit.utf8.count || digits.utf8.count == limit.utf8.count && digits <= limit[...] else { return nil }
            return input
        }
        guard kind(type) == "native", input.utf8.count <= 29 else { return nil }
        let bytes = Array(input.utf8)
        func number(_ start: Int, _ count: Int) -> Int? {
            guard start + count <= bytes.count else { return nil }
            var value = 0
            for byte in bytes[start..<(start + count)] {
                guard (48...57).contains(byte) else { return nil }
                value = value * 10 + Int(byte - 48)
            }
            return value
        }
        var offset = 0
        if type == "DATE" || type.hasPrefix("TIMESTAMP") {
            guard let year = number(0, 4), year > 0, let month = number(5, 2), (1...12).contains(month),
                  let day = number(8, 2), bytes[4] == 45, bytes[7] == 45 else { return nil }
            let leap = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)
            let days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
            guard (1...days[month - 1]).contains(day) else { return nil }
            if type == "DATE" { return bytes.count == 10 ? input : nil }
            guard bytes.count >= 19, bytes[10] == 32 else { return nil }
            offset = 11
        }
        guard let scale = fractionalDigits[type],
              let hour = number(offset, 2), hour < 24, let minute = number(offset + 3, 2), minute < 60,
              let second = number(offset + 6, 2), second < 60, bytes[offset + 2] == 58, bytes[offset + 5] == 58 else { return nil }
        var result = input
        if bytes.count > offset + 8 {
            let count = bytes.count - offset - 9
            guard bytes[offset + 8] == 46, count > 0, count <= scale, number(offset + 9, count) != nil else { return nil }
            while result.last == "0" { result.removeLast() }
            if result.last == "." { result.removeLast() }
        }
        if type == "TIMESTAMP_NS", result < "1677-09-21 00:12:43.145224194" || result > "2262-04-11 23:47:16.854775806" { return nil }
        return result
    }

    static func prefixEnd(_ input: String) -> String? {
        var scalars = input.unicodeScalars
        while !scalars.isEmpty {
            let last = scalars.removeLast()
            if last.value == 0x10ffff { continue }
            guard let next = Unicode.Scalar(last.value == 0xd7ff ? 0xe000 : last.value + 1) else { return nil }
            scalars.append(next)
            let end = String(scalars)
            return end.utf8.count <= 4_096 ? end : nil
        }
        return nil
    }

    static func bounds(_ expression: CatalogFilterExpression, enabled: Bool) -> (CatalogFilter, CatalogFilter?)? {
        guard expression.isValid, !expression.hasNativeOperands, !expression.hasSQLiteOperands else { return nil }
        if let filter = expression.condition {
            guard ["eq", "contains", "isNull"].contains(filter.operator), (filter.value?.utf8.count ?? 0) <= 4_096 else { return nil }
            return (filter, nil)
        }
        guard enabled, expression.kind == "and", let children = expression.children, children.count == 2,
              let lower = children[0].condition, let upper = children[1].condition,
              lower.column.utf8.elementsEqual(upper.column.utf8), lower.operator == "gte",
              let a = lower.value, let b = upper.value, a.utf8.count <= 4_096, b.utf8.count <= 4_096,
              upper.operator == "lte" || upper.operator == "lt" && prefixEnd(a)?.utf8.elementsEqual(b.utf8) == true else { return nil }
        return (lower, upper)
    }

    static func accepts(_ expression: CatalogFilterExpression?, columns: [[String: String]], enabled: Bool,
                        intervals: Bool = true) -> Bool {
        guard let expression, enabled, let (lower, upper) = bounds(expression, enabled: intervals) else {
            return DuckDBCatalogAdmission.filtersMatchColumns(expression, columns: columns)
        }
        let matches = columns.filter { ($0["name"] ?? "").utf8.elementsEqual(lower.column.utf8) }
        guard matches.count == 1, let info = matches.first, (info["generated"] ?? "").isEmpty,
              let type = info["nativeType"] else { return false }
        if upper?.operator == "lt" { return type == "VARCHAR" }
        guard let category = kind(type) else {
            guard DuckDBCatalogAdmission.filtersMatchColumns(expression, columns: columns) else { return false }
            if let a = lower.value, let b = upper?.value { return !numberLess(b, a) }
            return true
        }
        if lower.operator == "isNull" { return true }
        guard let input = lower.value, let a = canonical(input, as: type) else { return false }
        guard let upper else { return lower.operator == "eq" }
        guard let value = upper.value, let b = canonical(value, as: type), category != "boolean" else { return false }
        return category == "integer" ? !numberLess(b, a) : a <= b
    }

    static func matchesCell(_ cell: NativeValue, type: String, value: String) -> Bool {
        guard let expected = kind(type), cell.kind == expected, canonical(value, as: type) == value else { return false }
        return expected != "native" || cell.engine == "duckdb" && cell.nativeType == type
    }

    static func matchesInterval(_ cell: NativeValue, value: String, type: String, lower: String, upper: CatalogFilter) -> Bool {
        guard let end = upper.value else { return false }
        if upper.operator == "lt" { return type == "VARCHAR" && cell.kind == "text" && value.utf8.starts(with: lower.utf8) }
        if kind(type) != nil {
            guard matchesCell(cell, type: type, value: value), let a = canonical(lower, as: type), let b = canonical(end, as: type) else { return false }
            if cell.kind == "native" { return a <= value && value <= b }
        } else {
            let filter = CatalogFilter(column: upper.column, operator: "eq", value: value)
            guard DuckDBCatalogAdmission.filtersMatchColumns(.init(kind: "condition", condition: filter),
                    columns: [["name": upper.column, "nativeType": type]]) else { return false }
            if let decimal = DuckDBCatalogAdmission.decimalType(type) {
                guard cell.kind == "decimal", (value.split(separator: ".").dropFirst().first?.utf8.count ?? 0) == decimal.1 else { return false }
            } else if cell.kind != "integer" { return false }
        }
        return !numberLess(value, lower) && !numberLess(end, value)
    }

    // Decimal operands have already passed canonical type, precision and scale
    // checks. Compare signs, digit counts and digits without rounding to Double.
    static func numberLess(_ lhs: String, _ rhs: String) -> Bool {
        func parts(_ raw: String) -> (negative: Bool, whole: Substring, fraction: Substring) {
            let digits = (raw.first == "-" ? raw.dropFirst() : raw[...]).split(separator: ".")
            var fraction: Substring = digits.count == 2 ? digits[1] : ""
            while fraction.last == "0" { fraction.removeLast() }
            let whole = digits.first ?? "0"
            return (raw.first == "-" && (whole != "0" || !fraction.isEmpty), whole, fraction)
        }
        let a = parts(lhs), b = parts(rhs)
        if a.negative != b.negative { return a.negative }
        if a.whole.count != b.whole.count { return a.negative ? a.whole.count > b.whole.count : a.whole.count < b.whole.count }
        if a.whole != b.whole { return a.negative ? a.whole > b.whole : a.whole < b.whole }
        return a.negative ? a.fraction > b.fraction : a.fraction < b.fraction
    }
}
