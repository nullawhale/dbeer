import Foundation
import Testing
@testable import DBeer

@MainActor
private final class DuckDBDraftBackend {
    var baseline: StructureBaseline
    var calls: [String] = []
    var review: StructurePlan?
    var closed = false
    var current = true
    let profile: SavedConnection
    let scope: DuckDBStructureScope

    init(profile: SavedConnection, scope: DuckDBStructureScope, baseline: StructureBaseline) {
        self.profile = profile
        self.scope = scope
        self.baseline = baseline
    }

    func editor() -> TableStructureEditorModel {
        TableStructureEditorModel(profile: profile, schema: "main", table: baseline.target.create ? "" : baseline.target.table,
            create: baseline.target.create, duckDBScope: scope, supportsTypedDuckDBCreate: { true },
            connect: { self.calls.append("connect"); return "new-owner" }, send: { command in
                self.calls.append(command.type)
                var result = BackendMessage(type: command.type + ".result", requestId: command.requestId,
                    sessionId: command.sessionId, queryId: command.queryId)
                if command.type == "structure.load", command.structure?.target == self.baseline.target {
                    result.structure = .init(baseline: self.baseline)
                } else if command.type == "structure.preview", let plan = self.review, command.structure?.baselineId == self.baseline.id {
                    result.structure = .init(plan: plan)
                } else { throw BackendRequestError.invalidCommand }
                return result
            }, authorize: { _, _, _ in nil }, bindingIsCurrent: { self.current },
            sessionIsKnownClosed: { self.closed }, changed: { _ in })
    }
}

