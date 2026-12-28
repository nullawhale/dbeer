import Foundation

enum ExplainMode: String, Codable, Sendable { case plan, analyze
    var title: String { self == .analyze ? "Explain Analyze" : "Explain" }
}

enum DuckDBWorkingCopyStatement: String, Codable, Sendable {
    case insert, update, delete, insertCTE, updateCTE, deleteCTE

    var isCTE: Bool { self == .insertCTE || self == .updateCTE || self == .deleteCTE }
    var label: String { isCTE ? rawValue.dropLast(3).uppercased() + " CTE" : rawValue.uppercased() }
}

enum DuckDBRawExplainFormat: String, Codable, CaseIterable, Sendable {
    case text, graphviz, html, mermaid, yaml

    var label: String {
        switch self {
        case .text: "Text"
        case .graphviz: "DOT"
        case .html: "HTML"
        case .mermaid: "Mermaid"
        case .yaml: "YAML"
        }
    }

    var requiresAdditionalCapability: Bool { self != .text && self != .graphviz }
}

enum DuckDBExplainAdmission {
    static let capability = "duckdbExplainV1"
    static let rawFormatsCapability = "duckdbExplainRawFormatsV1"
    static let additionalRawFormatsCapability = "duckdbExplainAdditionalRawFormatsV1"
    static let workingCopyCapability = "duckdbWorkingCopyExplainV1"
    static let workingCopyCTECapability = "duckdbWorkingCopyExplainCTEV1"
    static let workingCopyDMLCapability = "duckdbWorkingCopyDMLV2"

    static func canUseRawFormat(_ format: DuckDBRawExplainFormat, capabilities: Set<String>) -> Bool {
        capabilities.contains(rawFormatsCapability) &&
            (!format.requiresAdditionalCapability || capabilities.contains(additionalRawFormatsCapability))
    }

    static func canUseWorkingCopy(_ statement: DuckDBWorkingCopyStatement, capabilities: Set<String>,
                                  parameters: [QueryParameterBinding]? = nil) -> Bool {
        guard capabilities.contains(workingCopyCapability),
              !statement.isCTE || capabilities.contains(workingCopyCTECapability) else { return false }
        if parameters != nil || statement == .updateCTE || statement == .deleteCTE {
            guard capabilities.contains(workingCopyDMLCapability) else { return false }
        }
        if let parameters {
            guard capabilities.isSuperset(of: [DuckDBQueryParameters.queryCapability, DuckDBQueryParameters.explainCapability]),
                  !DuckDBQueryParameters.needsScalarOwner(parameters) || capabilities.contains(DuckDBQueryParameters.scalarCapability),
                  !parameters.contains(where: { $0.type.duckDBExtendedType != nil }) ||
                    capabilities.contains(DuckDBQueryParameters.exactCapability) else { return false }
        }
        return true
    }

    static func workingCopyStatement(_ sql: String, parameters: [QueryParameterBinding]? = nil) -> DuckDBWorkingCopyStatement? {
        if let parameters {
            guard let masked = DuckDBQueryParameters.assessmentSQL(sql, parameters) else { return nil }
            return workingCopyStatement(masked)
        }
        let parsed = SQLScriptParser.parse(sql, engine: .duckdb)
        let tokens = parsed.tokens.filter { $0.kind != .comment }
        guard parsed.statements.count == 1, parsed.diagnostics.isEmpty,
              let first = tokens.first, first.kind == .keyword else { return nil }
        let source = sql as NSString
        let verb = source.substring(with: first.range).lowercased()
        var prefix = source.substring(to: first.range.location)
        for comment in parsed.tokens.filter({ $0.kind == .comment && NSMaxRange($0.range) <= first.range.location }).reversed() {
            prefix = (prefix as NSString).replacingCharacters(in: comment.range, with: "")
        }
        guard prefix.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        if verb == "with" {
            return workingCopyCTE(parsed, source: source, tokens: tokens)
        }
        guard let statement = DuckDBWorkingCopyStatement(rawValue: verb), !statement.isCTE else { return nil }
        if statement != .update {
            guard tokens.count > 1,
                  source.substring(with: tokens[1].range).uppercased() == (statement == .insert ? "INTO" : "FROM") else { return nil }
        }
        return statement
    }

