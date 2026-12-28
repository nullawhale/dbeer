import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReconstructionTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let connection: BackendCommand
        let load: BackendCommand
        let preview: BackendCommand
        let baseline: StructureBaseline
        let plan: StructurePlan
        let outcome: StructureOutcome
        let unknown: StructureOutcome
        let foreignKeyDrafts: [StructureDraft]
        let conversionDraft: StructureDraft
        let groupedColumnDraft: StructureDraft
        let keyChanges: [StructureDraft]
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func projectedViewsKeepColumnIdentityAndRejectAlteredReceipts() throws {
        struct ViewFixture: Decodable {
            let version: Int
            let capability: String
            let baseline: StructureBaseline
            let load: BackendCommand
            let draft: StructureDraft
        }
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reconstruction-views-v1.json")
        let fixture = try JSONDecoder().decode(ViewFixture.self, from: Data(contentsOf: url))
        let base = fixture.baseline
        #expect(fixture.version == 1 && fixture.capability == DuckDBReconstructionAdmission.viewsCapability)
        var request = try #require(fixture.load.structure)
        #expect(request.observeDuckDBViews == true && request.valid(for: "structure.load"))
        request.observeDuckDBARTContent = true
        #expect(!request.valid(for: "structure.load"))
        request.observeDuckDBARTContent = nil
        request.observeDuckDBViews = false
        #expect(!request.valid(for: "structure.load"))
        #expect(base.valid && DuckDBStructureScope.reconstruction.admitsLoad(base))
        let view = try #require(base.duckDBViews?.first)
        let order = DuckDBReconstructionAdmission.orderedColumns(base, draft: fixture.draft)
        let sources = order.map { Optional($0.name) }
        #expect(DuckDBReconstructionAdmission.preservesViews(base, columns: order, sources: sources))
        var changed = sources
        changed[try #require(order.firstIndex(where: { $0.name == "bucket" }))] = nil
        #expect(!DuckDBReconstructionAdmission.preservesViews(base, columns: order, sources: changed))
        for columns in [[], ["id", "id"], ["ID"], ["id", "missing"], ["upper(id)"]] {
            var broken = base
            broken.duckDBViews = [.init(name: view.name, table: view.table, columns: columns, definitionDigest: view.definitionDigest)]
            #expect(!broken.valid && !DuckDBStructureScope.reconstruction.admitsLoad(broken))
        }
        let priorURL = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let prior = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: priorURL))
        var updated = try #require(prior.outcome.observed)
        let scope = DuckDBStructureScope.reconstruction
        #expect(!scope.observes(updated, target: base.target, draft: fixture.draft, original: base))
        updated.duckDBViews = base.duckDBViews
        #expect(scope.observes(updated, target: base.target, draft: fixture.draft, original: base))
        updated.duckDBViews = [.init(name: view.name, table: view.table, columns: view.columns, definitionDigest: String(repeating: "b", count: 64))]
        #expect(!scope.observes(updated, target: base.target, draft: fixture.draft, original: base))
    }

    @Test func checksAreBoundToTheDeclaredReconstructionAndExactColumnNames() throws {
        struct ValidationFixture: Decodable {
            let version: Int
            let capability: String
            let baseline: StructureBaseline
            let preview: BackendCommand
            let checks: [StructureValidationCheck]
        }
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reconstruction-checks-v1.json")
        let fixture = try JSONDecoder().decode(ValidationFixture.self, from: Data(contentsOf: url))
        #expect(fixture.version == 1 && fixture.capability == DuckDBReconstructionAdmission.checksCapability)
        var request = try #require(fixture.preview.structure)
        let draft = try #require(request.draft)
        #expect(request.valid(for: "structure.preview") && request.duckDBReconstructionChecks == true)
        #expect(DuckDBReconstructionAdmission.checks(fixture.baseline, draft) == fixture.checks)
        request.duckDBReconstructionChecks = false
        #expect(!request.valid(for: "structure.preview"))
        request.duckDBReconstructionChecks = true
        request.draft = DuckDBReconstructionAdmission.draft()
        #expect(!request.valid(for: "structure.preview"))
    }

    @Test func sharedRebuildRequiresExactSQLPhysicalOrderAndChangedLineage() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.reconstruction
        let baseline = fixture.baseline
        let plan = fixture.plan
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.version == 1 && fixture.capability == scope.capability)
        #expect(fixture.connection.connection?.sessionPurpose == scope.rawValue)
        #expect(fixture.connection.connection?.hasValidNativeFields == true)
        #expect(fixture.load.structure?.target == baseline.target)
        #expect(baseline.valid && observed.valid && fixture.outcome.valid && fixture.unknown.valid)
        #expect(fixture.unknown.observed == nil && fixture.unknown.steps.map(\.state) == ["unknown"])
        #expect(scope.admitsLoad(baseline) && !DuckDBStructureScope.columnRename.admitsLoad(baseline))
        #expect(scope.validDraft(DuckDBReconstructionAdmission.draft(), for: baseline))
        #expect(scope.matchesPlan(plan, draft, baseline))
        #expect(scope.observes(observed, target: plan.target, draft: draft, original: baseline))
        #expect(scope.observes(observed, target: plan.target, draft: draft))
        #expect(!scope.validDraft(DuckDBReconstructionAdmission.draft(columnOrder: baseline.columns.map(\.name)), for: baseline))
        #expect(!scope.validDraft(DuckDBReconstructionAdmission.draft(columnOrder: ["bucket", "ID", "label\"quoted"]), for: baseline))
        var wrong = draft
        wrong.allowDestructive = nil
        #expect(!scope.validDraft(wrong, for: baseline))
        var wrongSQL = plan
        wrongSQL.sql = plan.sql[0].components(separatedBy: "\n")
        #expect(!scope.matchesPlan(wrongSQL, draft, baseline))
        wrongSQL.sql = [plan.sql[0].replacingOccurrences(of: " RESTRICT", with: " CASCADE")]
        #expect(!scope.matchesPlan(wrongSQL, draft, baseline))
        var wrongObservation = observed
        wrongObservation.duckDBReconstructionTableIdentity = baseline.duckDBReconstructionTableIdentity
        #expect(wrongObservation.valid && !scope.observes(wrongObservation, target: plan.target, draft: draft, original: baseline))
        wrongObservation = observed
        wrongObservation.keys?[0].columns.reverse()
        #expect(wrongObservation.valid && !scope.observes(wrongObservation, target: plan.target, draft: draft, original: baseline))
        wrongObservation = observed
        wrongObservation.columns.reverse()
        #expect(!scope.observes(wrongObservation, target: plan.target, draft: draft, original: baseline))
    }

    @Test func foreignKeyChangesRequireTheExactOriginalMapping() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.reconstruction
        let admission = DuckDBReconstructionAdmission.self
        var baseline = fixture.baseline
        try #require(fixture.foreignKeyDrafts.count == 3)
        for draft in fixture.foreignKeyDrafts {
            try #require(scope.admitsLoad(baseline) && scope.validDraft(draft, for: baseline))
            let key = try #require(draft.keys?.first)
            if key.action == "drop" {
                #expect(draft == admission.removeForeignKeyDraft())
                baseline.keys?.removeLast()
            } else {
                #expect(draft == admission.foreignDraft(source: ["bucket", "id"], table: key.reference?.table ?? "",
                                                       target: ["grp", "id"], replacing: key.action == "replace"))
                baseline.keys = [try #require(baseline.keys?.first),
                    .init(kind: key.kind, name: key.name, columns: key.columns ?? [], reference: key.reference,
                          referenceColumns: key.referenceColumns, onUpdate: key.onUpdate, onDelete: key.onDelete, supported: false)]
                #expect(!scope.validDraft(admission.draft(), for: baseline))
            }
            #expect(!scope.validDraft(draft, for: baseline))
        }
        #expect(baseline.keys == fixture.baseline.keys)
    }

    @Test func orderedKeysAndGroupedColumnDraftsUseTheOriginalCatalogSpelling() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.reconstruction
        var baseline = fixture.baseline
        let draft = fixture.groupedColumnDraft
        #expect(scope.validDraft(draft, for: baseline))
        let projected = try #require(DuckDBReconstructionAdmission.columnProjection(baseline, draft))
        #expect(projected.keys.first?.columns == ["other\"bucket", "id"])
        #expect(projected.columns.map(\.name) == ["id", "other\"bucket", "extra", "amount"])
        for name in ["ID", "other\"BUCKET", "AMOUNT"] {
            var invalid = draft
            invalid.columns[0].name = name
            #expect(!scope.validDraft(invalid, for: baseline))
        }
        let changes: [StructureColumnChange] = [
            .init(name: "bucket", drop: true), .init(name: "id", nullable: true),
            .init(name: "unknown", renameTo: "known"), .init(name: "id", renameTo: "BUCKET"),
            .init(name: "id", default: .init(kind: "none")), .init(name: "label\"quoted", nullable: true)
        ]
        for change in changes {
            #expect(!scope.validDraft(DuckDBReconstructionAdmission.columnDraft(changes: [change]), for: baseline))
        }
        for edit in fixture.keyChanges {
            try #require(scope.validDraft(edit, for: baseline))
            let keys = try #require(DuckDBReconstructionAdmission.resultingKeys(baseline, edit))
            baseline.keys = keys
        }
        #expect(baseline.keys?.map(\.name) == ["PRIMARY", "FOREIGN", "UNIQUE"])
        #expect(baseline.keys?.last?.columns == ["label\"quoted", "bucket"])
        #expect(!scope.validDraft(draft, for: baseline))
    }

    @Test func numericConversionRequiresNonKeyNumericColumnAndExplicitReview() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.reconstruction
        var baseline = fixture.baseline
        baseline.columns.append(.init(name: "qty", nativeType: "INTEGER", nullable: true, canModify: false))
        let draft = fixture.conversionDraft
        #expect(scope.validDraft(draft, for: baseline))
        for kind in DuckDBReconstructionAdmission.numericTypes where DuckDBAppendColumnType.extendedKind(kind.rawValue) {
            let extended = DuckDBReconstructionAdmission.conversionDraft(name: "qty", type: kind.initialType)
            #expect(scope.validDraft(extended, for: baseline))
            #expect(DuckDBReconstructionAdmission.requiresExtendedConversion(extended, baseline: baseline))
            let checks = DuckDBReconstructionAdmission.checks(baseline, extended)
            #expect(checks.count == 1 && checks.first?.sql?.contains(" AS " + kind.label + ") AS INTEGER)") == true)
            var back = baseline
            back.columns[back.columns.count - 1].nativeType = kind.label
            #expect(scope.validDraft(draft, for: back))
            #expect(DuckDBReconstructionAdmission.requiresExtendedConversion(draft, baseline: back))
        }
        for name in ["bucket", "id", "label\"quoted", "missing"] {
            var wrong = draft
            wrong.changes?[0].name = name
            #expect(!scope.validDraft(wrong, for: baseline))
        }
        var injected = draft
        injected.changes?[0].usingExpression = "0"
        #expect(!scope.validDraft(injected, for: baseline))
        var unconfirmed = draft
        unconfirmed.allowDestructive = nil
        #expect(!scope.validDraft(unconfirmed, for: baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_RECONSTRUCTION"] == "1"))
    func catalogRebuildRequiresApprovalAndReopensGridInPhysicalOrder() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let withProjection = environment["DBEER_TEST_DUCKDB_RECONSTRUCTION_VIEWS"]
        let fixture = URL(fileURLWithPath: try #require(withProjection ?? environment["DBEER_TEST_DUCKDB_COMPOSITE_GRID_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-reconstruction/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed rebuild.duckdb")
        let reportURL = directory.appendingPathComponent("rebuild.dbeerstructurereport")
        try FileManager.default.copyItem(at: fixture, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB reconstruction fixture", settings: settings)
        var approve = false
        var confirmations: [OperationConfirmation] = []
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { confirmation in
                confirmations.append(confirmation)
                return approve
            }, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let node = CatalogNode(profileID: profile.id, name: "composite_rows", kind: .object, schema: "main",
                object: "composite_rows", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            let beforeGrid = try #require(document.grid)
            try #require(beforeGrid.duckDBKeyColumns == [2, 0])
            try #require(workspace.canReconstructDuckDBTable(node))
            await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing reconstruction baseline"))
            #expect(baseline.keys?.first?.columns == ["shard", "code"])
            if withProjection != nil {
                let view = try #require(baseline.duckDBViews?.first)
                #expect(view.name == "bucket_ids" && view.columns == ["code", "shard"])
            }
            editor.setDuckDBReconstruction(true)
            #expect(editor.canPreview && editor.draft.columnOrder == nil)
            editor.setDuckDBReconstructionColumnOrder(true)
            #expect(!editor.canPreview)
            editor.moveReconstructionColumn(at: 0, by: 1)
            let order = ["qty", "code", "shard"]
            try #require(editor.canPreview && editor.draft.columnOrder == order)
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing reconstruction preview"))
            #expect(plan.destructive == true && plan.sql.count == 1)
            #expect(DuckDBStructureScope.reconstruction.matchesPlan(plan, editor.draft, baseline))

            await editor.apply()
            #expect(editor.outcome == nil && editor.error == nil)
            #expect(confirmations.count == 1 && confirmations.first?.operations.first?.type == "structure.apply")
            #expect(confirmations.first?.assessment.operations.first?.kind == "destructive")
            #expect(confirmations.first?.generatedPreview?.contains(plan.sql[0]) == true)
            #expect(!beforeGrid.resultIsStale)

            approve = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing reconstruction acknowledgement"))
            let observed = try #require(outcome.observed, Comment(rawValue: outcome.refreshError ?? editor.error ?? "Missing reconstruction observation"))
            #expect(confirmations.count == 2)
            #expect(outcome.state == "applied" && outcome.steps.map(\.state) == ["applied"])
            #expect(observed.columns.map(\.name) == order && observed.keys == baseline.keys)
            #expect(observed.duckDBViews == baseline.duckDBViews)
            #expect(observed.duckDBReconstructionTableIdentity != baseline.duckDBReconstructionTableIdentity)
            #expect(beforeGrid.resultIsStale)
            await editor.checkExecutionStatus()
            #expect(editor.error == nil && editor.outcome == outcome)
            await workspace.closeTableStructure()

            await workspace.run(document)
            let refreshed = try #require(document.grid, Comment(rawValue: document.localError ?? "No refreshed grid"))
            #expect(refreshed.duckDBKeyColumns == [2, 1] && !refreshed.resultIsStale)
            let values = refreshed.rows.compactMap(\.original).map { $0.map(\.value) }
            #expect(values == [["11", "same", "1"], ["22", "same", "2"]])
            await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
            let conversion = try #require(workspace.structureEditor)
            let current = try #require(conversion.baseline)
            #expect(conversion.duckDBConversionColumns.map(\.name) == ["qty"])
            conversion.setDuckDBConversion(column: "qty", type: .init(kind: "numeric", precision: 12, scale: 3))
            try #require(conversion.canPreview)
            await conversion.preparePreview()
            let preview = try #require(conversion.preview, Comment(rawValue: conversion.error ?? "Missing conversion preview"))
            #expect(preview.risks.contains(DuckDBReconstructionAdmission.conversionRisk))
            #expect(preview.sql[0].contains(#"CAST("qty" AS DECIMAL(12,3))"#))
            var unsafe = preview
            unsafe.risks.removeLast()
            #expect(!DuckDBStructureScope.reconstruction.matchesPlan(unsafe, conversion.draft, current))
            try #require(conversion.canValidateData && preview.validationChecks.count == 1)
            let sql = try #require(preview.validationChecks[0].sql)
            #expect(sql.contains("TRY_CAST(TRY_CAST("))
            unsafe = preview
            unsafe.validationChecks[0].sql = "SELECT 0"
            #expect(!DuckDBStructureScope.reconstruction.matchesPlan(unsafe, conversion.draft, current))
            approve = false
            let before = confirmations.count
            await conversion.validateData()
            #expect(confirmations.count == before + 1 && confirmations.last?.generatedPreview?.contains(sql) == true)
            #expect(conversion.validation == nil && conversion.outcome == nil && conversion.canApply)
            approve = true
            await conversion.validateData()
            let checked = try #require(conversion.validation, Comment(rawValue: conversion.error ?? "Missing data checks"))
            #expect(checked.state == "completed" && checked.digest == preview.digest)
            #expect(checked.checks.first?.state == "passed" && checked.checks.first?.invalidRows == "0")
            #expect(conversion.preview == preview && conversion.outcome == nil && conversion.canApply)
            let beforeApply = confirmations.count
            await conversion.apply()
            #expect(confirmations.count == beforeApply + 1)
            let receipt = try #require(conversion.outcome, Comment(rawValue: conversion.error ?? "Missing conversion receipt"))
            #expect(receipt.state == "applied" && receipt.observed?.columns.first?.nativeType == "DECIMAL(12,3)")
            #expect(receipt.observed?.duckDBViews == current.duckDBViews)
            await conversion.checkExecutionStatus()
            #expect(conversion.outcome == receipt && conversion.error == nil && conversion.validation == checked)
            if withProjection != nil {
                let report = try #require(conversion.outcomeReview?.duckDBEvidence)
                try #require(report.comparison.needsViews && report.comparison.planned?.duckDBViews == current.duckDBViews)
                await conversion.saveDuckDBReport(to: reportURL, expected: report, version: nil)
                try #require(conversion.error == nil)
            }
            await workspace.closeTableStructure()
            await workspace.run(document)
            let converted = try #require(document.grid)
            #expect(converted.rows.compactMap(\.original).map { $0.first?.value } == ["11.000", "22.000"])
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        if withProjection != nil {
            try await inspectProjectionReport(reportURL, profile: profile, executable: executable)
        }
    }

    private func inspectProjectionReport(_ url: URL, profile: SavedConnection, executable: URL) async throws {
        let client = BackendClient(executableURL: executable)
        var commands: [String] = []
        let editor = TableStructureEditorModel(profile: profile, schema: "main", table: "composite_rows", create: false,
            duckDBScope: .reconstruction, connect: {
                commands.append("connect")
                var connection = profile.settings(password: "")
                connection.sessionPurpose = DuckDBStructureScope.reconstruction.rawValue
                let response = try await client.request(.connect(connection))
                return try #require(response.sessionId)
            }, send: { command in
                commands.append(command.type)
                return try await client.request(command)
            }, authorize: { _, _, _ in nil }, bindingIsCurrent: { true }, changed: { _ in })
        await editor.openDuckDBReport(from: url)
        let report = try #require(editor.duckDBReports.first, Comment(rawValue: editor.error ?? "Missing reconstruction report"))
        try #require(commands.isEmpty && editor.baseline == nil && editor.preview == nil && !editor.canApply)
        do {
            try await client.start()
            await editor.inspectDuckDB(report)
            let result = try #require(editor.duckDBInspection, Comment(rawValue: editor.error ?? "Missing projection inventory"))
            #expect(commands == ["connect", "structure.migration.reconcile"] && result.request.includeViews == true)
            #expect(result.objects.first?.definition?.duckDBViews == report.comparison.planned?.duckDBViews)
            #expect(report.comparison.planned?.matches(result.objects.first?.definition) == true)
            #expect(editor.duckDBReports == [report] && editor.outcome == nil && editor.preview == nil)
            try #require(await editor.close())
        } catch {
            _ = await client.shutdown()
            throw error
        }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"] != nil))
    func reviewedKeyEditsKeepOtherConstraintsAndRecheckAllRows() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"]))
        let directory = repository.appendingPathComponent("build/duckdb-reconstruction/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("multiple keys.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Reviewed keys", settings: settings)
        var confirmations = 0
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { _ in confirmations += 1; return true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let node = CatalogNode(profileID: profile.id, name: "items", kind: .object, schema: "main",
                                   object: "items", objectKind: "table")
            for operation in ["add", "replace", "drop", "foreign", "reorder"] {
                await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
                let current = workspace.structureEditor
                let editor = try #require(current)
                let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing baseline"))
                let original = try #require(baseline.keys)
                switch operation {
                case "add":
                    #expect(original.map(\.name) == ["PRIMARY", "FOREIGN", "UNIQUE", "FOREIGN 2"])
                    editor.setDuckDBNewKey("unique")
                    editor.draft.keys?[0].columns = ["code", "id"]
                    #expect(!editor.canPreview)
                    editor.draft.keys?[0].columns = ["group_id", "parent_id"]
                case "replace":
                    editor.setDuckDBKeyChange(name: "UNIQUE 2", action: "replace")
                    #expect(!editor.canPreview)
                    editor.draft.keys?[0].columns = ["group_id"]
                case "drop":
                    editor.setDuckDBKeyChange(name: "FOREIGN 2", action: "drop")
                case "foreign":
                    editor.setDuckDBNewKey("foreign")
                    editor.draft.keys?[0].columns = ["group_id", "code"]
                    editor.draft.keys?[0].reference?.table = "other"
                    editor.draft.keys?[0].referenceColumns = ["group_id", "label"]
                default:
                    editor.setDuckDBReconstruction(true)
                    editor.setDuckDBReconstructionColumnOrder(true)
                    editor.moveReconstructionColumn(at: 0, by: 1)
                }
                try #require(editor.canPreview)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No key preview"))
                #expect(plan.destructive == true && plan.sql.count == 1)
                #expect(plan.sql[0].contains(#"FOREIGN KEY ("parent_id") REFERENCES "parent" ("id")"#))
                #expect(plan.sql[0].contains(#"UNIQUE ("code", "id")"#))
                var forged = plan
                forged.sql[0] = forged.sql[0].replacingOccurrences(of: #"UNIQUE ("code", "id")"#, with: #"UNIQUE ("id", "code")"#)
                let scope = DuckDBStructureScope.reconstruction
                #expect(!scope.matchesPlan(forged, editor.draft, baseline))
                await editor.apply()
                let result = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing receipt"))
                let after = try #require(result.observed, Comment(rawValue: result.refreshError ?? "No refreshed keys"))
                #expect(result.state == "applied")
                #expect(after.keys?.prefix(3).elementsEqual(original.prefix(3)) == true)
                var changed = after
                changed.keys?[2].columns.reverse()
                #expect(!scope.observes(changed, target: baseline.target, draft: editor.draft, original: baseline))
                await editor.checkExecutionStatus()
                #expect(editor.outcome == result)
                await workspace.closeTableStructure()
            }
            for append in [true, false] {
                await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
                let current = workspace.structureEditor
                let editor = try #require(current)
                let baseline = try #require(editor.baseline)
                editor.beginDuckDBColumnEdits()
                #expect(!editor.canPreview)
                editor.editDuckDBColumn("id") { $0.drop = true }
                #expect(!editor.canPreview)
                editor.editDuckDBColumn("id") { $0.drop = false }
                if append {
                    for name in ["qty", "obsolete"] {
                        editor.appendDuckDBRebuildColumn()
                        editor.editDuckDBRebuildColumn(at: editor.draft.columns.count - 1) { $0.name = name }
                    }
                } else {
                    editor.editDuckDBColumn("group_id") { $0.renameTo = "group" }
                    editor.editDuckDBColumn("id") { $0.renameTo = "item" }
                    editor.editDuckDBColumn("obsolete") { $0.drop = true }
                    editor.editDuckDBColumn("qty") { $0.type = .init(kind: "bigint") }
                }
                try #require(editor.canPreview)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing column preview"))
                let scope = DuckDBStructureScope.reconstruction
                var forged = plan
                forged.risks.removeLast()
                #expect(!scope.matchesPlan(forged, editor.draft, baseline))
                if !append {
                    #expect(plan.sql[0].contains(#"FOREIGN KEY ("group", "code") REFERENCES "other" ("group_id", "label")"#))
                    #expect(plan.risks.contains(DuckDBReconstructionAdmission.dropColumnRisk))
                    forged = plan
                    forged.sql[0] = forged.sql[0].replacingOccurrences(of: #"CAST("qty" AS BIGINT)"#, with: "NULL")
                    #expect(!scope.matchesPlan(forged, editor.draft, baseline))
                }
                await editor.apply()
                let receipt = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing column receipt"))
                #expect(receipt.state == "applied")
                let after = try #require(receipt.observed)
                #expect(scope.observes(after, target: baseline.target, draft: editor.draft, original: baseline))
                if !append {
                    #expect(after.columns.last?.nativeType == "BIGINT")
                    #expect(after.keys?.first?.columns == ["item"])
                    #expect(after.keys?.last?.referenceColumns == ["group_id", "label"])
                }
                await workspace.closeTableStructure()
            }
            for drop in [true, false] {
                await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
                let current = workspace.structureEditor
                let editor = try #require(current)
                let baseline = try #require(editor.baseline)
                if drop {
                    editor.setDuckDBKeyChange(name: "PRIMARY", action: "drop")
                } else {
                    #expect(baseline.limitations == [DuckDBReconstructionAdmission.keylessLimitation])
                    #expect(baseline.keys?.first?.kind == "foreign")
                    editor.setDuckDBNewKey("primary")
                    editor.draft.keys?[0].columns = ["group"]
                    #expect(!editor.canPreview)
                    editor.draft.keys?[0].columns = ["item"]
                }
                try #require(editor.canPreview)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing primary key preview"))
                #expect(plan.sql[0].contains("PRIMARY KEY") == !drop)
                #expect(plan.risks.contains(DuckDBReconstructionAdmission.keyRemovalRisk) == drop)
                await editor.apply()
                let receipt = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing primary key receipt"))
                #expect(receipt.state == "applied")
                let after = try #require(receipt.observed)
                #expect(after.columns == baseline.columns)
                #expect(after.keys?.filter { $0.kind != "primary" } == baseline.keys?.filter { $0.kind != "primary" })
                #expect((after.keys?.first?.kind == "primary") == !drop)
                await workspace.closeTableStructure()
            }
            #expect(confirmations == 9)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