@MainActor
struct DuckDBStructureDraftTests {
    private struct Fixture: Decodable {
        let baseline: StructureBaseline
        let connection: BackendCommand
        let preview: BackendCommand
        let compositePreview: BackendCommand?
        let backfillPreview: BackendCommand?
        let conversionDraft: StructureDraft?
        let groupedColumnDraft: StructureDraft?
        let foreignKeyDrafts: [StructureDraft]?
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture(_ name: String) throws -> Fixture {
        let url = root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-\(name)-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    private func directory() throws -> URL {
        let directory = root.appendingPathComponent("build/duckdb-structure-drafts/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        return directory
    }

    private func profile(_ database: URL) -> SavedConnection {
        SavedConnection(name: "Private profile", settings: .init(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(environment: .development),
            duckdb: .init(path: database.path, reviewedWrites: true)))
    }

    @Test(arguments: ["structure-create", "column-append", "column-rename", "payload-widen", "art-index", "art-index-drop", "reconstruction"])
    func exportsOnlyTheExactUnexecutedDuckDBReview(_ kind: String) async throws {
        struct Plan: Decodable { let plan: StructurePlan }
        let input = try fixture(kind)
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-" + kind + "-v1.json")
        let reviewed = try JSONDecoder().decode(Plan.self, from: Data(contentsOf: file)).plan
        let scope = try #require(input.connection.connection?.sessionPurpose.flatMap(DuckDBStructureScope.init(rawValue:)))
        let draft = try #require(input.preview.structure?.draft)
        let directory = try directory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("local.duckdb")
        try Data("local file identity".utf8).write(to: database)
        let selected = profile(database)
        let backend = DuckDBDraftBackend(profile: selected, scope: scope, baseline: input.baseline)
        backend.review = reviewed
        let editor = backend.editor()
        editor.table = input.baseline.target.table
        await editor.load()
        editor.draft = draft
        await editor.preparePreview()
        let plan = try #require(editor.exportablePlan, Comment(rawValue: editor.error ?? "Missing verified preview"))
        var tampered = plan
        tampered.sql[0] += "\nSELECT 1;"
        #expect(throws: StructureDraftFileError.self) {
            try DuckDBStructureSQLExport.text(tampered, scope: scope, baseline: input.baseline, draft: draft)
        }
        let destination = directory.appendingPathComponent("review.sql")
        await editor.exportSQL(to: destination, expectedPlan: tampered, expectedVersion: nil)
        #expect(!FileManager.default.fileExists(atPath: destination.path))
        await editor.exportSQL(to: destination, expectedPlan: plan, expectedVersion: nil)
        try #require(editor.error == nil, Comment(rawValue: editor.error ?? "Export failed"))
        let text = try String(contentsOf: destination, encoding: .utf8)
        let block = "BEGIN TRANSACTION;\n" + plan.sql.joined(separator: "\n") + "\nCOMMIT;\n"
        #expect(text.utf8.suffix(block.utf8.count).elementsEqual(block.utf8))
        #expect(text.contains("omits DBeer's file, data and dependency checks") && text.contains("Stop on the first error"))
        for token in [database.path, selected.name, selected.id.uuidString, "new-owner", "authorization", "password", plan.digest] {
            #expect(!text.contains(token))
        }
        #expect(editor.canApply && editor.outcome == nil && editor.preview == plan)
        let retry = directory.appendingPathComponent("retry.sql")
        backend.closed = true
        await editor.exportSQL(to: retry, expectedPlan: plan, expectedVersion: nil)
        #expect(editor.error != nil && !FileManager.default.fileExists(atPath: retry.path))
        backend.closed = false
        backend.current = false
        #expect(editor.exportablePlan == nil)
        backend.current = true
        try #require(editor.exportablePlan == plan)
        editor.draft = .init(columns: [])
        await editor.exportSQL(to: retry, expectedPlan: plan, expectedVersion: nil)
        #expect(editor.exportablePlan == nil && !FileManager.default.fileExists(atPath: retry.path))
        #expect(backend.calls == ["connect", "structure.load", "structure.preview"])
    }

    @Test(arguments: ["existing", "occupied", "symlink", "renamed", "parent", "extension", "database", "wal"])
    func standaloneExportPreservesOtherFilesAndRejectsChangedInputs(_ scenario: String) async throws {
        struct Plan: Decodable { let plan: StructurePlan }
        let input = try fixture("column-append")
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-column-append-v1.json")
        let reviewed = try JSONDecoder().decode(Plan.self, from: Data(contentsOf: file)).plan
        let dir = try directory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let parent = dir.appendingPathComponent("export")
        try FileManager.default.createDirectory(at: parent, withIntermediateDirectories: false)
        let database = dir.appendingPathComponent("local.duckdb")
        let marker = Data("original".utf8)
        try marker.write(to: database)
        let backend = DuckDBDraftBackend(profile: profile(database), scope: .columnAppend, baseline: input.baseline)
        backend.review = reviewed
        let editor = backend.editor()
        await editor.load()
        editor.draft = try #require(input.preview.structure?.draft)
        await editor.preparePreview()
        let plan = try #require(editor.exportablePlan)
        let intended = parent.appendingPathComponent("review.sql")
        let target = try DuckDBStructureSQLExport.Destination(intended)
        var output = intended
        var version: SQLFileVersion?
        switch scenario {
        case "existing", "occupied":
            try marker.write(to: intended)
            if scenario == "existing" { version = try SQLFileBinding.reviewedVersion(at: intended) }
        case "symlink": try FileManager.default.createSymbolicLink(at: intended, withDestinationURL: database)
        case "renamed": output = parent.appendingPathComponent("other.sql")
        case "parent":
            try FileManager.default.moveItem(at: parent, to: dir.appendingPathComponent("previous"))
            try FileManager.default.createDirectory(at: parent, withIntermediateDirectories: false)
        case "extension": output = parent.appendingPathComponent("output.duckdb")
        case "database": try Data("foreign".utf8).write(to: database, options: .atomic)
        default: try marker.write(to: URL(fileURLWithPath: database.path + ".wal"))
        }
        await editor.exportSQL(to: output, expectedPlan: plan, expectedVersion: version,
                               duckDBDestination: scenario == "extension" ? nil : target)
        #expect(editor.error != nil && editor.preview == plan)
        if ["existing", "occupied", "symlink"].contains(scenario) {
            #expect(try Data(contentsOf: intended) == marker)
        } else {
            #expect(!FileManager.default.fileExists(atPath: intended.path) && !FileManager.default.fileExists(atPath: output.path))
        }
        #expect(try Data(contentsOf: database) == (scenario == "database" ? Data("foreign".utf8) : marker))
    }

    @Test(arguments: ["structure-create", "column-append", "column-rename", "payload-widen", "art-index", "art-index-drop",
                      "typed-art-index", "typed-art-index-drop", "reconstruction", "conversion", "backfill", "foreign",
                      "unique", "grouped", "nullability", "keyless-create", "constraints-create"])
    func typedIntentReopensOnlyAfterAnExplicitFreshLoad(_ kind: String) async throws {
        let rebuild = ["conversion", "backfill", "foreign", "unique", "grouped", "nullability"].contains(kind)
        let name = kind.hasSuffix("-create") ? "structure-create" : kind.replacingOccurrences(of: "typed-", with: "")
        let fixture = try fixture(rebuild ? "reconstruction" : name)
        let purpose = try #require(fixture.connection.connection?.sessionPurpose)
        let scope = try #require(DuckDBStructureScope(rawValue: purpose))
        let directory = try directory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("private-name.duckdb")
        let destination = directory.appendingPathComponent("local.dbeerstructure")
        try Data("local file identity".utf8).write(to: database)
        let profile = profile(database)
        var baseline = fixture.baseline
        var intent = try #require(fixture.preview.structure?.draft)
        switch kind {
        case "keyless-create", "constraints-create":
            struct Creates: Decodable { let drafts: [StructureDraft] }
            let file = root.appendingPathComponent("protocol/fixtures/duckdb-create-constraints-v1.json")
            let creates = try JSONDecoder().decode(Creates.self, from: Data(contentsOf: file))
            intent = try #require(kind == "keyless-create" ? creates.drafts.first : creates.drafts.last)
        case "typed-art-index", "typed-art-index-drop":
            baseline.columns.append(.init(name: "label", nativeType: "VARCHAR", nullable: true, canModify: false))
            if scope == .artIndex {
                baseline.limitations = [DuckDBARTIndexAdmission.typedCreate]
                intent = DuckDBARTIndexAdmission.typedDraft(name: "multi", columns: ["label", "payload"], unique: true)
            } else {
                baseline.limitations = [DuckDBARTIndexAdmission.typedDrop]
                baseline.indexes = [.init(name: "multi", columns: ["label", "payload"], unique: true, supported: false)]
                intent = DuckDBARTIndexAdmission.dropDraft(name: "multi")
            }
        case "grouped": intent = try #require(fixture.groupedColumnDraft)
        case "nullability": intent = DuckDBReconstructionAdmission.columnDraft(changes: [.init(name: baseline.columns[2].name, nullable: false)])
        case "conversion":
            baseline.columns[2].name = "qty"
            baseline.columns[2].nativeType = "BIGINT"
            intent = try #require(fixture.conversionDraft)
        case "backfill": intent = try #require(fixture.backfillPreview?.structure?.draft)
        case "foreign": intent = try #require(fixture.foreignKeyDrafts?.first)
        case "unique":
            intent = DuckDBReconstructionAdmission.keyDraft(.init(action: "add", kind: "unique", name: "UNIQUE", columns: ["id"]))
        case "structure-create": intent = try #require(fixture.compositePreview?.structure?.draft)
        default: break
        }
        let comparison = try #require(DuckDBInspectionComparison(baseline: baseline, draft: intent, scope: scope))
        let owner = try #require(DuckDBInspectionOwner(profile))
        let unknown = StructureOutcome(executionId: "attempt", planId: "plan", state: "outcomeUnknown", steps: [.init(state: "unknown")])
        let report = try #require(DuckDBStructureEvidence(owner: owner.digest, operation: purpose, digest: baseline.fingerprint,
                                                        comparison: comparison, outcome: unknown))
        #expect(try DuckDBStructureEvidence.decode(report.encoded()) == report)
        let backend = DuckDBDraftBackend(profile: profile, scope: scope, baseline: baseline)
        let original = backend.editor()
        original.table = baseline.target.table
        await original.load()
        original.draft = intent
        try #require(original.canSaveDraft && original.canPreview)
        let expected = original.portableDraft
        await original.saveDraft(to: destination, expectedDocument: expected, expectedVersion: nil)
        try #require(original.draftFileVersion != nil)
        let file = try String(contentsOf: destination, encoding: .utf8)
        for excluded in [database.path, database.lastPathComponent, profile.name, profile.id.uuidString, baseline.id,
                         baseline.fingerprint, "allowDestructive", "authorization", "password", "planId", "executionId", "sessionId"] {
            #expect(!file.contains(excluded))
        }
        #expect(expected.formatVersion == 15 && expected.draft.allowDestructive == nil)
        #expect(try StructureDraftStore.read(destination).document == expected)

