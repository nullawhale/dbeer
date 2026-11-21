import Foundation
import Testing
@testable import DBeer

/// Normal helper with owned tables and the fully private R8 dependency graph.
/// No application windows, activation, presenters, file watchers or SSH.
@Suite(.serialized) @MainActor struct MariaDBNativeIntegrationTests {
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperExplainExecutesOnceAndMonitorKeepsSeparateOwner() async throws {
        try await exercise(explainWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperOptimizerTrialRequiresReviewAndRestoresNativeState() async throws {
        try await exercise(tuningWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperRowsImportPreserveExactValuesAndReviewedAuthority() async throws {
        try await exercise(rowWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperSQLResultEditsPreserveExactOriginals() async throws {
        try await exercise(sqlResultWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperTransferRetainsRowsAndOneUseAuthority() async throws {
        try await exercise(transferWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperBasicStructureCreatesAppendsDefaultsAndIndexes() async throws {
        try await exercise(basicStructureWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperExplicitMariaDBCreateRetainsOnlyTheReviewedKind() async throws {
        try await exercise(explicitCreateWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperTimestampHistoryConfirmsEffectsAndReconcilesReadOnly() async throws {
        try await exercise(timestampHistoryWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperNativeStorageAppendUsesOnlyTheDedicatedOwner() async throws {
        try await exercise(nativeStorageAppendWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperIntegerNarrowingRetainsRangeAndCopyReceipt() async throws {
        try await exercise(integerNarrowingWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperRequiredBackfillRetainsScopeAndStatus() async throws {
        try await exercise(backfillWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"), arguments: [false, true])
    func normalHelperMigrationRepairsOnlySelectedForeignKey(withSupportingIndex: Bool) async throws {
        try await exercise(migrationWorkflow: true, migrationSupportingIndex: withSupportingIndex)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"), arguments: [false, true])
    func normalHelperOrdinaryMigrationKeepsAcknowledgedAppendAndOriginalIdentity(blockedRename: Bool) async throws {
        try await exercise(ordinaryMigrationBlockedRename: blockedRename)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperMigrationCreateKeepsAcknowledgementIndependentOfCurrentName() async throws {
        try await exercise(createMigrationWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperRangePartitionAppendKeepsIndexesAndRows() async throws {
        try await exercise(rangeAppendWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperDropsOnlyTheReviewedIndependentColumn() async throws {
        try await exercise(dropColumnWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperSignednessValidatesRangeAndRetainsReceipt() async throws {
        try await exercise(signednessWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperNumericReorderRetainsExactRowsAndOrder() async throws {
        try await exercise(reorderWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperNumericRebuildReviewsForceAndRetainsOriginalReceipt() async throws {
        try await exercise(numericRebuildWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperReviewedTableRemovalRetainsOnlyTheOriginalReceipt() async throws {
        try await exercise(dropTableWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperVirtualExpressionConfirmsEffectsAndRetainsReceipt() async throws {
        try await exercise(virtualExpressionWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperAutoIncrementRemovalKeepsExactRowsAndOriginalReceipt() async throws {
        try await exercise(autoIncrementEnable: false)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperAutoIncrementEnableReviewsCopyAndRetainsOriginalReceipt() async throws {
        try await exercise(autoIncrementEnable: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperCharsetConversionValidatesWithoutWritesAndRetainsCOPY() async throws {
        try await exercise(charsetWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperCollationConfirmsComparisonEffectAndRetainsBytes() async throws {
        try await exercise(collationWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperStoredAppendReviewsCOPYAndRetainsRows() async throws {
        try await exercise(storedAppendWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperWidenVarcharUsesLockedInstantReviewAndOriginalStatus() async throws {
        try await exercise(varcharWidenWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperMixedForceRetainsTextBinaryDecimalAndOriginalReceipt() async throws {
        try await exercise(mixedRebuildWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperMixedReorderRetainsTextBinaryDecimalAndOriginalReceipt() async throws {
        try await exercise(mixedRebuildWorkflow: false)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperVarcharNarrowingSeparatesValidationAndRefusesLateLongValues() async throws {
        try await exercise(varcharNarrowWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperTimestampHistoryAppendKeepsPeriodsAndOriginalReceipt() async throws {
        try await exercise(timestampHistoryAppendWorkflow: true)
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func normalHelperDecimalNarrowingRefusesRoundingAndRetainsExactType() async throws {
        try await exercise(decimalNarrowWorkflow: true)
    }
    private func exercise(explainWorkflow: Bool = false, tuningWorkflow: Bool = false, rowWorkflow: Bool = false, sqlResultWorkflow: Bool = false,
                          transferWorkflow: Bool = false, basicStructureWorkflow: Bool = false, migrationWorkflow: Bool = false, migrationSupportingIndex: Bool = false, dropColumnWorkflow: Bool = false, rangeAppendWorkflow: Bool = false, backfillWorkflow: Bool = false, signednessWorkflow: Bool = false, explicitCreateWorkflow: Bool = false, reorderWorkflow: Bool = false, numericRebuildWorkflow: Bool = false, dropTableWorkflow: Bool = false, virtualExpressionWorkflow: Bool = false, autoIncrementEnable: Bool? = nil, collationWorkflow: Bool = false, charsetWorkflow: Bool = false, nativeStorageAppendWorkflow: Bool = false, integerNarrowingWorkflow: Bool = false, timestampHistoryWorkflow: Bool = false, storedAppendWorkflow: Bool = false, ordinaryMigrationBlockedRename: Bool? = nil, createMigrationWorkflow: Bool = false, varcharWidenWorkflow: Bool = false, varcharNarrowWorkflow: Bool = false, mixedRebuildWorkflow: Bool? = nil, timestampHistoryAppendWorkflow: Bool = false, decimalNarrowWorkflow: Bool = false) async throws {
        let env = ProcessInfo.processInfo.environment
        let port = try #require(Int(env["DBEER_TEST_MARIADB_PORT"] ?? ""))
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let executable = env["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) } ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let folder = root.appendingPathComponent("build/mariadb-native/" + UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultsName = "DBeer.MariaDBIntegration." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName); try? FileManager.default.removeItem(at: folder) }
        let requiredTLS = env["DBEER_REQUIRE_MARIADB_TLS"] == "1"
        let globalMetadata = !explainWorkflow && !rowWorkflow && !sqlResultWorkflow && !transferWorkflow
        if globalMetadata {
            try #require(env["DBEER_TEST_MARIADB_ADMIN_USER"]?.isEmpty == false)
            try #require(env["DBEER_TEST_MARIADB_ADMIN_PASSWORD"]?.isEmpty == false)
        }
        if requiredTLS { try #require(env["DBEER_TEST_MARIADB_CA_FILE"]?.isEmpty == false) }
        let settings = ConnectionSettings(host: env["DBEER_TEST_MARIADB_HOST"] ?? "localhost", port: port,
            database: env["DBEER_TEST_MARIADB_DATABASE"] ?? "dbeer", user: globalMetadata ? (env["DBEER_TEST_MARIADB_ADMIN_USER"] ?? "") : (env["DBEER_TEST_MARIADB_USER"] ?? "dbeer"),
            password: globalMetadata ? (env["DBEER_TEST_MARIADB_ADMIN_PASSWORD"] ?? "") : (env["DBEER_TEST_MARIADB_PASSWORD"] ?? ""), sslMode: requiredTLS ? "verify-full" : (env["DBEER_TEST_MARIADB_SSLMODE"] ?? "disable"),
            sslRootCert: env["DBEER_TEST_MARIADB_CA_FILE"], engine: .mariadb, policy: .init(environment: .production))
        let snapshots = ResultSnapshotStore(rootURL: folder.appendingPathComponent("snapshots"))
        let plans = PlanArtifactStore(rootURL: folder.appendingPathComponent("evidence"))
        let themes = EditorThemeStore(defaults: defaults, directory: folder.appendingPathComponent("themes"))
        var confirmations: [OperationConfirmation] = []
        var accept = true
        let client = BackendClient(executableURL: executable)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            commandShortcuts: AppShortcutStore(defaults: defaults), copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes,
            appearance: AppAppearance(defaults: defaults, editorThemes: themes), sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: folder.appendingPathComponent("presets.json")),
            tableImportMappingPresets: TransferMappingPresetStore(url: folder.appendingPathComponent("import-mappings.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: folder.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots), planArtifacts: PlanArtifactsModel(store: plans),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { confirmations.append($0); return accept },
            queryParameterDecision: { _, _ in nil }, explainOptionsDecision: { _ in .use(nil) }, helperFactory: { client },
            explainCollectorFactory: { id in ExplainCollector(store: PlanArtifactStore(rootURL: folder.appendingPathComponent("collector-" + id.uuidString))) })
        await workspace.start()
        let table = "g1_native_" + UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
        var document: SQLDocument?
        do {
            try #require(await workspace.library.saveConnection(name: "MariaDB native fixture", settings: settings))
            let profile = try #require(workspace.library.selectedConnectionId)
            let sql = workspace.newDocument(profileID: profile); document = sql
            let other = workspace.newDocument(profileID: profile)
            let rowColumns = rowWorkflow ? ",f FLOAT,d DOUBLE,t TIMESTAMP(6) NULL,e ENUM('','a'),s SET('','a'),g BIGINT AS(id*2) PERSISTENT" : ""
            let charset = sqlResultWorkflow ? " DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci" : ""
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id BIGINT PRIMARY KEY,payload VARCHAR(40),n DECIMAL(65,38),b LONGBLOB,j JSON,calls INTEGER NOT NULL DEFAULT 0\(rowColumns)) ENGINE=InnoDB\(charset)")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            let exactJSON = "{ \"a\":1, \"a\":2 }"
            let decimal = "123456789012345678901234567.12345678901234567890123456789012345678"
            await workspace.run(sql, sql: "INSERT INTO \(table)(id,payload,n,b,j) VALUES(1,'',\(decimal),X'00FF','\(exactJSON)'),(11,'NULL',NULL,NULL,NULL),(12,NULL,NULL,X'',NULL)")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            await workspace.run(sql, sql: "SELECT id,payload,n,HEX(b),j FROM \(table) ORDER BY id")
            let originalRows = try #require(sql.runtime?.result?.rows)
            #expect(originalRows == [["1", "", decimal, "00FF", exactJSON], ["11", "NULL", nil, nil, nil], ["12", nil, nil, "", nil]])
            let columns = try #require(sql.runtime?.result?.columns)
            #expect(columns.allSatisfy { $0.engine == .mariadb })
            await workspace.run(sql, sql: "START TRANSACTION")
            await workspace.run(sql, sql: "INSERT INTO \(table)(id) VALUES(2)")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            await workspace.run(other, sql: "SELECT COUNT(*) FROM \(table) WHERE id=2")
            #expect(other.runtime?.result?.rows == [["0"]])
            await workspace.run(sql, sql: "ROLLBACK")
            if rowWorkflow {
                await workspace.run(sql, sql: "UPDATE \(table) SET f=1.25,d=1.0000000000000002,t='2024-10-27 00:30:00.123456',e=1,s=1 WHERE id=1")
                try #require(sql.runtime?.queryFailure == nil)
                try await rowsAndImport(workspace, target: sql, other: other, profile: profile, schema: settings.database,
                    table: table, folder: folder, decimal: decimal, json: exactJSON,
                    setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if sqlResultWorkflow {
                try await editSQLResult(workspace, target: sql, observer: other, table: table, decimal: decimal, json: exactJSON,
                    setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if basicStructureWorkflow {
                try await basicStructure(workspace, target: sql, profile: profile, schema: settings.database,
                    table: table + "_basic", setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if explicitCreateWorkflow {
                try await explicitCreate(workspace, target: sql, profile: profile, schema: settings.database,
                    stem: table, setAcceptance: { accept = $0 })
            } else if timestampHistoryAppendWorkflow {
                try await appendTimestampHistory(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_append",
                    setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if timestampHistoryWorkflow {
                try await createTimestampHistory(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_history",
                    setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if nativeStorageAppendWorkflow {
                try await appendNativeStorage(workspace, target: sql, profile: profile, schema: settings.database, stem: table)
            } else if integerNarrowingWorkflow {
                try await narrowInteger(workspace, target: sql, profile: profile, schema: settings.database, table: table + "_narrow")
            } else if backfillWorkflow {
                try await backfill(workspace, target: sql, profile: profile, schema: settings.database,
                    table: table + "_fill", setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if let mixedRebuildWorkflow {
                try await rebuildMixed(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_mixed",
                    changesOrder: !mixedRebuildWorkflow, setAcceptance: { accept = $0 })
            } else if reorderWorkflow || numericRebuildWorkflow {
                let suffix = numericRebuildWorkflow ? "_rebuild" : "_reorder"
                try await reconstructNumeric(workspace, target: sql, profile: profile, schema: settings.database, table: table + suffix,
                    setAcceptance: { accept = $0 }, confirmations: { confirmations }, rebuildOnly: numericRebuildWorkflow)
            } else if storedAppendWorkflow {
                try await appendStoredColumn(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_stored",
                    setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if virtualExpressionWorkflow {
                try await changeVirtualExpression(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_virtual",
                    setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if decimalNarrowWorkflow {
                try await narrowDecimal(workspace, sql: sql, peer: other, profile: profile, schema: settings.database,
                    table: table + "_narrow_decimal", setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if varcharNarrowWorkflow {
                try await narrowVarchar(workspace, sql: sql, peer: other, profile: profile, schema: settings.database,
                    table: table + "_narrow_text", setAcceptance: { accept = $0 }, confirmations: { confirmations })
            } else if varcharWidenWorkflow {
                try await widenVarchar(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_widen",
                    setAcceptance: { accept = $0 })
            } else if charsetWorkflow {
                try await convertCharset(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_charset",
                    setAcceptance: { accept = $0 })
            } else if collationWorkflow {
                try await changeCollation(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_collation",
                    setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if createMigrationWorkflow {
                try await createMigrationTable(workspace, observer: other, profile: profile, schema: settings.database, origin: table,
                    setAcceptance: { accept = $0 })
            } else if let ordinaryMigrationBlockedRename {
                try await ordinaryMigration(workspace, observer: other, profile: profile, schema: settings.database, stem: table,
                    blockedRename: ordinaryMigrationBlockedRename, setAcceptance: { accept = $0 })
            } else if migrationWorkflow {
                try await repairForeignKey(workspace, target: sql, observer: other, profile: profile, schema: settings.database, table: table,
                    setAcceptance: { accept = $0 }, confirmations: { confirmations }, withSupportingIndex: migrationSupportingIndex)
            } else if rangeAppendWorkflow {
                try await appendRangeColumn(workspace, target: sql, profile: profile, schema: settings.database, table: table + "_range",
                    setAcceptance: { accept = $0 })
            } else if dropColumnWorkflow {
                try await dropIndependentColumn(workspace, sql: sql, profile: profile, schema: settings.database, table: table,
                    retainedRows: originalRows, setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if dropTableWorkflow {
                try await dropIndependentTable(workspace, target: sql, profile: profile, schema: settings.database,
                    table: table + "_drop", setAcceptance: { accept = $0 })
            } else if let autoIncrementEnable {
                try await changeAutoIncrement(workspace, target: sql, profile: profile, schema: settings.database,
                    table: table + "_identity", enabling: autoIncrementEnable, setAcceptance: { accept = $0 })
            } else if signednessWorkflow {
                try await convertSignedness(workspace, sql: sql, profile: profile, schema: settings.database, table: table + "_signedness",
                    setAcceptance: { accept = $0 })
            } else if transferWorkflow {
                try await transfer(workspace, target: sql, other: other, profile: profile, settings: settings,
                    table: table, folder: folder, executable: executable, expected: originalRows)
            } else if tuningWorkflow {
                try await tune(workspace, target: sql, profile: profile, schema: settings.database, table: table,
                    setAcceptance: { accept = $0 }, confirmationCount: { confirmations.count })
            } else if explainWorkflow {
                try await explain(workspace, target: sql, other: other, profile: profile, table: table)
                var monitorSettings = settings
                monitorSettings.sessionPurpose = "monitor"
                let connected = try await client.request(.connect(monitorSettings))
                let monitor = try #require(connected.sessionId)
                #expect(monitor != sql.runtime?.sessionId && connected.engine == .mariadb)
                let snapshot = try await client.request(.monitorSnapshot(sessionId: monitor))
                #expect(snapshot.monitor?.engine == .mariadb)
                _ = try await client.request(.disconnect(sessionId: monitor))
            }
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
        } catch {
            await workspace.closeTableStructure()
            await workspace.closeTableImport()
            if let document { await workspace.run(document, sql: "ROLLBACK"); await workspace.run(document, sql: "DROP TABLE IF EXISTS \(table)") }
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func createMigrationTable(_ workspace: ApplicationWorkspace, observer: SQLDocument, profile: UUID, schema: String,
                                      origin: String, setAcceptance: (Bool) -> Void) async throws {
        let destination = origin + "_new"
        let target = StructureTarget(schema: schema, table: destination, create: true)
        let quoted = quoteMariaDBStructureIdentifier(destination)
        let node = CatalogNode(profileID: profile, name: origin, kind: .object, schema: schema, object: origin, objectKind: "table", engine: .mariadb)

        func cleanup() async {
            setAcceptance(true)
            await workspace.closeMigration()
            await workspace.run(observer, sql: "DROP TABLE IF EXISTS \(quoted)")
        }

        do {
            try #require(workspace.canComposeMigration(node))
            workspace.openMigration(node)
            let model = try #require(workspace.migrationComposer)
            try #require(model.allowsMariaDBMigrationCreate)
            await model.editObject(nil, target: target)
            let editor = try #require(model.objectEditor)
            let intent = StructureDraft(columns: [
                .init(name: "id", type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none")),
                .init(name: "value", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))
            ], keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: ["id"])])
            editor.draft = intent
            model.stageObject()
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing eligible CREATE plan"))
            #expect(plan.mariaDBMigrationCreateTarget == target && plan.steps.count == 1 && plan.steps.first?.matchesMariaDBMigrationCreate == true)
            setAcceptance(false)
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            await workspace.run(observer, sql: "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(destination)'")
            #expect(observer.runtime?.result?.rows == [["0"]])

            setAcceptance(true)
            await model.apply()
            let report = try #require(model.report)
            let receipt = try #require(report.outcome.steps.first)
            #expect(report.outcome.state == "applied" && receipt.statements.map(\.state) == ["applied"])
            #expect(receipt.observed == nil && model.observations.isEmpty && report.outcome.reconciliationRequired)
            await model.checkStatus()
            #expect(model.report?.outcome == report.outcome)
            await workspace.run(observer, sql: "SELECT COUNT(*) FROM \(quoted)")
            #expect(observer.runtime?.result?.rows == [["0"]])

            await workspace.run(observer, sql: "DROP TABLE \(quoted)")
            try #require(observer.runtime?.queryFailure == nil)
            await workspace.run(observer, sql: "CREATE TABLE \(quoted)(different_id INT PRIMARY KEY) ENGINE=InnoDB")
            try #require(observer.runtime?.queryFailure == nil)
            await model.reconcile()
            let reconciled = try #require(model.report)
            #expect(reconciled.outcome.state == report.outcome.state && reconciled.outcome.steps == report.outcome.steps)
            #expect(!reconciled.outcome.reconciliationRequired && model.observations.first?.columns.map(\.name) == ["different_id"])
            #expect(try MigrationExecutionDocument.decode(reconciled.encoded()) == reconciled)
            await model.apply()
            #expect(model.report == reconciled && model.preview == nil)
            await cleanup()
        } catch {
            await cleanup()
            throw error
        }
    }

    private func ordinaryMigration(_ workspace: ApplicationWorkspace, observer: SQLDocument, profile: UUID, schema: String,
                                   stem: String, blockedRename: Bool, setAcceptance: (Bool) -> Void) async throws {
        let append = stem + "_a", source = stem + "_r", destination = stem + "_d"
        let principal = "'\(stem)_acl'@'127.0.0.1'"
        let objects = [append, source, destination].joined(separator: ",")
        func nativeID(_ table: String) async -> String? {
            await workspace.run(observer, sql: "SELECT CAST(TABLE_ID AS CHAR) FROM information_schema.INNODB_SYS_TABLES WHERE BINARY NAME=BINARY CONCAT(DATABASE(),'/','\(table)')")
            return observer.runtime?.result?.rows?.first?.first ?? nil
        }
        func cleanup() async {
            setAcceptance(true)
            await workspace.closeMigration()
            await workspace.run(observer, sql: "DROP TABLE IF EXISTS \(objects)")
            if blockedRename { await workspace.run(observer, sql: "DROP USER IF EXISTS \(principal)") }
        }

        do {
            for table in [append, source] {
                await workspace.run(observer, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY,n BIGINT DEFAULT NULL,b VARBINARY(8),KEY keep_n(n)) ENGINE=InnoDB")
                try #require(observer.runtime?.queryFailure == nil)
                await workspace.run(observer, sql: "INSERT INTO \(table) VALUES (1,9007199254740993,X'00FF'),(2,NULL,X'')")
                try #require(observer.runtime?.queryFailure == nil)
            }
            let oldAppendID = try #require(await nativeID(append))
            let oldSourceID = try #require(await nativeID(source))
            let appendTarget = StructureTarget(schema: schema, table: append, create: false)
            let sourceTarget = StructureTarget(schema: schema, table: source, create: false)
            let node = CatalogNode(profileID: profile, name: source, kind: .object, schema: schema, object: source, objectKind: "table", engine: .mariadb)
            try #require(workspace.canComposeMigration(node))
            workspace.openMigration(node)
            let model = try #require(workspace.migrationComposer)
            try #require(model.allowsMariaDBOrdinaryMigration)
            await model.editObject(nil, target: sourceTarget)
            let renameEditor = try #require(model.objectEditor)
            renameEditor.draft = .init(columns: [], renameTable: destination, authoringVersion: 2)
            model.stageObject()
            let renameID = try #require(model.draft.objects.first?.id)
            await model.editObject(nil, target: appendTarget)
            let appendEditor = try #require(model.objectEditor)
            appendEditor.draft = .init(columns: [.init(name: "appended", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "null"))])
            model.stageObject()
            let appendID = try #require(model.draft.objects.last?.id)
            model.setPrerequisite(objectID: renameID, prerequisiteID: appendID, selected: true)
            let portable = try model.portableDraft.encoded()
            #expect(try MigrationDraftDocument.decode(portable) == model.portableDraft)
            #expect(!portable.contains("fingerprint") && !portable.contains("ALGORITHM") && !portable.contains("authorization"))
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "No reviewed ordinary migration"))
            #expect(plan.steps.map(\.objectId) == [appendID, renameID])
            #expect(plan.steps.map(\.matchesMariaDBOrdinaryMigration) == [true, true])
            #expect(plan.steps[1].risks.contains { $0.contains("grant tables") })
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.report == nil)
            setAcceptance(true)
            if blockedRename {
                await workspace.run(observer, sql: "CREATE USER \(principal)")
                try #require(observer.runtime?.queryFailure == nil)
                let qualified = quoteMariaDBStructureIdentifier(schema) + "." + quoteMariaDBStructureIdentifier(destination)
                await workspace.run(observer, sql: "GRANT CREATE ON \(qualified) TO \(principal)")
                try #require(observer.runtime?.queryFailure == nil)
            }
            await model.apply()
            let report = try #require(model.report)
            #expect(report.outcome.state == (blockedRename ? "partiallyApplied" : "applied"))
            #expect(report.outcome.steps.map { $0.statements.first?.state } == ["applied", blockedRename ? "notStarted" : "applied"])
            #expect(try MigrationExecutionDocument.decode(report.encoded()) == report)
            await model.checkStatus()
            #expect(model.report?.outcome == report.outcome)
            await model.apply()
            #expect(model.report?.outcome == report.outcome)
            let retainedSource = blockedRename ? source : destination
            #expect(await nativeID(append) == oldAppendID)
            #expect(await nativeID(retainedSource) == oldSourceID)
            #expect(await nativeID(blockedRename ? destination : source) == nil)
            await workspace.run(observer, sql: "SELECT id,n,HEX(b),appended FROM \(append) ORDER BY id")
            #expect(observer.runtime?.result?.rows == [["1", "9007199254740993", "00FF", nil], ["2", nil, "", nil]])
            await workspace.run(observer, sql: "SELECT id,n,HEX(b) FROM \(retainedSource) ORDER BY id")
            #expect(observer.runtime?.result?.rows == [["1", "9007199254740993", "00FF"], ["2", nil, ""]])
            await cleanup()
        } catch {
            await cleanup()
            throw error
        }
    }

    private func appendRangeColumn(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID,
                                   schema: String, table: String, setAcceptance: (Bool) -> Void) async throws {
        await workspace.run(target, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY,b VARBINARY(8),KEY keep_b(b)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p1 VALUES LESS THAN(10),PARTITION p2 VALUES LESS THAN(MAXVALUE))")
        do {
            try #require(target.runtime?.queryFailure == nil)
            await workspace.run(target, sql: "INSERT INTO \(table) VALUES(1,X'00FF'),(10,X''),(11,NULL)")
            try #require(target.runtime?.queryFailure == nil)
            let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, object: table, objectKind: "table")
            await workspace.openTableStructure(node, create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            try #require(model.mariaDBRangeAppendAvailable && baseline.admitsMariaDBRangeAppend)
            #expect(model.permitsAdvanced("addColumn") && !model.permitsAdvanced("index") && !model.permitsAdvanced("reconstruction"))
            let column = StructureColumn(name: "appended", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))
            var wrong = column
            wrong.type = .init(kind: "bigint")
            model.draft = .init(columns: [wrong])
            #expect(!model.canPreview)
            model.draft = .init(columns: [column])
            try #require(model.canPreview)
            await model.preparePreview()
            let preview = try #require(model.preview)
            #expect(preview.matchesMariaDBRangeAppend(model.draft, baseline: baseline))
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == preview && model.outcome == nil)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcomeReview?.outcome)
            try #require(outcome.state == "applied" && outcome.steps.allSatisfy { $0.state == "applied" && ($0.message ?? "").isEmpty })
            let final = try #require(outcome.observed)
            #expect(final.admitsMariaDBRangeAppend && final.indexes == baseline.indexes && final.columns.last?.name == "appended")
            await workspace.run(target, sql: "SELECT id,HEX(b),appended FROM \(table) PARTITION (p1) ORDER BY id")
            #expect(target.runtime?.result?.rows == [["1", "00FF", nil]])
            await workspace.run(target, sql: "SELECT id,HEX(b),appended FROM \(table) PARTITION (p2) ORDER BY id")
            #expect(target.runtime?.result?.rows == [["10", "", nil], ["11", nil, nil]])
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(table)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func repairForeignKey(_ workspace: ApplicationWorkspace, target: SQLDocument, observer: SQLDocument,
                                  profile: UUID, schema: String, table: String, setAcceptance: (Bool) -> Void,
                                  confirmations: () -> [OperationConfirmation], withSupportingIndex: Bool) async throws {
        let child = table + "_child"
        let keyName = table + "_fk"
        let parentTarget = StructureTarget(schema: schema, table: table, create: false)
        let childTarget = StructureTarget(schema: schema, table: child, create: false)
        await workspace.run(observer, sql: "CREATE TABLE \(child)(id INT PRIMARY KEY,parent_id BIGINT,next_parent_id BIGINT,KEY keep_support(parent_id),CONSTRAINT \(keyName) FOREIGN KEY(parent_id) REFERENCES \(table)(id)) ENGINE=InnoDB")
        do {
            try #require(observer.runtime?.queryFailure == nil)
            await workspace.run(observer, sql: "INSERT INTO \(child) VALUES(2,1,1),(3,NULL,NULL)")
            try #require(observer.runtime?.queryFailure == nil)
            let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, object: table, objectKind: "table")
            try #require(workspace.canComposeMigration(node))
            workspace.openMigration(node)
            let model = try #require(workspace.migrationComposer)
            await model.editObject(nil, target: parentTarget)
            let editor = try #require(model.objectEditor)
            editor.draft = .init(columns: [], changes: [.init(name: "id", renameTo: "renamed_id")], authoringVersion: 2)
            model.stageObject()
            try #require(model.canPreview)
            await model.preparePreview()
            #expect(model.preview == nil && model.error?.contains("individually selected repair") == true)

            await model.loadRepairTarget(childTarget)
            let key = try #require(model.repairBaseline?.keys?.first { $0.name == keyName && $0.kind == "foreign" })
            model.selectRepair(key: key)
            try #require(model.draft.repairs.count == 1)
            model.draft.repairs[0].replacement?.referenceColumns = ["renamed_id"]
            if withSupportingIndex {
                try #require(model.allowsMariaDBSupportingIndex)
                model.draft.repairs[0].replacement?.columns = ["next_parent_id"]
                await model.preparePreview()
                #expect(model.preview == nil && model.error?.contains("supporting index") == true)
                let parentID = try #require(model.draft.objects.first?.id)
                await model.editObject(nil, target: childTarget)
                let childEditor = try #require(model.objectEditor)
                childEditor.draft = .init(columns: [], indexes: [.init(action: "add", name: "new_support", columns: ["next_parent_id"])])
                model.stageObject()
                let indexID = try #require(model.draft.objects.last?.id)
                model.setPrerequisite(objectID: indexID, prerequisiteID: parentID, selected: true)
                try #require(model.canPreview)
            }
            await model.preparePreview()
            let plan = try #require(model.preview)
            let phases = withSupportingIndex ? ["repairDrop", "object", "object", "repairAdd"] : ["repairDrop", "object", "repairAdd"]
            #expect(plan.engine == "mariadb" && plan.steps.map(\.phase) == phases)
            #expect(plan.steps.contains(where: \.matchesMariaDBSupportingMigrationIndex) == withSupportingIndex)
            let confirmationCount = confirmations().count
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.report == nil && confirmations().count == confirmationCount + 1)
            await workspace.run(target, sql: "SELECT HEX(b) FROM \(table) WHERE id=1")
            #expect(target.runtime?.result?.rows == [["00FF"]])

            setAcceptance(true)
            await model.apply()
            let report = try #require(model.report)
            try #require(report.outcome.state == "applied")
            #expect(report.outcome.steps.map(\.state) == Array(repeating: "applied", count: phases.count))
            let reopened = try MigrationExecutionDocument.decode(report.encoded())
            #expect(reopened == report)
            await model.apply()
            #expect(model.report == report && confirmations().count == confirmationCount + 2)
            await workspace.run(target, sql: "SELECT HEX(b) FROM \(table) WHERE renamed_id=1")
            #expect(target.runtime?.result?.rows == [["00FF"]])
            await workspace.run(observer, sql: "SELECT COLUMN_NAME, REFERENCED_COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(child)' AND CONSTRAINT_NAME='\(keyName)'")
            #expect(observer.runtime?.result?.rows == [[withSupportingIndex ? "next_parent_id" : "parent_id", "renamed_id"]])
            if withSupportingIndex {
                await workspace.run(observer, sql: "SELECT COLUMN_NAME FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(child)' AND INDEX_NAME='new_support'")
                #expect(observer.runtime?.result?.rows == [["next_parent_id"]])
                await model.checkStatus()
                #expect(model.report?.outcome.executionId == report.outcome.executionId)
            }
            await workspace.closeMigration()
            await workspace.run(observer, sql: "DROP TABLE \(child)")
            try #require(observer.runtime?.queryFailure == nil)
        } catch {
            await workspace.closeMigration()
            await workspace.run(observer, sql: "DROP TABLE IF EXISTS \(child)")
            throw error
        }
    }

    private func dropIndependentColumn(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                       retainedRows: [[String?]], setAcceptance: (Bool) -> Void, confirmationCount: () -> Int) async throws {
        await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
        let model = try #require(workspace.structureEditor)
        try #require(model.columnDropAvailable && !model.destructiveAvailable && !model.conversionAvailable)
        model.draft = .init(columns: [], dropTable: true)
        #expect(model.tableDropAvailable && !model.canPreview)
        model.draft = .init(columns: [], changes: [.init(name: "calls", type: .init(kind: "text"))], allowDestructive: true, authoringVersion: 4)
        #expect(!model.canPreview)
        model.draft = .init(columns: [], changes: [.init(name: "calls", drop: true)])
        #expect(!model.canPreview)
        model.draft.allowDestructive = true
        try #require(model.canPreview && model.draft.authoringVersion == 4)
        let count = confirmationCount()
        await model.preparePreview()
        let plan = try #require(model.preview)
        #expect(plan.matchesMariaDBColumnDrop(model.draft) && !model.canValidateData && confirmationCount() == count)
        setAcceptance(false)
        await model.apply()
        #expect(model.outcome == nil && model.preview == plan && confirmationCount() == count + 1)
        await workspace.run(sql, sql: "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)' AND COLUMN_NAME='calls'")
        #expect(sql.runtime?.result?.rows == [["1"]])
        setAcceptance(true)
        await model.apply()
        let outcome = try #require(model.outcomeReview?.outcome)
        #expect(outcome.state == "applied" && outcome.observed?.columns.contains { $0.name == "calls" } == false && !model.canApply)
        #expect(outcome.observed?.requiresDestructiveAuthoring == false && confirmationCount() == count + 3)
        await model.checkExecutionStatus()
        #expect(model.outcomeReview?.outcome.planId == plan.id)
        await workspace.closeTableStructure()
        await workspace.run(sql, sql: "SELECT id,payload,n,HEX(b),j FROM \(table) ORDER BY id")
        #expect(sql.runtime?.result?.rows == retainedRows)
    }

    private func dropIndependentTable(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String,
                                      setAcceptance: (Bool) -> Void) async throws {
        let create = "CREATE TABLE `\(table)` (id INT PRIMARY KEY, exact BIGINT) ENGINE=InnoDB"
        await workspace.run(target, sql: create)
        try #require(target.runtime?.queryFailure == nil)
        do {
            await workspace.run(target, sql: "INSERT INTO `\(table)` VALUES (1,9223372036854775807)")
            try #require(target.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            #expect(model.tableDropAvailable && !model.destructiveAvailable)
            model.draft = .init(columns: [], allowDestructive: true, dropTable: true)
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.sql == ["SET STATEMENT lock_wait_timeout=5 FOR\nDROP TABLE `\(schema)`.`\(table)`;"])
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview?.id == plan.id)
            setAcceptance(true)
            await model.apply()
            let applied = try #require(model.outcome)
            try #require(applied.state == "applied" && applied.droppedTarget && applied.observed == nil)
            #expect(model.targetWasDropped && !model.canApply)
            await workspace.run(target, sql: create)
            try #require(target.runtime?.queryFailure == nil)
            await workspace.run(target, sql: "INSERT INTO `\(table)` VALUES (5,-9223372036854775808)")
            try #require(target.runtime?.queryFailure == nil)
            await model.checkExecutionStatus()
            #expect(model.outcome == applied)
            await model.load()
            #expect(model.outcome == applied && model.targetWasDropped)
            await workspace.run(target, sql: "SELECT id,exact FROM `\(table)`")
            #expect(target.runtime?.result?.rows == [["5", "-9223372036854775808"]])
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE `\(table)`")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS `\(table)`")
            throw error
        }
    }

    private func changeAutoIncrement(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String,
                                     enabling: Bool, setAcceptance: (Bool) -> Void) async throws {
        let quoted = "`\(table)`"
        let identity = enabling ? "" : " AUTO_INCREMENT"
        await workspace.run(target, sql: "CREATE TABLE \(quoted) (id BIGINT NOT NULL\(identity) COMMENT 'retained column' PRIMARY KEY, amount DECIMAL(65,38), bytes VARBINARY(12)) ENGINE=InnoDB")
        try #require(target.runtime?.queryFailure == nil)
        do {
            await workspace.run(target, sql: "INSERT INTO \(quoted) (id, amount, bytes) VALUES (-7,NULL,NULL),(42,0.12345678901234567890123456789012345678,X'00FF'),(9007199254740993,NULL,'')")
            try #require(target.runtime?.queryFailure == nil)
            let projection = "SELECT id,CAST(amount AS CHAR),HEX(bytes) FROM \(quoted) ORDER BY id"
            await workspace.run(target, sql: projection)
            let rows = try #require(target.runtime?.result?.rows)
            #expect(rows == [["-7", nil, nil], ["42", "0.12345678901234567890123456789012345678", "00FF"], ["9007199254740993", nil, ""]])
            await workspace.run(target, sql: "SELECT LAST_INSERT_ID(77)")
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            let candidate = enabling ? model.mariaDBAutoIncrementEnableColumn : model.mariaDBAutoIncrementRemovalColumn
            #expect(candidate?.name == "id" && !model.destructiveAvailable)
            model.draft = .init(columns: [], changes: [.init(name: "id", identity: .init(kind: enabling ? "autoIncrement" : "none"))], authoringVersion: 4)
            #expect(!model.canPreview)
            model.draft.allowDestructive = true
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview)
            if enabling {
                #expect(plan.matchesMariaDBAutoIncrementEnable(model.draft, baseline: baseline))
                #expect(plan.consequences.first?.message.contains("largest existing key at Apply") == true)
                #expect(plan.risks.contains { $0.contains("NO_AUTO_VALUE_ON_ZERO") })
            } else {
                #expect(plan.matchesMariaDBAutoIncrementRemoval(model.draft, baseline: baseline))
            }
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview?.id == plan.id)
            setAcceptance(true)
            await model.apply()
            let applied = try #require(model.outcome)
            try #require(applied.state == "applied" && applied.steps.allSatisfy { $0.state == "applied" && $0.message?.isEmpty != false })
            if enabling { try #require(applied.observed?.target == baseline.target && applied.refreshError == nil) }
            await model.checkExecutionStatus()
            #expect(model.outcome?.executionId == applied.executionId && model.outcome?.planId == plan.id)
            await workspace.run(target, sql: projection)
            #expect(target.runtime?.result?.rows == rows)
            await workspace.run(target, sql: "SELECT LAST_INSERT_ID()")
            #expect(target.runtime?.result?.rows == [["77"]])
            await workspace.run(target, sql: "INSERT INTO \(quoted) (amount, bytes) VALUES (NULL, NULL)")
            if enabling {
                try #require(target.runtime?.queryFailure == nil)
                await workspace.run(target, sql: "SELECT CAST(LAST_INSERT_ID() AS CHAR)")
                #expect(target.runtime?.result?.rows == [["9007199254740994"]])
                await workspace.run(target, sql: projection)
                #expect(target.runtime?.result?.rows == rows + [["9007199254740994", nil, nil]])
            } else {
                #expect(target.runtime?.queryFailure != nil)
                await workspace.run(target, sql: "INSERT INTO \(quoted) (id, amount, bytes) VALUES (50, NULL, NULL)")
                try #require(target.runtime?.queryFailure == nil)
            }
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(quoted)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(quoted)")
            throw error
        }
    }

    private func convertSignedness(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                   setAcceptance: (Bool) -> Void) async throws {
        await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, amount BIGINT(20) NULL COMMENT 'retained', bytes VARBINARY(8)) ENGINE=InnoDB")
        try #require(sql.runtime?.queryFailure == nil)
        do {
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES (1,9223372036854775807,X'00FF'),(2,NULL,NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            #expect(model.mariaDBSignednessAvailable && !model.destructiveAvailable && !model.conversionAvailable)
            #expect(baseline.columns.map(\.unsigned) == [nil, false, nil])
            model.draft = .init(columns: [], changes: [.init(name: "amount", type: .init(kind: "bigint"), unsigned: true)], allowDestructive: true)
            #expect(!model.canPreview)
            model.draft = .init(columns: [], changes: [.init(name: "amount", unsigned: true)], allowDestructive: true)
            try #require(model.canPreview && model.draft.authoringVersion == 4)
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.matchesMariaDBSignedness(model.draft, baseline: baseline))
            try #require(model.canValidateData)
            await model.validateData()
            try #require(model.validation?.checks.first?.state == "passed" && model.validation?.checks.first?.invalidRows == "0")
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview == plan)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcomeReview?.outcome)
            #expect(outcome.state == "applied" && outcome.steps.allSatisfy { $0.state == "applied" && ($0.message?.isEmpty ?? true) })
            #expect(outcome.observed?.columns.map(\.unsigned) == [nil, true, nil])
            await model.checkExecutionStatus()
            #expect(model.error == nil && model.outcomeReview?.outcome.planId == plan.id)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "SELECT id,amount,HEX(bytes) FROM \(table) ORDER BY id")
            #expect(sql.runtime?.result?.rows == [["1", "9223372036854775807", "00FF"], ["2", nil, nil]])
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func editSQLResult(_ workspace: ApplicationWorkspace, target: SQLDocument, observer: SQLDocument,
                               table: String, decimal: String, json: String, setAcceptance: (Bool) -> Void,
                               confirmations: () -> [OperationConfirmation]) async throws {
        await workspace.run(target, sql: "SELECT payload AS shown,j,b,n,id AS original_id,calls FROM \(table) WHERE id=1")
        let grid = try #require(target.grid)
        let originalSession = try #require(target.runtime?.sessionId)
        let executions = target.executions.map(\.id)
        try #require(grid.querySource?.isEditable == true && grid.canEditRow(0))
        #expect(grid.columns.map(\.name) == ["shown", "j", "b", "n", "original_id", "calls"])
        #expect(!grid.supportsRowInsertionAndDeletion)
        grid.set(.null, row: 0, column: 0)
        let request = grid.request()
        #expect(request.sourceServerIdentity?.utf8.count == 64)
        #expect(request.columns.map(\.name) == ["id", "payload", "n", "b", "j", "calls"])
        #expect(request.changes.first?.original == [.init(kind: "text", value: "1"), .init(kind: "text", value: ""),
            .init(kind: "text", value: decimal), .init(kind: "binary", value: "AP8="), .init(kind: "text", value: json),
            .init(kind: "text", value: "0")])
        #expect(request.changes.first?.values == [.init(column: "payload", value: .null)])
        await workspace.previewGrid(target)
        try #require(grid.preview != nil && grid.error == nil)

        let reviewCount = confirmations().count
        setAcceptance(false)
        let declined = await workspace.applyGrid(target)
        #expect(!declined && grid.pendingCount == 1)
        #expect(confirmations().count == reviewCount + 1 && confirmations().last?.operations.first?.changes == request)
        await workspace.run(observer, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(observer.runtime?.result?.rows == [[""]])

        setAcceptance(true)
        let applied = await workspace.applyGrid(target)
        try #require(applied)
        #expect(target.grid === grid && grid.resultIsStale && grid.pendingCount == 0)
        #expect(target.runtime?.sessionId == originalSession && target.executions.map(\.id) == executions)
        await workspace.run(observer, sql: "SELECT payload,n,HEX(b),j FROM \(table) WHERE id=1")
        #expect(observer.runtime?.result?.rows == [[nil, decimal, "00FF", json]])

        await workspace.run(target, sql: "SELECT id,payload FROM \(table)")
        #expect(target.grid?.querySource?.canOpenRow == true && target.grid?.canEdit == false)
        await workspace.run(target, sql: "START TRANSACTION")
        await workspace.run(target, sql: "SELECT * FROM \(table)")
        #expect(target.runtime?.transactionStatus == .transaction && target.grid == nil)
        await workspace.run(target, sql: "ROLLBACK")
    }

    private func rebuildMixed(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                              changesOrder: Bool, setAcceptance: (Bool) -> Void) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBMixedRebuildCapability))
        #expect(!service.capabilities.contains(structureMariaDBMixedReorderCapability))
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, label VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, notes TEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL, b VARBINARY(16) DEFAULT NULL, amount DECIMAL(50,20), KEY amount_index(amount)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='retained definition'")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES(1,_utf8mb4 0xF09F8C8D0020,_utf8mb4 0xE282AC2020,X'00FF',123456789012345678901234567890.12345678901234567890),(2,NULL,'',X'',NULL),(3,NULL,'',X'',NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            let rows = "SELECT id,HEX(label),HEX(notes),HEX(b),CAST(amount AS CHAR) FROM \(table) ORDER BY id"
            await workspace.run(sql, sql: rows)
            let original = try #require(sql.runtime?.result?.rows)
            #expect(original.first == ["1", "F09F8C8D0020", "E282AC2020", "00FF", "123456789012345678901234567890.12345678901234567890"])
            await workspace.run(sql, sql: "SHOW CREATE TABLE \(table)")
            let definition = try #require(sql.runtime?.result?.rows)
            await workspace.openTableStructure(.init(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            try #require(model.mariaDBMixedRebuildAvailable && !model.mariaDBNumericRebuildAvailable && !model.reconstructionAvailable)
            #expect(!model.draft.mariaDBMixedRebuild)
            let expectedOrder = ["id", "b", "label", "notes", "amount"]
            if changesOrder {
                try #require(model.mariaDBMixedReorderAvailable)
                model.selectMariaDBMixedReorder(true)
                #expect(model.draft.isMariaDBMixedReorder && !model.canPreview)
                model.moveReconstructionColumn(at: 3, by: -1)
                model.moveReconstructionColumn(at: 2, by: -1)
                #expect(model.draft.columnOrder == expectedOrder)
                let document = StructureDraftDocument(engine: .mariadb, target: model.target, draft: model.draft)
                #expect(document.formatVersion == StructureDraftDocument.mariaDBMixedReorderFormatVersion)
                let encoded = try StructureDraftStore.text(document)
                #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(encoded.utf8)) == document)
            } else {
                model.selectMariaDBMixedRebuild(true)
                #expect(model.draft.mariaDBMixedRebuild && !model.canPreview)
            }
            model.draft.allowDestructive = true
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Mixed layout preview missing"))
            #expect(plan.matchesMariaDBMixedRebuild(model.draft, baseline: baseline) && !model.canValidateData)
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview == plan)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome)
            let observed = try #require(outcome.observed)
            try #require(outcome.state == "applied" && (observed.fingerprint != baseline.fingerprint) == changesOrder && outcome.refreshError == nil)
            #expect(outcome.observed?.mariaDBMixedRebuildAvailable == nil)
            await model.checkExecutionStatus()
            #expect(model.outcome == outcome && model.error == nil)
            await workspace.run(sql, sql: rows)
            #expect(sql.runtime?.result?.rows == original)
            if changesOrder {
                #expect(observed.columns.map(\.name) == expectedOrder)
                await workspace.run(sql, sql: "SELECT * FROM \(table) ORDER BY id")
                #expect(sql.runtime?.result?.columns?.map(\.name) == expectedOrder)
            } else {
                await workspace.run(sql, sql: "SHOW CREATE TABLE \(table)")
                #expect(sql.runtime?.result?.rows == definition)
            }
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func reconstructNumeric(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String,
                                    setAcceptance: (Bool) -> Void, confirmations: () -> [OperationConfirmation], rebuildOnly: Bool) async throws {
        do {
            await workspace.run(target, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, a BIGINT UNSIGNED NOT NULL DEFAULT 18446744073709551615, b INT DEFAULT NULL COMMENT 'retained comment', c DECIMAL(40,12), secret SMALLINT DEFAULT -7 INVISIBLE, KEY retained (b,a)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC")
            try #require(target.runtime?.queryFailure == nil && target.localError == nil)
            await workspace.run(target, sql: "INSERT INTO \(table)(id,a,b,c,secret) VALUES (1,18446744073709551615,NULL,12345678901234567890.123456789012,-7),(2,9007199254740993,-8,NULL,NULL)")
            try #require(target.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table"), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            try #require(!model.reconstructionAvailable)
            let original = ["id", "a", "b", "c", "secret"]
            let expectedOrder = rebuildOnly ? original : ["id", "b", "a", "c", "secret"]
            let definition: [[String?]]?
            if rebuildOnly {
                try #require(model.mariaDBNumericRebuildAvailable)
                await workspace.run(target, sql: "SHOW CREATE TABLE \(table)")
                definition = try #require(target.runtime?.result?.rows)
                model.draft = .init(columns: [], reconstruct: true)
                #expect(!model.canPreview)
                model.draft.allowDestructive = true
                model.draft.columnOrder = original
                #expect(!model.canPreview)
                model.draft.columnOrder = nil
            } else {
                definition = nil
                try #require(model.mariaDBNumericReorderAvailable)
                model.draft = .init(columns: [], allowDestructive: true, columnOrder: original)
                #expect(!model.canPreview)
                model.moveReconstructionColumn(at: 2, by: -1)
                model.draft.allowDestructive = true
                #expect(model.draft.columnOrder == expectedOrder)
            }
            try #require(model.canPreview)
            let reviewCount = confirmations().count
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing numeric reconstruction plan"))
            if rebuildOnly {
                #expect(plan.matchesMariaDBNumericRebuild(model.draft, baseline: baseline))
            } else {
                #expect(plan.sql.count == 1 && plan.sql[0].hasSuffix("MODIFY COLUMN `b` int(11) DEFAULT NULL COMMENT 'retained comment' AFTER `id`, FORCE, ALGORITHM=INPLACE, LOCK=NONE;"))
            }
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.outcome == nil && confirmations().count == reviewCount + 1)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome)
            try #require(outcome.state == "applied" && outcome.steps.allSatisfy { $0.state == "applied" && $0.message?.isEmpty != false })
            #expect(outcome.observed?.columns.map(\.name) == expectedOrder)
            await model.checkExecutionStatus()
            #expect(model.error == nil && model.outcome?.executionId == outcome.executionId &&
                model.outcome?.planId == plan.id && model.preview == nil)
            await workspace.run(target, sql: "SELECT id,a,b,c,secret FROM \(table) ORDER BY id")
            #expect(target.runtime?.result?.rows == [["1", "18446744073709551615", nil, "12345678901234567890.123456789012", "-7"], ["2", "9007199254740993", "-8", nil, nil]])
            await workspace.run(target, sql: "SELECT * FROM \(table) ORDER BY id")
            #expect(target.runtime?.result?.columns?.map(\.name) == Array(expectedOrder.dropLast()))
            if let definition {
                await workspace.run(target, sql: "SHOW CREATE TABLE \(table)")
                #expect(target.runtime?.result?.rows == definition)
            }
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(table)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func widenVarchar(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                              setAcceptance: (Bool) -> Void) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBVarcharWidenCapability))
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT, label VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, b VARBINARY(8), KEY retained(id)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES(1,_utf8mb4 0xF09F8C8D2020,X'00FF'),(2,NULL,X''),(2,NULL,X''),(3,'',NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            let projection = "SELECT CAST(id AS CHAR),HEX(label),HEX(b),CHARSET(label),COLLATION(label) FROM \(table) ORDER BY id"
            await workspace.run(sql, sql: projection)
            let original = try #require(sql.runtime?.result?.rows)
            #expect(original.first == ["1", "F09F8C8D2020", "00FF", "utf8mb4", "utf8mb4_bin"])
            await workspace.openTableStructure(.init(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            try #require(model.mariaDBVarcharWidenColumns.map(\.name) == ["label"] && !model.destructiveAvailable)
            #expect(!model.draft.mariaDBVarcharWiden)
            model.selectMariaDBVarcharWidenColumn("label")
            model.draft.changes?[0].type?.length = 64
            #expect(!model.canPreview)
            model.draft.changes?[0].type?.length = 63
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.matchesMariaDBVarcharWiden(model.draft, baseline: baseline) && !model.canValidateData)
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview == plan)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome)
            try #require(outcome.state == "applied" && outcome.observed?.columns[1].nativeType == "varchar(63)" && outcome.refreshError == nil)
            #expect(outcome.observed?.hasMariaDBVarcharWidenEvidence == false)
            await model.checkExecutionStatus()
            #expect(model.outcome == outcome && model.error == nil)
            await workspace.run(sql, sql: projection)
            #expect(sql.runtime?.result?.rows == original)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func convertCharset(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                setAcceptance: (Bool) -> Void) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBCharsetCapability))
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id BIGINT PRIMARY KEY, label VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, b VARBINARY(8), KEY retained(b)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES(1,CONVERT(X'E282ACC3A92020' USING utf8mb4),X'00FF'),(2,NULL,X''),(3,'',NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            let projection = "SELECT CAST(id AS CHAR),HEX(label),HEX(b),CHARSET(label),COLLATION(label) FROM \(table) ORDER BY id"
            await workspace.run(sql, sql: projection)
            let original = try #require(sql.runtime?.result?.rows)
            #expect(original.first == ["1", "E282ACC3A92020", "00FF", "utf8mb4", "utf8mb4_bin"])
            await workspace.openTableStructure(.init(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            let baseline = try #require(model.baseline)
            try #require(model.mariaDBCharsetColumns.map(\.name) == ["label"] && !model.destructiveAvailable)
            model.draft = .init(columns: [], changes: [MariaDBStructureCharset.latin1.change(column: "label")], authoringVersion: 4)
            #expect(!model.canPreview)
            model.draft.allowDestructive = true
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.matchesMariaDBCharset(model.draft, baseline: baseline))
            setAcceptance(false)
            await model.validateData()
            #expect(model.validation == nil && model.preview == plan)
            setAcceptance(true)
            await model.validateData()
            let reviewed = try #require(model.validation)
            #expect(reviewed.checks.first?.state == "passed" && reviewed.checks.first?.invalidRows == "0")
            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview == plan)
            setAcceptance(true)
            await workspace.run(sql, sql: projection)
            #expect(sql.runtime?.result?.rows == original)
            await model.apply()
            let outcome = try #require(model.outcome)
            try #require(outcome.state == "applied" && outcome.observed != nil && outcome.refreshError == nil)
            await model.checkExecutionStatus()
            #expect(model.outcome == outcome && model.outcomeReview?.validation == reviewed && model.error == nil)
            await workspace.run(sql, sql: projection)
            #expect(sql.runtime?.result?.rows == [
                ["1", "80E92020", "00FF", "latin1", "latin1_bin"],
                ["2", nil, "", "latin1", "latin1_bin"], ["3", "", nil, "latin1", "latin1_bin"],
            ])
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func changeCollation(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                 setAcceptance: (Bool) -> Void, confirmationCount: () -> Int) async throws {
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, label VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, b VARBINARY(8)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES (1,CONVERT(X'C3A9' USING utf8mb4),X'00FF'),(2,CONVERT(X'65CC81' USING utf8mb4),X''),(3,CONVERT(X'F09F8C8D2020' USING utf8mb4),NULL),(4,NULL,X''),(5,'',NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "SELECT original.label = decomposed.label FROM \(table) AS original JOIN \(table) AS decomposed ON original.id=1 AND decomposed.id=2")
            #expect(sql.runtime?.result?.rows == [["0"]])
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table"), create: false)
            let model = try #require(workspace.structureEditor)
            let column = try #require(model.mariaDBCollationColumns.first, Comment(rawValue: model.error ?? "Missing independent collation source"))
            #expect(model.mariaDBCollationColumns.count == 1 && column.name == "label" && column.mariaDBCollation == "utf8mb4_bin")
            #expect(!model.destructiveAvailable && !model.reconstructionAvailable)
            model.draft = .init(columns: [], changes: [.init(name: column.name, collation: .init(schema: "", name: "utf8mb4_unicode_ci"))])
            #expect(!model.canPreview)
            model.draft.allowDestructive = true
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing collation Preview"))
            #expect(plan.consequences.map(\.kind) == ["typeConversion"])
            let beforeConfirmation = confirmationCount()
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.outcome == nil && confirmationCount() == beforeConfirmation + 1)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome, Comment(rawValue: model.error ?? "Missing collation receipt"))
            try #require(outcome.state == "applied" && outcome.steps.map(\.state) == ["applied"] && outcome.steps[0].message == nil)
            await model.checkExecutionStatus()
            #expect(model.outcome?.executionId == outcome.executionId && model.outcome?.planId == plan.id)
            await workspace.run(sql, sql: "SELECT HEX(label),HEX(b),COLLATION(label),CHARSET(label) FROM \(table) ORDER BY id")
            #expect(sql.runtime?.result?.rows == [
                ["C3A9", "00FF", "utf8mb4_unicode_ci", "utf8mb4"], ["65CC81", "", "utf8mb4_unicode_ci", "utf8mb4"],
                ["F09F8C8D2020", nil, "utf8mb4_unicode_ci", "utf8mb4"], [nil, "", "utf8mb4_unicode_ci", "utf8mb4"],
                ["", nil, "utf8mb4_unicode_ci", "utf8mb4"],
            ])
            await workspace.run(sql, sql: "SELECT original.label = decomposed.label FROM \(table) AS original JOIN \(table) AS decomposed ON original.id=1 AND decomposed.id=2")
            #expect(sql.runtime?.result?.rows == [["1"]])
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func appendStoredColumn(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                    setAcceptance: (Bool) -> Void, confirmationCount: () -> Int) async throws {
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, n BIGINT, b VARBINARY(8), KEY retained(b)) ENGINE=InnoDB")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES (1,9007199254740993,X'00FF'),(2,NULL,X''),(3,-7,NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table"), create: false)
            let model = try #require(workspace.structureEditor)
            try #require(model.mariaDBStoredAppendAvailable)
            let column = StructureColumn(name: "computed", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"),
                generated: .init(storage: "stored", expression: "(`id` * 2) + `n`"))
            model.draft = .init(columns: [column])
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing stored-column COPY preview"))
            #expect(plan.destructive == true && plan.consequences.map(\.kind) == ["valueGeneration"])
            #expect(plan.sql.first?.hasSuffix(" STORED, ALGORITHM=COPY, LOCK=EXCLUSIVE;") == true)
            let beforeConfirmation = confirmationCount()
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.outcome == nil && confirmationCount() == beforeConfirmation + 1)
            await workspace.run(sql, sql: "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)' AND COLUMN_NAME='computed'")
            #expect(sql.runtime?.result?.rows == [["0"]])
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome, Comment(rawValue: model.error ?? "Missing stored-column COPY receipt"))
            try #require(outcome.state == "applied" && outcome.steps.map(\.state) == ["applied"])
            #expect(outcome.observed?.columns.last?.name == "computed" && outcome.refreshError == nil)
            await model.checkExecutionStatus()
            #expect(model.outcome?.executionId == outcome.executionId && model.outcome?.planId == plan.id)
            await workspace.run(sql, sql: "SELECT id,CAST(n AS CHAR),HEX(b),CAST(computed AS CHAR) FROM \(table) ORDER BY id")
            #expect(sql.runtime?.result?.rows == [["1", "9007199254740993", "00FF", "9007199254740995"], ["2", nil, "", nil], ["3", "-7", nil, "-1"]])
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func changeVirtualExpression(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID, schema: String, table: String,
                                         setAcceptance: (Bool) -> Void, confirmationCount: () -> Int) async throws {
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(n INT, g BIGINT GENERATED ALWAYS AS (n+1) VIRTUAL, b VARBINARY(8)) ENGINE=InnoDB")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            await workspace.run(sql, sql: "INSERT INTO \(table)(n,b) VALUES (4,X'00FF'),(4,X'00FF'),(NULL,X''),(NULL,NULL)")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table"), create: false)
            let model = try #require(workspace.structureEditor)
            let column = try #require(model.mariaDBVirtualExpressionColumn)
            #expect(column.name == "g" && column.nativeType == "bigint(20)")
            #expect(!model.destructiveAvailable && !model.reconstructionAvailable)
            model.draft = .init(columns: [], changes: [.init(name: column.name, generated: .init(storage: "virtual", expression: "`n` + 2"))])
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing VIRTUAL expression Preview"))
            #expect(plan.consequences.map(\.kind) == ["valueGeneration"])
            let beforeConfirmation = confirmationCount()
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.outcome == nil && confirmationCount() == beforeConfirmation + 1)
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcome, Comment(rawValue: model.error ?? "Missing VIRTUAL expression receipt"))
            try #require(outcome.state == "applied" && outcome.steps.map(\.state) == ["applied"])
            #expect(outcome.observed?.columns.first(where: { $0.name == "g" })?.nativeType == "bigint(20)")
            await model.checkExecutionStatus()
            #expect(model.outcome?.executionId == outcome.executionId && model.outcome?.planId == plan.id)
            await workspace.run(sql, sql: "SELECT n,g,HEX(b) FROM \(table) ORDER BY n,HEX(b)")
            #expect(sql.runtime?.result?.rows == [[nil, nil, nil], [nil, nil, ""], ["4", "6", "00FF"], ["4", "6", "00FF"]])
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func backfill(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String,
                          setAcceptance: (Bool) -> Void, confirmations: () -> [OperationConfirmation]) async throws {
        do {
            await workspace.run(target, sql: "CREATE TABLE \(table)(id BIGINT, payload BLOB) ENGINE=InnoDB")
            try #require(target.runtime?.queryFailure == nil && target.localError == nil)
            await workspace.run(target, sql: "INSERT INTO \(table) VALUES (4,X'00FF'),(4,X'00FF')")
            try #require(target.runtime?.queryFailure == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table"), create: false)
            let model = try #require(workspace.structureEditor)
            try #require(model.mariaDBRequiredBackfillAvailable && !model.reconstructionAvailable && !model.destructiveAvailable)
            model.draft = .init(columns: [], allowDestructive: true, columnOrder: ["payload", "id"], reconstruct: true)
            #expect(!model.canPreview)
            model.draft = .init(columns: [.init(name: "required", type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none"))],
                                allowDestructive: true, backfills: [.init(column: "required", expression: "`id` + 1")])
            let originalCount = confirmations().count
            await model.preparePreview()
            let plan = try #require(model.preview)
            try #require(plan.sql.count == 3 && plan.sql[1].contains("SET `required` = (`id` + 1)") && !model.canValidateData)
            #expect(confirmations().count == originalCount && plan.validationChecks.first?.unavailableReason != nil)
            setAcceptance(false)
            await model.apply()
            #expect(model.preview == plan && model.outcome == nil && confirmations().count == originalCount + 1)
            await workspace.run(target, sql: "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)' AND COLUMN_NAME='required'")
            #expect(target.runtime?.result?.rows == [["0"]])
            setAcceptance(true)
            await model.apply()
            let outcome = try #require(model.outcomeReview?.outcome)
            try #require(outcome.state == "applied" && outcome.steps.count == 3 && outcome.steps.allSatisfy { $0.state == "applied" && $0.message?.isEmpty != false })
            await model.checkExecutionStatus()
            #expect(model.outcome?.executionId == outcome.executionId && model.preview == nil)
            await workspace.run(target, sql: "SELECT id,HEX(payload),required FROM \(table)")
            #expect(target.runtime?.result?.rows == [["4", "00FF", "5"], ["4", "00FF", "5"]])
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(table)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func explicitCreate(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, stem: String,
                                setAcceptance: (Bool) -> Void) async throws {
        for storage in ["MyISAM", "Aria"] {
            let table = stem + "_" + storage.lowercased()
            do {
                await workspace.openTableStructure(CatalogNode(profileID: profile, name: schema, kind: .schema, schema: schema), create: true)
                let model = try #require(workspace.structureEditor)
                model.table = table
                await model.load()
                try #require(model.error == nil && model.mariaDBExplicitCreateAvailable && !model.destructiveAvailable)
                model.draft = .init(columns: [
                    .init(name: "z", type: .init(kind: "integer"), nullable: false, default: .init(kind: "none")),
                    .init(name: "a", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))
                ], mariaDBCreateEngine: storage)
                await model.preparePreview()
                let plan = try #require(model.preview)
                #expect(plan.sql.count == 1 && plan.sql[0].contains("ENGINE=" + storage))
                setAcceptance(false)
                await model.apply()
                #expect(model.preview == plan && model.outcome == nil)
                await workspace.run(target, sql: "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)'")
                #expect(target.runtime?.result?.rows == [["0"]])
                setAcceptance(true)
                await model.apply()
                let outcome = try #require(model.outcome)
                try #require(outcome.state == "applied" && outcome.steps.allSatisfy { $0.message?.isEmpty != false })
                #expect(outcome.observed?.advanced?.nontransactional == true && outcome.observed?.columns.map(\.name) == ["z", "a"])
                await model.checkExecutionStatus()
                #expect(model.outcome?.executionId == outcome.executionId)
                await model.load()
                try #require(model.error == nil && model.baseline?.advanced?.nontransactional == true && !model.create)
                #expect(model.baseline?.advanced?.operations.allSatisfy { !$0.available } == true && !model.canPreview)
                await workspace.run(target, sql: "START TRANSACTION")
                await workspace.run(target, sql: "INSERT INTO \(table)(z) VALUES(17)")
                try #require(target.runtime?.queryFailure == nil)
                await workspace.run(target, sql: "ROLLBACK")
                await workspace.run(target, sql: "SELECT z,a FROM \(table)")
                #expect(target.runtime?.result?.rows == [["17", nil]])
                await workspace.closeTableStructure()
                await workspace.run(target, sql: "DROP TABLE \(table)")
                try #require(target.runtime?.queryFailure == nil)
            } catch {
                setAcceptance(true)
                await workspace.closeTableStructure()
                await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
                throw error
            }
        }
    }

    private func appendTimestampHistory(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID,
                                        schema: String, table: String, setAcceptance: (Bool) -> Void,
                                        confirmations: () -> [OperationConfirmation]) async throws {
        func run(_ statement: String) async throws {
            await workspace.run(sql, sql: statement)
            try #require(sql.localError == nil && sql.runtime?.queryFailure == nil)
        }
        try await run("SELECT @@GLOBAL.system_versioning_alter_history")
        let modeRows = try #require(sql.runtime?.result?.rows)
        let originalMode = try #require(modeRows.first?.first.flatMap { $0 })
        try #require(["ERROR", "KEEP"].contains(originalMode))
        let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table")
        do {
            try await run("SET GLOBAL system_versioning_alter_history=ERROR")
            try await run("SET SESSION system_versioning_alter_history=ERROR")
            try await run("CREATE TABLE \(table)(id INT PRIMARY KEY, raw VARBINARY(8), KEY keep_raw(raw)) ENGINE=InnoDB WITH SYSTEM VERSIONING")
            try await run("INSERT INTO \(table) VALUES(1,X'00FF'),(2,X''),(3,NULL)")
            try await run("UPDATE \(table) SET raw=NULL WHERE id=1")
            try await run("DELETE FROM \(table) WHERE id=2")
            let witness = "SELECT id,HEX(raw),CAST(UNIX_TIMESTAMP(ROW_START) AS CHAR),CAST(UNIX_TIMESTAMP(ROW_END) AS CHAR) FROM \(table) FOR SYSTEM_TIME ALL ORDER BY id,ROW_START"
            try await run(witness)
            let before = try #require(sql.runtime?.result?.rows)
            try #require(before.count == 4)

            await workspace.openTableStructure(node, create: false)
            let refused = try #require(workspace.structureEditor)
            #expect(!refused.mariaDBTimestampHistoryAppendAvailable && refused.baseline == nil &&
                refused.error?.contains("system_versioning_alter_history=KEEP") == true)
            await workspace.closeTableStructure()

            try await run("SET GLOBAL system_versioning_alter_history=KEEP")
            await workspace.openTableStructure(node, create: false)
            let model = try #require(workspace.structureEditor)
            let source = try #require(model.baseline, Comment(rawValue: model.error ?? "Missing original history table"))
            try #require(model.mariaDBTimestampHistoryAppendAvailable)
            try await run("SELECT @@SESSION.system_versioning_alter_history")
            #expect(sql.runtime?.result?.rows == [["ERROR"]])
            model.beginMariaDBTimestampHistoryAppend()
            #expect(!model.canPreview)
            for name in ["ROW_START", "row_end", "ID", "with space"] {
                model.draft.columns[0].name = name
                #expect(!model.canPreview)
            }
            model.draft.columns[0].name = "extra"
            try #require(model.canPreview)
            let document = model.portableDraft
            let portable = try JSONEncoder().encode(document)
            let reopened = try JSONDecoder().decode(StructureDraftDocument.self, from: portable)
            #expect(document.formatVersion == 13 && reopened == document)
            #expect(!String(decoding: portable, as: UTF8.self).contains(source.fingerprint) &&
                !String(decoding: portable, as: UTF8.self).contains("ALTER TABLE"))
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed history append"))
            #expect(plan.matchesMariaDBTimestampHistoryAppend(model.draft, baseline: source))

            setAcceptance(false)
            await model.apply()
            #expect(model.outcome == nil && model.preview == plan)
            let disclosure = try #require(confirmations().last?.generatedPreview)
            #expect(disclosure.contains("system_versioning_alter_history=KEEP") && disclosure.contains("past versions expose the new column"))
            setAcceptance(true)
            try await run(witness)
            #expect(sql.runtime?.result?.rows == before)

            await model.apply()
            let receipt = try #require(model.outcome, Comment(rawValue: model.error ?? "Missing original history append receipt"))
            try #require(receipt.state == "applied" && receipt.steps == [.init(state: "applied")] &&
                receipt.observed?.matchesMariaDBTimestampHistoryAppendResult(source, column: model.draft.columns[0]) == true)
            await model.checkExecutionStatus()
            #expect(model.error == nil && model.outcome == receipt && !model.canApply)
            try await run(witness)
            #expect(sql.runtime?.result?.rows == before)
            try await run("SELECT COUNT(*),COUNT(extra) FROM \(table) FOR SYSTEM_TIME ALL")
            #expect(sql.runtime?.result?.rows == [["4", "0"]])

            await model.load()
            #expect(model.error == nil && model.historyReviews.last?.outcome == receipt && model.outcome == nil)
            #expect(model.baseline?.columns.last?.name == "extra" && !model.canApply && !model.canPreview)
            await workspace.closeTableStructure()
            try await run("DROP TABLE \(table)")
            try await run("SET GLOBAL system_versioning_alter_history=\(originalMode)")
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            await workspace.run(sql, sql: "SET GLOBAL system_versioning_alter_history=\(originalMode)")
            throw error
        }
    }

    private func createTimestampHistory(_ workspace: ApplicationWorkspace, sql: SQLDocument, profile: UUID,
                                        schema: String, table: String, setAcceptance: (Bool) -> Void,
                                        confirmations: () -> [OperationConfirmation]) async throws {
        do {
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: schema, kind: .schema, schema: schema), create: true)
            let model = try #require(workspace.structureEditor)
            model.table = table
            await model.load()
            let baseline = try #require(model.baseline)
            try #require(model.error == nil && model.mariaDBTimestampHistoryAvailable && !model.destructiveAvailable)
            model.draft = .init(columns: [
                .init(name: "id", type: .init(kind: "integer"), nullable: false, default: .init(kind: "none")),
                .init(name: "amount", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "null"))
            ], mariaDBTimestampHistory: true)
            #expect(!model.canPreview)
            model.draft.keys = [.init(action: "add", kind: "primary", name: "PRIMARY", columns: ["id"])]
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.matchesMariaDBTimestampHistory(model.draft, baseline: baseline))
            #expect(plan.consequences.map(\.message) == [structureMariaDBTimestampHistoryEffect])

            let confirmationCount = confirmations().count
            setAcceptance(false)
            await model.apply()
            #expect(confirmations().count == confirmationCount + 1)
            #expect(confirmations().last?.generatedPreview?.contains(structureMariaDBTimestampHistoryEffect) == true)
            #expect(model.preview == plan && model.outcome == nil)
            setAcceptance(true)
            await workspace.run(sql, sql: "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)'")
            #expect(sql.runtime?.result?.rows == [["0"]])

            await model.apply()
            let outcome = try #require(model.outcome)
            try #require(outcome.state == "applied" && outcome.observed?.mariaDBTimestampHistory == true && outcome.refreshError == nil)
            let created = StructureTarget(schema: schema, table: table, create: false)
            #expect(outcome.observed?.observesMariaDBTimestampHistory(target: created, draft: model.draft) == true)
            await model.checkExecutionStatus()
            #expect(model.error == nil && model.outcome == outcome)

            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES (1,9223372036854775807)")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "UPDATE \(table) SET amount=NULL WHERE id=1")
            try #require(sql.runtime?.queryFailure == nil)
            await workspace.run(sql, sql: "SELECT amount,CAST(ROW_START AS CHAR),CAST(ROW_END AS CHAR) FROM \(table) FOR SYSTEM_TIME ALL ORDER BY ROW_END")
            let rows = try #require(sql.runtime?.result?.rows)
            try #require(rows.count == 2 && rows.allSatisfy { $0.count == 3 })
            #expect(rows.map { $0[0] } == ["9223372036854775807", nil])
            #expect(rows[0][2] == rows[1][1] && rows[0][2] != nil && (rows[1][2] ?? "") > (rows[0][2] ?? ""))

            await model.load()
            try #require(model.error == nil && model.baseline?.observesMariaDBTimestampHistory(target: created) == true && !model.create)
            #expect(model.outcome == nil && model.historyReviews.last?.outcome == outcome)
            model.draft = .init(columns: [.init(name: "later", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))])
            #expect(!model.canPreview)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func appendNativeStorage(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, stem: String) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBNativeStorageAppendCapability))
        let fixtures = [("Aria", "ENGINE=Aria PAGE_CHECKSUM=1 ROW_FORMAT=PAGE TRANSACTIONAL=1"), ("MyISAM", "ENGINE=MyISAM ROW_FORMAT=FIXED")]
        for (engine, options) in fixtures {
            let table = stem + "_" + engine.lowercased()
            do {
                await workspace.run(target, sql: "CREATE TABLE \(table)(id BIGINT) \(options)")
                await workspace.run(target, sql: "INSERT INTO \(table) VALUES (NULL),(NULL),(9007199254740993)")
                try #require(target.runtime?.queryFailure == nil && target.localError == nil)
                await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
                let model = try #require(workspace.structureEditor)
                try #require(model.error == nil && model.mariaDBNativeStorageAppendAvailable && !model.destructiveAvailable)
                #expect(model.baseline?.mariaDBNativeStorageAppendEngine == engine)
                model.draft = .init(columns: [.init(name: "extra", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))],
                                    allowDestructive: true, authoringVersion: 4)
                await model.preparePreview()
                let plan = try #require(model.preview)
                #expect(plan.sql.count == 1 && plan.sql[0].hasSuffix("INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"))
                await model.apply()
                let outcome = try #require(model.outcome)
                try #require(outcome.state == "applied" && outcome.observed?.mariaDBNativeStorageAppendEngine == engine && outcome.refreshError == nil)
                await model.checkExecutionStatus()
                #expect(model.outcome == outcome && model.error == nil)
                await workspace.run(target, sql: "SELECT id,extra FROM \(table) ORDER BY id")
                #expect(target.runtime?.result?.rows == [[nil, nil], [nil, nil], ["9007199254740993", nil]])
                await workspace.closeTableStructure()
                await workspace.run(target, sql: "DROP TABLE \(table)")
                try #require(target.runtime?.queryFailure == nil)
            } catch {
                await workspace.closeTableStructure()
                await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
                throw error
            }
        }
    }

    private func narrowVarchar(_ workspace: ApplicationWorkspace, sql: SQLDocument, peer: SQLDocument, profile: UUID,
                               schema: String, table: String, setAcceptance: (Bool) -> Void,
                               confirmations: () -> [OperationConfirmation]) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBVarcharNarrowingCapability))
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY,label VARCHAR(63) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, payload VARBINARY(8), KEY keep_bytes(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES(1,REPEAT(_utf8mb4 0xF09F8C8D,32),X'00FF'),(2,NULL,NULL),(3,'',X''),(4,_utf8mb4 0x65CC810020,X'20')")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            let read = "SELECT id,HEX(label),HEX(payload) FROM \(table) ORDER BY id"
            await workspace.run(sql, sql: read)
            let original = try #require(sql.runtime?.result?.rows)
            try #require(original.count == 4)
            let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb)

            func prepare() async throws -> TableStructureEditorModel {
                await workspace.openTableStructure(node, create: false)
                let model = try #require(workspace.structureEditor)
                try #require(model.error == nil && !model.destructiveAvailable && model.mariaDBVarcharNarrowingColumns.map(\.name) == ["label"])
                #expect(model.mariaDBVarcharNarrowingColumns.first?.mariaDBVarcharNarrowingLengths == 1...62)
                model.selectMariaDBVarcharNarrowingColumn("label")
                model.draft.changes?[0].type?.length = 32
                #expect(!model.canPreview)
                model.draft.allowDestructive = true
                try #require(model.canPreview)
                let count = confirmations().count
                await model.preparePreview()
                let plan = try #require(model.preview)
                #expect(confirmations().count == count && model.validation == nil)
                #expect(plan.sql.first?.hasSuffix("varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;") == true)
                #expect(plan.validationChecks.map(\.id) == [mariaDBVarcharNarrowingCheckID])
                #expect(plan.validationChecks.first?.sql?.hasSuffix("WHERE CHAR_LENGTH(`label`) > 32;") == true)
                return model
            }

            let stopped = try await prepare()
            var count = confirmations().count
            setAcceptance(false)
            await stopped.validateData()
            #expect(stopped.validation == nil && confirmations().count == count + 1)
            #expect(confirmations().last?.operations.map(\.type) == ["structure.validate"])
            #expect(confirmations().last?.assessment.operations.map(\.kind) == ["read"])
            setAcceptance(true)
            await stopped.validateData()
            let passed = try #require(stopped.validation)
            #expect(passed.checks.first?.state == "passed" && passed.checks.first?.invalidRows == "0")
            await workspace.run(peer, sql: "INSERT INTO \(table) VALUES(5,REPEAT(' ',33),NULL)")
            try #require(peer.runtime?.queryFailure == nil && peer.localError == nil)
            count = confirmations().count
            await stopped.apply()
            let refused = try #require(stopped.outcome)
            try #require(refused.state == "failed" && refused.steps.map(\.state) == ["notStarted"] && refused.observed == nil)
            #expect(refused.steps.first?.message?.contains("character length") == true)
            #expect(confirmations().count == count + 2)
            #expect(confirmations().last?.operations.map(\.type) == ["structure.apply"])
            await stopped.checkExecutionStatus()
            #expect(stopped.error == nil && stopped.outcome == refused && stopped.outcomeReview?.validation == passed)
            await workspace.closeTableStructure()
            await workspace.run(peer, sql: "DELETE FROM \(table) WHERE id=5")
            try #require(peer.runtime?.queryFailure == nil && peer.localError == nil)

            let finished = try await prepare()
            await finished.validateData()
            let valid = try #require(finished.validation)
            #expect(valid.checks.first?.invalidRows == "0")
            await finished.apply()
            let applied = try #require(finished.outcome)
            try #require(applied.state == "applied" && applied.refreshError == nil && applied.observed?.columns[1].nativeType == "varchar(32)")
            #expect(applied.observed?.hasMariaDBVarcharNarrowingEvidence == false)
            await finished.checkExecutionStatus()
            #expect(finished.error == nil && finished.outcome == applied && finished.outcomeReview?.validation == valid)
            await workspace.run(sql, sql: read)
            #expect(sql.runtime?.result?.rows == original)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func narrowDecimal(_ workspace: ApplicationWorkspace, sql: SQLDocument, peer: SQLDocument, profile: UUID,
                               schema: String, table: String, setAcceptance: (Bool) -> Void,
                               confirmations: () -> [OperationConfirmation]) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBDecimalNarrowingCapability))
        do {
            await workspace.run(sql, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY,amount DECIMAL(50,20) DEFAULT NULL, payload VARBINARY(8), KEY keep_bytes(payload)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC")
            await workspace.run(sql, sql: "INSERT INTO \(table) VALUES(1,9999999999999999999999.99999999999999999900,X'00FF'),(2,NULL,NULL),(3,-0.12345678901234567800,X''),(4,0,X'20')")
            try #require(sql.runtime?.queryFailure == nil && sql.localError == nil)
            let read = "SELECT id,CAST(amount AS DECIMAL(50,20)),HEX(payload) FROM \(table) ORDER BY id"
            await workspace.run(sql, sql: read)
            let original = try #require(sql.runtime?.result?.rows)
            try #require(original.count == 4)
            let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb)

            func prepare() async throws -> TableStructureEditorModel {
                await workspace.openTableStructure(node, create: false)
                let model = try #require(workspace.structureEditor)
                try #require(model.error == nil && !model.destructiveAvailable && model.mariaDBDecimalNarrowingColumns.map(\.name) == ["amount"])
                #expect(model.mariaDBDecimalNarrowingColumns.first?.mariaDBDecimalNarrowingType == .init(kind: "numeric", precision: 50, scale: 20))
                model.selectMariaDBDecimalNarrowingColumn("amount")
                model.draft.changes?[0].type?.precision = 40
                model.draft.changes?[0].type?.scale = 18
                #expect(!model.canPreview)
                model.draft.allowDestructive = true
                try #require(model.canPreview)
                let count = confirmations().count
                await model.preparePreview()
                let plan = try #require(model.preview)
                #expect(confirmations().count == count && model.validation == nil)
                #expect(plan.sql.first?.hasSuffix("decimal(40,18) DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;") == true)
                #expect(plan.consequences.first?.message.contains("MariaDB can round even in strict mode.") == true)
                #expect(plan.validationChecks.map(\.id) == [mariaDBDecimalNarrowingCheckID])
                #expect(plan.validationChecks.first?.sql?.hasSuffix("OR `amount` <> TRUNCATE(`amount`,18);") == true)
                return model
            }

            let stopped = try await prepare()
            var count = confirmations().count
            setAcceptance(false)
            await stopped.validateData()
            #expect(stopped.validation == nil && confirmations().count == count + 1)
            #expect(confirmations().last?.operations.map(\.type) == ["structure.validate"])
            #expect(confirmations().last?.assessment.operations.map(\.kind) == ["read"])
            setAcceptance(true)
            await stopped.validateData()
            let passed = try #require(stopped.validation)
            #expect(passed.checks.first?.state == "passed" && passed.checks.first?.invalidRows == "0")
            await workspace.run(peer, sql: "INSERT INTO \(table) VALUES(5,0.12345678901234567891,NULL),(6,10000000000000000000000.00000000000000000000,X'AA')")
            try #require(peer.runtime?.queryFailure == nil && peer.localError == nil)
            count = confirmations().count
            await stopped.apply()
            let refused = try #require(stopped.outcome)
            try #require(refused.state == "failed" && refused.steps.map(\.state) == ["notStarted"] && refused.observed == nil)
            #expect(refused.steps.first?.message?.contains("rounding") == true)
            #expect(confirmations().count == count + 2)
            #expect(confirmations().last?.operations.map(\.type) == ["structure.apply"])
            await stopped.checkExecutionStatus()
            #expect(stopped.error == nil && stopped.outcome == refused && stopped.outcomeReview?.validation == passed)
            await workspace.closeTableStructure()
            await workspace.run(peer, sql: "DELETE FROM \(table) WHERE id IN (5,6)")
            try #require(peer.runtime?.queryFailure == nil && peer.localError == nil)

            let finished = try await prepare()
            await finished.validateData()
            let valid = try #require(finished.validation)
            #expect(valid.checks.first?.invalidRows == "0")
            await finished.apply()
            let applied = try #require(finished.outcome)
            try #require(applied.state == "applied" && applied.refreshError == nil && applied.observed?.columns[1].nativeType == "decimal(40,18)")
            #expect(applied.observed?.columns[1].editableType == .init(kind: "numeric", precision: 40, scale: 18))
            #expect(applied.observed?.hasMariaDBDecimalNarrowingEvidence == false)
            await finished.checkExecutionStatus()
            #expect(finished.error == nil && finished.outcome == applied && finished.outcomeReview?.validation == valid)
            await workspace.run(sql, sql: read)
            #expect(sql.runtime?.result?.rows == original)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE \(table)")
            try #require(sql.runtime?.queryFailure == nil)
        } catch {
            setAcceptance(true)
            await workspace.closeTableStructure()
            await workspace.run(sql, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func narrowInteger(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String) async throws {
        let service = try #require(workspace.services[profile])
        #expect(!service.capabilities.contains(structureMariaDBIntegerNarrowingCapability))
        do {
            await workspace.run(target, sql: "CREATE TABLE \(table)(id INT PRIMARY KEY, n BIGINT COMMENT 'retained', d BIGINT DEFAULT 5) ENGINE=InnoDB")
            await workspace.run(target, sql: "INSERT INTO \(table)(id,n) VALUES(1,-2147483648),(2,2147483647),(3,NULL),(4,2147483647)")
            try #require(target.runtime?.queryFailure == nil && target.localError == nil)
            await workspace.openTableStructure(CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, objectKind: "table", engine: .mariadb), create: false)
            let model = try #require(workspace.structureEditor)
            try #require(model.error == nil && model.mariaDBIntegerNarrowingColumns.map(\.name) == ["n"] && !model.destructiveAvailable)
            model.draft = .init(columns: [], changes: [.init(name: "n", type: .init(kind: "integer"))], allowDestructive: true, authoringVersion: 4)
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.validationChecks.map(\.id) == [mariaDBIntegerNarrowingCheckID])
            #expect(plan.sql.first?.hasSuffix("INT DEFAULT NULL COMMENT 'retained', ALGORITHM=COPY, LOCK=EXCLUSIVE;") == true)
            await model.validateData()
            let validation = try #require(model.validation)
            try #require(validation.checks.first?.state == "passed" && validation.checks.first?.invalidRows == "0")
            await model.apply()
            let outcome = try #require(model.outcome)
            try #require(outcome.state == "applied" && outcome.refreshError == nil && outcome.observed?.columns[1].nativeType == "int(11)")
            await model.checkExecutionStatus()
            #expect(model.error == nil && model.outcome == outcome && model.outcomeReview?.validation == validation)
            await workspace.run(target, sql: "SELECT id,n,d FROM \(table) ORDER BY id")
            #expect(target.runtime?.result?.rows == [["1", "-2147483648", "5"], ["2", "2147483647", "5"], ["3", nil, "5"], ["4", "2147483647", "5"]])
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(table)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func basicStructure(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID,
                                schema: String, table: String, setAcceptance: (Bool) -> Void,
                                confirmationCount: () -> Int) async throws {
        await workspace.openTableStructure(CatalogNode(profileID: profile, name: schema, kind: .schema, schema: schema), create: true)
        let model = try #require(workspace.structureEditor)
        model.table = table
        #expect(model.mariaDBAutoIncrementCreateAvailable)
        do {
            func apply(_ draft: StructureDraft, stage: String, declineFirst: Bool = false) async throws {
                await model.load()
                try #require(model.error == nil && model.baseline?.engine == "mariadb")
                model.draft = draft
                let beforePreview = confirmationCount()
                await model.preparePreview()
                let plan = try #require(model.preview)
                try #require(model.error == nil && model.canApply)
                let count = confirmationCount()
                #expect(count == beforePreview)
                if declineFirst {
                    setAcceptance(false)
                    await model.apply()
                    #expect(model.preview == plan && model.outcome == nil && confirmationCount() == count + 1)
                    await workspace.run(target, sql: "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(table)'")
                    #expect(target.runtime?.result?.rows == [["0"]])
                }
                setAcceptance(true)
                await model.apply()
                let outcome = try #require(model.outcomeReview?.outcome)
                try #require(outcome.state == "applied" && !model.canApply && outcome.steps.allSatisfy { $0.state == "applied" && ($0.message == nil || $0.message == "") },
                    "\(stage): outcome=\(outcome.state), steps=\(outcome.steps.map(\.state)), stepMessages=\(outcome.steps.map { $0.message?.isEmpty == false }), canApply=\(model.canApply), modelError=\(model.error != nil), refreshError=\(outcome.refreshError?.isEmpty == false), observed=\(outcome.observed != nil)")
                #expect(confirmationCount() == count + (declineFirst ? 2 : 1))
            }
            try await apply(.init(columns: [
                .init(name: "id", type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none"), identity: .init(kind: "autoIncrement")),
                .init(name: "payload", type: .init(kind: "varchar", length: 40), nullable: true, default: .init(kind: "none")),
                .init(name: "doubled", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"), generated: .init(storage: "virtual", expression: "`id` * 2")),
                .init(name: "payload_size", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"), generated: .init(storage: "stored", expression: "CHAR_LENGTH(`payload`)"))
            ], keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: ["id"])]), stage: "create table with identity and generated columns", declineFirst: true)
            #expect(model.mariaDBGeneratedColumnsAvailable && !model.mariaDBAutoIncrementCreateAvailable)
            let createSQL = try #require(model.outcomeReview?.plan.sql)
            #expect(createSQL.count == 1 && createSQL.first?.contains("AUTO_INCREMENT") == true && createSQL.first?.contains("PRIMARY KEY (`id`)") == true)
            await workspace.run(target, sql: "INSERT INTO \(table)(payload) VALUES('kept')")
            try #require(target.runtime?.queryFailure == nil)
            try await apply(.init(columns: [.init(name: "extra", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))]), stage: "append column")
            try await apply(.init(columns: [
                .init(name: "shifted", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"), generated: .init(storage: "virtual", expression: "`id` + 2"))
            ]), stage: "append virtual column")
            #expect(model.outcomeReview?.plan.sql.first?.contains(" VIRTUAL, ALGORITHM=NOCOPY;") == true)
            try await apply(.init(columns: [], changes: [.init(name: "payload", default: .init(kind: "text", value: "NULL"))]), stage: "set literal text default")
            try await apply(.init(columns: [], indexes: [.init(action: "add", name: "native_payload_idx", columns: ["payload"], unique: false)]), stage: "add nonunique index")
            let indexes = model.outcomeReview?.outcome.observed?.indexes ?? []
            #expect(indexes.contains(where: { $0.name == "native_payload_idx" && $0.columns == ["payload"] }))
            await workspace.run(target, sql: "INSERT INTO \(table)() VALUES()")
            try #require(target.runtime?.queryFailure == nil)
            await workspace.run(target, sql: "SELECT id,payload,extra,doubled,payload_size,shifted FROM \(table) ORDER BY id")
            #expect(target.runtime?.result?.rows == [["1", "kept", nil, "2", "4", "3"], ["2", "NULL", nil, "4", "4", "4"]])
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE \(table)")
            try #require(target.runtime?.queryFailure == nil)
        } catch {
            await workspace.closeTableStructure()
            await workspace.run(target, sql: "DROP TABLE IF EXISTS \(table)")
            throw error
        }
    }

    private func transfer(_ workspace: ApplicationWorkspace, target: SQLDocument, other: SQLDocument, profile: UUID,
                          settings: ConnectionSettings, table: String, folder: URL, executable: URL, expected: [[String?]]) async throws {
        let destination = table + "_copy"
        let saved = SavedConnection(id: profile, name: "Private transfer fixture", settings: settings)
        var accept = false, reviews = 0, changed = 0
        let model = DataTransferModel(profiles: [saved], resolve: { _, _ in settings }, current: { $0.id == profile },
            authorize: { _, review in
                reviews += 1
                return accept && review.state == "ready" && review.planDigest?.isEmpty == false
            }, factory: { DataTransferHelperBackend(executableURL: executable, scratchParentURL: folder) },
            presets: TransferMappingPresetStore(url: folder.appendingPathComponent("transfer-mappings.json")), changed: { _ in changed += 1 })
        model.mode = "table"; model.sourceID = profile; model.targetID = profile
        model.sourceSchema = settings.database; model.sourceTable = table
        model.targetSchema = settings.database; model.targetTable = destination
        do {
            await workspace.run(target, sql: "START TRANSACTION")
            await workspace.run(target, sql: "INSERT INTO \(table)(id) VALUES(2)")
            try #require(target.runtime?.queryFailure == nil && target.runtime?.transactionStatus == .transaction)
            await model.describe()
            try #require(model.error == nil && model.reply?.state == "described" && model.columns.contains(where: { $0.type == "decimal" && $0.scale == 38 }))
            await model.preview()
            let reviewed = try #require(model.reply)
            try #require(model.error == nil && model.canApply && reviewed.state == "ready" && reviewed.rowsRead == 3)
            await model.apply()
            #expect(reviews == 1 && model.reply?.planDigest == reviewed.planDigest && model.canApply && changed == 0)
            await workspace.run(other, sql: "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='\(destination)'")
            #expect(other.runtime?.result?.rows == [["0"]])
            await workspace.run(target, sql: "UPDATE \(table) SET payload='changed after review' WHERE id=1")
            try #require(target.runtime?.queryFailure == nil)
            accept = true
            await model.apply()
            let completed = try #require(model.reply)
            try #require(model.error == nil && completed.state == "completed" && completed.rowsWritten == 3 && completed.tableCreated && !completed.outcomeUnknown)
            #expect(reviews == 2 && changed == 1 && !model.canApply && target.runtime?.transactionStatus == .transaction)
            await workspace.run(other, sql: "SELECT id,payload,n,HEX(b),j FROM \(destination) ORDER BY id")
            #expect(other.runtime?.result?.rows == expected)
            await model.apply()
            #expect(reviews == 2 && model.reply == completed)
            await workspace.run(target, sql: "ROLLBACK")
            await model.close()
            await workspace.run(other, sql: "DROP TABLE \(destination)")
            try #require(other.runtime?.queryFailure == nil)
        } catch {
            await model.close()
            await workspace.run(target, sql: "ROLLBACK")
            await workspace.run(other, sql: "DROP TABLE IF EXISTS \(destination)")
            throw error
        }
    }

    private func rowsAndImport(_ workspace: ApplicationWorkspace, target: SQLDocument, other: SQLDocument, profile: UUID,
                               schema: String, table: String, folder: URL, decimal: String, json: String,
                               setAcceptance: (Bool) -> Void, confirmations: () -> [OperationConfirmation]) async throws {
        let node = CatalogNode(profileID: profile, name: table, kind: .object, schema: schema, object: table, objectKind: "table")
        await workspace.connectProfile(profile)
        let service = try #require(workspace.services[profile])
        try #require(service.connectionState == .connected)
        let catalogOwner = try #require(service.sessionId)
        let opened = await workspace.openData(node, inNewTab: true)
        let document = try #require(opened)
        document.tableSort = [.init(column: "id", direction: "asc")]
        await workspace.run(document)
        let grid = try #require(document.grid)
        let idColumn = try #require(grid.columns.firstIndex { $0.name == "id" })
        let payloadColumn = try #require(grid.columns.firstIndex { $0.name == "payload" })
        let generatedColumn = try #require(grid.columns.firstIndex { $0.name == "g" })
        let row = try #require(grid.rows.firstIndex { $0.values[idColumn].value == "1" })
        #expect(grid.rows.map { $0.values[idColumn].value } == ["1", "11", "12"])
        try #require(grid.canEditRow(row) && grid.nativeValues != nil)
        try #require(grid.rows[row].originalStorageToken?.hasPrefix("mariadb.storage.v1:") == true)
        let generated = grid.rows[row].values[generatedColumn]
        grid.set(.init(kind: "text", value: "unrequested"), row: row, column: generatedColumn)
        #expect(grid.pendingCount == 0 && grid.rows[row].values[generatedColumn] == generated)
        grid.set(.init(kind: "text", value: "edited"), row: row, column: payloadColumn)
        let reviewed = grid.request()
        #expect(reviewed.columns.allSatisfy { $0.engine == .mariadb } && reviewed.changes.first?.storageToken == grid.rows[row].originalStorageToken)
        await workspace.previewGrid(document)
        try #require(grid.error == nil && grid.preview != nil && grid.pendingCount == 1)
        let count = confirmations().count
        setAcceptance(false)
        let cancelled = await workspace.applyGrid(document)
        #expect(!cancelled && grid.pendingCount == 1 && confirmations().count == count + 1 && !grid.outcomeUnknown)
        #expect(confirmations().last?.operations.first?.changes == reviewed)
        await workspace.run(other, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(other.runtime?.result?.rows == [[""]])
        setAcceptance(true)
        let applied = await workspace.applyGrid(document)
        try #require(applied)
        #expect(confirmations().count == count + 2)
        await workspace.run(target, sql: "SELECT payload,n,HEX(b),j,g FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [["edited", decimal, "00FF", json, "2"]])
        let fresh = try #require(document.grid)
        let freshRow = try #require(fresh.rows.firstIndex { $0.values[idColumn].value == "1" })
        let lateRow = try #require(fresh.rows.firstIndex { $0.values[idColumn].value == "11" })
        fresh.set(.init(kind: "text", value: "local"), row: freshRow, column: payloadColumn)
        fresh.set(.init(kind: "text", value: "local2"), row: lateRow, column: payloadColumn)
        await workspace.run(other, sql: "UPDATE \(table) SET payload='late' WHERE id=11")
        await workspace.previewGrid(document)
        try #require(fresh.error == nil && fresh.preview != nil)
        let conflicted = await workspace.applyGrid(document)
        #expect(!conflicted && fresh.pendingCount == 2 && fresh.error != nil && !fresh.outcomeUnknown)
        await workspace.run(target, sql: "SELECT id,payload FROM \(table) WHERE id IN (1,11) ORDER BY id")
        #expect(target.runtime?.result?.rows == [["1", "edited"], ["11", "late"]])
        await workspace.discardGrid(document)
        let exact = try #require(document.grid)
        let nullRow = try #require(exact.rows.firstIndex { $0.values[idColumn].value == "11" })
        let emptyRow = try #require(exact.rows.firstIndex { $0.values[idColumn].value == "12" })
        let binaryColumn = try #require(exact.columns.firstIndex { $0.name == "b" })
        let jsonColumn = try #require(exact.columns.firstIndex { $0.name == "j" })
        exact.set(.null, row: nullRow, column: payloadColumn)
        exact.set(.init(kind: "binary", value: ""), row: nullRow, column: binaryColumn)
        exact.set(.init(kind: "text", value: json), row: nullRow, column: jsonColumn)
        exact.set(.init(kind: "text", value: ""), row: emptyRow, column: payloadColumn)
        exact.set(.init(kind: "binary", value: "AP8="), row: emptyRow, column: binaryColumn)
        await workspace.previewGrid(document)
        try #require(exact.error == nil && exact.preview != nil)
        let exactApplied = await workspace.applyGrid(document)
        try #require(exactApplied)
        await workspace.run(target, sql: "SELECT id,payload,HEX(b),j FROM \(table) WHERE id IN (11,12) ORDER BY id")
        #expect(target.runtime?.result?.rows == [["11", nil, "", json], ["12", "", "00FF", nil]])
        try #require(workspace.canImportTableData(node))
        await workspace.openTableImport(node)
        let importer = try #require(workspace.tableImporter)
        try #require(importer.error == nil && importer.columns.contains { $0.name == "g" && $0.generated })
        let input = folder.appendingPathComponent("rows.csv")
        try Data("id,payload,n\n21,\"NULL\",0.12345678901234567890123456789012345678\n22,\"\",0.45678901234567890123456789012345678901\n".utf8).write(to: input)
        await importer.loadFile(url: input)
        try #require(importer.canPreview)
        await importer.preparePreview()
        try #require(importer.preview?.rowCount == 2 && importer.canApply && importer.error == nil)
        try Data("id,payload,n\n99,changed,1\n".utf8).write(to: input)
        let sqlOwner = try #require(target.runtime?.sessionId)
        await workspace.run(target, sql: "START TRANSACTION")
        await workspace.run(target, sql: "INSERT INTO \(table)(id) VALUES(2)")
        try #require(target.runtime?.transactionStatus == .transaction && target.runtime?.queryFailure == nil)
        let importCount = confirmations().count
        setAcceptance(false)
        await importer.apply()
        #expect(importer.appliedRowCount == nil && importer.canApply && confirmations().count == importCount + 1)
        setAcceptance(true)
        await importer.apply()
        try #require(importer.appliedRowCount == 2 && importer.error == nil && !importer.canApply)
        #expect(target.runtime?.sessionId == sqlOwner && target.runtime?.transactionStatus == .transaction)
        let completedConfirmations = confirmations().count
        await importer.apply()
        #expect(confirmations().count == completedConfirmations)
        await workspace.run(other, sql: "SELECT id,payload,n,g,calls FROM \(table) WHERE id IN (2,21,22,99) ORDER BY id")
        #expect(other.runtime?.result?.rows == [["21", "NULL", "0.12345678901234567890123456789012345678", "42", "0"], ["22", "", "0.45678901234567890123456789012345678901", "44", "0"]])
        await workspace.run(target, sql: "ROLLBACK")
        await workspace.closeTableImport()
        #expect(workspace.tableImporter == nil)
        #expect(workspace.services[profile] === service && service.sessionId == catalogOwner && service.connectionState == .connected)
        await workspace.run(target, sql: "SELECT COUNT(*) FROM \(table) WHERE id=2")
        #expect(target.runtime?.result?.rows == [["0"]])
    }
    private func explain(_ workspace: ApplicationWorkspace, target: SQLDocument, other: SQLDocument, profile: UUID, table: String) async throws {
        let source = workspace.newDocument(profileID: profile, text: "")
        let session = try #require(target.runtime?.sessionId)
        let support = try #require(target.runtime?.explainSupport)
        try #require(support.engine == .mariadb && support.format == "json" && support.options == nil && support.dml?.analyzeTargetExecution == "executes")
        func run(_ sql: String, mode: ExplainMode) async throws -> ExplainPlanModel {
            source.text = sql
            workspace.beginExplainSelection(source, mode: mode, selections: [NSRange(location: 0, length: sql.utf16.count)])
            let selected = try #require(workspace.explainSelection)
            workspace.explainSelection = nil
            await workspace.runExplainSelection(selected, selected: Set(selected.statements.filter(\.selectedByDefault).map(\.id)), targetID: target.id.uuidString, planKind: nil)
            let plan = try #require(source.explainPlan)
            try #require(source.localError == nil && plan.failure == nil && plan.result?.valid == true)
            #expect(source.runtime == nil && plan.sessionID == session && plan.targetDocumentID == target.id)
            #expect(plan.request.options == nil && plan.result?.support.engine == .mariadb)
            return plan
        }
        let estimated = try await run("UPDATE \(table) SET payload='analyzed',calls=calls+1 WHERE id=1", mode: .plan)
        #expect(estimated.dmlOutcome?.execution == "estimated" && estimated.dmlOutcome?.targetExecution == "notExecuted")
        await workspace.run(target, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [[""]])
        let analyzed = try await run("UPDATE \(table) SET payload='analyzed',calls=calls+1 WHERE id=1", mode: .analyze)
        #expect(analyzed.dmlOutcome?.execution == "completed" && analyzed.dmlOutcome?.targetExecution == "executed" && analyzed.dmlOutcome?.persistence == "committed")
        #expect(analyzed.request.writeIntent?.expectedTransactionStatus == "idle")
        await workspace.run(target, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [["analyzed"]])
        await workspace.run(target, sql: "SELECT calls FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [["1"]])
        await workspace.run(target, sql: "START TRANSACTION")
        let pending = try await run("UPDATE \(table) SET payload='pending',calls=calls+1 WHERE id=1", mode: .analyze)
        #expect(pending.dmlOutcome?.persistence == "transactionPending" && target.runtime?.transactionStatus == .transaction)
        await workspace.run(other, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(other.runtime?.result?.rows == [["analyzed"]])
        await workspace.run(target, sql: "ROLLBACK")
        await workspace.run(target, sql: "SELECT payload FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [["analyzed"]])
        await workspace.run(target, sql: "SELECT calls FROM \(table) WHERE id=1")
        #expect(target.runtime?.result?.rows == [["1"]])
        let plan = try await run("SELECT id,payload FROM \(table) WHERE id=1", mode: .analyze)
        let result = try #require(plan.result)
        #expect(result.format == "json" && !result.raw.isEmpty && !result.nodes.isEmpty)
        #expect(result.nodes.compactMap { $0.metrics["totalTime"] }.allSatisfy { $0.unit == "ms" && $0.basis == "inclusiveTotal" })
    }

    private func tune(_ workspace: ApplicationWorkspace, target: SQLDocument, profile: UUID, schema: String, table: String,
                      setAcceptance: (Bool) -> Void, confirmationCount: () -> Int) async throws {
        await workspace.run(target, sql: "SELECT @@SESSION.optimizer_switch")
        let beforeRows = try #require(target.runtime?.result?.rows)
        let before = try #require(beforeRows.first?.first ?? nil)
        try #require((schema + table).utf8.allSatisfy { (97...122).contains($0) || (48...57).contains($0) || $0 == 95 })
        let qualified = schema + "." + table
        let text = "SELECT id,calls FROM \(qualified) WHERE calls=0"
        let source = workspace.newDocument(profileID: profile, text: text)
        workspace.beginExplainSelection(source, mode: .plan, selections: [NSRange(location: 0, length: text.utf16.count)])
        let selected = try #require(workspace.explainSelection)
        workspace.explainSelection = nil
        await workspace.runExplainSelection(selected, selected: Set(selected.statements.filter(\.selectedByDefault).map(\.id)), targetID: target.id.uuidString, planKind: nil)
        let plan = try #require(source.explainPlan)
        try #require(plan.result?.valid == true && plan.failure == nil)
        let model = try #require(workspace.makeTuningPanel(source, plan: plan))
        await model.inspect(schema: schema, table: table)
        let observed = try #require(model.inspection?.mariaDBOptimizer)
        #expect(observed.valid && observed.nativeSwitch.utf8.elementsEqual(before.utf8))
        let count = confirmationCount()
        setAcceptance(false)
        await model.validateOptimizer()
        #expect(confirmationCount() == count + 1 && model.validation == nil)
        setAcceptance(true)
        await model.inspect(schema: schema, table: table)
        await model.validateOptimizer()
        let result = try #require(model.validation)
        #expect(result.complete && result.state == "observedEqual" && result.originalRows == 3 && result.variantRows == 3)
        #expect(confirmationCount() == count + 2 && target.runtime?.transactionStatus == .idle)
        await workspace.run(target, sql: "SELECT @@SESSION.optimizer_switch")
        let afterRows = try #require(target.runtime?.result?.rows)
        let after = try #require(afterRows.first?.first ?? nil)
        #expect(after.utf8.elementsEqual(before.utf8))
        await workspace.run(target, sql: "SELECT SUM(calls) FROM \(qualified)")
        #expect(target.runtime?.result?.rows == [["0"]])
        await model.close()
    }

}