    // Candidate detection for the editor. The helper checks the complete
    // token grammar and the native prepared SELECT before any copy dispatch.
    private static func workingCopyCTE(_ parsed: SQLParseResult, source: NSString, tokens: [SQLToken]) -> DuckDBWorkingCopyStatement? {
        guard tokens.count >= 11 else { return nil }
        let end = tokens.count - 4
        func word(_ index: Int) -> String? {
            let token = tokens[index]
            guard token.kind == .keyword || token.kind == .identifier else { return nil }
            let value = source.substring(with: token.range)
            guard !value.isEmpty, value.utf8.allSatisfy({ (65...90).contains($0) || (97...122).contains($0) ||
                (48...57).contains($0) || $0 == 95 }) else { return nil }
            return value.uppercased()
        }
        func gap(after start: NSRange, before finish: Int) -> String {
            let lower = NSMaxRange(start)
            let range = NSRange(location: lower, length: finish - lower)
            var text = source.substring(with: range)
            for comment in parsed.tokens.reversed() where comment.kind == .comment &&
                comment.range.location >= lower && NSMaxRange(comment.range) <= finish {
                let local = NSRange(location: comment.range.location - lower, length: comment.range.length)
                text = (text as NSString).replacingCharacters(in: local, with: "")
            }
            return text.filter { !$0.isWhitespace }
        }
        guard let name = word(1), name.utf8.count <= 63, name != "RECURSIVE",
              name.utf8.first.map({ (65...90).contains($0) || $0 == 95 }) == true,
              word(2) == "AS",
              word(end) == "RETURNING", word(end + 1) == "SELECT", word(end + 2) == "FROM", word(end + 3) == name,
              gap(after: tokens[2].range, before: tokens[3].range.location) == "(",
              gap(after: tokens[end].range, before: tokens[end + 1].range.location) == "*)",
              gap(after: tokens[end + 1].range, before: tokens[end + 2].range.location) == "*",
              gap(after: tokens[end + 2].range, before: tokens[end + 3].range.location).isEmpty,
              ["", ";"].contains(gap(after: tokens[end + 3].range, before: source.length)) else { return nil }
        let statement: DuckDBWorkingCopyStatement
        let words = (4..<end).compactMap(word)
        switch word(3) {
        case "INSERT" where word(4) == "INTO" && words.contains("VALUES"):
            statement = .insertCTE
        case "UPDATE" where words.contains("SET") && words.contains("WHERE") && !words.contains("FROM"):
            statement = .updateCTE
        case "DELETE" where word(4) == "FROM" && words.contains("WHERE") && !words.dropFirst().contains("FROM"):
            statement = .deleteCTE
        default: return nil
        }
        let forbidden: Set<String> = ["WITH", "SELECT", "INSERT", "UPDATE", "DELETE", "RETURNING", "QUERY", "QUERY_TABLE"]
        guard forbidden.isDisjoint(with: words), !words.contains("USING"), !words.contains("JOIN"),
              !tokens[4..<end].contains(where: {
                  $0.kind == .identifier && ["\"QUERY\"", "\"QUERY_TABLE\""].contains(source.substring(with: $0.range).uppercased())
              }) else { return nil }
        var offset = 0
        for token in parsed.tokens {
            guard token.range.location >= offset else { return nil }
            let range = NSRange(location: offset, length: token.range.location - offset)
            let punctuation = source.substring(with: range).replacingOccurrences(of: "::", with: "")
            if punctuation.contains("?") || punctuation.contains("$") || punctuation.contains(":") { return nil }
            offset = NSMaxRange(token.range)
        }
        return statement
    }

