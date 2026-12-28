import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBRawExplainFormatsTests {
    private struct Fixture: Decodable {
        struct Format: Decodable {
            let assessment: BackendCommand
            let run: BackendCommand
            let preview: ExplainPreview
            let result: ExplainResult
        }

        let version: Int
        let capability: String
        let additionalCapability: String
        let cases: [Format]
    }

    @Test func sharedNativeFormatsKeepExactReviewAndPortableRawEvidence() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-raw-explain-formats-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        #expect(fixture.version == 1 && fixture.capability == DuckDBExplainAdmission.rawFormatsCapability)
        #expect(fixture.additionalCapability == DuckDBExplainAdmission.additionalRawFormatsCapability)
        #expect(fixture.cases.compactMap { $0.run.explain?.duckDBFormat } == [.text, .graphviz, .html])
        for format in DuckDBRawExplainFormat.allCases {
            #expect(DuckDBExplainAdmission.canUseRawFormat(format, capabilities: [fixture.capability]) ==
                [DuckDBRawExplainFormat.text, .graphviz].contains(format))
            #expect(!DuckDBExplainAdmission.canUseRawFormat(format, capabilities: [fixture.additionalCapability]))
            #expect(DuckDBExplainAdmission.canUseRawFormat(format, capabilities: [fixture.capability, fixture.additionalCapability]))
        }
        for example in fixture.cases {
            let request = try #require(example.run.explain)
            let format = try #require(request.duckDBFormat)
            #expect(request == example.assessment.operations?.first?.explain)
            #expect(DuckDBExplainAdmission.accepts(request, sessionID: "fixture-owner"))
            #expect(!DuckDBExplainAdmission.accepts(request, sessionID: "other-owner"))
            #expect(example.preview.valid && example.preview.format == format.rawValue && example.preview.support.format == "json")
            #expect(example.result.valid && example.result.format == format.rawValue && example.result.status == "rawOnly")
            var assessment = OperationAssessment(decision: request.mode == .plan ? "allow" : "confirm", policy: .init(readOnly: true),
                operations: [.init(kind: "read", statements: [.init(start: 0, end: request.sql.utf8.count,
                    kind: "read", reason: "select")], explain: example.preview)], authorization: "single-use")
            #expect(DuckDBExplainAdmission.accepts(assessment, request: request, owner: example.preview.support))
            assessment.operations[0].explain?.format = format == .text ? "graphviz" : "text"
            #expect(!DuckDBExplainAdmission.accepts(assessment, request: request, owner: example.preview.support))

            var invalid = request
            invalid.duckDBWorkingCopy = true
            #expect(!invalid.valid)
            invalid = request
            invalid.context?.targetDocumentId = "other"
            #expect(!invalid.valid)
            var altered = example.result
            altered.status = "tree"
            #expect(!altered.valid)
            altered = example.result
            altered.raw = ""
            #expect(!altered.valid)

            var plan = ExplainPlanModel(request: request, sourceText: request.sql,
                sourceRange: NSRange(location: 0, length: request.sql.utf16.count), profileID: UUID())
            plan.result = example.result
            let artifact = try PlanArtifact.capture(plan, title: format.label)
            let reopened = try PlanArtifact.decode(artifact.encoded())
            #expect(reopened.version == 8 && reopened.request.context == nil && reopened.request.duckDBFormat == format && reopened.result == example.result)
            var substituted = reopened
            substituted.request.duckDBFormat = nil
            #expect(!substituted.valid)
            #expect(throws: PlanArtifactError.invalid) {
                _ = try PlanArtifact.decode(artifact.encoded().replacingOccurrences(of: "\"version\" : 8", with: "\"version\" : 7"))
            }
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_RAW_EXPLAIN"] == "1"))
    func normalQueryActionsKeepRawPlansOnTheReadOnlyOwner() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_RAW_EXPLAIN_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-raw-explain-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let suiteName = "DBeer.DuckDBRawExplain." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            defaults.removePersistentDomain(forName: suiteName)
            try? FileManager.default.removeItem(at: directory)
        }
        let source = directory.appendingPathComponent("owned raw format source.duckdb")
        try FileManager.default.copyItem(at: fixture, to: source)
        let bytes = try Data(contentsOf: source)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: source.path))
        let profile = SavedConnection(name: "DuckDB raw format fixture", settings: settings)
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        var reviews: [OperationConfirmation] = []
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: connections, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes,
            appearance: AppAppearance(defaults: defaults, editorThemes: themes), sqlFolders: SQLFolderLibrary(automaticallyRefresh: false),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("plans"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, executionDecision: { decision in reviews.append(decision); return approved },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            let sql = "SELECT label, count(*) FROM main.witness GROUP BY label ORDER BY label"
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            let context = AppCommandContext(documentID: document.id, focus: .sqlEditor, isWorkspaceWindow: true, hasModal: false)
            #expect(workspace.commands.perform(.explainDuckDBText, context: context) == nil)
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let session = try #require(runtime.sessionId)
            let initial = try #require(runtime.result)
            #expect(initial.rows == [["seed", "250"]])
            #expect(runtime.capabilities.contains(DuckDBExplainAdmission.rawFormatsCapability))
            #expect(runtime.capabilities.contains(DuckDBExplainAdmission.additionalRawFormatsCapability))

            let declined = try #require(workspace.commands.perform(.analyzeDuckDBDOT, context: context))
            await declined.value
            #expect(reviews.count == 1)
            #expect(reviews.last?.assessment.operations.first?.explain?.sql == "EXPLAIN (ANALYZE, FORMAT GRAPHVIZ)\n" + sql)
            #expect(document.explainPlan?.result == nil && document.explainPlan?.status.contains("review cancelled") == true)
            approved = true

            let prefixes: [DuckDBRawExplainFormat: String] = [
                .text: "╭", .graphviz: "digraph G {", .html: "<!DOCTYPE html>", .mermaid: "flowchart TD", .yaml: "- name:"
            ]
            for command in AppCommandID.duckDBRawExplainCommands {
                let selection = try #require(command.duckDBRawExplain)
                let prefix = try #require(prefixes[selection.format])
                let run = try #require(workspace.commands.perform(command, context: context))
                await run.value
                let plan = try #require(document.explainPlan)
                let result = try #require(plan.result, Comment(rawValue: document.localError ?? plan.failure?.message ?? "Raw Explain failed"))
                #expect(plan.request.context?.sessionId == session && plan.request.duckDBFormat == selection.format)
                #expect(result.mode == selection.mode && result.format == selection.format.rawValue && result.support.format == "json")
                #expect(result.complete && result.status == "rawOnly" && result.nodes.isEmpty && result.roots.isEmpty && result.metrics.isEmpty)
                #expect(result.raw.trimmingCharacters(in: .whitespacesAndNewlines).hasPrefix(prefix))
                #expect(document.runtime === runtime && runtime.sessionId == session && runtime.transactionStatus == .idle && runtime.result == initial)
            }
            #expect(reviews.count == 1 + DuckDBRawExplainFormat.allCases.count)
            #expect(reviews.allSatisfy { $0.assessment.decision == "confirm" })

            let fragment = try #require(workspace.executionFragment(document, script: false))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            #expect(document.explainPlan?.result?.status == "tree" && document.explainPlan?.result?.format == "json")
            let structured = try #require(document.explainPlan)
            #expect(structured.request.duckDBFormat == nil && runtime.sessionId == session)
            #expect(try PlanArtifact.capture(structured, title: "JSON plan").version == 7)
            await workspace.run(document, sql: sql)
            #expect(document.runtime === runtime && runtime.sessionId == session && runtime.result?.rows == initial.rows)
            #expect(try Data(contentsOf: source) == bytes)
            #expect(!FileManager.default.fileExists(atPath: source.path + ".wal"))
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