        // A new helper issues new IDs and fingerprints even if the file did not change.
        backend.baseline.id = String(repeating: "e", count: 48)
        backend.baseline.fingerprint = String(repeating: "d", count: 64)
        if scope == .reconstruction { backend.baseline.duckDBReconstructionTableIdentity = String(repeating: "f", count: 64) }
        backend.calls = []
        let restored = backend.editor()
        await restored.openDraft(from: destination, expectedDocument: restored.portableDraft, replaceReviewed: false)
        try #require(restored.hasPendingDuckDBDraft, Comment(rawValue: restored.error ?? "No pending intent"))
        #expect(backend.calls.isEmpty && restored.baseline == nil && restored.preview == nil && !restored.canPreview && !restored.canApply)
        #expect(restored.draft.allowDestructive == nil && restored.draft == expected.draft)
        await restored.load()
        try #require(restored.baseline?.id == backend.baseline.id, Comment(rawValue: restored.error ?? "Binding was not refreshed"))
        #expect(backend.calls == ["connect", "structure.load"] && restored.preview == nil && !restored.canApply)
        #expect(restored.portableDraft == expected && restored.draftFileLabel?.contains("Saved") == true)
        if scope.confirmsOnAssessment {
            #expect(restored.needsDuckDBDraftReview && !restored.canPreview)
            restored.reviewDuckDBDraft()
        }
        #expect(restored.canPreview && restored.draft == intent && restored.portableDraft == expected)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"),
          arguments: ["append", "create", "conversion"])
    func reopensWithANewHelperAndFreshPlan(_ operation: String) async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let directory = try directory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("source.duckdb")
        try FileManager.default.copyItem(at: original, to: database)
        let destination = directory.appendingPathComponent("intent.dbeerstructure")
        let profile = profile(database)
        let scope: DuckDBStructureScope = operation == "create" ? .table : operation == "append" ? .columnAppend : .reconstruction
        let intent: StructureDraft
        switch scope {
        case .table: intent = DuckDBStructureCreateAdmission.draft(primary: "id", value: "payload")
        case .columnAppend: intent = DuckDBColumnAppendAdmission.draft(name: "price", type: .init(kind: "numeric", precision: 38, scale: 38))
        default: intent = DuckDBReconstructionAdmission.conversionDraft(name: "value", type: .init(kind: "numeric", precision: 18, scale: 2))
        }
        var firstPlan: StructurePlan?
        for restoring in [false, true] {
            let client = BackendClient(executableURL: helper)
            let editor = TableStructureEditorModel(profile: profile, schema: "main", table: operation == "create" ? "" : "managed_rows",
                create: operation == "create", duckDBScope: scope, supportsTypedDuckDBCreate: { true },
                connect: {
                    var settings = profile.settings(password: "")
                    settings.sessionPurpose = scope.rawValue
                    let owner = try await client.request(.connect(settings))
                    return try #require(owner.sessionId)
                }, send: { try await client.request($0) }, authorize: { _, _, _ in nil },
                bindingIsCurrent: { true }, changed: { _ in })
            do {
                if restoring {
                    // This is deliberately before helper startup.
                    await editor.openDraft(from: destination, expectedDocument: editor.portableDraft, replaceReviewed: false)
                    try #require(editor.hasPendingDuckDBDraft, Comment(rawValue: editor.error ?? "Missing draft"))
                    #expect(!editor.canPreview && !editor.canApply && editor.baseline == nil)
                } else if operation == "create" { editor.table = "fresh" }
                try await client.start()
                await editor.load()
                _ = try #require(editor.baseline, Comment(rawValue: editor.error ?? "No baseline"))
                if restoring {
                    #expect(editor.preview == nil && !editor.canApply)
                    if operation == "conversion" {
                        try #require(editor.needsDuckDBDraftReview && editor.draft.authoringVersion == 4 && !editor.canPreview)
                        editor.reviewDuckDBDraft()
                    }
                    #expect(editor.draft == intent)
                } else {
                    editor.draft = intent
                    try #require(editor.canSaveDraft)
                    await editor.saveDraft(to: destination, expectedDocument: editor.portableDraft, expectedVersion: nil)
                    _ = try #require(editor.draftFileVersion, Comment(rawValue: editor.error ?? "Save failed"))
                }
                try #require(editor.canPreview)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing new preview"))
                if restoring {
                    let sql = directory.appendingPathComponent("review.sql")
                    await editor.exportSQL(to: sql, expectedPlan: plan, expectedVersion: nil)
                    try #require(editor.error == nil, Comment(rawValue: editor.error ?? "No reviewed SQL"))
                    let text = try String(contentsOf: sql, encoding: .utf8)
                    #expect(text.hasSuffix("BEGIN TRANSACTION;\n" + plan.sql[0] + "\nCOMMIT;\n"))
                    #expect(!text.contains(database.path) && editor.preview == plan && editor.canApply)
                }
                if let firstPlan {
                    #expect(plan.id != firstPlan.id && plan.baselineId != firstPlan.baselineId && plan.target == firstPlan.target)
                } else { firstPlan = plan }
                try #require(await editor.close())
            } catch {
                _ = await client.shutdown()
                throw error
            }
            _ = await client.shutdown()
        }
    }

    @Test(arguments: ["file", "wal", "copy", "replaced", "scope", "shape", "edited-intent", "duplicated-key", "grant", "changed-before-load"])
    func rejectsDriftAndDoesNotDispatch(_ scenario: String) async throws {
        let fixture = try fixture("column-append")
        let directory = try directory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("source.duckdb")
        let destination = directory.appendingPathComponent("intent.dbeerstructure")
        try Data("selected file".utf8).write(to: database)
        let backend = DuckDBDraftBackend(profile: profile(database), scope: .columnAppend, baseline: fixture.baseline)
        let source = backend.editor()
        await source.load()
        source.draft = DuckDBColumnAppendAdmission.draft(name: "strict_identity", type: .init(kind: "blob"))
        try #require(source.canSaveDraft)
        await source.saveDraft(to: destination, expectedDocument: source.portableDraft, expectedVersion: nil)
        let original = try String(contentsOf: destination, encoding: .utf8)
        var selected = database
        switch scenario {
        case "file": try Data("changed pages".utf8).write(to: database)
        case "wal": try Data("changes".utf8).write(to: URL(fileURLWithPath: database.path + ".wal"))
        case "copy":
            selected = directory.appendingPathComponent("copy.duckdb")
            try FileManager.default.copyItem(at: database, to: selected)
        case "replaced": try Data("selected file".utf8).write(to: database, options: .atomic)
        case "edited-intent":
            try original.replacingOccurrences(of: "strict_identity", with: "rewritten").write(to: destination, atomically: true, encoding: .utf8)
        case "duplicated-key":
            try original.replacingOccurrences(of: "\"engine\" : \"duckdb\"", with: "\"engine\":\"duckdb\",\"engine\":\"duckdb\"")
                .write(to: destination, atomically: true, encoding: .utf8)
        case "grant":
            try original.replacingOccurrences(of: "\"columns\" :", with: "\"allowDestructive\":true,\"columns\":")
                .write(to: destination, atomically: true, encoding: .utf8)
        default: break
        }
        let receiver = DuckDBDraftBackend(profile: profile(selected), scope: scenario == "scope" ? .columnRename : .columnAppend,
                                          baseline: fixture.baseline)
        let model = receiver.editor()
        let previous = model.portableDraft
        await model.openDraft(from: destination, expectedDocument: previous, replaceReviewed: false)
        if scenario == "shape" || scenario == "changed-before-load" {
            try #require(model.hasPendingDuckDBDraft && receiver.calls.isEmpty)
            if scenario == "shape" { receiver.baseline.columns[1].name = "other" }
            else { try Data(original.utf8).write(to: destination, options: .atomic) }
            await model.load()
            #expect(model.hasPendingDuckDBDraft && model.baseline == nil)
        } else {
            #expect(model.portableDraft == previous && !model.hasPendingDuckDBDraft && model.draftFileURL == nil)
        }
        #expect(model.error != nil && !model.canApply && !model.canPreview)
        #expect(receiver.calls == (scenario == "shape" ? ["connect", "structure.load"] : []))
    }
}
