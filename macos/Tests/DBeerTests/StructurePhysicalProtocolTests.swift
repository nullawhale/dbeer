import Foundation
import Testing
@testable import DBeer

@Suite struct StructurePhysicalProtocolTests {
    private struct Command: Decodable {
        var type: String
        var structure: StructureRequest

        private struct Key: CodingKey {
            var stringValue: String
            var intValue: Int? { nil }
            init?(stringValue: String) { self.stringValue = stringValue }
            init?(intValue: Int) { return nil }
        }
        private enum CodingKeys: String, CodingKey { case type, requestId, sessionId, queryId, structure, authorization }
        init(from decoder: any Decoder) throws {
            let all = try decoder.container(keyedBy: Key.self)
            let allowed: Set<String> = ["type", "requestId", "sessionId", "queryId", "structure", "authorization"]
            guard Set(all.allKeys.map(\.stringValue)).isSubset(of: allowed) else { throw BackendTransportError(.invalidMessage) }
            for key in all.allKeys { if try all.decodeNil(forKey: key) { throw BackendTransportError(.invalidMessage) } }
            let c = try decoder.container(keyedBy: CodingKeys.self)
            type = try c.decode(String.self, forKey: .type)
            structure = try c.decode(StructureRequest.self, forKey: .structure)
            for key in [CodingKeys.requestId, .sessionId, .queryId] {
                guard BackendMessage.validID(try c.decode(String.self, forKey: key)) else { throw BackendTransportError(.invalidMessage) }
            }
            if let authorization = try c.decodeIfPresent(String.self, forKey: .authorization) {
                guard type == "structure.physical.apply", BackendMessage.validID(authorization) else { throw BackendTransportError(.invalidMessage) }
            }
        }
    }
    private struct Reply: Decodable { var type: String; var structure: StructureReply }
    private struct Fixture: Decodable { var valid: [Command]; var invalid: [String]; var validReplies: [Reply]; var invalidReplies: [String]; var portable: StructurePhysicalDraft }
    private func fixture() throws -> Fixture {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/table-structure-physical-v1.json")))
    }
    @Test func strictSharedIntentAndReplies() throws {
        let f = try fixture()
        for (index, command) in f.valid.enumerated() { #expect(command.structure.valid(for: command.type), "Valid physical command fixture \(index)") }
        for (index, raw) in f.invalid.enumerated() {
            var admitted = false
            if let command = try? JSONDecoder().decode(Command.self, from: Data(raw.utf8)) { admitted = command.structure.valid(for: command.type) }
            #expect(!admitted, "Invalid physical command fixture \(index) was admitted")
        }
        for (index, reply) in f.validReplies.enumerated() { #expect(reply.structure.valid(for: reply.type), "Valid physical reply fixture \(index)") }
        for (index, raw) in f.invalidReplies.enumerated() {
            if let reply = try? JSONDecoder().decode(Reply.self, from: Data(raw.utf8)) { #expect(!reply.structure.valid(for: reply.type), "Invalid physical reply fixture \(index) was admitted") }
        }
    }
    @Test(arguments: [structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
    func mariaDBKeyBindsDefaultLayoutAndExactNativeEffect(operation: String) throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let plan = try #require(replies.first { $0.plan?.draft.intent.kind == operation }?.plan)
        let inspection = try #require(replies.first { $0.inspection?.operations.contains(operation) == true }?.inspection)
        let source = try #require(inspection.objects.first)
        let outcome = try #require(replies.first { $0.draft?.intent.kind == operation && $0.outcome != nil }?.outcome)
        #expect(plan.matchesMariaDBKey && inspection.valid && source.admitsMariaDBKeyDraft(plan.draft))
        #expect(!plan.draft.valid(for: .mysql) && !plan.draft.valid(for: .postgresql))
        for count in [1, 9, source.partitions.count] {
            var changed = plan.draft
            changed.intent.count = count
            #expect(!source.admitsMariaDBKeyDraft(changed))
        }
        var changed = plan
        changed.risks.removeAll()
        #expect(!changed.matchesMariaDBKey)
        changed = plan
        changed.sql[0] = changed.sql[0].replacingOccurrences(of: "PARTITION", with: "PARTITIONS")
        #expect(!changed.matchesMariaDBKey)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        var unrelated = outcome
        unrelated.observed?[0].identity = source.identity
        #expect(!PhysicalTransportAdmission.matches(unrelated, plan: plan))
        unrelated = outcome
        unrelated.observed?[0].partitions[0].method = "hash"
        #expect(!PhysicalTransportAdmission.matches(unrelated, plan: plan))
        let document = PhysicalStructureIntentDocument(engine: .mariadb, draft: plan.draft)
        let saved = try document.encoded()
        #expect(try PhysicalStructureIntentDocument.decode(saved) == document)
        #expect(!saved.contains("identity") && !saved.contains("planId"))

        if operation == structureMariaDBKeyCreateOperation {
            var all = inspection
            all.objects[0].mariaDBFiniteRangeColumn = "id"
            all.objects[0].mariaDBHashCreateColumn = "id"
            all.operations.insert(contentsOf: [structureMariaDBFiniteRangeCreateOperation, structureMariaDBListCreateOperation, structureMariaDBHashCreateOperation], at: 1)
            #expect(all.valid && source.matchesMariaDBPartitionCreateInspection(all.objects[0], kind: operation))
            all.operations.removeLast()
            #expect(!all.valid)
        }
    }

    @Test func mariaDBInitialHashBindsTheOrdinaryIdentityAndFixedCopy() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let op = structureMariaDBHashCreateOperation
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == op })
        let plan = try #require(reviewed.plan)
        let inspection = try #require(replies.first { $0.inspection?.operations.contains(op) == true }?.inspection)
        let source = try #require(inspection.objects.first)
        #expect(source.partitions.isEmpty && source.admitsMariaDBHashCreateDraft(plan.draft) && plan.matchesMariaDBHashCreate)
        #expect(!plan.draft.valid(for: .mysql) && !plan.draft.valid(for: .postgresql))
        let command = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: command)

        var combined = inspection
        combined.objects[0].mariaDBFiniteRangeColumn = "id"
        combined.operations = ["onlineIndex", structureMariaDBFiniteRangeCreateOperation, structureMariaDBListCreateOperation, op]
        #expect(combined.valid && source.matchesMariaDBPartitionCreateInspection(combined.objects[0], kind: op))
        combined.operations.removeLast()
        #expect(!combined.valid)

        for (from, to) in [("COPY", "INPLACE"), ("EXCLUSIVE PARTITION", "EXCLUSIVE, PARTITION"), ("HASH (`id`)", "HASH (`other`)"), ("PARTITIONS 3", "PARTITIONS 4")] {
            var changed = plan
            changed.sql[0] = changed.sql[0].replacingOccurrences(of: from, with: to)
            #expect(!changed.matchesMariaDBHashCreate)
        }
        var mixed = plan
        mixed.objects[0].mariaDBFiniteRangeColumn = "id"
        #expect(!mixed.matchesMariaDBHashCreate)
        let applied = try #require(replies.first { $0.draft?.intent.kind == op && $0.outcome != nil }?.outcome)
        #expect(PhysicalTransportAdmission.matches(applied, plan: plan))
        var unrelated = applied
        unrelated.observed?[0].identity = source.identity
        #expect(!PhysicalTransportAdmission.matches(unrelated, plan: plan))
        unrelated = applied
        unrelated.observed?[0].partitions[2].name = "p4"
        #expect(!PhysicalTransportAdmission.matches(unrelated, plan: plan))
    }

