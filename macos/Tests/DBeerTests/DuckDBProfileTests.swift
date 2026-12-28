import Foundation
import Testing
@testable import DBeer

/// Local fixtures, private model stores and the regular helper. No app or window activation.
@MainActor
struct DuckDBProfileTests {
    private func settings(_ path: String = "/fixture/private/local.duckdb") -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
              engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
    }

    @Test func existingFileDraftForcesReadOnlyAndKeepsSeparateWireFields() throws {
        var draft = ConnectionDraft(connection: nil)
        draft.selectEngine(.sqlite)
        draft.sqlitePath = "/fixture/private/older.sqlite"
        draft.selectEngine(.duckdb)
        #expect(draft.settings == nil)
        draft.duckdbPath = "/fixture/private/local.duckdb"
        draft.policy.readOnly = false
        let connection = try #require(draft.settings)
        #expect(connection == settings() && connection.hasValidNativeFields)
        let wire = try JSONEncoder().encode(BackendCommand.connect(connection))
        let envelope = try #require(JSONSerialization.jsonObject(with: wire) as? [String: Any])
        let payload = try #require(envelope["connection"] as? [String: Any])
        #expect(payload["duckdb"] as? [String: String] == ["path": "/fixture/private/local.duckdb"])
        #expect(payload["sqlite"] == nil && payload["ssh"] == nil)
        #expect((payload["policy"] as? [String: Any])?["readOnly"] as? Bool == true)
        #expect(try JSONDecoder().decode(BackendCommand.self, from: wire).connection == connection)
        let profile = SavedConnection(name: "Local research", settings: connection)
        let persisted = try JSONEncoder().encode(SavedConnectionLibrary(connections: [profile]))
        #expect(try JSONDecoder().decode(SavedConnectionLibrary.self, from: persisted).connections == [profile])
        #expect(profile.endpointDescription == "/fixture/private/local.duckdb")
        #expect(SQLHistoryProfile(profile).endpointDescription == profile.endpointDescription)
        #expect(!profile.matches(settings("/fixture/private/other.duckdb")))

        var rejected = connection
        rejected.policy.readOnly = false
        #expect(!rejected.hasValidNativeFields)
        rejected = connection
        rejected.sqlite = .init(path: "/fixture/private/older.sqlite")
        #expect(!rejected.hasValidNativeFields)
        rejected = connection
        rejected.host = "fixture.invalid"
        #expect(!rejected.hasValidNativeFields)
        rejected = connection
        rejected.sessionPurpose = "structure"
        #expect(!rejected.hasValidNativeFields)
        for invalid in ["", "relative.duckdb", "//server/db", "file:/fixture/local.duckdb", "/fixture/bad\0file"] {
            #expect(!settings(invalid).hasValidNativeFields)
        }
    }

    @Test func portableFilenameIsAReSelectionHintWithoutAbsolutePathOrWriteAuthority() throws {
        let saved = SavedConnection(name: "Local research", settings: settings())
        let exported = try ProfileTransfer.encode([saved])
        let text = String(decoding: exported, as: UTF8.self)
        #expect(text.contains("\"duckdbFileName\"") && text.contains("local.duckdb"))
        #expect(!text.contains("/fixture/private/") && !text.contains("password") && !text.contains("sqliteFileName"))
        let preview = try #require(ProfileTransfer.preview(exported).first)
        #expect(preview.profile.id != saved.id)
        #expect(preview.profile.engine == .duckdb && preview.profile.policy.readOnly)
        #expect(preview.localDatabaseFileNameHint == "local.duckdb")
        #expect(preview.requiresLocalDatabaseSelection && preview.profile.duckdb?.path == "")
        #expect(!preview.profile.settings(password: "").hasValidNativeFields)
        let forged = text.replacingOccurrences(of: "local.duckdb", with: "/fixture/private/local.duckdb")
        #expect(throws: ProfileTransferError.self) { try ProfileTransfer.preview(Data(forged.utf8)) }
    }

    @Test func reviewedWritesRequirePairedProfileFieldsAndDoNotTransfer() throws {
        var draft = ConnectionDraft(connection: nil)
        draft.selectEngine(.duckdb)
        draft.duckdbPath = "/fixture/private/local.duckdb"
        draft.duckDBReviewedWrites = true
        let connection = try #require(draft.settings)
        #expect(connection.hasValidNativeFields && !connection.policy.readOnly)
        let wire = try JSONEncoder().encode(BackendCommand.connect(connection))
        let envelope = try #require(JSONSerialization.jsonObject(with: wire) as? [String: Any])
        let payload = try #require(envelope["connection"] as? [String: Any])
        let duckdb = try #require(payload["duckdb"] as? [String: Any])
        #expect(Set(duckdb.keys) == ["path", "reviewedWrites"])
        #expect(duckdb["path"] as? String == connection.duckdb?.path && duckdb["reviewedWrites"] as? Bool == true)
        #expect(try JSONDecoder().decode(BackendCommand.self, from: wire).connection == connection)
        var rejected = connection
        rejected.policy.readOnly = true
        #expect(!rejected.hasValidNativeFields)
        rejected = connection
        rejected.duckdbFileIdentity = .init(device: "1", inode: "2")
        #expect(!rejected.hasValidNativeFields)

        let saved = SavedConnection(name: "Managed file", settings: connection)
        let persisted = try JSONEncoder().encode(SavedConnectionLibrary(connections: [saved]))
        #expect(try JSONDecoder().decode(SavedConnectionLibrary.self, from: persisted).connections == [saved])
        var edited = ConnectionDraft(connection: saved)
        #expect(edited.duckDBReviewedWrites)
        edited.duckdbPath = "/fixture/private/other.duckdb"
        #expect(!edited.duckDBReviewedWrites && edited.settings?.policy.readOnly == true)
        let exported = try ProfileTransfer.encode([saved])
        #expect(!String(decoding: exported, as: UTF8.self).contains("reviewedWrites"))
        let preview = try #require(ProfileTransfer.preview(exported).first)
        var imported = preview.profile
        imported.selectLocalDatabaseFile(connection.duckdb?.path ?? "")
        #expect(preview.requiresLocalDatabaseSelection && imported.settings(password: "") == settings())
    }

    @Test func reviewedBrowseOnlyBindsNullableBIGINTUpdates() throws {
        let table = TableReference(schema: "main", name: "managed_rows", kind: "table")
        let value = ResultColumn(index: 0, name: "value", engine: .duckdb, nativeType: "BIGINT")
        let key = ResultColumn(index: 1, name: "id", engine: .duckdb, nativeType: "BIGINT")
        let identity = String(repeating: "a", count: 64)
        let source = SQLResultSource(schema: table.schema, table: table.name, columns: [
            .init(name: value.name, nativeType: "BIGINT", tableIndex: 0, primaryKey: 0, editable: true, generated: false),
            .init(name: key.name, nativeType: "BIGINT", tableIndex: 1, primaryKey: 1, editable: false, generated: false),
        ], sourceServerIdentity: identity)
        let metadata = [
            ["name": "value", "nativeType": "BIGINT", "primaryKey": "0", "editable": "true", "nullable": "true", "generated": ""],
            ["name": "id", "nativeType": "BIGINT", "primaryKey": "1", "editable": "false", "nullable": "false", "generated": ""],
        ]
        let result = BackendMessage(type: "query.result", requestId: "reviewed-browse", sessionId: "managed-owner",
            columns: [value, key], rows: [[nil, "9223372036854775807"]], nativeValues: [[
                .init(kind: "null", engine: "duckdb", nativeType: "BIGINT"),
                .init(kind: "integer", value: "9223372036854775807", engine: "duckdb", nativeType: "BIGINT"),
            ]], source: source)
        let grid = GridDraft(reference: table, result: result, metadata: metadata)
        try #require(grid.canEdit && grid.editableColumns == IndexSet(integer: 0))
        #expect(!grid.supportsRowInsertionAndDeletion)
        let editing = GridColumnEditing(column: value, metadata: metadata[0])
        #expect(editing.allowsNull && !editing.allowsDefault && !editing.allowsEmptyString)
        grid.set(.init(kind: "text", value: "1"), row: 0, column: 1)
        grid.set(.init(kind: "text", value: "-9223372036854775809"), row: 0, column: 0)
        #expect(grid.pendingCount == 0 && grid.error != nil)
        grid.set(.init(kind: "text", value: "+007"), row: 0, column: 0)
        let request = grid.request()
        let update = try #require(request.changes.first)
        #expect(request.sourceServerIdentity == identity && grid.duckDBBrowseSessionID == "managed-owner")
        #expect(request.changes.count == 1 && update.kind == "update" && update.storageToken == nil)
        #expect(update.original == [.null, .init(kind: "text", value: "9223372036854775807")])
        #expect(update.values == [.init(column: "value", value: .init(kind: "text", value: "7"))])
        #expect(DuckDBReviewedWriteAdmission.admits(request))
        var unproven = request
        unproven.sourceServerIdentity = nil
        #expect(!DuckDBReviewedWriteAdmission.admits(unproven))
        var missingValues = result
        missingValues.nativeValues = nil
        #expect(!GridDraft(reference: table, result: missingValues, metadata: metadata).canEdit)
        #expect(!GridDraft(reference: table, result: result, metadata: metadata, querySource: source).canEdit)
    }

    @Test func ordinaryTypedResultsAdmitDuckDBScalarListAndMapEvidence() throws {
        let integer = NativeValue(kind: "integer", value: "9223372036854775807", engine: "duckdb", nativeType: "BIGINT")
        let list = NativeValue(kind: "list", engine: "duckdb", nativeType: "BIGINT[]", items: [integer])
        let map = NativeValue(kind: "map", engine: "duckdb", nativeType: "MAP(VARCHAR, BIGINT[])",
                              entries: [.init(key: .init(kind: "text", value: "entry"), value: list)])
        #expect(integer.valid && list.valid && map.valid)
        #expect(try JSONDecoder().decode(NativeValue.self, from: JSONEncoder().encode(map)) == map)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PATH"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB"] == "1"))
    func existingDuckDBFileUsesNormalReadOnlyWorkspaceAndIndependentSQLTabs() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-swift-profile/run-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultsName = "DBeer.DuckDBIntegration." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: directory) }
        let profile = SavedConnection(name: "DuckDB fixture", settings: settings(path))
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let credentials = MemoryConnectionCredentialStore()
        let documents = MemorySQLDocumentStore()

        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
                                      connections: connections, credentials: credentials, documents: documents)
        var restoredId: UUID?
        do {
            await workspace.start()
            let first = workspace.newDocument(profileID: profile.id, text: "SELECT exact FROM native_fixture")
            let second = workspace.newDocument(profileID: profile.id, text: "SELECT absent FROM native_fixture")
            let exactJSON = #"{"n":9007199254740993,"n":2}"#
            let nested = workspace.newDocument(profileID: profile.id, text: "SELECT '\(exactJSON)'::JSON, map([3, 1], [9, NULL]) FROM native_fixture")
            #expect(workspace.services.isEmpty && first.runtime == nil && second.runtime == nil)
            await workspace.connectProfile(profile.id)
            let service = try #require(workspace.services[profile.id])
            try #require(service.connectionState == .connected, Comment(rawValue: service.errorMessage ?? "DuckDB connection failed"))
            #expect(service.engine == .duckdb && service.policy.readOnly)
            #expect(service.capabilities.contains(duckDBReadOnlyCapability) && service.capabilities.contains("execute") &&
                    !service.capabilities.contains("gridEditing") &&
                    !service.capabilities.contains("tableStructureEditorV1"))
            await workspace.run(first, sql: first.text)
            await workspace.run(second, sql: second.text)
            await workspace.run(nested, sql: nested.text)
            let firstRuntime = try #require(first.runtime)
            let secondRuntime = try #require(second.runtime)
            let sessions = try [service.sessionId, firstRuntime.sessionId, secondRuntime.sessionId].map { try #require($0) }
            #expect(Set(sessions).count == 3)
            try #require(firstRuntime.queryFailure == nil && secondRuntime.queryFailure == nil)
            #expect(firstRuntime.result?.rows == [["9223372036854775807"]])
            #expect(firstRuntime.result?.nativeValues?.first?.first?.kind == "integer")
            #expect(firstRuntime.result?.nativeValues?.first?.first?.engine == "duckdb")
            #expect(secondRuntime.result?.rows == [[nil]])
            #expect(secondRuntime.result?.nativeValues?.first?.first?.kind == "null")
            let nestedRuntime = try #require(nested.runtime)
            let values = try #require(nestedRuntime.result?.nativeValues?.first)
            try #require(nestedRuntime.queryFailure == nil && values.count == 2)
            #expect(values[0].value == exactJSON && values[0].nativeType == "JSON")
            #expect(values[1].entries?.map { $0.key.value } == ["3", "1"])
            #expect(values[1].entries?.last?.value.kind == "null")
            let temporal = "SELECT TIMESTAMPTZ_NS '1970-01-01 05:44:59.999999999+05:45', " +
                "[DATE '0001-01-01 (BC)', DATE 'infinity', NULL]::DATE[]"
            nested.text = temporal
            await workspace.run(nested, sql: temporal)
            let captured = try #require(nestedRuntime.result?.nativeValues?.first)
            try #require(nestedRuntime.queryFailure == nil && captured.count == 2)
            #expect(captured[0] == NativeValue(kind: "native", value: "1969-12-31 23:59:59.999999999+00",
                                               engine: "duckdb", nativeType: "TIMESTAMPTZ_NS"))
            #expect(nestedRuntime.result?.rows?.first?.first == "1969-12-31 23:59:59.999999999+00")
            #expect(captured[1].items?.map(\.value) == ["0001-01-01 (BC)", "infinity", nil])
            #expect(captured[1].items?.last?.kind == "null")
            restoredId = first.id
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.flushDocuments()
        await workspace.shutdown()

        let restored = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
                                    connections: connections, credentials: credentials, documents: documents)
        await restored.start()
        let restoredDocument = restored.documents.first { $0.id == restoredId }
        #expect(restoredDocument?.profileID == profile.id && restoredDocument?.text == "SELECT exact FROM native_fixture")
        #expect(restoredDocument?.runtime == nil && restored.services.isEmpty)
        await restored.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_CATALOG_PATH"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_CATALOG"] == "1"))
    func catalogAndReadOnlyBrowseUseTheNormalWorkspace() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_CATALOG_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-g2-catalog-swift/native-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultsName = "DBeer.DuckDBCatalog." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: directory) }
        let fixture = URL(fileURLWithPath: path)
        let alias = directory.appendingPathComponent("selected.duckdb")
        try FileManager.default.createSymbolicLink(at: alias, withDestinationURL: fixture)
        let profile = SavedConnection(name: "DuckDB catalog fixture", settings: settings(alias.path))
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
                                      connections: connections, credentials: MemoryConnectionCredentialStore(),
                                      documents: MemorySQLDocumentStore())
        let schema = "g2 fixtures"
        do {
            await workspace.start()
            #expect(!workspace.canReadCatalog(profile.id) && !workspace.canBrowseCatalogData(profile.id))
            await workspace.connectProfile(profile.id)
            try #require(workspace.canReadCatalog(profile.id) && workspace.canBrowseCatalogData(profile.id))
            await workspace.loadSchemas(profile.id)
            let schemaNode = try #require(workspace.catalogRoots[profile.id]?.first { $0.name == schema })
            await workspace.expand(schemaNode)
            #expect(schemaNode.children?.map(\.name) == ["Tables", "Views"])
            let tableGroup = try #require(schemaNode.children?.first { $0.objectKind == "table" })
            await workspace.expand(tableGroup)
            let parent = try #require(tableGroup.children?.first { $0.name == "g2 Parent" })
            let child = try #require(tableGroup.children?.first { $0.name == "g2 Child" })
            await workspace.expand(child)
            let related = try #require(child.children?.first { $0.objectKind == "foreignKeys" })
            await workspace.expand(related)
            #expect(related.children?.count == 1)
            #expect(related.children?.first?.detail?.contains("a → a, b → b") == true)
            await workspace.inspect(parent)
            #expect(workspace.inspection?.error == nil)
            #expect(workspace.inspection?.definition?.contains("PRIMARY KEY") == true)
            let name = await workspace.generatedName(parent)
            #expect(name == "\"g2 fixtures\".\"g2 Parent\"")
            let editor = try #require(await workspace.openGeneratedSelect(parent))
            #expect(editor.text == "SELECT * FROM \"g2 fixtures\".\"g2 Parent\" LIMIT 200" && editor.runtime == nil)
            let data = try #require(await workspace.openData(parent))
            let grid = try #require(data.grid)
            try #require(grid.rows.count == 200 && !grid.canEdit)
            #expect(data.tableColumns.filter { $0["primaryKey"] != "0" }.compactMap { $0["primaryKey"] } == ["1", "2"])
            #expect(data.tableResult?.rows?.first?.first == "1")
            let search = ResultGridSearch.find("200", rows: grid.presentation.rows, columns: IndexSet(integer: 0),
                valueKinds: grid.presentation.valueKinds, matchingOnly: true)
            #expect(search.sourceRows == [199] && search.matches == [.init(row: 199, column: 0)])
            let loaded = try ResultCopy.selection(columns: grid.columns, rows: grid.presentation.rows,
                valueKinds: grid.presentation.valueKinds, nativeValues: data.tableResult?.nativeValues,
                rowIndices: Array(grid.rows.indices), columnIndices: [0])
            let profileReport = try GridDataProfiler.profile(.init(payload: loaded,
                scope: .init(title: "First DuckDB table page", notice: "Loaded values", partial: true)))
            let countColumn = try #require(profileReport.columns.first)
            #expect(loaded.nativeValues?.first?.first?.kind == "integer")
            #expect(profileReport.rowCount == 200 && countColumn.sum == "20100" && countColumn.average == "100.5")
            let next = try #require(TableBrowseNavigation.nextPage(document: data, workspace: workspace))
            await next.value
            #expect(data.page == 1 && data.grid?.rows.count == 50 && data.tableResult?.rows?.first?.first == "201")

            let secondPage = try #require(data.grid)
            try #require(data.runtime.map { DuckDBCatalogAdmission.supportsFilters($0.capabilities) } == true)
            TableBrowseNavigation.addCellFilter(.init(action: .equal, cell: .init(row: 0, column: 0), rows: []),
                document: data, workspace: workspace, grid: secondPage)
            #expect(data.hasPendingBrowseChanges && data.grid?.rows.count == 50)
            let apply = try #require(TableBrowseNavigation.apply(document: data, workspace: workspace))
            await apply.value
            #expect(data.page == 0 && data.tableResult?.rows == [["201", "1", "seed"]])
            #expect(data.tableSnapshotSource == nil)

            let childData = try #require(await workspace.openData(child))
            let childKey = try #require(childData.tableForeignKeys.first)
            let childRow = try #require(childData.grid?.rows.first)
            let existing = Set(workspace.documents.map(\.id))
            let originalOwner = try #require(childData.runtime?.sessionId)
            await workspace.followForeignKey(childKey, rowID: childRow.id, in: childData, inNewTab: true)
            #expect(Set(workspace.documents.map(\.id)) == existing && childData.table?.name == "g2 Child")
            await workspace.followForeignKey(childKey, rowID: childRow.id, in: childData)
            #expect(childData.table?.name == "g2 Parent" && childData.tableResult?.rows == [["10", "1", "seed"]])
            #expect(childData.browseConfiguration.filterExpression?.conditionCount == 2 && childData.runtime?.sessionId == originalOwner)
            await workspace.navigateTableBack(childData)
            #expect(childData.table?.name == "g2 Child" && childData.grid?.rows.count == 1 && childData.runtime?.sessionId == originalOwner)

            let source = try #require(childData.table)
            await workspace.logicalRelationships.load()
            workspace.editLogicalRelationship(sourceProfileID: profile.id, reference: source)
            let relationship = try #require(workspace.logicalRelationshipEditor)
            relationship.name = "Local child link"
            relationship.targetName = "g2 Parent"
            relationship.columns = [.init(source: "a", target: "a"), .init(source: "b", target: "b")]
            await relationship.validate()
            try #require(relationship.canConfirm, Comment(rawValue: relationship.error ?? "Link validation did not complete"))
            await relationship.confirm(in: workspace.logicalRelationships)
            try #require(relationship.saved)
            workspace.dismissLogicalRelationships()
            let childGrid = try #require(childData.grid)
            let linkedRow = try #require(childGrid.rows.first)
            let link = try #require(workspace.logicalRelationshipDirections(childData, grid: childGrid).first)
            await workspace.followLogicalRelationship(link, rowID: linkedRow.id, in: childData)
            #expect(childData.table?.name == "g2 Parent" && childData.tableResult?.rows == [["10", "1", "seed"]])
            #expect(Set(workspace.documents.map(\.id)) == existing && childData.runtime?.sessionId == originalOwner)
            let diagram = try #require(workspace.openERDiagram(schemaNode))
            let graph = try #require(diagram.erDiagramModel)
            graph.add(.init(profileID: profile.id, schema: schema, name: "g2 Child"))
            graph.add(.init(profileID: profile.id, schema: schema, name: "g2 Parent"))
            await workspace.buildERDiagram(diagram, profileID: profile.id)
            #expect(graph.relationships.contains { $0.kind == .logical && $0.logicalID == link.relationship.id })

            let viewGroup = try #require(schemaNode.children?.first { $0.objectKind == "view" })
            await workspace.expand(viewGroup)
            let view = try #require(viewGroup.children?.first { $0.name == "g2 View" })
            let viewData = try #require(await workspace.openData(view))
            try #require(viewData.grid?.rows.count == 200)
            #expect(!TableBrowseNavigation.supportsMorePages(document: viewData))
            #expect(TableBrowseNavigation.nextPage(document: viewData, workspace: workspace) == nil)
            #expect(!TableBrowseNavigation.supportsCustomConfiguration(document: viewData, workspace: workspace))

            await workspace.navigateTableBack(childData)
            let originalGrid = try #require(childData.grid)
            let originalRow = try #require(originalGrid.rows.first)
            let replacement = directory.appendingPathComponent("replacement.duckdb")
            try FileManager.default.copyItem(at: fixture, to: replacement)
            try FileManager.default.removeItem(at: alias)
            try FileManager.default.createSymbolicLink(at: alias, withDestinationURL: replacement)
            let beforeRetry = Set(workspace.documents.map(\.id))
            await workspace.followLogicalRelationship(link, rowID: originalRow.id, in: childData)
            #expect(Set(workspace.documents.map(\.id)) == beforeRetry && childData.table?.name == "g2 Child")
            #expect(childData.grid === originalGrid && childData.tableNavigationError != nil)
            await childData.runtime?.disconnect()
            #expect(childData.grid === originalGrid && childData.duckDBTableSession == nil && !childData.canNavigateTable)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_WRITE"] == "1"))
    func reviewedFileUpdatesUseNormalWorkspacePreviewAndApply() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-swift-reviewed-write/run-" + UUID().uuidString)
        let defaultsName = "DBeer.DuckDBReviewedWrite." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: directory) }
        try #require(!FileManager.default.fileExists(atPath: path + ".wal"))
        let selected = directory.appendingPathComponent("managed.duckdb")
        try FileManager.default.copyItem(at: URL(fileURLWithPath: path), to: selected)
        var connection = settings(selected.path)
        connection.duckdb?.reviewedWrites = true
        connection.policy.readOnly = false
        let profile = SavedConnection(name: "DuckDB reviewed write fixture", settings: connection)
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
            connections: connections, credentials: MemoryConnectionCredentialStore(), documents: MemorySQLDocumentStore())
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let owner = try #require(workspace.services[profile.id])
            try #require(owner.supportsGridEditing, Comment(rawValue: owner.errorMessage ?? "Missing reviewed-write capability"))
            #expect(!owner.capabilities.contains(duckDBReadOnlyCapability) && !owner.canBackUpDuckDB)
            let node = CatalogNode(profileID: profile.id, name: "managed_rows", kind: .object,
                schema: "main", object: "managed_rows", objectKind: "table")
            let data = try #require(await workspace.openData(node))
            let loadedGrid = data.grid
            let grid = try #require(loadedGrid, Comment(rawValue: data.tableFailure?.message ?? data.localError ?? "Missing reviewed browse result"))
            try #require(grid.canEdit, Comment(rawValue: grid.readOnlyReason ?? "The managed browse grid is unavailable"))
            #expect(grid.editableColumns == IndexSet(integer: 1) && grid.supportsRowInsertionAndDeletion)
            #expect(data.tableResult?.rows == [["1", "7"], ["2", nil]])
            grid.set(.null, row: 0, column: 1)
            grid.set(.init(kind: "text", value: "-9223372036854775808"), row: 1, column: 1)
            try #require(grid.pendingCount == 2)
            await workspace.previewGrid(data)
            let preview = try #require(grid.preview, Comment(rawValue: grid.error ?? "Missing reviewed SQL"))
            #expect(preview.catalogRecords.count == 2 && preview.catalogRecords.allSatisfy { $0["sql"]?.hasPrefix("UPDATE ") == true })
            #expect(data.tableResult?.rows == [["1", "7"], ["2", nil]])
            let applied = await workspace.applyGrid(data)
            try #require(applied, Comment(rawValue: grid.error ?? "Missing reviewed acknowledgement"))
            #expect(data.grid?.pendingCount == 0 && data.grid?.notice == "APPLY")
            #expect(data.tableResult?.rows == [["1", nil], ["2", "-9223372036854775808"]])

            let select = workspace.newDocument(profileID: profile.id, text: "SELECT * FROM managed_rows ORDER BY id")
            await workspace.run(select, sql: select.text)
            #expect(select.runtime?.result?.rows == [["1", nil], ["2", "-9223372036854775808"]])
            #expect(select.runtime?.result?.source == nil && select.grid == nil)

            let currentGrid = try #require(data.grid)
            #expect(!currentGrid.insertDuckDBRow(key: "2", value: "100"))
            try #require(currentGrid.insertDuckDBRow(key: "+003", value: ""))
            currentGrid.selectedRows = IndexSet(integer: 0)
            currentGrid.deleteSelected()
            try #require(currentGrid.pendingCount == 2)
            await workspace.previewGrid(data)
            let mixedPreview = try #require(currentGrid.preview, Comment(rawValue: currentGrid.error ?? "Missing mixed preview"))
            #expect(mixedPreview.catalogRecords.compactMap { $0["operation"] } == ["delete", "insert"])
            let appliedRows = await workspace.applyGrid(data)
            try #require(appliedRows, Comment(rawValue: currentGrid.error ?? "Missing mixed acknowledgement"))
            #expect(data.tableResult?.rows == [["2", "-9223372036854775808"], ["3", nil]])
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_EXPLAIN"] == "1"))
    func normalWorkspaceDuckDBExplainKeepsReadOwnerAndReviewsAnalyze() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_CATALOG_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-explain-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultsName = "DBeer.DuckDBExplain." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: directory) }
        let profile = SavedConnection(name: "DuckDB Explain fixture", settings: settings(path))
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        var decisions: [OperationConfirmation] = []
        var authorizeAnalyze = false
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
            connections: connections, credentials: MemoryConnectionCredentialStore(), documents: MemorySQLDocumentStore(),
            executionDecision: { decision in decisions.append(decision); return authorizeAnalyze })
        do {
            await workspace.start()
            let sql = #"SELECT label, count(*) FROM "g2 fixtures"."g2 Parent" GROUP BY label ORDER BY label"#
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let owner = try #require(runtime.sessionId)
            let initialRows = try #require(runtime.result)
            #expect(initialRows.rows == [["seed", "250"]])
            #expect(runtime.capabilities.contains(DuckDBExplainAdmission.capability) && runtime.transactionStatus == .idle)
            let fragment = try #require(SQLExecutionFragment.resolve(text: sql,
                selection: NSRange(location: 0, length: sql.utf16.count), engine: .duckdb))

            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let estimate = try #require(document.explainPlan)
            let plan = try #require(estimate.result, Comment(rawValue: document.localError ?? "Estimated plan unavailable"))
            #expect(plan.mode == .plan && plan.status == "tree" && plan.complete && decisions.isEmpty)
            #expect(estimate.request.context?.sessionId == owner && estimate.request.context?.transactionStatus == "idle")
            #expect(plan.nodes.allSatisfy { $0.execution == "estimated" && $0.metrics["operatorTime"] == nil })

            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            #expect(decisions.count == 1 && document.explainPlan?.result == nil)
            #expect(decisions.first?.assessment.operations.first?.explain?.sql == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + sql)
            #expect(document.explainPlan?.status.contains("review cancelled") == true)
            authorizeAnalyze = true
            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            let executed = try #require(document.explainPlan)
            let analyzed = try #require(executed.result, Comment(rawValue: document.localError ?? "Analyzed plan unavailable"))
            #expect(decisions.count == 2 && analyzed.mode == .analyze && analyzed.status == "tree" && analyzed.complete)
            #expect(analyzed.nodes.contains { $0.metrics["operatorRows"]?.value == "250" })
            #expect(analyzed.nodes.contains { $0.metrics["operatorTime"]?.unit == "ms" && $0.metrics["operatorTime"]?.basis == "total" })
            #expect(ExplainFlameBasis.selection(.inclusiveTime, for: analyzed) == .operatorTime)
            #expect(ExplainFlameBasis.choices(for: plan) == [.estimatedCardinality])
            let measured = ExplainRanking(analyzed)
            #expect(!measured.entries.isEmpty && measured.entries.count <= 3)
            for entry in measured.entries {
                let captured = try #require(analyzed.nodes.first { $0.id == entry.id })
                #expect(!analyzed.roots.contains(entry.id))
                #expect(captured.metrics["operatorTime"]?.decimal == entry.score)
            }
            #expect(document.runtime === runtime && runtime.sessionId == owner && runtime.transactionStatus == .idle && runtime.result == initialRows)

            let baseline = try #require(await workspace.planArtifacts.save(estimate, title: "DuckDB estimate", baselineName: "Estimate"))
            let saved = try #require(await workspace.planArtifacts.save(executed, title: "DuckDB reviewed plan", baselineName: nil))
            let reopened = try await workspace.planArtifacts.store.load(saved.id)
            #expect(reopened.result == analyzed && reopened.request.context == nil && reopened.request.sql == sql)
            let savedEstimate = try await workspace.planArtifacts.store.load(baseline.id)
            let comparison = PlanComparison(before: savedEstimate, after: reopened)
            #expect(savedEstimate.result == plan && savedEstimate.request.context == nil)
            #expect(comparison.comparableEngine && comparison.shapeAvailable && !comparison.incomplete && !comparison.metricsComparable)
            #expect(comparison.matches.flatMap(\.after).contains { $0.metrics["operatorRows"]?.value == "250" })
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_RUN_TO_FILE"] == "1" ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_PARQUET_EXPORT"] == "1"))
    func normalWorkspaceDuckDBRunToFilePublishesCompleteNativeRows() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_CATALOG_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-run-to-file-workspace/" + UUID().uuidString)
            .resolvingSymlinksInPath()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultsName = "DBeer.DuckDBRunToFile." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: directory) }
        let profile = SavedConnection(name: "DuckDB Run to File fixture", settings: settings(path))
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable,
            connections: connections, credentials: MemoryConnectionCredentialStore(), documents: MemorySQLDocumentStore())
        do {
            await workspace.start()
            let sql = """
                SELECT i, '9007199254740993.1200'::DECIMAL(38,4) AS amount, from_hex('00ff') AS bytes,
                CASE i % 3 WHEN 0 THEN NULL WHEN 1 THEN '' ELSE 'NULL' END AS distinction
                FROM range(4200) AS sample(i)
                """
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            let fragment = try #require(SQLExecutionFragment.resolve(text: sql,
                selection: NSRange(location: 0, length: sql.utf16.count), engine: .duckdb))
            let json = directory.appendingPathComponent("all.json")
            await workspace.runToFile(document, format: "json", fragment: fragment, chooseDestination: { (json, nil) })
            let runtime = try #require(document.runtime, Comment(rawValue: document.localError ?? "No DuckDB owner"))
            let owner = try #require(runtime.sessionId)
            let receipt = try #require(runtime.result, Comment(rawValue: document.localError ?? runtime.errorMessage ?? "No export receipt"))
            #expect(runtime.capabilities.contains(DuckDBRunToFileAdmission.capability))
            #expect(receipt.exportPath == json.path && receipt.exportFormat == "json" && receipt.exportRowCount == 4200)
            #expect(receipt.rowCount == 4200 && receipt.displayedRowCount == 1000 && receipt.truncated == true)
            let data = try Data(contentsOf: json)
            // Loaded-result import is intentionally bounded, while Run to File keeps the complete payload.
            let payload = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            let sets = try #require(payload["resultSets"] as? [[String: Any]])
            let set = try #require(sets.first)
            let rows = try #require(set["rows"] as? [[String: Any]])
            #expect(payload["nativeValuesFormat"] as? String == "nativeV1" && rows.count == 4200)
            let first = try #require(rows.first?["nativeValues"] as? [[String: Any]])
            #expect(first[1]["value"] as? String == "9007199254740993.1200")
            #expect(first[2]["value"] as? String == "AP8=" && first[3]["kind"] as? String == "null")

            if environment["DBEER_REQUIRE_DUCKDB_PARQUET_EXPORT"] == "1" {
                let parquet = directory.appendingPathComponent("all.parquet")
                try #require(workspace.canRunToFile(document, format: "parquet"))
                await workspace.runToFile(document, format: "parquet", fragment: fragment, chooseDestination: { (parquet, nil) })
                let complete = try #require(runtime.result, Comment(rawValue: document.localError ?? runtime.errorMessage ?? "No Parquet receipt"))
                #expect(complete.exportPath == parquet.path && complete.exportFormat == "parquet" && complete.exportRowCount == 4200)
                #expect(complete.displayedRowCount == 1000 && complete.truncated == true && runtime.sessionId == owner)
                let lease = try #require(DuckDBAgentFileLease.open(at: parquet.path))
                let preview = try await DuckDBParquetWorker(executable: executable).preview(path: parquet.path, identity: lease.identity)
                try #require(preview.rows.count == 100 && preview.hasMore)
                #expect(preview.columns.map(\.nativeType) == ["BIGINT", "DECIMAL(38,4)", "BLOB", "VARCHAR"])
                #expect(preview.nativeValues.first?.map(\.value) == ["0", "9007199254740993.1200", "AP8=", nil])
                #expect(preview.nativeValues[1][3].value == "" && preview.nativeValues[2][3].value == "NULL")
                let parquetBytes = try Data(contentsOf: parquet)
                await workspace.runToFile(document, format: "parquet", fragment: fragment, chooseDestination: { (parquet, nil) })
                #expect(document.localError?.contains("already exists") == true)
                #expect(try Data(contentsOf: parquet) == parquetBytes)
            }

            let csv = directory.appendingPathComponent("all.csv")
            await workspace.runToFile(document, format: "csv", fragment: fragment, chooseDestination: { (csv, #"\N"#) })
            let csvReceipt = try #require(runtime.result)
            #expect(csvReceipt.exportPath == csv.path && csvReceipt.exportRowCount == 4200)
            let lines = try String(contentsOf: csv, encoding: .utf8).split(separator: "\n")
            #expect(lines.count == 4201 && lines[1].hasSuffix(#",\N"#) && lines[2].hasSuffix(",") && lines[3].hasSuffix(",NULL"))
            #expect(document.runtime === runtime && runtime.sessionId == owner && runtime.transactionStatus == .idle)

            await workspace.runToFile(document, format: "json", fragment: fragment, chooseDestination: { (json, nil) })
            #expect(document.localError?.contains("already exists") == true)
            #expect(try Data(contentsOf: json) == data)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func makeWorkspace(directory: URL, defaults: UserDefaults, executable: URL,
                               connections: MemoryConnectionLibraryStore, credentials: MemoryConnectionCredentialStore,
                               documents: MemorySQLDocumentStore,
                               executionDecision: @escaping @MainActor (OperationConfirmation) async -> Bool = { _ in true }) -> ApplicationWorkspace {
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        return ApplicationWorkspace(connectionStore: connections, credentialStore: credentials, documentStore: documents,
            commandShortcuts: AppShortcutStore(defaults: defaults), copySettings: ResultCopySettings(defaults: defaults),
            editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: executionDecision,
            queryParameterDecision: { _, _ in nil }, explainOptionsDecision: { _ in nil },
            helperFactory: { BackendClient(executableURL: executable) })
    }
}
