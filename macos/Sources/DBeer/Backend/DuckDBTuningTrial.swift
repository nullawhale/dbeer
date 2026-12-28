import Foundation

struct DuckDBTuningTrial: Codable, Equatable, Sendable {
    static let capability = "duckdbTuningTrialV1"
    var estimateQueryId: String
    var column: String
    var estimatedRows: String

    var valid: Bool {
        BackendMessage.validID(estimateQueryId) &&
            column.range(of: #"\A[a-z_][a-z0-9_]{0,62}\z"#, options: .regularExpression) != nil &&
            UInt64(estimatedRows).map { $0 > 0 && String($0) == estimatedRows } == true
    }
}

extension DuckDBTuningTrial {
    private enum CodingKeys: String, CodingKey { case estimateQueryId, column, estimatedRows }

    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["estimateQueryId", "column", "estimatedRows"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        estimateQueryId = try fields.decode(String.self, forKey: .estimateQueryId)
        column = try fields.decode(String.self, forKey: .column)
        estimatedRows = try fields.decode(String.self, forKey: .estimatedRows)
        guard valid else { throw BackendTransportError(.invalidMessage) }
    }
}

struct DuckDBTuningTrialResult: Codable, Equatable, Sendable {
    var trial: DuckDBTuningTrial
    var before: String
    var after: String
    var draftDigest: String?

    func matches(_ report: TuningValidation) -> Bool {
        guard trial.valid, before == "Sequential Scan", ["Index Scan", "Sequential Scan"].contains(after),
              report.version == 1, report.scope == "duckDBPrivateCopy", report.complete,
              report.comparison == "multiset", (0...1_000).contains(report.originalRows),
              (0...1_000).contains(report.variantRows), (0...1_048_576).contains(report.comparedBytes) else { return false }
        if report.state == "observedDifferent" { return draftDigest == nil }
        guard report.state == "observedEqual", report.originalRows == report.variantRows else { return false }
        guard let draftDigest else { return true }
        return report.originalRows > 0 && after == "Index Scan" && StructureBaseline.digest(draftDigest)
    }
}

extension DuckDBTuningTrialResult {
    private enum CodingKeys: String, CodingKey { case trial, before, after, draftDigest }

    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["trial", "before", "after"], optional: ["draftDigest"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        trial = try fields.decode(DuckDBTuningTrial.self, forKey: .trial)
        before = try fields.decode(String.self, forKey: .before)
        after = try fields.decode(String.self, forKey: .after)
        draftDigest = fields.contains(.draftDigest) ? try fields.decode(String.self, forKey: .draftDigest) : nil
    }
}

extension TuningValidationRequest {
    var validTrialVariant: Bool {
        if let duckDBTrial {
            guard duckDBTrial.valid, mariaDBOptimizer == nil, original == variant,
                  let exact = TuningTransportAdmission.exact(original), exact == TuningTransportAdmission.exact(variant),
                  original.parameters == nil, original.options == nil, original.planKind == nil,
                  original.sql.utf8.count <= 4_096, original.sql.utf8.elementsEqual(variant.sql.utf8),
                  maxRows == 1_000, maxBytes == 1_048_576, timeoutMs == 30_000 else { return false }
            return TuningTransportAdmission.matchesDuckDBPredicate(original.sql, target: target, column: duckDBTrial.column) != nil
        }
        return mariaDBOptimizer.map { $0.valid && original.sql.utf8.elementsEqual(variant.sql.utf8) } ?? (original.sql != variant.sql)
    }
}
