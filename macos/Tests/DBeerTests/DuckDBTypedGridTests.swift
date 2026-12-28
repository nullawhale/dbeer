import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTypedGridTests {
    @Test func sharedTypedRequestRequiresTheNegotiatedCapabilityAndCanonicalValues() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let preview: BackendCommand
        }
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-typed-rows-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let request = try #require(fixture.preview.changes)
        #expect(fixture.version == 1 && fixture.capability == DuckDBReviewedWriteAdmission.typedRowsCapability)
        #expect(!DuckDBReviewedWriteAdmission.admits(request))
        #expect(DuckDBReviewedWriteAdmission.admits(request, supportsTypedRows: true))
        var wrong = request
        wrong.changes[0].values = [.init(column: "amount", value: .init(kind: "text", value: "0.1"))]
        #expect(!DuckDBReviewedWriteAdmission.admits(wrong, supportsTypedRows: true))
        wrong.changes[0].values = [.init(column: "id", value: .init(kind: "text", value: "99"))]
        #expect(!DuckDBReviewedWriteAdmission.admits(wrong, supportsTypedRows: true, keyColumns: [0]))
    }

    @Test func editorPreservesEmptyTextEmptyBinaryAndFixedScaleWithoutRounding() {
        func normalize(_ value: ChangeValue, _ type: String, nullable: Bool = true) -> ChangeValue? {
            DuckDBReviewedWriteAdmission.editorValue(value,
                column: .init(index: 0, name: "value", engine: .duckdb, nativeType: type), nullable: nullable)
        }
        let empty = ChangeValue(kind: "text", value: "")
        let nul = ChangeValue(kind: "text", value: "A\0é")
        let zeroBytes = ChangeValue(kind: "binary", value: "")
        #expect(normalize(empty, "VARCHAR") == empty && normalize(nul, "VARCHAR") == nul)
        #expect(normalize(zeroBytes, "BLOB") == zeroBytes && normalize(empty, "BLOB") == nil)
        #expect(normalize(.null, "VARCHAR") == .null && normalize(.null, "VARCHAR", nullable: false) == nil)
        #expect(normalize(.init(kind: "text", value: "2147483648"), "INTEGER") == nil)
        #expect(normalize(.init(kind: "text", value: "TRUE"), "BOOLEAN") == nil)
        #expect(normalize(.init(kind: "binary", value: "AB=="), "BLOB") == nil)
        #expect(normalize(.init(kind: "text", value: "+000.12"), "DECIMAL(4,3)")?.value == "0.120")
        #expect(normalize(.init(kind: "text", value: "-0.0"), "DECIMAL(4,3)")?.value == "0.000")
        #expect(normalize(.init(kind: "text", value: "10.12"), "DECIMAL(4,3)") == nil)
        #expect(normalize(.init(kind: "text", value: "0.1234"), "DECIMAL(4,3)") == nil)
    }

    @Test func requiredBigIntPayloadNeedsTheTypedOwnerEvenWithTheLegacyColumnTypes() {
        let reference = TableReference(schema: "main", name: "required_values", kind: "table")
        let columns = ["payload", "id"].enumerated().map {
            ResultColumn(index: $0.offset, name: $0.element, engine: .duckdb, nativeType: "BIGINT")
        }
        let source = SQLResultSource(schema: "main", table: "required_values", columns: [
            .init(name: "payload", nativeType: "BIGINT", tableIndex: 0, primaryKey: 0, editable: true, generated: false),
            .init(name: "id", nativeType: "BIGINT", tableIndex: 1, primaryKey: 1, editable: false, generated: false),
        ], sourceServerIdentity: String(repeating: "a", count: 64))
        let metadata = [
            ["name": "payload", "nativeType": "BIGINT", "primaryKey": "0", "editable": "true", "nullable": "false", "generated": ""],
            ["name": "id", "nativeType": "BIGINT", "primaryKey": "1", "editable": "false", "nullable": "false", "generated": ""],
        ]
        let values = ["7", "1"].map { NativeValue(kind: "integer", value: $0, engine: "duckdb", nativeType: "BIGINT") }
        let result = BackendMessage(type: "query.result", requestId: "browse", sessionId: "owner",
            columns: columns, rows: [["7", "1"]], nativeValues: [values], source: source)
        #expect(!GridDraft(reference: reference, result: result, metadata: metadata).canEdit)
        let typed = GridDraft(reference: reference, result: result, metadata: metadata, supportsDuckDBTypedRows: true)
        #expect(typed.canEdit && typed.duckDBRequiresTypedRows)
        typed.set(.null, row: 0, column: 0)
        #expect(typed.pendingCount == 0 && typed.error != nil)
        typed.set(.init(kind: "text", value: "8"), row: 0, column: 0)
        #expect(typed.pendingCount == 1 && typed.value(row: 0, column: 0)?.value == "8")
    }

    @Test func compositeSourceUsesOrderedImmutableKeyComponentsAndByteExactDuplicates() throws {
        let reference = TableReference(schema: "main", name: "composite_rows", kind: "table")
        let columns = zip(["code", "qty", "shard"], ["VARCHAR", "INTEGER", "INTEGER"]).enumerated().map {
            ResultColumn(index: $0.offset, name: $0.element.0, engine: .duckdb, nativeType: $0.element.1)
        }
        let positions = [2, 0, 1]
        let source = SQLResultSource(schema: reference.schema, table: reference.name, columns: columns.map { column in
            let position = positions[column.index]
            return .init(name: column.name, nativeType: column.nativeType, tableIndex: column.index, primaryKey: position,
                editable: position == 0, generated: false)
        }, sourceServerIdentity: String(repeating: "a", count: 64))
        let metadata = source.columns.map { column in
            ["name": column.name, "nativeType": column.nativeType, "primaryKey": String(column.primaryKey),
                "editable": String(column.editable), "nullable": String(column.editable), "generated": ""]
        }
        let composed = "é\0", decomposed = "e\u{301}\0"
        let result = BackendMessage(type: "query.result", requestId: "browse", sessionId: "owner",
            columns: columns, rows: [[composed, "11", "1"]], nativeValues: [[
                .init(kind: "text", value: composed, engine: "duckdb", nativeType: "VARCHAR"),
                .init(kind: "integer", value: "11", engine: "duckdb", nativeType: "INTEGER"),
                .init(kind: "integer", value: "1", engine: "duckdb", nativeType: "INTEGER"),
            ]], source: source)
        var invalidSource = source
        invalidSource.columns[0].primaryKey = 1
        #expect(!invalidSource.valid(for: columns))
        invalidSource.columns[0].primaryKey = 3
        #expect(!invalidSource.valid(for: columns))
        #expect(!GridDraft(reference: reference, result: result, metadata: metadata).canEdit)
        let grid = GridDraft(reference: reference, result: result, metadata: metadata, supportsDuckDBTypedRows: true)
        grid.supportsDuckDBReviewedRows = true
        #expect(grid.canEdit && grid.duckDBKeyColumns == [2, 0] && grid.editableColumns == IndexSet(integer: 1))
        grid.set(text("wrong"), row: 0, column: 0)
        grid.set(text("9"), row: 0, column: 2)
        #expect(grid.pendingCount == 0)
        #expect(!grid.insertDuckDBRow(values: [text(composed), text("9"), text("1")]))
        #expect(!grid.insertDuckDBRow(values: [text(decomposed), text("9"), .null]))
        try #require(grid.insertDuckDBRow(values: [text(decomposed), text("9"), text("1")]))
        try #require(grid.insertDuckDBRow(values: [text(composed), .null, text("2")]))
        grid.set(text("30"), row: 0, column: 1)
        let request = grid.request()
        #expect(DuckDBReviewedWriteAdmission.admits(request, supportsTypedRows: true, keyColumns: grid.duckDBKeyColumns))
        var substituted = request
        substituted.changes[0].values = [.init(column: "shard", value: text("3"))]
        #expect(!DuckDBReviewedWriteAdmission.admits(substituted, supportsTypedRows: true, keyColumns: grid.duckDBKeyColumns))
        substituted = request
        substituted.changes[1].values?[0].value = text(composed)
        #expect(!DuckDBReviewedWriteAdmission.admits(substituted, supportsTypedRows: true, keyColumns: grid.duckDBKeyColumns))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_COMPOSITE_GRID"] == "1"))
    func reviewedWorkspaceUsesCompositeAndKeyOnlyScalarTables() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_COMPOSITE_GRID_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-typed-grid/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed keys.duckdb")
        try FileManager.default.copyItem(at: fixture, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB reviewed key fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            func open(_ name: String) async throws -> SQLDocument {
                try #require(await workspace.openData(.init(profileID: profile.id, name: name, kind: .object,
                    schema: "main", object: name, objectKind: "table")))
            }
            let composite = try await open("composite_rows")
            try await verifyCompositeEdits(workspace, document: composite)
            let keyOnly = try await open("key_only")
            try await verifyKeyOnlyEdits(workspace, document: keyOnly)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_GRID"] == "1"))
    func createdTableSupportsReviewedMixedRowsThroughNormalWorkspace() async throws {
        let executable = URL(fileURLWithPath: try #require(ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-typed-grid/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("typed grid.duckdb")
        let clean = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let creator = BackendClient(executableURL: executable)
        do {
            try await creator.start()
            let result = try await creator.request(.duckDBCreate(clean))
            #expect(result.type == "duckdb.create.result")
        } catch {
            _ = await creator.shutdown()
            throw error
        }
        _ = await creator.shutdown()
        var settings = clean
        settings.policy = .init(environment: .development)
        settings.duckdb?.reviewedWrites = true
        let profile = SavedConnection(name: "DuckDB typed grid fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.schema == "main" })
            try await createTypedTable(workspace, schema: schema)
            let node = CatalogNode(profileID: profile.id, name: "typed_rows", kind: .object, schema: "main",
                object: "typed_rows", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            try await verifyTypedEdits(workspace, document: document)
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func createTypedTable(_ workspace: ApplicationWorkspace, schema: CatalogNode) async throws {
        await workspace.openTableStructure(schema, create: true)
        let editor = try #require(workspace.structureEditor)
        editor.table = "typed_rows"
        await editor.load()
        var draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "qty")
        draft.columns[1].type = .init(kind: "integer")
        draft.columns.append(contentsOf: [
            .init(name: "flag", type: .init(kind: "boolean"), nullable: true, default: .init(kind: "none")),
            .init(name: "note", type: .init(kind: "text"), nullable: true, default: .init(kind: "none")),
            .init(name: "bytes", type: .init(kind: "blob"), nullable: true, default: .init(kind: "none")),
            .init(name: "amount", type: .init(kind: "numeric", precision: 38, scale: 38), nullable: true, default: .init(kind: "none")),
        ])
        editor.draft = draft
        await editor.preparePreview()
        await editor.apply()
        try #require(editor.outcome?.state == "applied", Comment(rawValue: editor.error ?? "Typed CREATE failed"))
        await workspace.closeTableStructure()
    }

    private func verifyTypedEdits(_ workspace: ApplicationWorkspace, document: SQLDocument) async throws {
        let runtime = try #require(document.runtime)
        try #require(runtime.supportsDuckDBReviewedTypedRows)
        let grid = try #require(document.grid, Comment(rawValue: document.localError ?? "No typed data grid"))
        try #require(grid.canEdit && grid.duckDBRequiresTypedRows && grid.rows.isEmpty,
            Comment(rawValue: grid.readOnlyReason ?? "Expected an empty editable table"))
        let exact = "0.12345678901234567890123456789012345678"
        let emptyBytes = ChangeValue(kind: "binary", value: "")
        try #require(grid.insertDuckDBRow(values: [text("1"), text(String(Int32.min)), text("true"), text(""), emptyBytes, text(exact)]))
        try #require(grid.insertDuckDBRow(values: [text("2"), .null, .null, .null, .null, .null]))
        await workspace.previewGrid(document)
        try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "No typed INSERT preview"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "No typed INSERT receipt"))
        let seeded = try #require(document.grid)
        #expect(seeded.rows.map(\.original) == [
            [text("1"), text(String(Int32.min)), text("true"), text(""), emptyBytes, text(exact)],
            [text("2"), .null, .null, .null, .null, .null],
        ])
        let nulText = "Cafe\u{301}\0"
        seeded.set(text("999"), row: 0, column: 0)
        seeded.set(text(String(Int32.max)), row: 0, column: 1)
        seeded.set(text("false"), row: 0, column: 2)
        seeded.set(text(nulText), row: 0, column: 3)
        seeded.set(.init(kind: "binary", value: "AP8="), row: 0, column: 4)
        seeded.set(text("0.12"), row: 0, column: 5)
        seeded.selectedRows = IndexSet(integer: 1)
        seeded.deleteSelected()
        try #require(seeded.insertDuckDBRow(values: [text(String(Int64.max)), .null, .null, text("NULL"), emptyBytes, .null]))
        let request = seeded.request()
        #expect(request.changes.map(\.kind) == ["update", "delete", "insert"])
        let update = try #require(request.changes.first)
        #expect(update.values?.map(\.column) == ["qty", "flag", "note", "bytes", "amount"])
        await workspace.previewGrid(document)
        try #require(seeded.preview != nil, Comment(rawValue: seeded.error ?? "No mixed typed preview"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: seeded.error ?? "No mixed typed receipt"))
        let refreshed = try #require(document.grid)
        #expect(refreshed.rows.map(\.original) == [
            [text("1"), text(String(Int32.max)), text("false"), text(nulText), .init(kind: "binary", value: "AP8="),
                text("0.12" + String(repeating: "0", count: 36))],
            [text(String(Int64.max)), .null, .null, text("NULL"), emptyBytes, .null],
        ])
        #expect(refreshed.pendingCount == 0 && refreshed.canEdit)
    }

    private func verifyCompositeEdits(_ workspace: ApplicationWorkspace, document: SQLDocument) async throws {
        let grid = try #require(document.grid)
        try #require(grid.canEdit && grid.duckDBKeyColumns == [2, 0],
            Comment(rawValue: grid.readOnlyReason ?? "Expected an editable native composite key"))
        try #require(grid.rows.map(\.original) == [
            [text("same"), text("11"), text("1")], [text("same"), text("22"), text("2")],
        ])
        grid.set(text("33"), row: 0, column: 1)
        grid.selectedRows = IndexSet(integer: 1)
        grid.deleteSelected()
        let exact = text("same\0suffix")
        try #require(grid.insertDuckDBRow(values: [exact, .null, text("3")]))
        await workspace.previewGrid(document)
        try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "Missing composite review"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "Missing composite receipt"))
        #expect(document.grid?.rows.map(\.original) == [[text("same"), text("33"), text("1")], [exact, .null, text("3")]])
    }

    private func verifyKeyOnlyEdits(_ workspace: ApplicationWorkspace, document: SQLDocument) async throws {
        let grid = try #require(document.grid)
        try #require(grid.canEdit && grid.supportsRowInsertionAndDeletion && grid.duckDBKeyColumns == [0] && grid.editableColumns.isEmpty,
            Comment(rawValue: grid.readOnlyReason ?? "Expected insert/delete for the native BLOB key"))
        try #require(grid.rows.map(\.original) == [[.init(kind: "binary", value: "AQ==")]])
        let empty = ChangeValue(kind: "binary", value: "")
        try #require(grid.insertDuckDBRow(values: [empty]))
        grid.selectedRows = IndexSet(integer: 0)
        grid.deleteSelected()
        await workspace.previewGrid(document)
        try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "Missing BLOB key review"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "Missing BLOB key receipt"))
        #expect(document.grid?.rows.map(\.original) == [[empty]])
    }

    private func text(_ value: String) -> ChangeValue { .init(kind: "text", value: value) }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
