import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBParquetWorkerTests {
    @Test(arguments: ["success", "extra", "deadline"])
    func standaloneWorkerAcceptsOneCorrelatedTerminalAndCanBeStopped(mode: String) async throws {
        let worker = DuckDBParquetWorker(executable: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json, signal, sys, time
        mode=sys.argv[1]
        if mode=='deadline': signal.signal(signal.SIGTERM, signal.SIG_IGN)
        lines=sys.stdin.readlines()
        assert len(lines)==1
        command=json.loads(lines[0])
        assert set(command)=={'type','requestId','protocolVersion','duckdbParquetPreview'}
        assert command['type']=='duckdb.parquetPreview' and command['protocolVersion']==6
        assert command['duckdbParquetPreview']=={'path':'/fixtures/input.parquet','fileIdentity':{'device':'1','inode':'2'}}
        if mode=='deadline': time.sleep(10)
        reply={'type':'duckdb.parquetPreview.result','requestId':command['requestId'],'hasMore':False,
               'columns':[{'index':0,'name':'n','engine':'duckdb','nativeType':'BIGINT'}],
               'rows':[['-9223372036854775808']],
               'nativeValues':[[{'kind':'integer','engine':'duckdb','nativeType':'BIGINT','value':'-9223372036854775808'}]]}
        print(json.dumps(reply),flush=True)
        if mode=='extra': print(json.dumps(reply),flush=True)
        """#, mode], timeout: mode == "deadline" ? .milliseconds(150) : .seconds(5))
        let identity = DuckDBAgentFileIdentity(device: "1", inode: "2")
        switch mode {
        case "success":
            let result = try await worker.preview(path: "/fixtures/input.parquet", identity: identity)
            #expect(result.rows == [["-9223372036854775808"]] && !result.hasMore)
        case "extra":
            await #expect(throws: BackendTransportError(.invalidMessage)) {
                try await worker.preview(path: "/fixtures/input.parquet", identity: identity)
            }
        default:
            await #expect(throws: DuckDBParquetWorker.Interruption.deadline) {
                try await worker.preview(path: "/fixtures/input.parquet", identity: identity)
            }
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_PARQUET_PREVIEW"] == "1"))
    func normalModelPreviewsABoundedNativeParquetFile() async throws {
        let path = try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PARQUET_PATH"])
        let url = URL(fileURLWithPath: path)
        let source = try Data(contentsOf: url)
        let lease = try #require(DuckDBAgentFileLease.open(at: path))
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let helper = root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let model = DuckDBParquetPreviewModel(file: url, lease: lease, worker: DuckDBParquetWorker(executable: helper))
        await model.load()
        guard case .result(let result) = model.state else {
            Issue.record("The dedicated helper did not return a Parquet preview.")
            return
        }
        #expect(result.columns.map(\.name) == ["id", "decimal_value", "data"])
        #expect(result.rows.count == 100 && result.hasMore)
        #expect(result.rows.first == ["0", "-9007199254740993.1200", nil])
        #expect(result.nativeValues.first?.map(\.kind) == ["integer", "decimal", "null"])
        #expect(result.nativeValues.dropFirst().first?.last?.value == "AP8=")
        #expect(try Data(contentsOf: url) == source)
    }
}
