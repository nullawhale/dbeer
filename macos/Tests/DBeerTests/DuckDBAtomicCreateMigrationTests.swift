import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBAtomicCreateMigrationTests {
    private struct Fixture: Decodable {
        struct Typed: Decodable {
            let capability: String
            let drafts: [StructureDraft]
            let sql: [String]
            let risk: String
        }
        struct Group: Decodable {
            let capability: String
            let risk: String
            let additionalObjects: [StructureMigrationObject]
            let sql: [String]
        }
        struct Mixed: Decodable {
            let capability: String
            let load: BackendCommand
            let appendObject: StructureMigrationObject
            let appendBaseline: StructureBaseline
            let sql: String
            let risk: String
            let appendRisk: String
        }
        struct AppendGroup: Decodable {
            let capability: String
            let risk: String
            let additionalAppend: StructureMigrationObject
            let sql: String
        }
        struct After: Decodable {
            let capability: String
            let prerequisites: [[String]]
            let order: [String]
        }
        struct Columns: Decodable {
            let capability: String
            let risk: String
            let duckDBAppendColumns: [StructureColumn]
            let sql: [String]
        }
        let capability: String
        let connection: BackendCommand
        let load: BackendCommand
        let preview: BackendCommand
        let plan: StructureMigrationPlan
        let outcome: StructureMigrationOutcome
        let rolledBack: StructureMigrationOutcome
        let unknown: StructureMigrationOutcome
        let typed: Typed
        let group: Group
        let mixed: Mixed
        let appendGroup: AppendGroup
        let after: After
        let columns: Columns
    }

    @Test func reviewedSQLRequiresTheSameLiveFileAndUnmodifiedPreview() async throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let plan = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url)).plan
        let directory = repository.appendingPathComponent("build/duckdb-script-export/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("selected.sql")
        let destination = directory.appendingPathComponent("migration.sql")
        let contents = Data("original file".utf8)
        try contents.write(to: database)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: database.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Reviewed migration", settings: settings)
        var commands: [String] = []
        var closed = false
        let composer = MigrationComposerModel(profile: profile, initialTarget: .init(schema: "main", table: "", create: true),
            connect: { "migration-owner" }, send: { command in
                commands.append(command.type)
                var result = BackendMessage(type: command.type + ".result", requestId: command.requestId,
                                            sessionId: command.sessionId, queryId: command.queryId)
                result.connected = true
                result.transactionStatus = .idle
                result.structure = .init(migration: .init(plan: plan, draft: plan.draft))
                return result
            }, authorize: { _, _, _ in Issue.record("Export requested execution authority"); return nil },
            bindingIsCurrent: { true }, helperIsClosed: { closed })
        composer.draft = plan.draft
        await composer.preparePreview()
        try #require(composer.exportablePlan == plan)
        var forged = plan
        forged.steps[0].sql[0] += " DROP TABLE unrelated;"
        #expect(MigrationReviewText.sql(forged).isEmpty)
        await composer.exportSQL(to: destination, expected: forged, version: nil)
        #expect(composer.error != nil && !FileManager.default.fileExists(atPath: destination.path))
        let version = try SQLFileBinding.version(of: database, maximumBytes: 128)
        await composer.exportSQL(to: database, expected: plan, version: version)
        #expect(composer.error != nil)
        #expect(try Data(contentsOf: database) == contents)
        closed = true
        await composer.exportSQL(to: destination, expected: plan, version: nil)
        #expect(composer.error != nil && !FileManager.default.fileExists(atPath: destination.path))
        closed = false
        try Data("changed".utf8).write(to: database.appendingPathExtension("wal"))
        #expect(composer.exportablePlan == nil)
        await composer.exportSQL(to: destination, expected: plan, version: nil)
        #expect(composer.error != nil && !FileManager.default.fileExists(atPath: destination.path))
        #expect(commands == ["structure.migration.preview"])
    }

    @Test func orderedColumnsShareOneBaselineAndRetainEachStatement() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        #expect(fixture.columns.capability == DuckDBAtomicCreateMigrationAdmission.columnsCapability)
        var object = fixture.mixed.appendObject
        object.duckDBAppendColumns = fixture.columns.duckDBAppendColumns
        let draft = StructureMigrationDraft(version: 1, objects: [object], repairs: [])
        let portable = MigrationDraftDocument(draft: draft)
        #expect(try MigrationDraftDocument.decode(portable.encoded()).draft == draft)
        var preview = fixture.preview
        preview.structure?.migration?.draft = draft
        var legacy = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true,
            supportsCreateAppend: true, supportsCreateAppendGroup: true, supportsAfter: true)
        #expect(throws: BackendRequestError.invalidCommand) { try legacy.admit(preview, live: true) }
        var owner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true,
            supportsCreateAppend: true, supportsCreateAppendGroup: true, supportsAfter: true, supportsColumns: true)
        try owner.admit(preview, live: true)

        var plan = fixture.plan
        plan.draft = draft
        plan.duckDBAtomicCreate = nil
        plan.duckDBAtomicCreateAppend = true
        plan.risks = [fixture.appendGroup.risk]
        let baseline = fixture.mixed.appendBaseline
        plan.baselines = [baseline]
        var step = plan.steps[1]
        step.target = object.target
        step.draft = object.draft
        step.draft.columns += fixture.columns.duckDBAppendColumns
        step.sql = [fixture.mixed.sql] + fixture.columns.sql
        step.risks = [fixture.mixed.appendRisk, fixture.columns.risk]
        let identity = try #require(baseline.duckDBColumnAppendTableIdentity)
        step.before = [.init(target: object.target, initialFingerprint: baseline.fingerprint, identityDigest: identity, afterSteps: [])]
        step.after = step.before
        step.after[0].afterSteps = [step.id]
        plan.steps = [step]
        try #require(plan.valid)
        #expect(!DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan, supportsColumns: false))
        var altered = plan
        altered.steps[0].sql.swapAt(1, 2)
        #expect(!altered.valid)
        altered = plan
        altered.draft.objects[0].duckDBAppendColumns?[1].name = "ACTIVE FLAG"
        #expect(!altered.draft.valid)
        altered = plan
        altered.steps[0].draft.columns.removeLast()
        #expect(!altered.valid)
        altered = plan
        altered.draft.objects[0].duckDBAppendColumns = []
        #expect(!altered.draft.valid)

        var receipt = fixture.outcome
        receipt.duckDBAtomicCreate = nil
        receipt.duckDBAtomicCreateAppend = true
        var result = receipt.steps[1]
        result.observed?[0].target = object.target
        result.statements = Array(repeating: .init(state: "applied"), count: 3)
        receipt.steps = [result]
        let report = MigrationExecutionDocument(plan: plan, outcome: receipt)
        #expect(try MigrationExecutionDocument.decode(report.encoded()) == report)
        receipt.steps[0].statements.removeLast()
        #expect(!MigrationTransportAdmission.matches(receipt, plan: plan))
        receipt.steps[0].observed = nil
        receipt.state = "failed"
        receipt.steps[0].state = "failed"
        receipt.steps[0].statements = [.init(state: "rolledBack"), .init(state: "failed"), .init(state: "notStarted")]
        #expect(MigrationTransportAdmission.matches(receipt, plan: plan))
        receipt.steps[0].statements.swapAt(1, 2)
        #expect(!receipt.valid)
        receipt.state = "outcomeUnknown"
        receipt.steps[0].state = "outcomeUnknown"
        receipt.steps[0].statements = Array(repeating: .init(state: "unknown"), count: 3)
        #expect(MigrationTransportAdmission.matches(receipt, plan: plan))
        receipt.steps[0].statements[1].state = "notStarted"
        #expect(!receipt.valid)
    }

    @Test func explicitPrerequisitesRequireNegotiationAndDeterministicPlanOrder() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        #expect(fixture.after.capability == DuckDBAtomicCreateMigrationAdmission.afterCapability)
        var draft = fixture.plan.draft
        draft.objects += fixture.group.additionalObjects
        try #require(draft.objects.count == fixture.after.prerequisites.count)
        for i in draft.objects.indices { draft.objects[i].after = fixture.after.prerequisites[i] }
        let order = try #require(DuckDBAtomicCreateMigrationAdmission.executionOrder(draft.objects))
        #expect(order.map(\.id) == fixture.after.order)
        var request = fixture.preview
        request.structure?.migration?.draft = draft
        var legacy = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true,
            supportsCreateAppend: true, supportsCreateAppendGroup: true)
        #expect(throws: BackendRequestError.invalidCommand) { try legacy.admit(request, live: true) }
        var owner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true, supportsAfter: true)
        try owner.admit(request, live: true)
        for invalid in [["first"], ["second"], ["unknown"], ["fourth", "fourth"]] {
            draft.objects[1].after = invalid
            request.structure?.migration?.draft = draft
            #expect(throws: BackendRequestError.invalidCommand) { try owner.admit(request, live: true) }
        }

        var plan = fixture.plan
        plan.draft.objects.reverse()
        #expect(!plan.valid)
        plan.draft.objects[0].after = ["first"]
        #expect(plan.valid)
        #expect(!DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan, supportsAfter: false))
        #expect(MigrationReviewText.confirmation(plan).contains("Step 2 · After step 1"))
        var changed = plan
        changed.draft.objects[1].after = ["second"]
        #expect(!changed.valid)
        changed = plan
        changed.steps[0].before[0].target.create = false
        #expect(!changed.valid)
    }

    @Test func createCheckpointsRetainOrderedTargetsAndDistinctIdentities() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let plan = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url)).plan
        try #require(plan.valid && plan.steps.count == 2)

        var changedBefore = plan
        changedBefore.steps[1].before[0].target.create = false
        #expect(!changedBefore.valid)
        var changedAfter = plan
        changedAfter.steps[0].after[1].target.create = false
        #expect(!changedAfter.valid)
        var reordered = plan
        reordered.steps[1].after.swapAt(0, 1)
        #expect(!reordered.valid)

        var duplicate = plan
        let identity = plan.steps[0].before[0].identityDigest
        for i in duplicate.steps.indices {
            duplicate.steps[i].before[1].identityDigest = identity
            duplicate.steps[i].after[1].identityDigest = identity
        }
        #expect(!duplicate.valid)
        let encoded = try JSONEncoder().encode(duplicate)
        #expect(throws: BackendTransportError.self) { try JSONDecoder().decode(StructureMigrationPlan.self, from: encoded) }
    }

    @Test func mixedPlanRequiresExactOldTableAndWholeGroupReceipt() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let mixed = fixture.mixed
        #expect(mixed.capability == DuckDBAtomicCreateMigrationAdmission.createAppendCapability)
        var plan = fixture.plan
        plan.duckDBAtomicCreate = nil
        plan.duckDBAtomicCreateAppend = true
        plan.risks = [mixed.risk]
        plan.draft.objects[1] = mixed.appendObject
        plan.baselines[1] = mixed.appendBaseline
        plan.steps[1].target = mixed.appendObject.target
        plan.steps[1].draft = mixed.appendObject.draft
        plan.steps[1].sql = [mixed.sql]
        plan.steps[1].risks = [mixed.appendRisk]
        let identity = try #require(mixed.appendBaseline.duckDBColumnAppendTableIdentity)
        for i in plan.steps.indices {
            plan.steps[i].before[1].target = mixed.appendObject.target
            plan.steps[i].before[1].identityDigest = identity
            plan.steps[i].after[1].target = mixed.appendObject.target
            plan.steps[i].after[1].identityDigest = identity
        }
        #expect(plan.valid)
        #expect(!DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan, supportsCreateAppend: false))
        var sharedIdentity = plan
        for i in sharedIdentity.steps.indices {
            sharedIdentity.steps[i].before[0].identityDigest = identity
            sharedIdentity.steps[i].after[0].identityDigest = identity
        }
        #expect(!sharedIdentity.valid)
        var omittedIdentity = plan
        omittedIdentity.steps[0].before[1].identityDigest = String(repeating: "c", count: 64)
        #expect(!omittedIdentity.valid)
        var altered = plan
        altered.steps[1].sql[0] += " "
        #expect(!altered.valid)
        var wrongBaseline = plan
        wrongBaseline.baselines[1].duckDBColumnAppendTableIdentity = nil
        #expect(!wrongBaseline.valid)

        var preview = fixture.preview
        preview.structure?.migration?.draft = plan.draft
        var old = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true)
        #expect(throws: BackendRequestError.invalidCommand) { try old.admit(mixed.load, live: true) }
        #expect(throws: BackendRequestError.invalidCommand) { try old.admit(preview, live: true) }
        var owner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true, supportsCreateAppend: true)
        try owner.admit(mixed.load, live: true)
        try owner.admit(preview, live: true)

        var receipt = fixture.outcome
        receipt.duckDBAtomicCreate = nil
        receipt.duckDBAtomicCreateAppend = true
        receipt.steps[1].observed?[0].target = mixed.appendObject.target
        #expect(MigrationTransportAdmission.matches(receipt, plan: plan))
        let report = MigrationExecutionDocument(plan: plan, outcome: receipt)
        #expect(try MigrationExecutionDocument.decode(report.encoded()) == report)
        receipt.steps[1].observed?[0].identityDigest = String(repeating: "c", count: 64)
        #expect(!MigrationTransportAdmission.matches(receipt, plan: plan))
        receipt.steps[1].observed = nil
        #expect(!receipt.valid)
        var unknown = fixture.unknown
        unknown.duckDBAtomicCreate = nil
        unknown.duckDBAtomicCreateAppend = true
        #expect(MigrationTransportAdmission.matches(unknown, plan: plan))
        #expect(!MigrationTransportAdmission.preserves(receipt, previous: unknown, plan: plan))
    }

    @Test func multipleAppendsRequireNegotiationAndIndependentTableIdentities() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        #expect(fixture.appendGroup.capability == DuckDBAtomicCreateMigrationAdmission.createAppendGroupCapability)
        var plan = fixture.plan
        plan.duckDBAtomicCreate = nil
        plan.duckDBAtomicCreateAppend = true
        plan.risks = [fixture.appendGroup.risk]
        plan.draft.objects = [fixture.mixed.appendObject, fixture.appendGroup.additionalAppend]
        var preview = fixture.preview
        preview.structure?.migration?.draft = plan.draft
        var pairOwner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true, supportsCreateAppend: true)
        #expect(throws: BackendRequestError.invalidCommand) { try pairOwner.admit(preview, live: true) }
        var owner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true, supportsCreateAppend: true,
            supportsCreateAppendGroup: true)
        try owner.admit(preview, live: true)
        for i in plan.steps.indices {
            let object = plan.draft.objects[i]
            var baseline = fixture.mixed.appendBaseline
            baseline.id = "append-\(i)"
            baseline.target = object.target
            baseline.fingerprint = String(repeating: i == 0 ? "2" : "3", count: 64)
            baseline.duckDBColumnAppendTableIdentity = String(repeating: i == 0 ? "a" : "b", count: 64)
            plan.baselines[i] = baseline
            plan.steps[i].objectId = object.id
            plan.steps[i].target = object.target
            plan.steps[i].draft = object.draft
            plan.steps[i].sql = [i == 0 ? fixture.mixed.sql : fixture.appendGroup.sql]
            plan.steps[i].risks = [fixture.mixed.appendRisk]
        }
        var checkpoints = try plan.baselines.map { baseline in
            StructureMigrationExpectation(target: baseline.target, initialFingerprint: baseline.fingerprint,
                identityDigest: try #require(baseline.duckDBColumnAppendTableIdentity), afterSteps: [])
        }
        for i in plan.steps.indices {
            plan.steps[i].before = checkpoints
            for target in checkpoints.indices { checkpoints[target].afterSteps.append(plan.steps[i].id) }
            plan.steps[i].after = checkpoints
        }
        #expect(plan.valid)
        #expect(!DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan, supportsCreateAppendGroup: false))
        var duplicate = plan
        duplicate.baselines[1].duckDBColumnAppendTableIdentity = plan.baselines[0].duckDBColumnAppendTableIdentity
        for i in duplicate.steps.indices {
            duplicate.steps[i].before[1].identityDigest = checkpoints[0].identityDigest
            duplicate.steps[i].after[1].identityDigest = checkpoints[0].identityDigest
        }
        #expect(!duplicate.valid)
        var aliased = plan.draft
        aliased.objects[1].target.table = "SENTINEL"
        preview.structure?.migration?.draft = aliased
        #expect(throws: BackendRequestError.invalidCommand) { try owner.admit(preview, live: true) }
        var dependent = plan.draft
        dependent.objects[1].after = [dependent.objects[0].id]
        preview.structure?.migration?.draft = dependent
        #expect(throws: BackendRequestError.invalidCommand) { try owner.admit(preview, live: true) }
        var orderedOwner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true,
            supportsCreateAppend: true, supportsCreateAppendGroup: true, supportsAfter: true)
        try orderedOwner.admit(preview, live: true)
        plan.draft = dependent
        #expect(plan.valid)
    }

    @Test func sharedPlanHasOneAtomicGroupAndOnlyWholeGroupObservations() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let plan = fixture.plan
        #expect(fixture.capability == DuckDBAtomicCreateMigrationAdmission.capability)
        #expect(fixture.connection.connection?.hasValidNativeFields == true && fixture.connection.connection?.sessionPurpose == DuckDBAtomicCreateMigrationAdmission.purpose)
        #expect(DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan) && plan.valid)
        #expect(fixture.preview.structure?.migration?.draft == plan.draft && fixture.load.structure?.target == plan.draft.objects[0].target)
        #expect(MigrationTransportAdmission.matches(fixture.outcome, plan: plan))
        #expect(MigrationTransportAdmission.matches(fixture.rolledBack, plan: plan))
        #expect(MigrationTransportAdmission.matches(fixture.unknown, plan: plan))

        var typedPlan = plan
        #expect(fixture.typed.capability == DuckDBStructureCreateAdmission.typedCapability)
        try #require(fixture.typed.drafts.count == 2 && fixture.typed.sql.count == 2)
        for (index, draft) in fixture.typed.drafts.enumerated() {
            typedPlan.draft.objects[index].draft = draft
            typedPlan.steps[index].draft = draft
            typedPlan.steps[index].sql = [fixture.typed.sql[index]]
            typedPlan.steps[index].risks = [fixture.typed.risk]
        }
        #expect(typedPlan.valid)
        #expect(!DuckDBAtomicCreateMigrationAdmission.admitsPlan(typedPlan, supportsTypedCreate: false))
        #expect(MigrationTransportAdmission.matches(fixture.outcome, plan: typedPlan))
        var typedPreview = fixture.preview
        typedPreview.structure?.migration?.draft = typedPlan.draft
        var legacyOwner = DuckDBAtomicCreateMigrationOwner()
        #expect(throws: BackendRequestError.invalidCommand) { try legacyOwner.admit(typedPreview, live: true) }
        var typedOwner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true)
        try typedOwner.admit(typedPreview, live: true)

        #expect(fixture.group.capability == DuckDBAtomicCreateMigrationAdmission.groupCapability)
        var groupPlan = typedPlan
        groupPlan.risks = [fixture.group.risk]
        for (index, object) in fixture.group.additionalObjects.enumerated() {
            groupPlan.draft.objects.append(object)
            var baseline = typedPlan.baselines[0]
            baseline.id = "group-baseline-\(index)"
            baseline.target = object.target
            groupPlan.baselines.append(baseline)
            var step = typedPlan.steps[0]
            step.id = "group-step-\(index)"
            step.target = object.target
            step.objectId = object.id
            step.draft = object.draft
            step.sql = [fixture.group.sql[index]]
            groupPlan.steps.append(step)
        }
        var checkpoints = groupPlan.baselines.enumerated().map { index, baseline in
            StructureMigrationExpectation(target: baseline.target, initialFingerprint: baseline.fingerprint,
                identityDigest: String(repeating: String(index), count: 64), afterSteps: [])
        }
        for index in groupPlan.steps.indices {
            groupPlan.steps[index].before = checkpoints
            for target in checkpoints.indices { checkpoints[target].afterSteps.append(groupPlan.steps[index].id) }
            groupPlan.steps[index].after = checkpoints
        }
        #expect(groupPlan.valid)
        typedPreview.structure?.migration?.draft = groupPlan.draft
        #expect(throws: BackendRequestError.invalidCommand) { try typedOwner.admit(typedPreview, live: true) }
        var groupOwner = DuckDBAtomicCreateMigrationOwner(supportsTypedCreate: true, supportsGroup: true)
        try groupOwner.admit(typedPreview, live: true)

        var groupedOutcome = fixture.rolledBack
        groupedOutcome.steps = zip(groupPlan.steps, ["rolledBack", "rolledBack", "failed", "notStarted"]).map { step, statement in
            StructureMigrationStepOutcome(id: step.id, state: statement == "notStarted" ? "notStarted" : "failed",
                statements: [.init(state: statement)])
        }
        #expect(MigrationTransportAdmission.matches(groupedOutcome, plan: groupPlan))
        groupedOutcome.steps[1].statements = [.init(state: "notStarted")]
        groupedOutcome.steps[1].state = "notStarted"
        #expect(!groupedOutcome.valid)
        groupedOutcome.state = "outcomeUnknown"
        groupedOutcome.steps = groupPlan.steps.map {
            StructureMigrationStepOutcome(id: $0.id, state: "outcomeUnknown", statements: [.init(state: "unknown")])
        }
        #expect(MigrationTransportAdmission.matches(groupedOutcome, plan: groupPlan))
        groupedOutcome.steps[1].state = "notStarted"
        groupedOutcome.steps[1].statements = [.init(state: "notStarted")]
        #expect(!groupedOutcome.valid)

        var renamed = plan
        renamed.steps.swapAt(0, 1)
        #expect(!renamed.valid)
        var mixedSQL = plan
        mixedSQL.steps[0].sql[0] += " "
        #expect(!mixedSQL.valid)
        var oneObservation = fixture.outcome
        oneObservation.steps[1].observed = nil
        #expect(!oneObservation.valid)
        var badOutcome = fixture.unknown
        badOutcome.steps[0].state = "notStarted"
        badOutcome.steps[0].statements = [.init(state: "notStarted")]
        #expect(!badOutcome.valid)
        badOutcome = fixture.unknown
        badOutcome.steps[1].state = "notStarted"
        badOutcome.steps[1].statements = [.init(state: "notStarted")]
        #expect(MigrationTransportAdmission.matches(badOutcome, plan: plan))
        var impossibleFailure = fixture.rolledBack
        impossibleFailure.steps[0].state = "notStarted"
        impossibleFailure.steps[0].statements = [.init(state: "notStarted")]
        #expect(!impossibleFailure.valid)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_ATOMIC_MIGRATION"] == "1"))
    func composerCreatesFourTablesAfterOneGroupReview() async throws {
        let environment = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let originalBytes = try Data(contentsOf: original)
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-atomic-migration-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("atomic group.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB migration fixture", settings: settings)
        var decisions: [OperationConfirmation] = []
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { decisions.append($0); return approved }, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let service = try #require(workspace.services[profile.id]?.sessionId)
            let schema = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
            try #require(workspace.canComposeMigration(schema))
            workspace.openMigration(schema)
            let composer = try #require(workspace.migrationComposer)
            try #require(composer.usesDuckDBAtomicCreate && composer.objectLimit == 8)
            let names = ["group_first", "group_second", "group_third", "group_fourth"]
            for (index, name) in names.enumerated() {
                await composer.editObject(nil, target: .init(schema: "main", table: name, create: true))
                let editor = try #require(composer.objectEditor, Comment(rawValue: composer.error ?? "No create editor"))
                try #require(editor.typedDuckDBCreateAvailable && editor.baseline?.target.create == true)
                if index == 2 {
                    editor.removeDuckDBCreateColumn(at: 1)
                    editor.setDuckDBCreateColumnName("digest", at: 0)
                    editor.setDuckDBCreateColumnType(.init(kind: "blob"), at: 0)
                    composer.stageObject()
                    continue
                }
                editor.setDuckDBCreateColumnName("id", at: 0)
                editor.setDuckDBCreateColumnName("payload", at: 1)
                if index == 3 {
                    editor.setDuckDBCreateColumnType(.init(kind: "bigint"), at: 1)
                    composer.stageObject()
                    continue
                }
                editor.setDuckDBCreateColumnType(index == 0 ? .init(kind: "numeric", precision: 38, scale: 38) : .init(kind: "blob"), at: 1)
                editor.addDuckDBCreateColumn()
                editor.setDuckDBCreateColumnName("active", at: 2)
                editor.setDuckDBCreateColumnType(.init(kind: "boolean"), at: 2)
                if index == 0 {
                    editor.setDuckDBCreatePrimaryKey(true, at: 2)
                    editor.moveDuckDBCreatePrimaryKey(at: 1, by: -1)
                }
                composer.stageObject()
            }
            try #require(composer.canPreview)
            await composer.preparePreview()
            let preview = try #require(composer.preview, Comment(rawValue: composer.error ?? "No migration preview"))
            #expect(preview.duckDBAtomicCreate == true && preview.steps.map(\.target.table) == names)
            #expect(preview.steps[0].sql[0].contains("DECIMAL(38,38)") && preview.steps[1].sql[0].contains("BLOB"))
            #expect(preview.steps[0].sql[0].contains(#"PRIMARY KEY ("active", "id")"#))
            #expect(preview.steps[2].sql[0].contains(#"("digest" BLOB NOT NULL, PRIMARY KEY ("digest"));"#))
            await composer.apply()
            #expect(decisions.count == 1 && composer.report == nil && composer.preview == preview)
            #expect(names.allSatisfy { decisions.last?.generatedPreview?.contains($0) == true })
            let request = CatalogRequest(kind: "objects", schema: "main", objectKind: "table")
            let untouched = try await workspace.catalog(request, profileID: profile.id)
            #expect(Set(untouched.catalogRecords.compactMap { $0["name"] }) == ["managed_rows"])

            approved = true
            await composer.apply()
            let report = try #require(composer.report, Comment(rawValue: composer.error ?? "No migration receipt"))
            #expect(decisions.count == 2 && report.outcome.state == "applied" && report.outcome.duckDBAtomicCreate == true)
            #expect(report.outcome.steps.compactMap { $0.observed?.first?.target.table } == names)
            await composer.checkStatus()
            #expect(composer.report?.outcome == report.outcome && composer.error == nil && !composer.canReconcile)
            try #require(report.version == 2 && report.comparisons?.count == 4)
            await composer.inspect(report)
            let snapshot = try #require(composer.duckDBInspection, Comment(rawValue: composer.error ?? "Missing group inspection"))
            #expect(snapshot.objects.map(\.name) == names)
            #expect(zip(report.comparisons ?? [], snapshot.objects).allSatisfy { $0.planned?.matches($1.definition) == true })
            #expect(composer.report == report && !composer.canApply && decisions.count == 2)
            let current = try await workspace.catalog(request, profileID: profile.id)
            #expect(Set(current.catalogRecords.compactMap { $0["name"] }) == Set(["managed_rows"] + names))
            for (name, nativeType) in [("group_first", "DECIMAL(38,38)"), ("group_second", "BLOB")] {
                let columns = try await workspace.catalog(.init(kind: "columns", schema: "main", object: name, objectKind: "table"), profileID: profile.id)
                #expect(columns.catalogRecords.compactMap { $0["nativeType"] } == ["BIGINT", nativeType, "BOOLEAN"])
                let positions = columns.catalogRecords.map { $0["primaryKey"] }
                #expect(positions == (name == "group_first" ? ["2", "0", "1"] : ["1", "0", "0"]))
            }
            let keyOnly = try await workspace.catalog(.init(kind: "columns", schema: "main", object: "group_third", objectKind: "table"), profileID: profile.id)
            #expect(keyOnly.catalogRecords.map { $0["nativeType"] } == ["BLOB"])
            #expect(keyOnly.catalogRecords.map { $0["primaryKey"] } == ["1"])
            let read = workspace.newDocument(profileID: profile.id, text: "SELECT id, value FROM main.managed_rows ORDER BY id")
            await workspace.run(read, sql: read.text)
            #expect(read.runtime?.result?.rows == [["1", "7"], ["2", nil]] && workspace.services[profile.id]?.sessionId == service)
            await workspace.closeMigration()

            workspace.openMigration(schema)
            let mixed = try #require(workspace.migrationComposer)
            try #require(mixed.duckDBCreateAppendAvailable && mixed.canAddDuckDBAppend)
            await mixed.editObject(nil, target: .init(schema: "main", table: "managed_rows", create: false))
            let appendEditor = try #require(mixed.objectEditor, Comment(rawValue: mixed.error ?? "No append editor"))
            #expect(appendEditor.isDuckDBColumnAppend)
            appendEditor.setDuckDBAppendedColumn(name: "audit", type: .init(kind: "blob"))
            mixed.stageObject()
            #expect(mixed.objectLimit == 8 && mixed.canAddDuckDBAppend)
            await mixed.editObject(nil, target: .init(schema: "main", table: "mixed_new", create: true))
            let createEditor = try #require(mixed.objectEditor, Comment(rawValue: mixed.error ?? "No mixed CREATE editor"))
            createEditor.setDuckDBCreateColumnName("id", at: 0)
            createEditor.setDuckDBCreateColumnName("value", at: 1)
            mixed.stageObject()
            await mixed.editObject(nil, target: .init(schema: "main", table: "group_fourth", create: false))
            let secondAppend = try #require(mixed.objectEditor, Comment(rawValue: mixed.error ?? "No second append editor"))
            secondAppend.setDuckDBAppendedColumn(name: "price", type: .init(kind: "numeric", precision: 38, scale: 9))
            mixed.stageObject()
            try #require(mixed.canPreview)
            await mixed.preparePreview()
            let mixedPlan = try #require(mixed.preview, Comment(rawValue: mixed.error ?? "No mixed preview"))
            let mixedNames = ["managed_rows", "mixed_new", "group_fourth"]
            #expect(mixedPlan.duckDBAtomicCreateAppend == true && mixedPlan.steps.map(\.target.table) == mixedNames)
            #expect(mixedPlan.steps[0].sql[0].hasSuffix(#"ADD COLUMN "audit" BLOB;"#))
            #expect(mixedPlan.steps[2].sql[0].hasSuffix(#"ADD COLUMN "price" DECIMAL(38,9);"#))
            #expect(mixedPlan.risks == [DuckDBAtomicCreateMigrationAdmission.createAppendGroupRisk])
            try #require(mixed.duckDBMigrationAfterAvailable)
            let ids = mixed.draft.objects.map(\.id)
            mixed.setPrerequisite(objectID: ids[0], prerequisiteID: ids[2], selected: true)
            #expect(mixed.preview == nil && !mixed.canApply)
            await mixed.apply()
            #expect(mixed.report == nil && decisions.count == 2)
            mixed.setPrerequisite(objectID: ids[1], prerequisiteID: ids[0], selected: true)
            try #require(mixed.duckDBMigrationColumnsAvailable)
            for id in ids.prefix(2) {
                mixed.addDuckDBColumn(to: id)
                #expect(!mixed.canPreview)
                mixed.updateDuckDBColumn(id, at: 0, name: "active flag", type: .init(kind: "boolean"))
                mixed.addDuckDBColumn(to: id)
                mixed.updateDuckDBColumn(id, at: 1, name: "audit\"note", type: .init(kind: "text"))
            }
            mixed.addDuckDBColumn(to: ids[1])
            #expect(!mixed.canAddObject && !mixed.canAddDuckDBAppend)
            mixed.removeDuckDBColumn(ids[1], at: 2)
            #expect(mixed.canAddObject && mixed.draft.duckDBStatementCount == 7)
            #expect(try MigrationDraftDocument.decode(mixed.portableDraft.encoded()).draft == mixed.draft)
            let orderedDraft = mixed.draft
            mixed.setPrerequisite(objectID: ids[2], prerequisiteID: ids[1], selected: true)
            #expect(mixed.error?.contains("cycle") == true && mixed.draft == orderedDraft)
            try #require(mixed.canPreview)
            await mixed.preparePreview()
            let orderedPlan = try #require(mixed.preview, Comment(rawValue: mixed.error ?? "No ordered preview"))
            let executionNames = ["group_fourth", "managed_rows", "mixed_new"]
            #expect(orderedPlan.id != mixedPlan.id && orderedPlan.draft == orderedDraft)
            #expect(orderedPlan.steps.map(\.target.table) == executionNames && orderedPlan.baselines.map(\.target.table) == executionNames)
            #expect(orderedPlan.steps.map { $0.sql.count } == [1, 3, 3])
            #expect(orderedPlan.steps[2].sql[0].hasPrefix("CREATE TABLE") && orderedPlan.steps[2].sql[1].hasPrefix("ALTER TABLE"))
            let script = directory.appendingPathComponent("review.sql")
            try #require(mixed.exportablePlan == orderedPlan)
            await mixed.exportSQL(to: script, expected: mixedPlan, version: nil)
            #expect(mixed.error != nil && !FileManager.default.fileExists(atPath: script.path))
            await mixed.exportSQL(to: script, expected: orderedPlan, version: nil)
            try #require(mixed.error == nil, Comment(rawValue: mixed.error ?? "Export failed"))
            let exported = try String(contentsOf: script, encoding: .utf8)
            let executableLines = exported.components(separatedBy: "\n").filter { !$0.isEmpty && !$0.hasPrefix("--") }
            #expect(executableLines == ["BEGIN TRANSACTION;"] + orderedPlan.steps.flatMap(\.sql) + ["COMMIT;"])
            #expect(exported.contains("-- Step 3 · After step 2") && !exported.contains("non-atomic"))
            #expect(!exported.contains(file.path) && !exported.contains(orderedPlan.id) && !exported.contains(orderedPlan.digest))
            #expect(decisions.count == 2 && mixed.preview == orderedPlan && mixed.canApply)
            await mixed.apply()
            let mixedReport = try #require(mixed.report, Comment(rawValue: mixed.error ?? "No mixed receipt"))
            #expect(mixed.exportablePlan == nil)
            #expect(decisions.count == 3 && mixedReport.outcome.state == "applied")
            #expect(mixedReport.outcome.steps.compactMap { $0.observed?.first?.target.table } == executionNames)
            #expect(mixedReport.outcome.steps.map { $0.statements.count } == [1, 3, 3])
            #expect(decisions.last?.generatedPreview?.contains("Step 3 · After step 2") == true)
            #expect(try MigrationExecutionDocument.decode(mixedReport.encoded()) == mixedReport)
            #expect(mixedNames.allSatisfy { decisions.last?.generatedPreview?.contains($0) == true })
            await mixed.checkStatus()
            #expect(mixed.report?.outcome == mixedReport.outcome && mixed.error == nil)
            await mixed.inspect(mixedReport)
            let currentGroup = try #require(mixed.duckDBInspection, Comment(rawValue: mixed.error ?? "No mixed inspection"))
            try #require(mixedReport.comparisons?.count == 3 && currentGroup.objects.map(\.name) == executionNames)
            #expect(zip(mixedReport.comparisons ?? [], currentGroup.objects).allSatisfy { $0.planned?.matches($1.definition) == true })
            await mixed.inspect(report)
            let priorGroup = try #require(mixed.duckDBInspection, Comment(rawValue: mixed.error ?? "No historical inspection"))
            #expect(priorGroup.objects.map(\.name) == names && report.comparisons?.last?.planned?.matches(priorGroup.objects.last?.definition) == false)
            #expect(mixed.report == mixedReport && !mixed.canApply && decisions.count == 3)
            let checked = workspace.newDocument(profileID: profile.id,
                text: #"SELECT id, value, audit IS NULL, "active flag" IS NULL, "audit""note" IS NULL FROM main.managed_rows ORDER BY id"#)
            await workspace.run(checked, sql: checked.text)
            #expect(checked.runtime?.result?.rows == [["1", "7", "true", "true", "true"], ["2", nil, "true", "true", "true"]])
            await workspace.closeMigration()
        } catch {
            await workspace.closeMigration()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == originalBytes)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
