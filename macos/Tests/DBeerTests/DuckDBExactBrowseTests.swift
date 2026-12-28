import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBExactBrowseTests {
    private struct Fixture: Decodable {
        struct Request: Decodable { let catalog: CatalogRequest }
        let capability: String
        let cursorCapability: String
        let command: Request
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-exact-browse-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
    }

    @Test func negotiatedOperatorsPreserveExactScalarBoundaries() throws {
        let input = try fixture()
        let caps = DuckDBCatalogAdmission.sampleCapabilities.union(DuckDBCatalogAdmission.capabilities)
            .union(["browseFilterTreeV1", DuckDBCatalogAdmission.sortCapability, input.capability, input.cursorCapability])
        var request = input.command.catalog
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: caps))
        for missing in [input.capability, input.cursorCapability, NativeValue.capability, DuckDBCatalogAdmission.sortCapability] {
            #expect(!DuckDBCatalogAdmission.admits(request, capabilities: caps.subtracting([missing])))
        }
        request.page = 1
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: caps))
        request.page = nil
        request.cursor = "caller-supplied"
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: caps))
        let columns = [["name": "stamp", "nativeType": "TIMESTAMP_NS"], ["name": "large_value", "nativeType": "UHUGEINT"]]
        #expect(!DuckDBCatalogAdmission.filtersMatchColumns(request.filterExpression, columns: columns))
        #expect(DuckDBCatalogAdmission.filtersMatchColumns(request.filterExpression, columns: columns, extended: true))
        struct Samples: Decodable {
            struct Entry: Decodable { let type, input, rejected: String }
            let samples: [Entry]
        }
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-search-predicates-v1.json")
        let samples = try JSONDecoder().decode(Samples.self, from: Data(contentsOf: file)).samples
        for sample in samples {
            let metadata = [["name": "v", "nativeType": sample.type]]
            let column = ResultColumn(index: 0, name: "v", engine: .duckdb, nativeType: sample.type)
            #expect(DuckDBCatalogAdmission.isSortable("v", columns: metadata, extended: true))
            #expect(DuckDBCatalogAdmission.sampleValueKind(column, extended: true) == DuckDBSearchPredicates.kind(sample.type))
            let condition = CatalogFilterExpression.predicate(.init(column: "v", operator: "ne", value: sample.input))
            #expect(DuckDBCatalogAdmission.filtersMatchColumns(condition, columns: metadata, extended: true))
            let unsafe = CatalogFilterExpression.predicate(.init(column: "v", operator: "eq", value: sample.rejected))
            #expect(!DuckDBCatalogAdmission.filtersMatchColumns(unsafe, columns: metadata, extended: true))
            #expect(!DuckDBCatalogAdmission.filtersMatchColumns(condition, columns: metadata))
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_EXACT_BROWSE"] != nil))
    func selectedNativeCellsProfilesAndContinuationRemainOnOneOwner() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let database = try #require(env["DBEER_TEST_DUCKDB_EXACT_BROWSE"])
        let directory = root.appendingPathComponent("build/duckdb-exact-browse/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let original = directory.appendingPathComponent("source.duckdb")
        try FileManager.default.copyItem(at: URL(fileURLWithPath: database), to: original)
        let bytes = try Data(contentsOf: original)
        let profile = SavedConnection(name: "Read-only DuckDB", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: original.path)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let table = CatalogNode(profileID: profile.id, name: "exact_rows", kind: .object,
                schema: "main", object: "exact_rows", objectKind: "table")
            let document = try #require(await workspace.openData(table))
            let sessionID = try #require(document.runtime?.sessionId)
            try #require(DuckDBCatalogAdmission.supportsExact(document.runtime?.capabilities ?? []))
            try await verifyCellsAndSamples(workspace, document)
            try await verifyPages(workspace, document)
            #expect(document.runtime?.sessionId == sessionID && document.runtime?.transactionStatus == .idle)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == bytes)
        #expect(!FileManager.default.fileExists(atPath: original.path + ".wal"))
    }

    private func verifyCellsAndSamples(_ workspace: ApplicationWorkspace, _ document: SQLDocument) async throws {
        let grid = try #require(document.grid)
        let cell = ResultGridCell(row: 0, column: 2)
        let equal = try TableBrowseNavigation.cellFilter(.init(action: .equal, cell: cell, rows: []),
            document: document, workspace: workspace, grid: grid)
        #expect(equal.filterExpression?.condition?.value == "2024-02-29 12:00:00.000000001")
        let selected = try TableBrowseNavigation.cellFilter(.init(action: .selectedValues, cell: cell, rows: [0, 1, 3]),
            document: document, workspace: workspace, grid: grid)
        #expect(selected.filterExpression?.children?.count == 2)
        let exclude = try TableBrowseNavigation.cellFilter(.init(action: .exclude, cell: .init(row: 1, column: 3), rows: []),
            document: document, workspace: workspace, grid: grid)
        #expect(exclude.filterExpression?.children?.first?.condition?.value == "false")
        #expect(exclude.filterExpression?.children?.last?.condition?.operator == "isNull")
        document.browseDraftConfiguration = equal
        let apply = try #require(TableBrowseNavigation.apply(document: document, workspace: workspace))
        await apply.value
        #expect(document.tableResult?.rows?.count == 135)
        let current = try #require(document.grid)
        let numbers = try workspace.makeGridProfileServer(document: document, grid: current, column: current.columns[1])
        await numbers.capture()
        let report = try #require(numbers.report)
        #expect(report.rowCount == 405 && report.nullCount == 202 && !report.scope.partial)
        #expect(report.columns.first?.sum == "69077320484950508083065045308648946925365")
        await numbers.close()
        let clock = try workspace.makeGridProfileServer(document: document, grid: current, column: current.columns[2])
        await clock.capture()
        let times = try #require(clock.report)
        #expect(times.columns.first?.distinctCount == 2 && times.columns.first?.sum == nil)
        #expect(times.columns.first?.frequencies.first?.count == 270)
        await clock.close()
        #expect(document.grid === current)
    }

    private func verifyPages(_ workspace: ApplicationWorkspace, _ document: SQLDocument) async throws {
        let input = try fixture().command.catalog
        document.browseDraftConfiguration = .init(filterExpression: input.filterExpression, sort: input.sort ?? [])
        let apply = try #require(TableBrowseNavigation.apply(document: document, workspace: workspace))
        await apply.value
        var ids = Set<String>()
        var tokens = Set<String>()
        for page in 0..<3 {
            if page > 0 {
                let next = try #require(TableBrowseNavigation.nextPage(document: document, workspace: workspace))
                await next.value
            }
            let rows = try #require(document.tableResult?.rows)
            try #require(document.page == page && rows.count == (page == 2 ? 5 : 200))
            for row in rows { ids.insert(try #require(row[0])) }
            if page < 2 {
                let token = try #require(document.tableNextCursor)
                #expect(DuckDBCatalogAdmission.validCursor(token) && !tokens.contains(token))
                tokens.insert(token)
            }
        }
        #expect(ids.count == 405 && tokens.count == 2 && document.tableNextCursor == nil)
        #expect(TableBrowseNavigation.nextPage(document: document, workspace: workspace) == nil)
    }
}