    static func accepts(_ request: ExplainRequest, sessionID: String) -> Bool {
        request.valid && preparedSQL(request) != nil && request.planKind == nil &&
            request.options == nil && request.writeIntent == nil &&
            request.context?.sessionId == sessionID && request.context?.transactionStatus == "idle"
    }

    static func preparedSQL(_ request: ExplainRequest) -> String? {
        var sql = request.sql
        if let parameters = request.parameters {
            guard let prepared = DuckDBQueryParameters.preparedSQL(sql, parameters) else { return nil }
            sql = prepared
        }
        let format = (request.duckDBFormat?.rawValue ?? "json").uppercased()
        let mode = request.mode == .plan ? "" : "ANALYZE, "
        return "EXPLAIN (\(mode)FORMAT \(format))\n" + sql
    }

    static func accepts(_ assessment: OperationAssessment, request: ExplainRequest, owner: ExplainSupport) -> Bool {
        guard assessment.policy.readOnly, assessment.operations.count == 1, let operation = assessment.operations.first,
              operation.kind == "read", operation.statements.count == 1, operation.statements.first?.kind == "read",
              assessment.decision == (request.mode == .plan ? "allow" : "confirm"),
              assessment.authorization.map(BackendMessage.validID) == true,
              let sql = preparedSQL(request), let preview = operation.explain, preview.support == owner, preview.mode == request.mode,
              preview.format == (request.duckDBFormat?.rawValue ?? "json"), preview.options == nil, preview.dml == nil,
              preview.duckDBWorkingCopy == request.workingCopyStatement else { return false }
        if request.duckDBWorkingCopy == true {
            guard operation.statements.first?.reason == "duckdb_working_copy_explain" else { return false }
        }
        return preview.sql.utf8.elementsEqual(sql.utf8)
    }
}
enum ExplainPlanKind: String, Codable, CaseIterable, Sendable { case custom, generic
    var title: String { self == .generic ? "Generic (PostgreSQL 16+, estimated only)" : "Custom (bound values)" }
}