    @Test func mariaDBHashResizeBindsOriginalCountAndExactNativeEffect() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let op = structureMariaDBHashResizeOperation
        let inspection = try #require(replies.first { $0.inspection?.operations == [op] }?.inspection)
        let source = try #require(inspection.objects.first)
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == op })
        let plan = try #require(reviewed.plan)
        let preview = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: preview)
        #expect(plan.matchesMariaDBHashResize && source.admitsMariaDBHashResizeDraft(plan.draft))
        #expect(!plan.draft.valid(for: .mysql) && !plan.draft.valid(for: .postgresql))
        for count in [1, 2, 9] {
            var draft = plan.draft
            draft.intent.count = count
            #expect(!source.admitsMariaDBHashResizeDraft(draft))
        }
        var mixed = plan.draft
        mixed.intent.lock = "EXCLUSIVE"
        #expect(!mixed.valid)
        var altered = plan
        altered.sql[0] = altered.sql[0].replacingOccurrences(of: "PARTITIONS 2", with: "PARTITIONS 4")
        #expect(!altered.matchesMariaDBHashResize)
        altered = plan
        altered.consequences[0].message = "Only empty partitions will be added."
        #expect(!altered.matchesMariaDBHashResize)

        let applied = try #require(replies.first { $0.draft?.intent.kind == op && $0.outcome != nil })
        let outcome = try #require(applied.outcome)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        let resized = try #require(outcome.observed?.first)
        var shrink = plan
        shrink.objects = [resized]
        shrink.draft.intent.count = 2
        shrink.consequences[0].message = "Redistribute the existing rows into exactly 2 default HASH partitions."
        shrink.sql[0] = shrink.sql[0].replacingOccurrences(of: "ADD PARTITION PARTITIONS", with: "COALESCE PARTITION")
        #expect(shrink.matchesMariaDBHashResize)
        var substituted = outcome
        substituted.observed?[0].identity = source.identity
        #expect(!PhysicalTransportAdmission.matches(substituted, plan: plan))
        substituted = outcome
        substituted.observed?[0].partitions[2].description = "4"
        #expect(!PhysicalTransportAdmission.matches(substituted, plan: plan))
    }

    @Test func mariaDBFiniteRangeRemovalBindsOriginalLayoutExactSQLAndEffect() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let op = structureMariaDBFiniteRangeRemoveOperation
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == op })
        let plan = try #require(reviewed.plan)
        let preview = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: preview)
        #expect(plan.draft.valid(for: .mariadb) && !plan.draft.valid(for: .mysql) && !plan.draft.valid(for: .postgresql))
        for sql in [plan.sql[0].replacingOccurrences(of: "COPY", with: "INPLACE"),
                    plan.sql[0].replacingOccurrences(of: "EXCLUSIVE REMOVE", with: "EXCLUSIVE, REMOVE"),
                    plan.sql[0].replacingOccurrences(of: "`finite_ranges`", with: "`other`")] {
            var altered = plan
            altered.sql = [sql]
            #expect(throws: BackendTransportError.self) {
                try PhysicalTransportAdmission.validate(.init(draft: altered.draft, plan: altered), command: preview)
            }
        }
        var altered = plan
        altered.consequences[0].message = "Removes the partition."
        #expect(!altered.matchesMariaDBFiniteRangeRemove)
        let inspection = try #require(replies.first { $0.inspection?.operations.contains(op) == true })
        var inspect = BackendCommand(type: "structure.physical.inspect", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(mariaDBFiniteRangeCreate: true, target: plan.draft.target)))
        #expect(throws: BackendTransportError.self) { try PhysicalTransportAdmission.validate(inspection, command: inspect) }
        inspect.structure?.physical?.mariaDBFiniteRangeRemove = true
        try PhysicalTransportAdmission.validate(inspection, command: inspect)
        var forged = try #require(inspection.inspection)
        forged.objects[0].partitions[1].description = "MAXVALUE"
        #expect(throws: BackendTransportError.self) {
            try PhysicalTransportAdmission.validate(.init(inspection: forged), command: inspect)
        }
        let applied = try #require(replies.first { $0.draft?.intent.kind == op && $0.outcome != nil })
        var outcome = try #require(applied.outcome)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome.observed?[0].identity = plan.objects[0].identity
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
    }

    @Test func mariaDBRangeTruncationBindsOnePartitionAndItsDataLoss() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let op = structureMariaDBRangeTruncateOperation
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == op })
        let plan = try #require(reviewed.plan)
        let preview = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: preview)
        #expect(plan.draft.valid(for: .mariadb) && !plan.draft.valid(for: .mysql))
        for sql in [plan.sql[0].replacingOccurrences(of: "`lower`", with: "`upper`"),
                    plan.sql[0].replacingOccurrences(of: "TRUNCATE", with: "DROP"),
                    plan.sql[0].replacingOccurrences(of: "TRUNCATE", with: "ALGORITHM=COPY TRUNCATE")] {
            var altered = plan
            altered.sql = [sql]
            #expect(throws: BackendTransportError.self) {
                try PhysicalTransportAdmission.validate(.init(draft: altered.draft, plan: altered), command: preview)
            }
        }
        var altered = plan
        altered.consequences[0].kind = "partitionLayout"
        #expect(!altered.matchesMariaDBRangeTruncate)
        let applied = try #require(replies.first { $0.draft?.intent.kind == op && $0.outcome != nil })
        var outcome = try #require(applied.outcome)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome.observed?[0].partitions[0].description = "-1"
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
    }

    @Test func mariaDBRangeExchangeBindsBothObjectsAndOneExactPartition() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let op = structureMariaDBRangeExchangeOperation
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == op })
        let plan = try #require(reviewed.plan)
        let preview = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: preview)
        #expect(plan.draft.valid(for: .mariadb) && !plan.draft.valid(for: .mysql))
        for sql in [plan.sql[0].replacingOccurrences(of: "`lower`", with: "`upper`"),
                    plan.sql[0].replacingOccurrences(of: "`finite_stage`", with: "`other`"),
                    plan.sql[0].replacingOccurrences(of: ";", with: " WITHOUT VALIDATION;")] {
            var altered = plan
            altered.sql = [sql]
            #expect(throws: BackendTransportError.self) {
                try PhysicalTransportAdmission.validate(.init(draft: altered.draft, plan: altered), command: preview)
            }
        }
        var altered = plan
        altered.objects.swapAt(0, 1)
        #expect(!altered.matchesMariaDBRangeExchange)
        let applied = try #require(replies.first { $0.draft?.intent.kind == op && $0.outcome != nil })
        var outcome = try #require(applied.outcome)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome.observed?[1].identity = plan.objects[1].identity
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome.observed?.removeLast()
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
    }
    @Test func mariaDBInteriorDropBindsSelectedBoundaryAndTheNextPartition() throws {
        let replies = try fixture().validReplies.compactMap(\.structure.physical)
        let operation = structureMariaDBRangeInteriorDropOperation
        let reviewed = try #require(replies.first { $0.plan?.draft.intent.kind == operation })
        let plan = try #require(reviewed.plan)
        let source = try #require(plan.objects.first)
        let preview = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
            structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(reviewed, command: preview)
        #expect(plan.matchesMariaDBRangeInteriorDrop && source.mariaDBRangeInteriorDropNames == ["middle"])
        #expect(source.mariaDBRangeInteriorDropEffect("middle")?.contains("0 inclusive to 5 exclusive route to upper") == true)
        #expect(!plan.draft.valid(for: .mysql) && !plan.draft.valid(for: .postgresql))
        for substitution in ["lower", "upper", "MIDDLE"] {
            var wrong = plan.draft
            wrong.intent.partitions = [substitution]
            #expect(!source.admitsMariaDBRangeInteriorDropDraft(wrong))
        }
        var altered = plan
        altered.consequences[0].message = "Permanently discards every row in middle."
        #expect(!altered.matchesMariaDBRangeInteriorDrop)
        altered = plan
        altered.sql[0] = altered.sql[0].replacingOccurrences(of: "DROP PARTITION", with: "DROP PARTITION IF EXISTS")
        #expect(!altered.matchesMariaDBRangeInteriorDrop)
        let applied = try #require(replies.first { $0.draft?.intent.kind == operation && $0.outcome != nil })
        var outcome = try #require(applied.outcome)
        #expect(PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome.observed?[0].partitions[1].description = "20"
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
        outcome = try #require(applied.outcome)
        outcome.observed?[0].identity = source.identity
        #expect(!PhysicalTransportAdmission.matches(outcome, plan: plan))
    }

    @Test func mariaDBRangeTailAdmitsOnlyTheExactReviewedNativeStatement() throws {
        let f = try fixture()
        let physical = try #require(f.validReplies.compactMap(\.structure.physical).first { $0.plan?.draft.intent.kind == structureMariaDBRangeTailOperation })
        var plan = try #require(physical.plan)
        let command = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(physical, command: command)
        #expect(!plan.draft.valid(for: .mysql) && plan.draft.valid(for: .mariadb))
        plan.sql[0] = plan.sql[0].replacingOccurrences(of: "(30)", with: "(40)")
        #expect(throws: BackendTransportError.self) {
            try PhysicalTransportAdmission.validate(.init(draft: plan.draft, plan: plan), command: command)
        }
        let inspection = try #require(f.validReplies.compactMap(\.structure.physical).first { $0.inspection?.operations == [structureMariaDBRangeTailOperation] })
        let legacyInspect = BackendCommand(type: "structure.physical.inspect", requestId: "request", sessionId: "owner", queryId: "query",
                                           structure: .init(physical: .init(target: plan.draft.target)))
        #expect(throws: BackendTransportError.self) { try PhysicalTransportAdmission.validate(inspection, command: legacyInspect) }
    }

    @Test func mariaDBRangeTailDropBindsExactFinalPartitionAndNativeDefaults() throws {
        let fixture = try fixture()
        let physical = try #require(fixture.validReplies.compactMap(\.structure.physical).first { $0.plan?.draft.intent.kind == structureMariaDBRangeTailDropOperation })
        let plan = try #require(physical.plan)
        let command = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(physical, command: command)
        #expect(!plan.draft.valid(for: .mysql) && plan.draft.valid(for: .mariadb))
        for sql in [plan.sql[0].replacingOccurrences(of: "`p_high`", with: "`p_low`"),
                    plan.sql[0].replacingOccurrences(of: ";", with: ", ALGORITHM=INPLACE;"),
                    plan.sql[0].replacingOccurrences(of: "`ranges`", with: "`other`")] {
            var altered = plan
            altered.sql = [sql]
            #expect(throws: BackendTransportError.self) {
                try PhysicalTransportAdmission.validate(.init(draft: altered.draft, plan: altered), command: command)
            }
        }
        var altered = plan
        altered.consequences[0].message = "Future values are unaffected."
        #expect(!altered.matchesMariaDBRangeTailDrop)

        let inspection = try #require(fixture.validReplies.compactMap(\.structure.physical).first { $0.inspection?.operations.contains(structureMariaDBRangeTailDropOperation) == true })
        let legacy = BackendCommand(type: "structure.physical.inspect", requestId: "request", sessionId: "owner", queryId: "query",
                                    structure: .init(physical: .init(mariaDBRangeTail: true, target: plan.draft.target)))
        #expect(throws: BackendTransportError.self) { try PhysicalTransportAdmission.validate(inspection, command: legacy) }
        var opted = legacy
        opted.structure?.physical?.mariaDBRangeTailDrop = true
        try PhysicalTransportAdmission.validate(inspection, command: opted)
    }

    @Test func mariaDBRangeTailSplitRequiresExactChildrenAndOptedInInspection() throws {
        let f = try fixture()
        let physical = try #require(f.validReplies.compactMap(\.structure.physical).first { $0.plan?.draft.intent.kind == structureMariaDBRangeTailSplitOperation })
        var plan = try #require(physical.plan)
        let command = BackendCommand(type: "structure.physical.preview", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(draft: plan.draft)))
        try PhysicalTransportAdmission.validate(physical, command: command)
        #expect(!plan.draft.valid(for: .mysql))
        plan.sql[0] = plan.sql[0].replacingOccurrences(of: "LESS THAN (20)", with: "LESS THAN (21)")
        #expect(throws: BackendTransportError.self) {
            try PhysicalTransportAdmission.validate(.init(draft: plan.draft, plan: plan), command: command)
        }
        let inspected = try #require(f.validReplies.compactMap(\.structure.physical).first { $0.inspection?.operations.contains(structureMariaDBRangeTailSplitOperation) == true })
        var inspect = BackendCommand(type: "structure.physical.inspect", requestId: "request", sessionId: "owner", queryId: "query",
                                     structure: .init(physical: .init(mariaDBRangeTail: true, mariaDBRangeTailDrop: true, target: plan.draft.target)))
        #expect(throws: BackendTransportError.self) { try PhysicalTransportAdmission.validate(inspected, command: inspect) }
        inspect.structure?.physical?.mariaDBRangeTailSplit = true
        try PhysicalTransportAdmission.validate(inspected, command: inspect)
    }

    @Test func portableDraftExcludesEvidenceAndExecutionAuthority() throws {
        var draft = try fixture().portable
        #expect(draft.valid)
        let encoded = try JSONEncoder().encode(draft)
        let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        #expect(Set(object.keys) == ["version", "target", "intent"])
        for key in ["authorization", "planId", "digest", "fingerprint", "password", "connection"] { #expect(object[key] == nil) }
        draft.version = 2
        #expect(!draft.valid)
        let null = #"{"version":1,"target":{"schema":"app","table":"p","create":false},"intent":null}"#
        #expect(throws: (any Error).self) { try JSONDecoder().decode(StructurePhysicalDraft.self, from: Data(null.utf8)) }
    }
    @Test func exactValueKindsAndIndependentVersion() throws {
        let empty = StructurePhysicalValue(kind: "text", value: "")
        let textNull = StructurePhysicalValue(kind: "text", value: "NULL")
        let sqlNull = StructurePhysicalValue(kind: "null")
        let exact = StructurePhysicalValue(kind: "integer", value: "90071992547409931234567890")
        let valuesAreValid = [empty, textNull, sqlNull, exact].allSatisfy(\.valid)
        #expect(valuesAreValid)
        #expect(empty != textNull && textNull != sqlNull)
        #expect(!StructurePhysicalValue(kind: "integer", value: "01").valid)
        var draft = try fixture().portable
        draft.target.table = "caf\u{00E9}"
        var decomposed = draft; decomposed.target.table = "cafe\u{0301}"
        #expect(draft != decomposed)
        let ordinary = StructureDraft(columns: [StructureColumn(name: "x", type: StructureDataType(kind: "integer"), nullable: true, default: StructureDefault(kind: "none"))])
        #expect(ordinary.valid && ordinary.authoringVersion == nil)
    }
}
