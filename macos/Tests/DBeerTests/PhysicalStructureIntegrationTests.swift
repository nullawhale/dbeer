import Foundation
import Testing
@testable import DBeer

@MainActor
private final class PhysicalIntegrationDecisions {
    var approve = true
    var reviews: [OperationConfirmation] = []
    var helpers = 0
}

/// Private state and runner credentials only. No SSH, keychain, file watchers,
/// NSApp, views/windows, default review/parameter/options/close presenters.
@MainActor
private final class PhysicalIntegrationFixture {
    let workspace: ApplicationWorkspace
    let profile: SavedConnection
    let document: SQLDocument
    let directory: URL
    let decisions: PhysicalIntegrationDecisions
    let schema: String
    let suffix = UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
    private let defaults: UserDefaults
    private let defaultsName: String
    private var tables: [String] = []
    init(workspace: ApplicationWorkspace, profile: SavedConnection, directory: URL, decisions: PhysicalIntegrationDecisions,
         defaults: UserDefaults, defaultsName: String, schema: String) {
        self.workspace = workspace; self.profile = profile; self.directory = directory; self.decisions = decisions
        self.defaults = defaults; self.defaultsName = defaultsName; self.schema = schema
        document = workspace.newDocument(profileID: profile.id)
    }
    static func make(_ engine: DatabaseEngine) async throws -> PhysicalIntegrationFixture {
        let env = ProcessInfo.processInfo.environment
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let directory = root.appendingPathComponent("build/physical-native-integration/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let settings: ConnectionSettings
        if engine == .mariadb {
            settings = .init(host: env["DBEER_TEST_MARIADB_HOST"] ?? "localhost", port: try #require(Int(env["DBEER_TEST_MARIADB_PORT"] ?? "")),
                database: env["DBEER_TEST_MARIADB_DATABASE"] ?? "dbeer", user: try #require(env["DBEER_TEST_MARIADB_ADMIN_USER"]),
                password: env["DBEER_TEST_MARIADB_ADMIN_PASSWORD"] ?? "", sslMode: env["DBEER_TEST_MARIADB_SSLMODE"] ?? "disable",
                sslRootCert: env["DBEER_TEST_MARIADB_CA_FILE"], engine: .mariadb)
        } else if engine == .mysql {
            settings = .init(host: env["DBEER_TEST_MYSQL_HOST"] ?? "localhost", port: try #require(Int(env["DBEER_TEST_MYSQL_PORT"] ?? "")), database: env["DBEER_TEST_MYSQL_DATABASE"] ?? "dbeer", user: env["DBEER_TEST_MYSQL_USER"] ?? "dbeer", password: env["DBEER_TEST_MYSQL_PASSWORD"] ?? "", sslMode: "disable", engine: .mysql)
        } else {
            let url = try #require(URLComponents(string: env["DBEER_TEST_DSN"] ?? ""))
            settings = .init(host: try #require(url.host), port: url.port ?? 5432, database: String(url.path.dropFirst()), user: try #require(url.user), password: url.password ?? "", sslMode: "disable")
        }
        let profile = SavedConnection(name: "Isolated physical operation", settings: settings)
        let credentials = MemoryConnectionCredentialStore(); await credentials.savePassword(settings.password, for: profile.id)
        let defaultsName = "DBeer.PhysicalIntegration." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let plans = PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        let decisions = PhysicalIntegrationDecisions()
        let executable = env["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) } ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: credentials, documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots), planArtifacts: PlanArtifactsModel(store: plans),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { review in
                decisions.reviews.append(review); return decisions.approve
            }, queryParameterDecision: { _, _ in nil }, explainOptionsDecision: { _ in nil }, helperFactory: {
                decisions.helpers += 1; return BackendClient(executableURL: executable)
            })
        await workspace.start(); await workspace.connectProfile(profile.id)
        let fixture = PhysicalIntegrationFixture(workspace: workspace, profile: profile, directory: directory, decisions: decisions,
            defaults: defaults, defaultsName: defaultsName, schema: engine == .postgresql ? "public" : settings.database)
        guard workspace.services[profile.id]?.connectionState == .connected else {
            await fixture.finish(); throw ExecutionPolicyError(message: "The disposable test profile did not connect.")
        }
        return fixture
    }
    func own(_ stem: String) -> String { let name = "e6n_" + stem + "_" + suffix; tables.append(name); return name }
    func run(_ sql: String) async throws {
        await workspace.run(document, sql: sql)
        try #require(document.localError == nil && document.runtime?.queryFailure == nil)
    }
    var rows: [[String?]]? { document.runtime?.result?.rows }
    func open(_ table: String) throws -> PhysicalStructureModel {
        let node = CatalogNode(profileID: profile.id, name: table, kind: .object, schema: schema, objectKind: "table")
        try #require(workspace.canManagePhysicalStructure(node))
        workspace.openPhysicalStructure(node)
        return try #require(workspace.physicalStructure)
    }
    func close() async { await workspace.closePhysicalStructure() }
    func finish() async {
        decisions.approve = true; await close()
        for table in tables.reversed() { await workspace.run(document, sql: "DROP TABLE IF EXISTS " + table + (profile.engine == .postgresql ? " CASCADE" : "")) }
        await workspace.shutdown()
        defaults.removePersistentDomain(forName: defaultsName)
        try? FileManager.default.removeItem(at: directory)
    }
}

/// Normal ApplicationWorkspace + shared helper, independent service/tab/physical
/// owners and disposable tables. All stores and user decisions are injected.
@Suite(.serialized)
@MainActor
struct PhysicalStructureIntegrationTests {
    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedKeyCreatesAndResizesThroughOriginalWorkspaceOwner() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("partition_key")
            let service = try #require(f.workspace.services[f.profile.id])
            #expect(!service.capabilities.contains(structureMariaDBKeyCreateCapability))
            #expect(!service.capabilities.contains(structureMariaDBKeyResizeCapability))
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, b VARBINARY(8), d DECIMAL(40,12), KEY keep_bytes(b)) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES (-9223372036854775808,X'00FF',1.123456789012),(-3,X'FF',NULL),(-2,X'',0),(0,NULL,-9.1),(1,X'BEEF',5),(9223372036854775807,NULL,10)")
            let select = "SELECT id, HEX(b), CAST(d AS CHAR) FROM \(table) ORDER BY id"
            try await f.run(select)
            let original = try #require(f.rows)

            for (originalCount, count, clause) in [
                (0, 3, " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY KEY (`id`) PARTITIONS 3;"),
                (3, 5, " ADD PARTITION PARTITIONS 2;"),
                (5, 2, " COALESCE PARTITION 3;")
            ] {
                let model = try f.open(table)
                await model.inspect()
                let source = try #require(model.inspection?.objects.first, Comment(rawValue: model.error ?? "Missing reviewed KEY source"))
                try #require(model.error == nil && source.partitions.count == originalCount)
                if originalCount == 0 {
                    #expect(model.operationKinds == ["onlineIndex", structureMariaDBFiniteRangeCreateOperation, structureMariaDBListCreateOperation,
                                                       structureMariaDBHashCreateOperation, structureMariaDBKeyCreateOperation])
                    #expect(source.mariaDBKeyCreateColumn == "id")
                    model.intent = PhysicalStructureModel.emptyIntent(structureMariaDBKeyCreateOperation, engine: .mariadb, schema: f.schema)
                } else {
                    #expect(model.operationKinds == [structureMariaDBKeyResizeOperation] && model.intent.kind == structureMariaDBKeyResizeOperation)
                }
                #expect(model.intent.count == nil && !model.canPreview)
                model.intent.count = originalCount
                #expect(!model.canPreview)
                model.intent.count = count
                try #require(model.canPreview)
                await model.preparePreview()
                let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing exact KEY preview"))
                #expect(plan.matchesMariaDBKey && plan.sql.first?.hasSuffix(clause) == true)
                #expect(plan.objects.first?.identity == source.identity && plan.objects.first?.mariaDBFiniteRangeColumn == nil &&
                        plan.objects.first?.mariaDBHashCreateColumn == nil)

                if originalCount == 0 {
                    f.decisions.approve = false
                    await model.apply()
                    #expect(model.report == nil && model.preview == plan)
                    let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
                    #expect(disclosure.contains("exactly 3 default KEY partitions"))
                    f.decisions.approve = true
                }
                await model.apply()
                let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing original KEY receipt"))
                let current = try #require(report.outcome.observed?.first)
                #expect(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
                #expect(source.matchesMariaDBKeyResult(current, count: count))
                #expect(current.partitions.map(\.name) == (0..<count).map { "p\($0)" })
                try await f.run(select)
                #expect(f.rows == original)
                await model.checkStatus()
                #expect(model.error == nil && model.report == report && !model.canApply)
                await model.reconcile()
                #expect(model.error == nil && model.report == report)
                #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
                await f.close()
            }
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedInitialHashCopiesOrdinaryRowsAndRetainsOriginalStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("hash_create")
            let operation = structureMariaDBHashCreateOperation
            let service = try #require(f.workspace.services[f.profile.id])
            #expect(!service.capabilities.contains(structureMariaDBHashCreateCapability))
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, b VARBINARY(8), KEY keep_bytes(b)) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES (-9223372036854775808,X'00FF'),(-3,X'FF'),(-2,X''),(0,NULL),(1,X'BEEF'),(2,X'AA'),(9223372036854775807,NULL)")
            let select = "SELECT id, HEX(b) FROM \(table)"
            try await f.run(select + " ORDER BY id")
            let originals = try #require(f.rows)
            let model = try f.open(table)
            #expect(!model.operationKinds.contains(operation))
            await model.inspect()
            let source = try #require(model.inspection?.objects.first, Comment(rawValue: model.error ?? "Missing ordinary HASH source"))
            try #require(model.error == nil && model.operationKinds == ["onlineIndex", structureMariaDBFiniteRangeCreateOperation,
                structureMariaDBListCreateOperation, operation, structureMariaDBKeyCreateOperation])
            #expect(source.partitions.isEmpty && source.mariaDBHashCreateColumn == "id" && source.mariaDBFiniteRangeColumn == "id")
            model.intent = PhysicalStructureModel.emptyIntent(operation, engine: .mariadb, schema: f.schema)
            #expect(model.intent.count == nil && !model.canPreview)
            for invalid in [1, 9] {
                model.intent.count = invalid
                #expect(!model.canPreview)
            }
            model.intent.count = 3
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed initial HASH operation"))
            #expect(plan.matchesMariaDBHashCreate && plan.objects.first?.identity == source.identity && plan.objects.first?.mariaDBFiniteRangeColumn == nil)
            let portable = try model.portableIntent.encoded()
            #expect(try PhysicalStructureIntentDocument.decode(portable) == model.portableIntent)
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
            #expect(disclosure.contains("Copy the ordinary InnoDB table into exactly 3 default HASH partitions on id."))
            f.decisions.approve = true
            try await f.run("SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '\(table)' AND PARTITION_NAME IS NOT NULL")
            try #require(f.rows == [["0"]])
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing initial HASH receipt"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let installed = try #require(report.outcome.observed?.first)
            #expect(source.matchesMariaDBHashResult(installed, count: 3))
            for slot in 0..<3 {
                try await f.run(select + " PARTITION (p\(slot)) ORDER BY id")
                #expect(f.rows == originals.filter { row in
                    guard let key = row.first.flatMap({ $0 }).flatMap(Int64.init) else { return false }
                    return abs(key % 3) == Int64(slot)
                })
            }
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.close()

            let resized = try f.open(table)
            await resized.inspect()
            #expect(resized.operationKinds == [structureMariaDBHashResizeOperation])
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedListCreatesAndAddsAnEmptyGroupWithOriginalStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("partition_list")
            let service = try #require(f.workspace.services[f.profile.id])
            #expect(!service.capabilities.contains(structureMariaDBListCapability))
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY,b VARBINARY(8),n DECIMAL(40,12),KEY keep_bytes(b)) ENGINE=InnoDB COMMENT='LIST fixture'")
            try await f.run("INSERT INTO \(table) VALUES (-9223372036854775808,X'00FF',12345678901234567890.123456789012),(-7,X'',NULL),(0,NULL,0),(7,X'00',0),(9223372036854775807,NULL,1)")
            let select = "SELECT id,HEX(b),CAST(n AS CHAR) FROM \(table)"
            try await f.run(select + " ORDER BY id")
            let exact = try #require(f.rows)
            func definition(_ name: String, _ values: [String]) -> StructurePhysicalPartitionDefinition {
                .init(name: name, bound: .init(kind: "list", values: values.map { [.init(kind: "integer", value: $0)] }))
            }

            let create = try f.open(table)
            #expect(!create.operationKinds.contains(structureMariaDBListCreateOperation))
            await create.inspect()
            let source = try #require(create.inspection?.objects.first, Comment(rawValue: create.error ?? "Missing LIST inspection"))
            try #require(create.error == nil && create.operationKinds == ["onlineIndex", structureMariaDBFiniteRangeCreateOperation,
                structureMariaDBListCreateOperation, structureMariaDBHashCreateOperation, structureMariaDBKeyCreateOperation] && source.mariaDBFiniteRangeColumn == "id")
            let groups = [definition("p_neg", ["-9223372036854775808", "-7"]), definition("p_main", ["0", "7", "9223372036854775807"])]
            create.intent = .init(kind: structureMariaDBListCreateOperation, definitions: [groups[0], definition("p_main", ["-7", "0"])], columns: ["id"])
            #expect(!create.canPreview)
            create.intent.definitions = groups
            await create.preparePreview()
            let plan = try #require(create.preview, Comment(rawValue: create.error ?? "Missing initial LIST preview"))
            #expect(plan.matchesMariaDBList && plan.sql.first?.contains("ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST") == true)
            f.decisions.approve = false
            await create.apply()
            #expect(create.preview == plan && create.report == nil)
            #expect(f.decisions.reviews.last?.generatedPreview?.contains("Every existing and future key must belong to one reviewed group.") == true)
            f.decisions.approve = true
            await create.apply()
            let created = try #require(create.report, Comment(rawValue: create.error ?? "Missing LIST create receipt"))
            try #require(created.serverEvidence && created.outcome.state == "applied" && created.outcome.reconciled)
            let partitioned = try #require(created.outcome.observed?.first)
            #expect(partitioned.mariaDBListGroups?.map(\.values) == [["-9223372036854775808", "-7"], ["0", "7", "9223372036854775807"]])
            try await f.run(select + " PARTITION (p_neg) ORDER BY id")
            #expect(f.rows == Array(exact.prefix(2)))
            try await f.run(select + " PARTITION (p_main) ORDER BY id")
            #expect(f.rows == Array(exact.suffix(3)))
            await create.checkStatus()
            #expect(create.report == created && create.error == nil)
            await f.close()

            let append = try f.open(table)
            await append.inspect()
            try #require(append.error == nil && append.operationKinds == [structureMariaDBListAppendOperation] && !append.canPreview)
            #expect(append.intent.kind == structureMariaDBListAppendOperation)
            append.intent.definitions = [definition("p_future", ["7", "43"])]
            #expect(!append.canPreview)
            append.intent.definitions = [definition("p_future", ["42", "43"])]
            await append.preparePreview()
            let addition = try #require(append.preview, Comment(rawValue: append.error ?? "Missing LIST append preview"))
            #expect(addition.matchesMariaDBList && addition.sql.first?.hasSuffix("ADD PARTITION (PARTITION `p_future` VALUES IN (42,43));") == true)
            await append.apply()
            let appended = try #require(append.report, Comment(rawValue: append.error ?? "Missing LIST append receipt"))
            try #require(appended.outcome.state == "applied" && appended.outcome.reconciled)
            let result = try #require(appended.outcome.observed?.first)
            #expect(result.mariaDBListGroups?.map(\.name) == ["p_neg", "p_main", "p_future"])
            #expect(result.identity != partitioned.identity)
            try await f.run(select + " PARTITION (p_future)")
            #expect(f.rows?.isEmpty == true)
            try await f.run(select + " ORDER BY id")
            #expect(f.rows == exact)
            await append.checkStatus()
            await append.reconcile()
            #expect(append.report == appended && append.error == nil && !append.canApply)
            #expect(try PhysicalStructureReport.decode(appended.encoded()) == appended)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedHashResizeRedistributesRowsAndRetainsOriginalStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("hash_resize")
            let operation = structureMariaDBHashResizeOperation
            let service = try #require(f.workspace.services[f.profile.id])
            #expect(!service.capabilities.contains(structureMariaDBHashResizeCapability))
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, b VARBINARY(8), KEY keep_bytes(b)) ENGINE=InnoDB PARTITION BY HASH(id) PARTITIONS 2")
            try await f.run("INSERT INTO \(table) VALUES (-9223372036854775808,X'00FF'),(-3,X'FF'),(-2,X''),(0,NULL),(1,X'BEEF'),(2,X'AA'),(3,NULL)")
            let select = "SELECT id, HEX(b) FROM \(table)"
            try await f.run(select + " ORDER BY id")
            let originals = try #require(f.rows)
            for (sourceCount, count, clause) in [(2, 4, "ADD PARTITION PARTITIONS 2"), (4, 2, "COALESCE PARTITION 2")] {
                let model = try f.open(table)
                #expect(!model.operationKinds.contains(operation))
                await model.inspect()
                let source = try #require(model.inspection?.objects.first, Comment(rawValue: model.error ?? "Missing HASH inspection"))
                try #require(model.error == nil && model.operationKinds == [operation] && source.partitions.count == sourceCount)
                #expect(model.intent.kind == operation && model.intent.count == nil && !model.canPreview)
                for invalid in [1, sourceCount, 9] {
                    model.intent.count = invalid
                    #expect(!model.canPreview)
                }
                model.intent.count = count
                try #require(model.canPreview)
                await model.preparePreview()
                let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed HASH resize"))
                #expect(plan.matchesMariaDBHashResize && plan.sql.first?.hasSuffix(clause + ";") == true)
                let portable = try model.portableIntent.encoded()
                #expect(try PhysicalStructureIntentDocument.decode(portable) == model.portableIntent)
                #expect(!portable.contains("ALTER TABLE") && !portable.contains("executionId") && !portable.contains("fingerprint"))
                f.decisions.approve = false
                await model.apply()
                #expect(model.report == nil && model.preview == plan)
                let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
                #expect(disclosure.contains("Redistribute the existing rows into exactly \(count) default HASH partitions."))
                f.decisions.approve = true
                try await f.run("SELECT COUNT(*) FROM information_schema.PARTITIONS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '\(table)'")
                try #require(f.rows == [[String(sourceCount)]])
                await model.apply()
                let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing HASH resize receipt"))
                try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
                let result = try #require(report.outcome.observed?.first)
                #expect(source.matchesMariaDBHashResult(result, count: count))
                for slot in 0..<count {
                    try await f.run(select + " PARTITION (p\(slot)) ORDER BY id")
                    #expect(f.rows == originals.filter { row in
                        guard let key = row.first.flatMap({ $0 }).flatMap(Int64.init) else { return false }
                        return abs(key % Int64(count)) == Int64(slot)
                    })
                }
                await model.checkStatus()
                #expect(model.error == nil && model.report == report && !model.canApply)
                await model.reconcile()
                #expect(model.error == nil && model.report == report)
                #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
                await f.close()
            }
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedStorageConversionRetainsRowsAndOriginalStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_storage")
            let service = try #require(f.workspace.services[f.profile.id])
            #expect(!service.capabilities.contains(structureMariaDBStorageConversionCapability))
            try await f.run("CREATE TABLE \(table)(z INT NOT NULL, n BIGINT) ENGINE=InnoDB ROW_FORMAT=DYNAMIC")
            try await f.run("INSERT INTO \(table) VALUES (7,NULL),(7,NULL),(7,9007199254740993),(7,-9223372036854775808)")
            try await f.run("SELECT z,n FROM \(table) ORDER BY z,n")
            let originals = try #require(f.rows)
            for (source, destination, operations) in [
                ("InnoDB", "MyISAM", ["onlineIndex", "storageEngine"]),
                ("MyISAM", "InnoDB", ["storageEngine"]),
            ] {
                let model = try f.open(table)
                #expect(!model.operationKinds.contains("storageEngine"))
                await model.inspect()
                try #require(model.error == nil && model.operationKinds == operations && model.objects.first?.storageEngine == source)
                #expect(model.mariaDBStorageDestination == destination)
                if source == "MyISAM" { #expect(model.intent.kind == "storageEngine" && model.intent.engine == destination) }
                model.intent = .init(kind: "storageEngine", engine: destination, algorithm: "COPY", lock: "SHARED")
                #expect(!model.canPreview)
                model.intent.lock = "EXCLUSIVE"
                await model.preparePreview()
                let plan = try #require(model.preview)
                #expect(plan.matchesMariaDBStorageConversion && plan.transactionMode == "implicitCommit")
                f.decisions.approve = false
                await model.apply()
                #expect(model.report == nil && model.preview == plan)
                f.decisions.approve = true
                await model.apply()
                let receipt = try #require(model.report)
                try #require(receipt.outcome.state == "applied" && receipt.outcome.reconciled &&
                    receipt.outcome.observed?.first?.storageEngine == destination)
                await model.checkStatus()
                #expect(model.error == nil && model.report?.outcome == receipt.outcome && !model.canApply)
                try await f.run("SELECT z,n FROM \(table) ORDER BY z,n")
                #expect(f.rows == originals)
                await f.close()
            }
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedPlainOnlineIndexUsesDedicatedOwner() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_index"), index = "e6i_" + f.suffix
            try await f.run("CREATE TABLE \(table)(id INTEGER NOT NULL, note VARCHAR(10)) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES (1, 'NULL'), (2, ''), (3, NULL)")
            let model = try f.open(table)
            await model.inspect()
            try #require(model.error == nil && model.operationKinds == ["onlineIndex"])
            model.intent.index = .init(action: "add", name: index, columns: ["id"])
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.sql.count == 1 && plan.sql[0].hasSuffix("ALGORITHM=INPLACE LOCK=NONE;"))
            let before = f.decisions.reviews.count
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan && f.decisions.reviews.count == before + 1)
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report)
            #expect(report.outcome.state == "applied" && report.outcome.reconciled == true)
            #expect(report.outcome.observed?.first?.indexes.map(\.name) == [index])
            #expect(f.decisions.reviews.last?.generatedPreview?.contains(plan.digest) == true)
            try await f.run("SELECT id, note FROM \(table) ORDER BY id")
            #expect(f.rows == [["1", "NULL"], ["2", ""], ["3", nil]])
            await model.checkStatus()
            #expect(model.report?.id == report.id && !model.canApply)
            await f.close()

            let removal = try f.open(table)
            removal.intent.index = .init(action: "drop", name: index)
            await removal.preparePreview()
            let dropPlan = try #require(removal.preview)
            #expect(dropPlan.sql.count == 1 && dropPlan.sql[0].hasSuffix(", ALGORITHM=INPLACE, LOCK=NONE;"))
            #expect(dropPlan.consequences.first?.object == index)
            await removal.apply()
            let dropReport = try #require(removal.report)
            #expect(dropReport.outcome.state == "applied" && dropReport.outcome.reconciled == true)
            #expect(dropReport.outcome.observed?.first?.indexes == [])
            try await f.run("SELECT id, note FROM \(table) ORDER BY id")
            #expect(f.rows == [["1", "NULL"], ["2", ""], ["3", nil]])
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedRangeTailUsesNativeDefaultsAndKeepsRows() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_range_tail")
            try await f.run("CREATE TABLE \(table)(id INT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10), PARTITION p_high VALUES LESS THAN(20))")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(-10,X''),(19,NULL)")
            let model = try f.open(table)
            #expect(!model.operationKinds.contains(structureMariaDBRangeTailOperation))
            await model.inspect()
            try #require(model.error == nil && Set(model.operationKinds) == Set([
                structureMariaDBRangeTailOperation, structureMariaDBRangeTailDropOperation,
                structureMariaDBRangeTailSplitOperation, structureMariaDBFiniteRangeRemoveOperation, structureMariaDBRangeTruncateOperation,
                structureMariaDBRangeExchangeOperation
            ]))
            #expect(model.objects.first?.partitions.map(\.description) == ["-10", "20"])
            model.intent = .init(kind: structureMariaDBRangeTailOperation, definitions: [
                .init(name: "p_tail", bound: .init(kind: "range", to: [.init(kind: "integer", value: "20")]))
            ])
            #expect(!model.canPreview)
            model.intent.definitions?[0].bound.to?[0].value = "30"
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.matchesMariaDBRangeTail && plan.locking.contains("native defaults"))
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report)
            #expect(report.outcome.state == "applied" && report.outcome.reconciled)
            #expect(report.outcome.observed?.first?.partitions.map(\.description) == ["-10", "20", "30"])
            #expect(report.outcome.observed?.first?.indexes.map(\.name).contains("keep_payload") == true)
            #expect(f.decisions.reviews.last?.generatedPreview?.contains(plan.digest) == true)
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            #expect(f.rows == [["-12", "00FF"], ["-10", ""], ["19", nil]])
            try await f.run("SELECT COUNT(*) FROM \(table) PARTITION (p_tail)")
            #expect(f.rows == [["0"]])
            await model.checkStatus()
            #expect(model.report?.id == report.id && !model.canApply)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedRangeTailDropKeepsRemainingRowsAndStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_drop_tail")
            try await f.run("CREATE TABLE \(table)(id INT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10), PARTITION p_high VALUES LESS THAN(20), PARTITION p_tail VALUES LESS THAN(30))")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(-10,X''),(19,NULL)")
            let model = try f.open(table)
            #expect(!model.operationKinds.contains(structureMariaDBRangeTailDropOperation))
            await model.inspect()
            try #require(model.error == nil && model.operationKinds.contains(structureMariaDBRangeTailDropOperation))
            model.intent = .init(kind: structureMariaDBRangeTailDropOperation, partitions: ["p_high"])
            #expect(!model.canPreview)
            model.intent.partitions = ["p_tail"]
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed tail removal"))
            #expect(plan.matchesMariaDBRangeTailDrop && plan.locking.contains("native defaults"))
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing tail removal status"))
            #expect(report.outcome.state == "applied" && report.outcome.reconciled)
            #expect(report.outcome.observed?.first?.partitions.map(\.name) == ["p_low", "p_high"])
            #expect(report.outcome.observed?.first?.partitions.map(\.description) == ["-10", "20"])
            #expect(report.outcome.observed?.first?.indexes.map(\.name).contains("keep_payload") == true)
            #expect(f.decisions.reviews.last?.generatedPreview?.contains("Future values outside the remaining ranges will be rejected.") == true)
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            #expect(f.rows == [["-12", "00FF"], ["-10", ""], ["19", nil]])
            await model.checkStatus()
            #expect(model.report?.id == report.id && model.report?.outcome == report.outcome && !model.canApply)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedRangeTailSplitPreservesExactChildRowsAndReceipt() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_split_tail")
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_early VALUES LESS THAN(0), PARTITION p_source VALUES LESS THAN(40))")
            try await f.run("INSERT INTO \(table) VALUES (-9223372036854775808,X'00FF'),(0,X''),(19,NULL),(20,X'00'),(39,X'FF')")
            let model = try f.open(table)
            #expect(!model.operationKinds.contains(structureMariaDBRangeTailSplitOperation))
            await model.inspect()
            try #require(model.error == nil && model.operationKinds.contains(structureMariaDBRangeTailSplitOperation))
            model.intent = .init(kind: structureMariaDBRangeTailSplitOperation, partitions: ["p_source"], definitions: [
                .init(name: "p_left", bound: .init(kind: "range", to: [.init(kind: "integer", value: "0")])),
                .init(name: "p_right", bound: .init(kind: "range", to: [.init(kind: "integer", value: "40")]))
            ])
            #expect(!model.canPreview)
            model.intent.definitions?[0].bound.to?[0].value = "20"
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed range split"))
            #expect(plan.matchesMariaDBRangeTailSplit && plan.locking.contains("native defaults"))
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing range split outcome"))
            #expect(report.outcome.state == "applied" && report.outcome.reconciled)
            #expect(report.outcome.observed?.first?.partitions.map(\.name) == ["p_early", "p_left", "p_right"])
            #expect(report.outcome.observed?.first?.partitions.map(\.description) == ["0", "20", "40"])
            #expect(report.outcome.observed?.first?.indexes.contains { $0.name == "keep_payload" } == true)
            try await f.run("SELECT id,HEX(payload) FROM \(table) PARTITION (p_left) ORDER BY id")
            #expect(f.rows == [["0", ""], ["19", nil]])
            try await f.run("SELECT id,HEX(payload) FROM \(table) PARTITION (p_right) ORDER BY id")
            #expect(f.rows == [["20", "00"], ["39", "FF"]])
            await model.checkStatus()
            #expect(model.report?.id == report.id && model.report?.outcome == report.outcome && !model.canApply)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }


    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedFiniteRangeUsesLockedCopyAndRetainsLineage() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_finite_range")
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(-10,X''),(19,NULL)")
            let model = try f.open(table)
            #expect(!model.operationKinds.contains(structureMariaDBFiniteRangeCreateOperation))
            await model.inspect()
            let source = try #require(model.objects.first)
            try #require(model.error == nil && model.operationKinds == ["onlineIndex", structureMariaDBFiniteRangeCreateOperation,
                structureMariaDBListCreateOperation, structureMariaDBHashCreateOperation, structureMariaDBKeyCreateOperation])
            #expect(source.mariaDBFiniteRangeColumn == "id" && source.mariaDBHashCreateColumn == "id" && source.partitions.isEmpty)
            model.intent = .init(kind: structureMariaDBFiniteRangeCreateOperation, definitions: [
                .init(name: "p_low", bound: .init(kind: "range", to: [.init(kind: "integer", value: "-10")])),
                .init(name: "p_high", bound: .init(kind: "range", to: [.init(kind: "integer", value: "20")]))
            ], columns: ["payload"])
            #expect(!model.canPreview)
            model.intent.columns = ["id"]
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing exact finite RANGE preview"))
            var rangeSource = source
            rangeSource.mariaDBHashCreateColumn = nil
            rangeSource.mariaDBKeyCreateColumn = nil
            #expect(plan.matchesMariaDBFiniteRangeCreate && plan.objects == [rangeSource])
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = f.decisions.reviews.last?.generatedPreview
            #expect(disclosure?.contains("final exclusive cutoff of 20") == true)
            #expect(disclosure?.contains("ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY RANGE") == true)
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing finite RANGE outcome"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let converted = try #require(report.outcome.observed?.first)
            #expect(converted.identity != source.identity && converted.mariaDBFiniteRangeColumn == nil)
            #expect(converted.partitions.map(\.name) == ["p_low", "p_high"] && converted.partitions.map(\.description) == ["-10", "20"])
            #expect(converted.indexes == source.indexes)
            try await f.run("SELECT id,HEX(payload) FROM \(table) PARTITION (p_low)")
            #expect(f.rows == [["-12", "00FF"]])
            try await f.run("SELECT id,HEX(payload) FROM \(table) PARTITION (p_high) ORDER BY id")
            #expect(f.rows == [["-10", ""], ["19", nil]])
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedFiniteRangeRemovalKeepsRowsAndExactReceipt() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("maria_range_remove")
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0), PARTITION p_high VALUES LESS THAN(20))")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(0,X''),(19,NULL)")
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            let exact = try #require(f.rows)
            let model = try f.open(table)
            let operation = structureMariaDBFiniteRangeRemoveOperation
            model.intent = PhysicalStructureModel.emptyIntent(operation, engine: .mariadb, schema: f.schema)
            #expect(model.intent.valid && !model.canPreview && !model.operationKinds.contains(operation))
            await model.inspect()
            let source = try #require(model.objects.first)
            try #require(model.error == nil && model.operationKinds.contains(operation) && model.canPreview)
            #expect(!model.operationKinds.contains("removePartitioning"))
            #expect(source.partitions.map(\.description) == ["0", "20"])
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed finite RANGE removal"))
            #expect(plan.matchesMariaDBFiniteRangeRemove)
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
            #expect(disclosure.contains("ALGORITHM=COPY, LOCK=EXCLUSIVE REMOVE PARTITIONING;"))
            #expect(disclosure.contains("removes the final exclusive key cutoff"))
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing original removal receipt"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let unpartitioned = try #require(report.outcome.observed?.first)
            #expect(unpartitioned.identity != source.identity && unpartitioned.partitions.isEmpty)
            #expect(unpartitioned.indexes == source.indexes)
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            #expect(f.rows == exact)
            try await f.run("INSERT INTO \(table) VALUES (20,NULL)")
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedInteriorDropDisclosesLossAndSuccessorAndRetainsReceipt() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("range_interior_drop")
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0), PARTITION p_mid VALUES LESS THAN(10), PARTITION p_next VALUES LESS THAN(20), PARTITION p_high VALUES LESS THAN(40))")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(0,X'AA'),(9,X'BB'),(10,X''),(19,NULL),(20,X'CC')")
            let model = try f.open(table)
            let operation = structureMariaDBRangeInteriorDropOperation
            #expect(!model.operationKinds.contains(operation))
            await model.inspect()
            let source = try #require(model.inspection?.objects.first)
            try #require(model.error == nil && model.operationKinds.contains(operation) &&
                model.operationKinds.contains(structureMariaDBRangeTruncateOperation))
            #expect(source.mariaDBRangeInteriorDropNames == ["p_mid", "p_next"])
            model.intent = PhysicalStructureModel.emptyIntent(operation, engine: .mariadb, schema: f.schema)
            #expect(model.intent.partitions == nil && !model.canPreview)
            for unreviewed in [["p_low"], ["p_high"], ["P_MID"], ["p_mid", "p_next"]] {
                model.intent.partitions = unreviewed
                #expect(!model.canPreview)
            }
            model.intent.partitions = ["p_mid"]
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed interior DROP"))
            #expect(plan.matchesMariaDBRangeInteriorDrop && plan.destructive)
            let portable = try model.portableIntent.encoded()
            #expect(try PhysicalStructureIntentDocument.decode(portable) == model.portableIntent)
            #expect(!portable.contains("DROP PARTITION") && !portable.contains("executionId") && !portable.contains("fingerprint"))

            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
            #expect(disclosure.contains("Permanently discards every row in p_mid") &&
                disclosure.contains("0 inclusive to 10 exclusive route to p_next") && disclosure.contains("cutoff remains 40"))
            f.decisions.approve = true
            try await f.run("SELECT COUNT(*) FROM \(table) PARTITION (p_mid)")
            try #require(f.rows == [["2"]])
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing original DROP receipt"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let retained = try #require(report.outcome.observed?.first)
            #expect(retained.identity != source.identity && retained.partitions.map(\.name) == ["p_low", "p_next", "p_high"] &&
                retained.partitions.map(\.description) == ["0", "20", "40"] && retained.indexes == source.indexes)
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            #expect(f.rows == [["-12", "00FF"], ["10", ""], ["19", nil], ["20", "CC"]])
            try await f.run("INSERT INTO \(table) VALUES (0,NULL),(9,NULL)")
            try await f.run("SELECT id FROM \(table) PARTITION(p_next) ORDER BY id")
            #expect(f.rows == [["0"], ["9"], ["10"], ["19"]])
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedRangeTruncateRequiresAnExactPartitionAndKeepsOriginalStatus() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let table = f.own("range_truncate")
            try await f.run("CREATE TABLE \(table)(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0), PARTITION p_mid VALUES LESS THAN(10), PARTITION p_high VALUES LESS THAN(20))")
            try await f.run("INSERT INTO \(table) VALUES (-12,X'00FF'),(0,X'AA'),(9,X'BB'),(19,NULL)")
            let model = try f.open(table)
            let operation = structureMariaDBRangeTruncateOperation
            #expect(!model.operationKinds.contains(operation))
            await model.inspect()
            let source = try #require(model.objects.first)
            try #require(model.error == nil && model.operationKinds.contains(operation) &&
                model.operationKinds.contains(structureMariaDBFiniteRangeRemoveOperation))
            model.intent = PhysicalStructureModel.emptyIntent(operation, engine: .mariadb, schema: f.schema)
            #expect(model.intent.partitions == nil && !model.canPreview)
            model.intent.partitions = ["P_MID"]
            #expect(!model.canPreview)
            model.intent.partitions = ["p_low", "p_mid"]
            #expect(!model.canPreview)
            model.intent.partitions = ["p_mid"]
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed partition truncation"))
            #expect(plan.matchesMariaDBRangeTruncate && plan.consequences.first?.kind == "dataLoss")
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
            #expect(disclosure.contains("TRUNCATE PARTITION `p_mid`;") && disclosure.contains("Permanently removes all rows from p_mid"))
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing original truncate receipt"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let retained = try #require(report.outcome.observed?.first)
            #expect(retained.identity != source.identity && retained.partitions == source.partitions && retained.indexes == source.indexes)
            try await f.run("SELECT COUNT(*) FROM \(table) PARTITION (p_mid)")
            #expect(f.rows == [["0"]])
            try await f.run("SELECT id,HEX(payload) FROM \(table) ORDER BY id")
            #expect(f.rows == [["-12", "00FF"], ["19", nil]])
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] != nil &&
        ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_ADMIN_USER"] != nil))
    func mariaDBReviewedRangeExchangeBindsAndRetainsBothTables() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mariadb)
        do {
            let source = f.own("range_exchange"), stage = f.own("exchange_stage")
            let schema = f.schema
            let definition = "(id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB"
            try await f.run("CREATE TABLE \(source)\(definition) PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0), PARTITION p_high VALUES LESS THAN(20))")
            try await f.run("CREATE TABLE \(stage)\(definition)")
            try await f.run("INSERT INTO \(source) VALUES(-8,X'00FF'),(0,NULL)")
            try await f.run("INSERT INTO \(stage) VALUES(3,X''),(19,X'CA')")
            let model = try f.open(source)
            let operation = structureMariaDBRangeExchangeOperation
            #expect(!model.operationKinds.contains(operation))
            await model.inspect()
            let original = try #require(model.objects.first)
            try #require(model.error == nil && model.operationKinds.contains(operation))
            model.intent = PhysicalStructureModel.emptyIntent(operation, engine: .mariadb, schema: schema)
            #expect(model.intent.partitions == nil && !model.canPreview)
            model.intent.partitions = ["p_high"]
            #expect(!model.canPreview)
            model.intent.child = .init(schema: schema, table: source.uppercased(), create: false)
            #expect(!model.canPreview)
            model.intent.child = .init(schema: schema, table: stage, create: false)
            try #require(model.canPreview)
            await model.preparePreview()
            let plan = try #require(model.preview, Comment(rawValue: model.error ?? "Missing reviewed exchange"))
            #expect(plan.matchesMariaDBRangeExchange && plan.objects.map(\.target.table) == [source, stage])
            f.decisions.approve = false
            await model.apply()
            #expect(model.report == nil && model.preview == plan)
            let disclosure = try #require(f.decisions.reviews.last?.generatedPreview)
            #expect(disclosure.contains("EXCHANGE PARTITION `p_high` WITH TABLE `\(schema)`.`\(stage)`;"))
            f.decisions.approve = true
            await model.apply()
            let report = try #require(model.report, Comment(rawValue: model.error ?? "Missing original exchange receipt"))
            try #require(report.serverEvidence && report.outcome.state == "applied" && report.outcome.reconciled)
            let pair = try #require(report.outcome.observed)
            try #require(pair.count == 2)
            #expect(pair.map(\.target.table) == [source, stage] && pair[0].partitions == original.partitions)
            #expect(pair[0].identity != original.identity && pair[1].identity != plan.objects[1].identity)
            try await f.run("SELECT id,HEX(payload) FROM \(source) ORDER BY id")
            #expect(f.rows == [["-8", "00FF"], ["3", ""], ["19", "CA"]])
            try await f.run("SELECT id,HEX(payload) FROM \(stage)")
            #expect(f.rows == [["0", nil]])
            await model.checkStatus()
            #expect(model.error == nil && model.report == report && !model.canApply)
            await model.reconcile()
            #expect(model.error == nil && model.report == report)
            #expect(try PhysicalStructureReport.decode(report.encoded()) == report)
            await f.finish()
        } catch {
            await f.finish()
            throw error
        }
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DSN"] ?? "").isEmpty))
    func postgresConcurrentSuccessAndInvalidFailureUseExactNativeReview() async throws {
        let f = try await PhysicalIntegrationFixture.make(.postgresql)
        do {
            let table = f.own("index"), index = "e6i_" + f.suffix, failedIndex = "e6bad_" + f.suffix
            try await f.run("CREATE TABLE \(table)(id INTEGER NOT NULL)")
            try await f.run("INSERT INTO \(table) VALUES(1),(1)")
            let model = try f.open(table)
            await model.inspect()
            try #require(model.error == nil && model.operationKinds.contains("concurrentIndex"))
            model.intent = .init(kind: "concurrentIndex", index: .init(action: "add", name: index, columns: ["id"]))
            await model.preparePreview()
            let plan = try #require(model.preview)
            #expect(plan.transactionMode == "outsideTransaction" && plan.sql.count == 1 && plan.sql[0].contains("CONCURRENTLY"))
            let before = f.decisions.reviews.count
            f.decisions.approve = false; await model.apply()
            #expect(model.report == nil && model.preview == plan && f.decisions.reviews.count == before + 1)
            try await f.run("SELECT count(*) FROM pg_catalog.pg_class WHERE relname='\(index)'")
            #expect(f.rows == [["0"]])
            f.decisions.approve = true; await model.apply()
            let report = try #require(model.report)
            try #require(report.outcome.state == "applied" && report.outcome.steps.map(\.state) == ["applied"])
            #expect(f.decisions.reviews.last?.generatedPreview?.contains(plan.digest) == true)
            #expect(f.decisions.reviews.last?.generatedPreview?.contains(plan.objects[0].fingerprint) == true)
            await model.checkStatus(); #expect(model.report?.id == report.id && !model.canApply)
            await f.close()
            let failed = try f.open(table)
            failed.intent = .init(kind: "concurrentIndex", index: .init(action: "add", name: failedIndex, columns: ["id"], unique: true))
            await failed.preparePreview(); try #require(failed.preview != nil)
            await failed.apply()
            try #require(failed.report?.outcome.state == "failed")
            #expect(failed.objects.first?.indexes.contains { $0.name == failedIndex && !$0.valid } == true)
            try await f.run("SELECT i.indisvalid::text FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class c ON c.oid=i.indexrelid WHERE c.relname='\(failedIndex)'")
            #expect(f.rows == [["false"]])
            await failed.reconcile(); #expect(failed.report?.outcome.state == "failed" && !failed.canPreview)
            try await f.run("SELECT count(*) FROM \(table)"); #expect(f.rows == [["2"]])
        } catch { await f.finish(); throw error }
        await f.finish()
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DSN"] ?? "").isEmpty))
    func postgresPartitionCreateAndConcurrentDetachPreserveIndependentNativeOwners() async throws {
        let f = try await PhysicalIntegrationFixture.make(.postgresql)
        do {
            let parent = f.own("range"), child = f.own("child")
            try await f.run("CREATE TABLE \(parent)(id INTEGER NOT NULL) PARTITION BY RANGE(id)")
            let model = try f.open(parent)
            let childTarget = StructureTarget(schema: f.schema, table: child, create: false)
            let bound = StructurePhysicalBound(kind: "range", from: [.init(kind: "integer", value: "0")], to: [.init(kind: "integer", value: "10")])
            await model.inspect(); try #require(model.error == nil && model.operationKinds.contains("createPartition"))
            model.intent = .init(kind: "createPartition", child: childTarget, bound: bound)
            await model.preparePreview(); try #require(model.preview?.transactionMode == "transaction")
            await model.apply(); try #require(model.report?.outcome.state == "applied")
            try await f.run("INSERT INTO \(parent) VALUES(1)")
            await f.close()
            let detach = try f.open(parent)
            await detach.inspect(); detach.intent = .init(kind: "detachPartition", child: childTarget, concurrent: true)
            await detach.preparePreview(); let plan = try #require(detach.preview)
            #expect(plan.transactionMode == "outsideTransaction" && plan.sql[0].contains("CONCURRENTLY"))
            await detach.apply(); try #require(detach.report?.outcome.state == "applied")
            await detach.checkStatus(); #expect(detach.report?.plan == plan && !detach.canApply)
            try await f.run("SELECT count(*) FROM \(parent)"); #expect(f.rows == [["0"]])
            try await f.run("SELECT count(*) FROM \(child)"); #expect(f.rows == [["1"]])
            let evidence = try #require(detach.report)
            let file = f.directory.appendingPathComponent("review.dbeerphysicalreport")
            await detach.saveReport(to: file, expected: evidence, version: nil)
            #expect(try PhysicalStructureReport.decode(SQLFileBinding.read(file).text) == evidence)
            await f.close()
            let reopen = try f.open(parent), helpers = f.decisions.helpers
            await reopen.openReport(from: file)
            #expect(reopen.openedReport == evidence && reopen.report == nil && reopen.preview == nil && !reopen.canCheckStatus && f.decisions.helpers == helpers)
            #expect(f.workspace.physicalStructureReports.count == 2)
        } catch { await f.finish(); throw error }
        await f.finish()
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MYSQL_PORT"] ?? "").isEmpty))
    func mysqlStrictOnlineIndexAndStorageEngineUseNormalNativeWorkflow() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mysql)
        do {
            let table = f.own("online"), index = "e6i_" + f.suffix
            try await f.run("CREATE TABLE \(table)(id INTEGER NOT NULL PRIMARY KEY,payload INTEGER) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES(1,7)")
            let model = try f.open(table)
            await model.inspect(); try #require(model.error == nil && model.operationKinds.contains("onlineIndex"))
            model.intent = .init(kind: "onlineIndex", index: .init(action: "add", name: index, columns: ["payload"]), algorithm: "INPLACE", lock: "NONE")
            await model.preparePreview(); let plan = try #require(model.preview)
            #expect(plan.transactionMode == "implicitCommit" && plan.sql[0].contains("ALGORITHM=INPLACE") && plan.sql[0].contains("LOCK=NONE"))
            await model.apply(); try #require(model.report?.outcome.state == "applied")
            await f.close()
            let engine = try f.open(table)
            engine.intent = .init(kind: "storageEngine", engine: "MyISAM", algorithm: "COPY", lock: "EXCLUSIVE")
            await engine.preparePreview(); try #require(engine.preview != nil)
            await engine.apply(); try #require(engine.report?.outcome.state == "applied")
            #expect(engine.objects.first?.storageEngine == "MyISAM")
            try await f.run("SELECT id,payload FROM \(table)"); #expect(f.rows == [["1", "7"]])
            #expect(!engine.canApply && !engine.canPreview)
        } catch { await f.finish(); throw error }
        await f.finish()
    }
    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MYSQL_PORT"] ?? "").isEmpty))
    func mysqlTypedRangePartitionAndTruncateAreReviewedSeparately() async throws {
        let f = try await PhysicalIntegrationFixture.make(.mysql)
        do {
            let table = f.own("partition")
            try await f.run("CREATE TABLE \(table)(id INTEGER NOT NULL PRIMARY KEY,payload INTEGER) ENGINE=InnoDB")
            try await f.run("INSERT INTO \(table) VALUES(1,7),(11,8)")
            let model = try f.open(table)
            let definitions = [StructurePhysicalPartitionDefinition(name: "p0", bound: .init(kind: "range", to: [.init(kind: "integer", value: "10")])),
                .init(name: "pmax", bound: .init(kind: "range", to: [.init(kind: "max")]))]
            model.intent = .init(kind: "partitionTable", algorithm: "COPY", lock: "SHARED", definitions: definitions, method: "range", columns: ["id"])
            await model.preparePreview(); let plan = try #require(model.preview)
            #expect(plan.sql[0].contains("PARTITION BY RANGE") && plan.sql[0].contains("ALGORITHM=COPY") && plan.sql[0].contains("LOCK=SHARED"))
            await model.apply(); try #require(model.report?.outcome.state == "applied")
            await f.close()
            let truncate = try f.open(table)
            await truncate.inspect(); try #require(truncate.operationKinds.contains("truncatePartition"))
            truncate.intent = .init(kind: "truncatePartition", algorithm: "INPLACE", lock: "NONE", partitions: ["p0"])
            await truncate.preparePreview(); try #require(truncate.preview?.destructive == true)
            await truncate.apply(); try #require(truncate.report?.outcome.state == "applied")
            #expect(truncate.report?.plan.draft.intent.partitions == ["p0"] && !truncate.canApply)
            try await f.run("SELECT id,payload FROM \(table) ORDER BY id"); #expect(f.rows == [["11", "8"]])
            await truncate.checkStatus(); await truncate.reconcile()
            #expect(truncate.report?.outcome.state == "applied" && truncate.report?.outcome.reconciled == true)
        } catch { await f.finish(); throw error }
        await f.finish()
    }
}