/// Process-local ownership copied into the single-use execution grant.
struct ExplainContext: Codable, Sendable, Equatable {
    var documentId: String
    var targetDocumentId: String
    var rangeLocation: Int
    var rangeLength: Int
    var profileId: String
    var sessionId: String
    var transactionStatus: String
    private enum CodingKeys: String, CodingKey { case documentId, targetDocumentId, rangeLocation, rangeLength, profileId, sessionId, transactionStatus }
    var valid: Bool {
        [documentId, targetDocumentId, profileId, sessionId].allSatisfy(BackendMessage.validID) &&
        (0...16_777_216).contains(rangeLocation) && (1...1_048_576).contains(rangeLength) &&
        ["idle", "transaction", "failedTransaction", "unsupported"].contains(transactionStatus)
    }
}
struct ExplainRequest: Codable, Sendable, Equatable {
    var sql: String
    var mode: ExplainMode
    var parameters: [QueryParameterBinding]? = nil
    var planKind: ExplainPlanKind? = nil
    var context: ExplainContext? = nil
    var options: ExplainOptions? = nil
    var writeIntent: ExplainWriteIntent? = nil
    var duckDBWorkingCopy: Bool? = nil
    var duckDBFormat: DuckDBRawExplainFormat? = nil
    private enum CodingKeys: String, CodingKey { case sql, mode, parameters, planKind, context, options, writeIntent, duckDBWorkingCopy, duckDBFormat }
    var workingCopyStatement: DuckDBWorkingCopyStatement? {
        duckDBWorkingCopy == true ? DuckDBExplainAdmission.workingCopyStatement(sql, parameters: parameters) : nil
    }
    var valid: Bool {
        !sql.isEmpty && sql.utf8.count <= 1_048_576 && !sql.contains("\0") &&
        (writeIntent.map { $0.valid && mode == .analyze && context != nil && context?.transactionStatus == $0.expectedTransactionStatus } ?? true) &&
        (options?.valid ?? true) && (parameters.map { (try? QueryParameterBinding.validate($0)) != nil } ?? true) &&
        (planKind != .generic || mode == .plan) && (context.map { $0.valid && $0.rangeLength == sql.utf16.count } ?? true) &&
        (duckDBFormat == nil || duckDBWorkingCopy == nil && writeIntent == nil && options == nil && planKind == nil &&
            (context.map { $0.transactionStatus == "idle" && $0.documentId == $0.targetDocumentId } ?? true)) &&
        (duckDBWorkingCopy == nil || duckDBWorkingCopy == true && workingCopyStatement != nil &&
            planKind == nil && options == nil && writeIntent == nil &&
            (context.map { $0.transactionStatus == "idle" && $0.documentId == $0.targetDocumentId } ?? true))
    }
    var portable: Self { var copy = self; copy.context = nil; copy.writeIntent = nil; return copy }
}
extension ExplainContext {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["documentId", "targetDocumentId", "rangeLocation", "rangeLength", "profileId", "sessionId", "transactionStatus"])
        let values = try decoder.container(keyedBy: CodingKeys.self)
        documentId = try values.decode(String.self, forKey: .documentId)
        targetDocumentId = try values.decode(String.self, forKey: .targetDocumentId)
        rangeLocation = try values.decode(Int.self, forKey: .rangeLocation)
        rangeLength = try values.decode(Int.self, forKey: .rangeLength)
        profileId = try values.decode(String.self, forKey: .profileId)
        sessionId = try values.decode(String.self, forKey: .sessionId)
        transactionStatus = try values.decode(String.self, forKey: .transactionStatus)
        guard valid else { throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Invalid Explain ownership context.")) }
    }
}
extension ExplainRequest {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["sql", "mode"], optional: ["parameters", "planKind", "context", "options", "writeIntent", "duckDBWorkingCopy", "duckDBFormat"])
        let values = try decoder.container(keyedBy: CodingKeys.self)
        sql = try values.decode(String.self, forKey: .sql)
        mode = try values.decode(ExplainMode.self, forKey: .mode)
        parameters = values.contains(.parameters) ? try values.decode([QueryParameterBinding].self, forKey: .parameters) : nil
        planKind = values.contains(.planKind) ? try values.decode(ExplainPlanKind.self, forKey: .planKind) : nil
        context = values.contains(.context) ? try values.decode(ExplainContext.self, forKey: .context) : nil
        options = values.contains(.options) ? try values.decode(ExplainOptions.self, forKey: .options) : nil
        writeIntent = values.contains(.writeIntent) ? try values.decode(ExplainWriteIntent.self, forKey: .writeIntent) : nil
        duckDBWorkingCopy = values.contains(.duckDBWorkingCopy) ? try values.decode(Bool.self, forKey: .duckDBWorkingCopy) : nil
        duckDBFormat = values.contains(.duckDBFormat) ? try values.decode(DuckDBRawExplainFormat.self, forKey: .duckDBFormat) : nil
        guard valid else { throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Invalid Explain request.")) }
    }
}
private struct ExplainCodingKey: CodingKey {
    var stringValue: String
    var intValue: Int? { nil }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue: Int) { return nil }
}
func requireExplainKeys(_ decoder: Decoder, required: Set<String>, optional: Set<String> = []) throws {
    let values = try decoder.container(keyedBy: ExplainCodingKey.self)
    let keys = Set(values.allKeys.map(\.stringValue))
    guard required.isSubset(of: keys), keys.isSubset(of: required.union(optional)) else {
        throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "Invalid Explain fields."))
    }
}
struct ExplainSupport: Codable, Sendable, Equatable {
    var engine: DatabaseEngine
    var serverVersion: String
    var format: String
    var modes: [ExplainMode]
    var unavailableReason: String?
    var planKinds: [ExplainPlanKind]? = nil
    var diagnosticModel: String? = nil
    var options: ExplainOptionSupport? = nil
    var analyzeUnavailableReason: String? = nil
    var notices: [String]? = nil
    var dml: ExplainDMLSupport? = nil
    private enum CodingKeys: String, CodingKey { case engine, serverVersion, format, modes, unavailableReason, planKinds, diagnosticModel, options, analyzeUnavailableReason, notices, dml }
    var valid: Bool {
        if engine == .duckdb {
            return serverVersion == "v2.0.0" && format == "json" && modes == [.plan, .analyze] &&
                unavailableReason == nil && diagnosticModel == nil && options == nil && dml == nil &&
                (planKinds?.isEmpty ?? true) && analyzeUnavailableReason == nil && (notices?.isEmpty ?? true)
        }
        return (dml.map { $0.valid(engine: engine) && !modes.isEmpty && ($0.analyze.isEmpty || modes.contains(.analyze)) } ?? true) &&
        [.postgresql, .mysql, .mariadb, .sqlite, .mongodb, .cassandra].contains(engine) && serverVersion.utf8.count <= 256 &&
        (engine == .mysql ? ["tree", "json"].contains(format) : format == ([.postgresql, .mariadb].contains(engine) ? "json" : engine == .sqlite ? "queryPlan" : engine == .mysql ? "tree" : engine == .mongodb ? "mongodbExplain" : "cassandraTrace")) &&
        (engine == .mongodb ? diagnosticModel == "mongodbExplain" : engine == .cassandra ? diagnosticModel == "cassandraTrace" && modes == [.analyze] : diagnosticModel == nil) && modes.count <= 2 &&
        Set(modes.map(\.rawValue)).count == modes.count &&
        (notices == nil || [.postgresql, .mysql, .mariadb].contains(engine) && notices!.count <= 8 && notices!.allSatisfy { !$0.isEmpty && $0.utf8.count <= 4096 }) &&
        (options?.valid(engine: engine) ?? true) &&
        (analyzeUnavailableReason == nil || [.mysql, .mariadb].contains(engine) && !modes.contains(.analyze) && analyzeUnavailableReason!.utf8.count <= 4096 && !analyzeUnavailableReason!.isEmpty) &&
        (planKinds == nil || engine == .postgresql && planKinds!.count <= 2 && Set(planKinds!.map(\.rawValue)).count == planKinds!.count) &&
        (modes.isEmpty ? unavailableReason?.isEmpty == false : unavailableReason == nil)
    }
}
struct ExplainPreview: Codable, Sendable, Equatable {
    var sql: String
    var mode: ExplainMode
    var support: ExplainSupport
    var options: ExplainOptions? = nil
    var format: String? = nil
    var dml: ExplainDMLTarget? = nil
    var duckDBWorkingCopy: DuckDBWorkingCopyStatement? = nil
    private enum CodingKeys: String, CodingKey { case sql, mode, support, options, format, dml, duckDBWorkingCopy }
    var valid: Bool {
        (duckDBWorkingCopy == nil || support.engine == .duckdb && options == nil && dml == nil && format == "json") &&
        (dml.map { $0.valid(engine: support.engine) && support.dml != nil && (mode == .plan ? support.dml!.permitsEstimated($0.analyzeForm, engine: support.engine) : support.dml!.analyze.contains($0.analyzeForm)) } ?? true) &&
        support.valid && validExplainSelection(support: support, options: options, mode: mode, format: format) &&
        support.modes.contains(mode) && !sql.isEmpty && sql.utf8.count <= 1_049_600 && !sql.contains("\0")
    }
}
struct ExplainMetric: Codable, Sendable, Equatable {
    var value: String?
    var unit: String
    var basis: String
    var unavailableReason: String?
    private enum CodingKeys: String, CodingKey { case value, unit, basis, unavailableReason }
    static func validDecimal(_ value: String) -> Bool {
        value.utf8.count <= 128 && value.range(of: #"^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$"#, options: .regularExpression) == value.startIndex..<value.endIndex
    }
    var valid: Bool {
        ["cost", "rows", "ms", "count", "blocks", "bytes"].contains(unit) &&
        ["inclusive", "perInvocation", "total", "inclusiveTotal", "exclusivePerInvocation"].contains(basis) &&
        (value.map { Self.validDecimal($0) && unavailableReason == nil } ??
            ["notCollected", "notReported", "unsupported", "notExecuted", "disabled", "inclusiveOnly", "parallel", "unknownScope", "partialInput"].contains(unavailableReason))
    }
    var unavailableLabel: String {
        switch unavailableReason {
        case "notCollected": "Unavailable — run Explain Analyze to collect this metric"
        case "disabled": "Unavailable — timing was disabled for this collection"
        case "notExecuted": "Unavailable — not executed"
        case "unsupported": "Unavailable — unsupported by this format"
        case "inclusiveOnly": "Unavailable — inclusive time cannot be safely partitioned"
        case "parallel": "Unavailable — parallel measurements can overlap"
        case "unknownScope": "Unavailable — serial execution could not be proved"
        case "partialInput": "Unavailable — input may have been consumed only partly"
        default: "Unavailable — server did not report this metric"
        }
    }
    var basisLabel: String {
        switch basis {
        case "perInvocation": "per invocation"
        case "inclusiveTotal": "inclusive total across loops"
        case "exclusivePerInvocation": "exclusive per invocation"
        default: basis
        }
    }
    var label: String { value.map { "\($0) \(unit) · \(basisLabel)" } ?? unavailableLabel }
    var decimal: Decimal? {
        guard let value, valid else { return nil }
        let mantissa = value.split(whereSeparator: { $0 == "e" || $0 == "E" }).first ?? ""
        let digits = mantissa.filter(\.isNumber).drop(while: { $0 == "0" })
        guard digits.count <= 38, let number = Decimal(string: value, locale: Locale(identifier: "en_US_POSIX")), !number.isNaN else { return nil }
        return number
    }
}
struct ExplainNode: Codable, Sendable, Equatable, Identifiable {
    var id: String
    var children: [String]
    var operation: String
    var details: [String: String]
    var execution: String
    var metrics: [String: ExplainMetric]
    var advancedMetrics: ExplainNodeMetrics? = nil
    private enum CodingKeys: String, CodingKey { case id, children, operation, details, execution, metrics, advancedMetrics }
}
struct ExplainResult: Codable, Sendable, Equatable {
    static let maximumRawBytes = 4 * 1_024 * 1_024
    var support: ExplainSupport
    var mode: ExplainMode
    var status: String
    var raw: String
    var complete: Bool
    var diagnostic: String?
    var roots: [String]
    var nodes: [ExplainNode]
    var metrics: [String: ExplainMetric]
    var advancedMetrics: ExplainPlanMetrics? = nil
    var engineDiagnostic: EngineDiagnostic? = nil
    var options: ExplainOptions? = nil
    var format: String? = nil
    var dml: ExplainDMLResult? = nil
    var duckDBWorkingCopy: DuckDBWorkingCopyStatement? = nil
    private enum CodingKeys: String, CodingKey { case support, mode, status, raw, complete, diagnostic, roots, nodes, metrics, advancedMetrics, engineDiagnostic, options, format, dml, duckDBWorkingCopy }
    var valid: Bool {
        if support.engine == .duckdb, let format, DuckDBRawExplainFormat(rawValue: format) != nil {
            guard duckDBWorkingCopy == nil, dml == nil, metrics.isEmpty,
                  status != "rawOnly" || complete && !raw.isEmpty else { return false }
        }
        guard duckDBWorkingCopy == nil || support.engine == .duckdb && options == nil && dml == nil && format == "json" && status == "tree",
              dml.map({ $0.valid(engine: support.engine, mode: mode) && support.dml != nil && (mode == .plan ? support.dml!.permitsEstimated($0.target.analyzeForm, engine: support.engine) : $0.execution == "completed" && support.dml!.analyze.contains($0.target.analyzeForm)) }) ?? true,
              support.valid, support.modes.contains(mode),
              advancedMetrics == nil || status == "tree" && advancedMetrics?.valid(engine: support.engine) == true,
              validExplainSelection(support: support, options: options, mode: mode, format: format, status: status), raw.utf8.count <= Self.maximumRawBytes,
              nodes.count <= 10_000, metrics.count <= 16, metrics.values.allSatisfy(\.valid),
              (diagnostic?.utf8.count ?? 0) <= 4_096 else { return false }
        if support.engine == .cassandra && complete { return false }
        if support.engine == .mongodb || support.engine == .cassandra {
            return engineDiagnostic?.valid(engine: support.engine, mode: mode) == true && status == "diagnostic" &&
                nodes.isEmpty && roots.isEmpty && metrics.isEmpty && diagnostic?.isEmpty == false
        }
        guard engineDiagnostic == nil, ["tree", "rawOnly", "limited"].contains(status) else { return false }
        if status == "tree" {
            guard complete, !nodes.isEmpty, !roots.isEmpty, diagnostic == nil else { return false }
        } else {
            guard nodes.isEmpty, roots.isEmpty, diagnostic?.isEmpty == false,
                  status != "limited" || !complete else { return false }
        }
        var indexed: [String: ExplainNode] = [:]
        for node in nodes {
            guard node.advancedMetrics == nil || advancedMetrics != nil && node.advancedMetrics?.valid(engine: support.engine, node: node, mode: mode) == true,
                  node.advancedMetrics?.jit == nil || roots.contains(node.id), BackendMessage.validID(node.id), indexed[node.id] == nil, !node.operation.isEmpty,
                  node.operation.utf8.count <= 65_536, node.details.count <= 128,
                  node.details.allSatisfy({ $0.key.utf8.count <= 1_024 && $0.value.utf8.count <= 65_536 }),
                  node.children.count <= 10_000, node.metrics.count <= 32, node.metrics.values.allSatisfy(\.valid),
                  ["estimated", "executed", "notExecuted", "unknown"].contains(node.execution) else { return false }
            indexed[node.id] = node
        }
        var seen = Set<String>()
        var pending = roots.map { ($0, 1) }
        while let (id, depth) = pending.popLast() {
            guard depth <= 128, let node = indexed[id], seen.insert(id).inserted else { return false }
            pending.append(contentsOf: node.children.map { ($0, depth + 1) })
        }
        return seen.count == nodes.count
    }
}

extension ExplainNode {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["id", "children", "operation", "details", "execution", "metrics"], optional: ["advancedMetrics"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        id = try fields.decode(String.self, forKey: .id)
        children = try fields.decode([String].self, forKey: .children)
        operation = try fields.decode(String.self, forKey: .operation)
        details = try fields.decode([String: String].self, forKey: .details)
        execution = try fields.decode(String.self, forKey: .execution)
        metrics = try fields.decode([String: ExplainMetric].self, forKey: .metrics)
        advancedMetrics = fields.contains(.advancedMetrics) ? try fields.decode(ExplainNodeMetrics.self, forKey: .advancedMetrics) : nil
    }
}
extension ExplainResult {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["support", "mode", "status", "raw", "complete", "roots", "nodes", "metrics"], optional: ["diagnostic", "engineDiagnostic", "options", "format", "advancedMetrics", "dml", "duckDBWorkingCopy"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        support = try fields.decode(ExplainSupport.self, forKey: .support)
        mode = try fields.decode(ExplainMode.self, forKey: .mode)
        status = try fields.decode(String.self, forKey: .status)
        raw = try fields.decode(String.self, forKey: .raw)
        complete = try fields.decode(Bool.self, forKey: .complete)
        diagnostic = try fields.decodeIfPresent(String.self, forKey: .diagnostic)
        roots = try fields.decode([String].self, forKey: .roots)
        nodes = try fields.decode([ExplainNode].self, forKey: .nodes)
        metrics = try fields.decode([String: ExplainMetric].self, forKey: .metrics)
        engineDiagnostic = try fields.decodeIfPresent(EngineDiagnostic.self, forKey: .engineDiagnostic)
        options = try fields.decodeIfPresent(ExplainOptions.self, forKey: .options)
        format = try fields.decodeIfPresent(String.self, forKey: .format)
        advancedMetrics = fields.contains(.advancedMetrics) ? try fields.decode(ExplainPlanMetrics.self, forKey: .advancedMetrics) : nil
        dml = fields.contains(.dml) ? try fields.decode(ExplainDMLResult.self, forKey: .dml) : nil
        duckDBWorkingCopy = fields.contains(.duckDBWorkingCopy) ? try fields.decode(DuckDBWorkingCopyStatement.self, forKey: .duckDBWorkingCopy) : nil
    }
}

extension ExplainMetric {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["unit", "basis"], optional: ["value", "unavailableReason"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        value = try fields.decodeIfPresent(String.self, forKey: .value)
        unit = try fields.decode(String.self, forKey: .unit)
        basis = try fields.decode(String.self, forKey: .basis)
        unavailableReason = try fields.decodeIfPresent(String.self, forKey: .unavailableReason)
    }
}

extension ExplainSupport {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["engine", "serverVersion", "format", "modes"], optional: ["unavailableReason", "planKinds", "diagnosticModel", "options", "analyzeUnavailableReason", "notices", "dml"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        engine = try fields.decode(DatabaseEngine.self, forKey: .engine)
        serverVersion = try fields.decode(String.self, forKey: .serverVersion)
        format = try fields.decode(String.self, forKey: .format)
        modes = try fields.decode([ExplainMode].self, forKey: .modes)
        unavailableReason = try fields.decodeIfPresent(String.self, forKey: .unavailableReason)
        planKinds = try fields.decodeIfPresent([ExplainPlanKind].self, forKey: .planKinds)
        diagnosticModel = try fields.decodeIfPresent(String.self, forKey: .diagnosticModel)
        options = try fields.decodeIfPresent(ExplainOptionSupport.self, forKey: .options)
        analyzeUnavailableReason = try fields.decodeIfPresent(String.self, forKey: .analyzeUnavailableReason)
        notices = try fields.decodeIfPresent([String].self, forKey: .notices)
        dml = fields.contains(.dml) ? try fields.decode(ExplainDMLSupport.self, forKey: .dml) : nil
    }
}
extension ExplainPreview {
    init(from decoder: Decoder) throws {
        try requireExplainKeys(decoder, required: ["sql", "mode", "support"], optional: ["options", "format", "dml", "duckDBWorkingCopy"])
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        sql = try fields.decode(String.self, forKey: .sql)
        mode = try fields.decode(ExplainMode.self, forKey: .mode)
        support = try fields.decode(ExplainSupport.self, forKey: .support)
        options = try fields.decodeIfPresent(ExplainOptions.self, forKey: .options)
        format = try fields.decodeIfPresent(String.self, forKey: .format)
        dml = fields.contains(.dml) ? try fields.decode(ExplainDMLTarget.self, forKey: .dml) : nil
        duckDBWorkingCopy = fields.contains(.duckDBWorkingCopy) ? try fields.decode(DuckDBWorkingCopyStatement.self, forKey: .duckDBWorkingCopy) : nil
    }
}
