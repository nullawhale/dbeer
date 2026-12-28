import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTypedParameterTests {
    private struct ExactFixture: Decodable {
        struct Execute: Decodable {
            let sql: String
            let parameters: [QueryParameterBinding]
        }
        let execute: Execute
        let preparedSQL: String
        let invalidValues: [String: [String]]
    }

    private func exactFixture() throws -> ExactFixture {
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/duckdb-exact-parameters-v1.json"))
        return try JSONDecoder().decode(ExactFixture.self, from: data)
    }

    private struct ScalarFixture: Decodable {
        struct Connect: Decodable { let connection: ConnectionSettings }
        let capability: String
        let connect: Connect
        let execute: ExactFixture.Execute
        let preparedSQL: String
        let nestedSQL: String
        let values: [String?]
        let nativeTypes: [String]
        let invalidValues: [String: [String]]
    }

    private func scalarFixture() throws -> ScalarFixture {
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/duckdb-scalar-parameters-v1.json"))
        return try JSONDecoder().decode(ScalarFixture.self, from: data)
    }

    @Test func scalarParametersRequireExactRangesAndOptInOnAnOrdinaryOwner() throws {
        let fixture = try scalarFixture()
        var settings = fixture.connect.connection
        #expect(fixture.capability == DuckDBQueryParameters.scalarCapability)
        #expect(settings.hasValidNativeFields && settings.duckdbScalarParameters == true)
        let saved = SavedConnection(name: "Profile", settings: settings)
        #expect(saved.settings(password: "").duckdbScalarParameters == nil)
        settings.duckdbLinkOwner = "target"
        #expect(!settings.hasValidNativeFields)
        settings = fixture.connect.connection
        settings.sessionPurpose = DuckDBValueSearchAdmission.purpose
        #expect(!settings.hasValidNativeFields)
        settings = fixture.connect.connection
        settings.policy.readOnly = false
        settings.duckdb?.reviewedWrites = true
        #expect(!settings.hasValidNativeFields)
        let bindings = fixture.execute.parameters
        #expect(DuckDBQueryParameters.preparedSQL(fixture.execute.sql, bindings) == fixture.preparedSQL)
        #expect(DuckDBQueryParameters.needsScalarOwner(bindings))
        let old: Set<String> = [DuckDBExplainAdmission.workingCopyCapability, DuckDBExplainAdmission.workingCopyDMLCapability,
            DuckDBQueryParameters.queryCapability, DuckDBQueryParameters.explainCapability, DuckDBQueryParameters.exactCapability]
        #expect(!DuckDBExplainAdmission.canUseWorkingCopy(.update, capabilities: old, parameters: bindings))
        #expect(DuckDBExplainAdmission.canUseWorkingCopy(.update, capabilities: old.union([fixture.capability]), parameters: bindings))
        for (name, invalidValues) in fixture.invalidValues {
            let type = try #require(QueryParameterType(rawValue: name))
            #expect(type.requiresDuckDB && type.duckDBScalarType != nil)
            for value in invalidValues {
                #expect(!type.accepts(value))
                #expect(DuckDBQueryParameters.preparedSQL("SELECT :n", [.init(name: "n", type: type, value: value)]) == nil)
            }
        }
        func decimal(_ value: String) -> [QueryParameterBinding] { [.init(name: "n", type: .decimal, value: value)] }
        let fraction = String(repeating: "9", count: 38)
        #expect(!DuckDBQueryParameters.needsScalarOwner(decimal("0.125")))
        #expect(DuckDBQueryParameters.needsScalarOwner(decimal("0." + fraction)))
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :n", decimal("0." + fraction)) == "SELECT CAST($1 AS DECIMAL(38,38))")
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :n", decimal("1." + fraction)) == nil)
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :n", decimal("0." + fraction + "0")) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func boundScalarsRetainNestedTypesAndExactInstantsOnTheOriginalOwner() async throws {
        let fixture = try scalarFixture()
        let bindings = fixture.execute.parameters
        let definitions = bindings.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBScalars." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Scalars", settings: settings(path))
        var reviews: [OperationConfirmation] = []
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { requested, selected in
                #expect(requested == definitions && selected.id == profile.id)
                return bindings
            }, review: { confirmation in
                reviews.append(confirmation)
                return true
            })
        do {
            await workspace.start()
            let sql = fixture.execute.sql
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            document.queryParameters = definitions
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let owner = try #require(runtime.sessionId)
            let result = try #require(runtime.result, Comment(rawValue: document.localError ?? runtime.errorMessage ?? "No exact scalars"))
            #expect(runtime.capabilities.contains(fixture.capability))
            #expect(result.rows == [fixture.values])
            let row = try #require(result.nativeValues?.first)
            #expect(row.map(\.nativeType) == fixture.nativeTypes.map(Optional.some))
            #expect(row.map(\.value) == fixture.values)
            let fragment = try #require(SQLExecutionFragment.resolve(text: sql,
                selection: NSRange(location: 0, length: sql.utf16.count), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            #expect(document.explainPlan?.result?.mode == .plan && reviews.isEmpty)
            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            #expect(document.explainPlan?.result?.mode == .analyze && reviews.count == 1)
            #expect(document.explainPlan?.request.parameters == bindings && document.explainPlan?.request.context?.sessionId == owner)
            let prepared = try #require(reviews.first?.assessment.operations.first?.explain?.sql)
            #expect(prepared == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + fixture.preparedSQL)
            document.text = fixture.nestedSQL
            await workspace.run(document, sql: fixture.nestedSQL)
            let nested = try #require(runtime.result?.nativeValues?.first)
            try verifyNestedScalars(nested, flat: row)
            #expect(document.runtime === runtime && runtime.sessionId == owner && runtime.transactionStatus == .idle)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    private func verifyNestedScalars(_ row: [NativeValue], flat: [NativeValue]) throws {
        try #require(row.count == 5 && flat.count == 16)
        let fields = try #require(row[0].entries)
        #expect(fields.map(\.value) == [flat[4], flat[7], flat[12]])
        let pair = try #require(row[1].entries?.first)
        #expect(row[1].kind == "map" && pair.key == flat[0] && pair.value == flat[5])
        let tagged = try #require(row[2].entries?.first)
        #expect(tagged.key.value == "span" && tagged.value == flat[9])
        #expect(row[3].kind == "tuple" && row[3].items == [flat[7], flat[10]])
        #expect(row[4].kind == "list" && row[4].items == [flat[6], flat[11]])
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ENUM_FILE"] ?? "").isEmpty))
    func boundEnumContainersSurviveWorkspaceStreamingAndNativeJSON() async throws {
        struct Fixture: Decodable {
            let execute: ExactFixture.Execute
            let labels: [String?]
        }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/duckdb-bound-enum-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let parameters = fixture.execute.parameters
        let source = try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ENUM_FILE"])
        let directory = repository.appendingPathComponent("build/duckdb-typed-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let path = directory.appendingPathComponent("bound-enum.duckdb")
        try FileManager.default.copyItem(at: URL(fileURLWithPath: source), to: path)
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBEnums." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Enum bindings", settings: settings(path))
        let definitions = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        var prompts = 0
        let workspace = makeWorkspace(directory: directory, defaults: defaults, profile: profile, parameters: { requested, selected in
            prompts += 1
            #expect(selected.id == profile.id && requested == definitions)
            return parameters
        }, review: { _ in false })
        do {
            await workspace.start()
            let sql = fixture.execute.sql
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            document.queryParameters = definitions
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let owner = try #require(runtime.sessionId)
            let result = try #require(runtime.result, Comment(rawValue: document.localError ?? runtime.errorMessage ?? "No bound result"))
            let columns = try #require(result.columns)
            let rows = try #require(result.rows)
            let matrix = try #require(result.nativeValues)
            try #require(prompts == 1 && matrix.count == fixture.labels.count && columns.count == 2)
            #expect(columns.allSatisfy { $0.typeIdentity?.hasPrefix("duckdb:enum-tree:") == true })
            let selection = try ResultCopy.selection(columns: columns, rows: rows, nativeValues: matrix,
                rowIndices: Array(rows.indices), columnIndices: [0, 1])
            let json = try ResultCopy.text(selection, format: .json, includesHeaders: false)
            let saved = try JSONDecoder().decode(ResultClipboardPayload.self, from: Data(json.utf8))
            try ResultCopy.validate(saved)
            #expect(saved.version == 2 && saved.nativeValues == matrix)
            let copied = try #require(saved.nativeValues)
            for (row, label) in zip(copied, fixture.labels) {
                try verifyBoundContainers(row, label: label)
            }
            document.queryParameters = []
            document.text = "SELECT 42"
            await workspace.run(document, sql: document.text)
            #expect(runtime.sessionId == owner && runtime.transactionStatus == .idle && runtime.result?.rows == [["42"]])
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    private func verifyBoundContainers(_ row: [NativeValue], label: String?) throws {
        try #require(row.count == 2)
        let fields = try #require(row[0].entries)
        try #require(fields.map(\.key.value) == ["fixed", "tagged"])
        #expect(fields.allSatisfy { $0.value.typeIdentity?.hasPrefix("duckdb:enum-tree:") == true })
        let fixed = try #require(fields[0].value.items)
        try #require(fields[0].value.kind == "tuple" && fixed.count == 2)
        let member = try #require(fields[1].value.entries?.first)
        #expect(member.key.value == "mark" && member.value == fixed[0])
        let identity = try #require(fixed[0].typeIdentity)
        #expect(identity.hasPrefix("duckdb:enum:") && fixed[1].typeIdentity == identity)
        #expect(fixed[0].nativeType == "ENUM" && fixed[0].kind == (label == nil ? "null" : "native"))
        #expect(fixed[0].value.map { Data($0.utf8) } == label.map { Data($0.utf8) })
        #expect(fixed[1].kind == "null" && fixed[1].value == nil)
        if label == nil {
            #expect(row[1].kind == "null")
        } else {
            let pair = try #require(row[1].entries?.first)
            #expect(row[1].kind == "map" && pair.key == fixed[0])
            #expect(pair.value.kind == "list" && pair.value.items == fixed)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func boundGeometryKeepsBinaryBytesAndNestedTypedNull() async throws {
        struct Fixture: Decodable {
            let execute: ExactFixture.Execute
            let bytes: String
        }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/duckdb-native-geometry-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBGeometry." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Geometry fixture", settings: settings(path))
        let parameters = fixture.execute.parameters
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { _, _ in parameters }, review: { _ in false })
        do {
            await workspace.start()
            let document = workspace.newDocument(profileID: profile.id, text: fixture.execute.sql)
            document.queryParameters = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
            await workspace.run(document, sql: fixture.execute.sql)
            let result = try #require(document.runtime?.result, Comment(rawValue: document.localError ?? "No geometry result"))
            let columns = try #require(result.columns)
            let matrix = try #require(result.nativeValues)
            #expect(columns.map(\.nativeType) == ["GEOMETRY", "GEOMETRY[]"])
            let payload = try ResultCopy.selection(columns: columns, rows: result.rows ?? [], nativeValues: matrix,
                rowIndices: [0], columnIndices: [0, 1])
            let json = try ResultCopy.text(payload, format: .json, includesHeaders: false)
            let saved = try JSONDecoder().decode(ResultClipboardPayload.self, from: Data(json.utf8))
            try ResultCopy.validate(saved)
            #expect(saved.nativeValues == matrix)
            let row = try #require(saved.nativeValues?.first)
            try #require(row.count == 2)
            #expect(row[0].kind == "binary" && row[0].value == fixture.bytes && row[0].nativeType == "GEOMETRY")
            let points = try #require(row[1].items)
            try #require(points.count == 2)
            #expect(points[0] == row[0])
            #expect(points[1].nativeType == "GEOMETRY" && points[1].kind == "null" && points[1].value == nil)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    @Test func exactIntegerAndTemporalSlotsRejectRoundingAndOverflow() throws {
        let fixture = try exactFixture()
        let parameters = fixture.execute.parameters
        #expect(parameters.allSatisfy { $0.type.requiresDuckDB && $0.type.duckDBExtendedType != nil })
        #expect(DuckDBQueryParameters.preparedSQL(fixture.execute.sql, parameters) == fixture.preparedSQL)
        let explain = ExplainRequest(sql: fixture.execute.sql, mode: .analyze, parameters: parameters)
        #expect(DuckDBExplainAdmission.preparedSQL(explain) == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + fixture.preparedSQL)
        for (name, invalid) in fixture.invalidValues {
            let kind = try #require(QueryParameterType(rawValue: name))
            let definition = SQLParameterDefinition(name: "operand", type: kind)
            for value in invalid {
                let input = SQLParameterInput(definition: definition, value: value)
                #expect(throws: QueryParameterError.self) { try input.validate() }
                let binding = QueryParameterBinding(name: "operand", type: kind, value: value)
                #expect(DuckDBQueryParameters.preparedSQL("SELECT :operand", [binding]) == nil)
            }
            let null = try SQLParameterInput(definition: definition, value: "invalid", isNull: true).validate()
            #expect(null.value == nil)
            #expect(DuckDBQueryParameters.preparedSQL("SELECT :operand", [null]) == "SELECT CAST($1 AS \(name.uppercased()))")
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func extendedBindingsStayOnTheirOriginalWorkspaceOwner() async throws {
        let fixture = try exactFixture()
        let parameters = fixture.execute.parameters
        let definitions = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBExact." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Exact parameter fixture", settings: settings(path))
        var reviews: [OperationConfirmation] = []
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { requested, chosen in
                #expect(requested == definitions && chosen.id == profile.id)
                return parameters
            }, review: { decision in
                reviews.append(decision)
                return true
            })
        do {
            await workspace.start()
            let sql = fixture.execute.sql
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            document.queryParameters = definitions
            await workspace.run(document, sql: sql)
            let owner = try #require(document.runtime)
            let ownerID = try #require(owner.sessionId)
            let result = try #require(owner.result, Comment(rawValue: document.localError ?? "No exact result"))
            #expect(owner.capabilities.contains(DuckDBQueryParameters.exactCapability))
            let expected = parameters + Array(parameters.prefix(1))
            #expect(result.rows == [expected.map(\.value)])
            let native = try #require(result.nativeValues?.first)
            #expect(native.map(\.nativeType) == expected.map { $0.type.duckDBExtendedType })
            #expect(native.filter { $0.kind == "null" }.count == 2)
            let fragment = try #require(SQLExecutionFragment.resolve(text: sql,
                selection: NSRange(location: 0, length: sql.utf16.count), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            #expect(document.explainPlan?.result?.status == "tree" && reviews.isEmpty)
            #expect(document.explainPlan?.request.context?.sessionId == ownerID)
            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            #expect(document.explainPlan?.result?.mode == .analyze && document.explainPlan?.result?.status == "tree")
            #expect(document.explainPlan?.request.parameters == parameters && reviews.count == 1)
            let preview = try #require(reviews.first?.assessment.operations.first?.explain?.sql)
            #expect(preview == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + fixture.preparedSQL)
            #expect(owner.sessionId == ownerID && document.runtime === owner && owner.transactionStatus == .idle)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    @Test func selectionsKeepOnlyReferencedBindings() {
        let n = QueryParameterBinding(name: "n", type: .integer, value: "7")
        let m = QueryParameterBinding(name: "m", type: .integer, value: nil)
        #expect(DuckDBQueryParameters.selectedBindings("SELECT :n, ':m', :n /* :m */", [m, n]) == [n])
        #expect(DuckDBQueryParameters.selectedBindings("SELECT ':m' AS \":n\" -- :m", [m, n]) == [])
        #expect(DuckDBQueryParameters.selectedBindings("SELECT :m", [m, n]) == [m])
        #expect(DuckDBQueryParameters.selectedBindings("SELECT :unknown", [m, n]) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func selectedReadsKeepSeparateApprovalsAndTheChosenOwner() async throws {
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBSelection." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Selected reads", settings: settings(path))
        let n = QueryParameterBinding(name: "n", type: .integer, value: "7")
        let m = QueryParameterBinding(name: "m", type: .integer, value: nil)
        let parameters = [n, m]
        let definitions = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        var reviews = 0
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { requested, chosen in
                #expect(requested == definitions && chosen.id == profile.id)
                return parameters
            }, review: { _ in
                reviews += 1
                return reviews != 5
            })
        do {
            await workspace.start()
            let target = workspace.newDocument(profileID: profile.id, text: "SELECT 42")
            await workspace.run(target, sql: target.text)
            let owner = try #require(target.runtime)
            let ownerID = try #require(owner.sessionId)
            let sql = "SELECT :n AS n, '🙂 :m' AS ignored;\nBEGIN;\nSELECT :m AS m;\nSELECT 99 AS untouched"
            let source = workspace.newDocument(profileID: profile.id, text: sql)
            source.queryParameters = definitions
            let items = SQLScriptParser.parse(sql, engine: .duckdb).statements
            try #require(items.count == 4)
            workspace.beginExplainSelection(source, mode: .analyze,
                selections: [items[2].range, items[0].range, items[3].range])
            let draft = try #require(workspace.explainSelection)
            workspace.explainSelection = nil
            let selected = Set(draft.statements.filter(\.selectedByDefault).map(\.id))
            try #require(selected.count == 3)
            let targetID = target.id.uuidString
            await workspace.runExplainSelection(draft, selected: Set(draft.statements.map(\.id)), targetID: targetID, planKind: nil)
            #expect(reviews == 0 && source.explainExecutions.isEmpty && source.localError != nil)
            await workspace.runExplainSelection(draft, selected: selected, targetID: targetID, planKind: nil)
            let plans = source.explainExecutions.compactMap(\.plan)
            try #require(plans.count == 3, Comment(rawValue: source.localError ?? "Missing selected plans"))
            #expect(reviews == 3 && plans.allSatisfy { $0.result?.mode == .analyze })
            #expect(plans.map(\.sourceRange) == [items[0].range, items[2].range, items[3].range])
            #expect(plans.allSatisfy { $0.request.context?.sessionId == ownerID && $0.request.context?.targetDocumentId == targetID })
            #expect(plans[0].request.parameters == [n])
            #expect(plans[1].request.parameters == [m])
            #expect(plans[2].request.parameters == nil)
            let saved = try PlanArtifact.capture(plans[0], title: "First selection")
            #expect(saved.request.context == nil && saved.request.parameters == [n])
            await workspace.runExplainSelection(draft, selected: selected, targetID: targetID, planKind: nil)
            try #require(reviews == 5 && source.explainExecutions.count == 3)
            #expect(source.explainExecutions[0].plan?.result?.mode == .analyze)
            #expect(source.explainExecutions[1].plan?.result == nil)
            #expect(source.explainExecutions[2].status == "Not executed")
            #expect(owner.sessionId == ownerID && owner.transactionStatus == .idle && source.runtime == nil)
            #expect(owner.result?.rows == [["42"]])
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    @Test func compiledSQLMatchesSharedTypedParameterFixture() throws {
        struct Fixture: Decodable {
            var execute: BackendCommand
            var duckDBPreparedSQL: String
        }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/query-parameters-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let source = try #require(fixture.execute.sql)
        var parameters = try #require(fixture.execute.parameters)
        #expect(DuckDBQueryParameters.preparedSQL(source, parameters)?.utf8.elementsEqual(fixture.duckDBPreparedSQL.utf8) == true)
        let explain = ExplainRequest(sql: source, mode: .analyze, parameters: parameters)
        #expect(DuckDBExplainAdmission.preparedSQL(explain) == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + fixture.duckDBPreparedSQL)
        let literals = #", ':not_bound', E'quoted\' :not_bound', "id:not_bound", $tag$:not_bound$tag$ /* outer /* :not_bound */ :not_bound */ --:not_bound"#
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :label" + literals, parameters) == "SELECT CAST($1 AS VARCHAR)" + literals)
        for invalid in ["SELECT :label, ?", "SELECT :label, $1", "SELECT :label, $other", "SELECT :label, name$x",
                        "SELECT :missing", #"SELECT :label, ':ambiguous\' :label'"#] {
            #expect(DuckDBQueryParameters.preparedSQL(invalid, parameters) == nil)
        }
        let amount = try #require(parameters.firstIndex { $0.type == .decimal })
        parameters[amount].value = String(repeating: "9", count: 39)
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :label", parameters) == nil)
    }

    @Test func uuidParametersMatchSharedFixtureAndValidateExactSyntax() throws {
        struct Fixture: Decodable {
            var execute: BackendCommand
            var preparedSQL: String
            var invalidValues: [String]
        }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/duckdb-uuid-parameters-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let sql = try #require(fixture.execute.sql)
        let parameters = try #require(fixture.execute.parameters)
        #expect(parameters.count == 3 && parameters.allSatisfy { $0.type == .uuid } && parameters[0].value == nil)
        #expect(DuckDBQueryParameters.preparedSQL(sql, parameters) == fixture.preparedSQL)
        for value in fixture.invalidValues {
            let invalid = QueryParameterBinding(name: "id", type: .uuid, value: value)
            #expect(DuckDBQueryParameters.preparedSQL("SELECT :id", [invalid]) == nil)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func normalWorkspaceBindsExactReadOnlyValues() async throws {
        let parameters: [QueryParameterBinding] = [
            .init(name: "label", type: .text, value: "é '' :not_sql"),
            .init(name: "id", type: .integer, value: "9223372036854775807"),
            .init(name: "amount", type: .decimal, value: "-9223372036854771.5807000000000000000000"),
            .init(name: "flag", type: .boolean, value: "false"),
            .init(name: "day", type: .date, value: "0001-01-01"),
            .init(name: "moment", type: .timestamp, value: "9999-12-31 23:59:59.123456"),
            .init(name: "missing", type: .integer, value: nil),
            .init(name: "identifier", type: .uuid, value: "FEDCBA98-7654-3210-89AB-CDEF01234567"),
            .init(name: "unknownIdentifier", type: .uuid, value: nil),
            .init(name: "payload", type: .binary, value: "AID/"),
            .init(name: "emptyPayload", type: .binary, value: ""),
            .init(name: "unknownPayload", type: .binary, value: nil),
            .init(name: "unused", type: .text, value: ""),
            .init(name: "limit", type: .integer, value: "47"),
        ]
        let definitions = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBTyped." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Typed local fixture", settings: settings(path))
        var prompts = 0
        var authorizeAnalyze = false
        var decisions: [OperationConfirmation] = []
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { requested, chosen in
                #expect(requested == definitions && chosen.id == profile.id)
                prompts += 1
                return parameters
            }, review: { decision in
                decisions.append(decision)
                return authorizeAnalyze
            })
        do {
            await workspace.start()
            let sql = """
                SELECT :id AS big, :label AS label, :amount AS amount, :flag AS flag, :day AS day, :moment AS moment,
                    :missing AS missing, :id AS repeated, :identifier AS identifier, :unknownIdentifier AS unknown_identifier,
                    :payload AS payload, :emptyPayload AS empty_payload, :unknownPayload AS unknown_payload
                """
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            document.queryParameters = definitions
            await workspace.run(document, sql: sql)
            let owner = try #require(document.runtime)
            let result = try #require(owner.result, Comment(rawValue: document.localError ?? "No bound result"))
            #expect(prompts == 1)
            #expect(owner.capabilities.contains(DuckDBQueryParameters.queryCapability) && owner.transactionStatus == .idle)
            let expected: [[String?]] = [["9223372036854775807", "é '' :not_sql", "-9223372036854771.5807000000000000000000",
                "false", "0001-01-01", "9999-12-31 23:59:59.123456", nil, "9223372036854775807", "fedcba98-7654-3210-89ab-cdef01234567",
                nil, "AID/", "", nil]]
            #expect(result.rows == expected)
            #expect(result.nativeValues?.first?.map(\.nativeType) == ["BIGINT", "VARCHAR", "DECIMAL(38,22)", "BOOLEAN", "DATE", "TIMESTAMP", "BIGINT", "BIGINT", "UUID", "UUID", "BLOB", "BLOB", "BLOB"])
            let native = try #require(result.nativeValues?.first)
            try #require(native.count == 13)
            #expect(native[6].kind == "null" && native[9].kind == "null" && native[12].kind == "null")
            #expect(native[10].kind == "binary" && native[10].value == "AID/")
            #expect(native[11].kind == "binary" && native[11].value == "")

            let ownerID = try #require(owner.sessionId)
            let planSQL = "SELECT i % 3 AS k, count(*) FROM range(1000) AS src(i) WHERE i < :limit AND :identifier IS NOT NULL AND :payload IS NOT NULL GROUP BY k ORDER BY k"
            document.text = planSQL
            let fragment = try #require(SQLExecutionFragment.resolve(text: planSQL,
                selection: NSRange(location: 0, length: planSQL.utf16.count), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let estimated = try #require(document.explainPlan?.result, Comment(rawValue: document.localError ?? "No bound Estimate"))
            #expect(estimated.mode == .plan && estimated.status == "tree" && decisions.isEmpty)
            #expect(document.explainPlan?.request.parameters == parameters && document.explainPlan?.request.context?.sessionId == ownerID)

            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            #expect(decisions.count == 1 && document.explainPlan?.result == nil)
            let reviewed = try #require(decisions.first?.assessment.operations.first?.explain?.sql)
            #expect(reviewed == "EXPLAIN (ANALYZE, FORMAT JSON)\nSELECT i % 3 AS k, count(*) FROM range(1000) AS src(i) WHERE i < CAST($1 AS BIGINT) AND CAST($2 AS UUID) IS NOT NULL AND CAST($3 AS BLOB) IS NOT NULL GROUP BY k ORDER BY k")
            authorizeAnalyze = true
            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            let analyzed = try #require(document.explainPlan?.result, Comment(rawValue: document.localError ?? "No bound Analyze"))
            #expect(prompts == 4 && decisions.count == 2 && analyzed.mode == .analyze && analyzed.status == "tree")
            #expect(analyzed.nodes.contains { $0.metrics["operatorRows"]?.value == "47" })
            #expect(document.runtime === owner && owner.sessionId == ownerID && owner.transactionStatus == .idle)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private var executable: URL {
        ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? repository.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
    }

    private func settings(_ path: URL) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
            policy: .init(environment: .development, readOnly: true), duckdb: .init(path: path.path))
    }

    private func prepareFile() async throws -> URL {
        let directory = repository.appendingPathComponent("build/duckdb-typed-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let file = directory.appendingPathComponent("typed fixture.duckdb")
        let creator = BackendClient(executableURL: executable)
        do {
            try await creator.start()
            let reply = try await creator.request(.duckDBCreate(settings(file)))
            try #require(reply.type == "duckdb.create.result")
            _ = await creator.shutdown()
            return file
        } catch {
            _ = await creator.shutdown()
            try? FileManager.default.removeItem(at: directory)
            throw error
        }
    }

    private func makeWorkspace(directory: URL, defaults: UserDefaults, profile: SavedConnection,
                               parameters: @escaping @MainActor ([SQLParameterDefinition], SavedConnection) async -> [QueryParameterBinding]?,
                               review: @escaping @MainActor (OperationConfirmation) async -> Bool) -> ApplicationWorkspace {
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        return ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            commandShortcuts: AppShortcutStore(defaults: defaults), copySettings: ResultCopySettings(defaults: defaults),
            editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: review,
            queryParameterDecision: parameters, helperFactory: { BackendClient(executableURL: executable) })
    }
}
