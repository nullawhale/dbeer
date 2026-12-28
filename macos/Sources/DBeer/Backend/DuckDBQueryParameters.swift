import Foundation

enum DuckDBQueryParameters {
    static let queryCapability = "queryParametersV1"
    static let explainCapability = "explainParametersV1"
    static let exactCapability = "duckdbExactParametersV1"

    // Mirrors the exact DuckDB branch in helper/internal/queryparams/bind.go.
    // No value bytes become SQL. DECIMAL contributes its bounded shape only.
    static func preparedSQL(_ sql: String, _ parameters: [QueryParameterBinding]) -> String? {
        compile(sql, parameters, mask: false)?.text
    }

    // Keep only bindings actually referenced by this selected statement.
    // Strings, quoted names, comments and other fragments cannot import slots.
    static func selectedBindings(_ sql: String, _ parameters: [QueryParameterBinding]) -> [QueryParameterBinding]? {
        guard let compiled = compile(sql, parameters, mask: false) else { return nil }
        return parameters.filter { compiled.slots[$0.name] != nil }
    }

    // Keep the original byte offsets while classifying a single writable CTE.
    // The actual review and execution always use the typed prepared statement.
    static func assessmentSQL(_ sql: String, _ parameters: [QueryParameterBinding]) -> String? {
        guard !parameters.isEmpty, let masked = compile(sql, parameters, mask: true)?.text,
              !masked.utf8.elementsEqual(sql.utf8) else { return nil }
        return masked
    }

    private struct Compilation: Equatable {
        let bytes: [UInt8]
        let slots: [String: Int]
        var text: String { String(decoding: bytes, as: UTF8.self) }
    }

    private static func compile(_ sql: String, _ parameters: [QueryParameterBinding], mask: Bool) -> Compilation? {
        guard !sql.isEmpty, sql.utf8.count <= 1_048_576, !sql.utf8.contains(0),
              (try? QueryParameterBinding.validate(parameters)) != nil else { return nil }
        if parameters.isEmpty { return Compilation(bytes: Array(sql.utf8), slots: [:]) }
        var types: [String: String] = [:]
        for parameter in parameters {
            guard let type = castType(parameter) else { return nil }
            types[parameter.name] = type
        }
        let bytes = Array(sql.utf8)
        guard let prepared = scan(bytes, types: types, alternateEscapes: false, mask: mask), prepared.bytes.count <= 1_048_576,
              !bytes.contains(92) || scan(bytes, types: types, alternateEscapes: true, mask: mask) == prepared else { return nil }
        return prepared
    }

    private static func castType(_ parameter: QueryParameterBinding) -> String? {
        switch parameter.type {
        case .text: return "VARCHAR"
        case .integer: return "BIGINT"
        case .boolean: return "BOOLEAN"
        case .date: return "DATE"
        case .timestamp: return "TIMESTAMP"
        case .uuid: return "UUID"
        case .binary: return "BLOB"
        case .decimal:
            guard let value = parameter.value else { return "DECIMAL(38,0)" }
            let (precision, scale, _) = decimalShape(value)
            return precision <= 38 ? "DECIMAL(\(precision),\(scale))" : nil
        default: return parameter.type.duckDBExtendedType
        }
    }

    private static func scan(_ bytes: [UInt8], types: [String: String], alternateEscapes: Bool, mask: Bool) -> Compilation? {
        var slots: [String: Int] = [:]
        var output: [UInt8] = []
        var cursor = 0
        var copied = 0
        while cursor < bytes.count {
            let byte = bytes[cursor]
            let next = cursor + 1 < bytes.count ? bytes[cursor + 1] : 0
            switch (byte, next) {
            case (39, _), (34, _):
                let eString = byte == 39 && cursor > 0 && (bytes[cursor - 1] == 69 || bytes[cursor - 1] == 101) &&
                    (cursor == 1 || !identifier(bytes[cursor - 2]))
                guard let end = quoteEnd(bytes, start: cursor, escaped: alternateEscapes || eString) else { return nil }
                cursor = end
            case (45, 45):
                cursor += 2
                while cursor < bytes.count && bytes[cursor] != 10 && bytes[cursor] != 13 { cursor += 1 }
            case (47, 42):
                guard let end = commentEnd(bytes, start: cursor) else { return nil }
                cursor = end
            case (36, _):
                guard cursor == 0 || !identifier(bytes[cursor - 1]),
                      let end = dollarEnd(bytes, start: cursor) else { return nil }
                cursor = end
            case (63, _):
                return nil
            case (58, 58), (58, 61):
                cursor += 2
            case (58, _) where nameStart(next):
                var end = cursor + 2
                while end < bytes.count && (nameStart(bytes[end]) || digit(bytes[end])) { end += 1 }
                guard end == bytes.count || (bytes[end] < 128 && bytes[end] != 36) else { return nil }
                let name = String(decoding: bytes[(cursor + 1)..<end], as: UTF8.self)
                guard let type = types[name] else { return nil }
                let slot = slots[name] ?? slots.count + 1
                slots[name] = slot
                output.append(contentsOf: bytes[copied..<cursor])
                if mask {
                    output.append(contentsOf: repeatElement(UInt8(48), count: end - cursor))
                } else {
                    output.append(contentsOf: "CAST($\(slot) AS \(type))".utf8)
                }
                copied = end
                cursor = end
            default:
                cursor += 1
            }
        }
        output.append(contentsOf: bytes[copied...])
        return Compilation(bytes: output, slots: slots)
    }

    private static func quoteEnd(_ bytes: [UInt8], start: Int, escaped: Bool) -> Int? {
        let quote = bytes[start]
        var index = start + 1
        while index < bytes.count {
            if escaped && bytes[index] == 92 {
                index += 2
            } else if bytes[index] == quote {
                let next = index + 1
                if next >= bytes.count || bytes[next] != quote { return next }
                index += 2
            } else {
                index += 1
            }
        }
        return nil
    }

    private static func commentEnd(_ bytes: [UInt8], start: Int) -> Int? {
        var depth = 1
        var index = start + 2
        while index + 1 < bytes.count {
            switch (bytes[index], bytes[index + 1]) {
            case (47, 42): depth += 1; index += 2
            case (42, 47):
                depth -= 1
                index += 2
                if depth == 0 { return index }
            default: index += 1
            }
        }
        return nil
    }

    private static func dollarEnd(_ bytes: [UInt8], start: Int) -> Int? {
        var closing = start + 1
        while closing < bytes.count && (nameStart(bytes[closing]) || bytes[closing] >= 128 ||
                                        closing > start + 1 && digit(bytes[closing])) { closing += 1 }
        guard closing < bytes.count && bytes[closing] == 36 else { return nil }
        let delimiter = bytes[start...closing]
        var index = closing + 1
        while index < bytes.count {
            if bytes[index] == 36 && bytes[index...].starts(with: delimiter) { return index + delimiter.count }
            index += 1
        }
        return nil
    }

    private static func digit(_ byte: UInt8) -> Bool { (48...57).contains(byte) }
    private static func nameStart(_ byte: UInt8) -> Bool {
        (65...90).contains(byte) || (97...122).contains(byte) || byte == 95
    }
    private static func identifier(_ byte: UInt8) -> Bool {
        nameStart(byte) || digit(byte) || byte == 36 || byte >= 128
    }
}
