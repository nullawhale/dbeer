import Foundation

extension TuningTransportAdmission {
    // A recommendation is restricted to the exact single equality from the
    // owned Estimate. Combined predicates only carry inspection evidence.
    static func matchesDuckDBAdvice(_ advice: DuckDBTuningARTAdvice, request: TuningInspectRequest) -> Bool {
        let capture = request.capture
        guard advice.valid, capture.nodes.count == 1, capture.roots == [advice.nodeId],
              let scan = capture.nodes.first, scan.id == advice.nodeId, scan.operation == "SEQ_SCAN",
              scan.execution == "estimated", scan.children.isEmpty, scan.details.count == 4,
              scan.details["Type"] == "Sequential Scan", let table = scan.details["Table"],
              let filter = scan.details["Filters"], scan.metrics.count == 1,
              let rows = scan.metrics["estimatedCardinality"], rows.unit == "rows", rows.basis == "total",
              rows.value == advice.estimatedRows, request.source.sql.utf8.count <= 4_096 else { return false }

        guard let (projection, value) = matchesDuckDBPredicate(request.source.sql, target: request.target, column: advice.column),
              scan.details["Projections"] == projection,
              filter.utf8.elementsEqual("(\(advice.column) = \(value))".utf8) else { return false }
        let schema = request.target.schema
        let relation = request.target.table
        let suffixes = [schema, "\"\(schema)\""].flatMap { prefix in
            [".\(prefix).\(relation)", ".\(prefix).\"\(relation)\""]
        }
        return suffixes.contains { table.utf8.count > $0.utf8.count && table.hasSuffix($0) }
    }

    static func matchesDuckDBPredicate(_ source: String, target: StructureTarget, column expected: String) -> (String, String)? {
        let sql = source.trimmingCharacters(in: .whitespacesAndNewlines) as NSString
        let identifier = #"([a-z_][a-z0-9_]{0,62})"#
        let literal = #"(-?(?:0|[1-9][0-9]{0,37})(?:[.][0-9]{1,38})?|'[^'\\[:cntrl:]]{0,256}'(?:::BLOB)?)"#
        let pattern = #"\A(?i:SELECT)\s+"# + identifier + #"\s+(?i:FROM)\s+"# + identifier + #"\."# + identifier +
            #"\s+(?i:WHERE)\s+"# + identifier + #"\s*=\s*"# + literal + #"\s*;?\z"#
        guard let regex = try? NSRegularExpression(pattern: pattern),
              let match = regex.firstMatch(in: sql as String, range: NSRange(location: 0, length: sql.length)) else { return nil }
        let projection = sql.substring(with: match.range(at: 1))
        let schema = sql.substring(with: match.range(at: 2))
        let relation = sql.substring(with: match.range(at: 3))
        let column = sql.substring(with: match.range(at: 4))
        let value = sql.substring(with: match.range(at: 5))
        guard target.schema == schema, target.table == relation, expected == column else { return nil }
        return (projection, value)
    }
}
