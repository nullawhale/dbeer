package mariadb

import (
	"context"
	"errors"
	"slices"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBStorageConversionEvidence struct {
	Baseline tableedit.Baseline
	TableID  string
}

func mariaDBStorageConversionColumns(b tableedit.Baseline) ([]tableedit.Column, bool) {
	if b.Engine != "mariadb" || b.Target.Create || !mariaDBReorderDictionaryTarget(b.Target) || b.Facts == nil || !b.Facts.Proof ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || (!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES")) ||
		mariaDBStructureModeHas(b, "ORACLE") || mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") {
		return nil, false
	}
	facts := b.Facts.Table
	if facts.Storage.Value == nil || (*facts.Storage.Value != "InnoDB" && *facts.Storage.Value != "MyISAM") ||
		!mariaDBStructureIdentityGrants(b) || *facts.Storage.Value == "InnoDB" && b.NativeTargetID == "" ||
		!facts.Options.Complete || !facts.Dependencies.Complete || !facts.Columns.Complete || facts.Charset.Value == nil || facts.Collation.Value == nil ||
		len(b.Facts.Incoming) != 0 || len(facts.Columns.Items) != len(b.Columns) ||
		!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "ownedTriggerCount", Value: "0"}) {
		return nil, false
	}
	for _, dependencies := range b.Facts.Dependents {
		if len(dependencies) != 0 {
			return nil, false
		}
	}
	columns := make([]tableedit.Column, len(b.Columns))
	for i, column := range facts.Columns.Items {
		typ, ok := tableedit.ColumnType(column, "mariadb")
		if !ok || (typ.Kind != "integer" && typ.Kind != "bigint") || b.Columns[i].Name != column.Ref.Name {
			return nil, false
		}
		columns[i] = tableedit.Column{Name: column.Ref.Name, Type: typ, Nullable: b.Columns[i].Nullable}
	}
	return columns, mariaDBPlainStorageDefinition(b, *facts.Storage.Value, columns, *facts.Charset.Value, facts.Collation.Value.Name)
}

func mariaDBStorageConversionIntent(draft tableedit.PhysicalDraft) bool {
	return draft.Valid() && draft.Intent.Kind == "storageEngine" && draft.Intent.Algorithm == "COPY" && draft.Intent.Lock == "EXCLUSIVE"
}

func mariaDBStorageConversionSQL(b tableedit.Baseline, draft tableedit.PhysicalDraft) (string, []tableedit.Column, error) {
	columns, eligible := mariaDBStorageConversionColumns(b)
	if !eligible || !mariaDBStorageConversionIntent(draft) || draft.Target != b.Target ||
		draft.Intent.Engine == *b.Facts.Table.Storage.Value {
		return "", nil, errors.New("Review COPY between standalone InnoDB DYNAMIC and MyISAM FIXED, on one independently proven plain signed-integer table with the required native metadata and locking grants.")
	}
	name := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + name + " " + mariaDBExplicitCreateSuffix(draft.Intent.Engine) + ", ALGORITHM=COPY, LOCK=EXCLUSIVE;", columns, nil
}

func (s *Session) mariaDBStorageConversionInspectable(ctx context.Context, b tableedit.Baseline) bool {
	if _, ok := mariaDBStorageConversionColumns(b); !ok {
		return false
	}
	destination := "MyISAM"
	if *b.Facts.Table.Storage.Value == "MyISAM" {
		destination = "InnoDB"
	}
	return s.checkMariaDBStorageDestination(ctx, b, destination)
}

func (s *Session) checkMariaDBStorageDestination(ctx context.Context, b tableedit.Baseline, destination string) bool {
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		if b.NativeTargetID != "" {
			identity, err := s.readMariaDBTableIdentity(b.Target)
			if err != nil || identity != b.NativeTargetID {
				return tableedit.ErrStale
			}
		}
		return s.readMariaDBExplicitCreateEngine(destination)
	})
	return response.Type == "query.result"
}

func (s *Session) prepareMariaDBStorageConversion(ctx context.Context, draft tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !mariaDBStorageConversionIntent(draft) {
		return tableedit.PhysicalPlan{}, tableedit.ErrUnsupported
	}
	b, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	sql, _, err := mariaDBStorageConversionSQL(b, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	if !s.checkMariaDBStorageDestination(ctx, b, draft.Intent.Engine) {
		return tableedit.PhysicalPlan{}, tableedit.ErrUnsupported
	}
	evidence := mariaDBStorageConversionEvidence{Baseline: b, TableID: b.NativeTargetID}
	consequence := "InnoDB DYNAMIC supports transactional writes. COPY verifies the new native table identity and exact original rows."
	if draft.Intent.Engine == "MyISAM" {
		consequence = "MyISAM FIXED uses table-level locking. Future MyISAM writes survive SQL rollback."
	}
	return tableedit.PhysicalPlan{
		Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: draft,
		Objects: []tableedit.PhysicalObject{mariaDBPhysicalObject(b)}, SQL: []string{sql}, Destructive: true,
		Evidence: evidence, EvidenceDigest: tableedit.Fingerprint(evidence), TransactionMode: "implicitCommit",
		Locking:       "Exclusive table write lock through the native COPY and the retained metadata and row comparison.",
		Prerequisites: []string{"Strict mode and NO_ENGINE_SUBSTITUTION, standalone autocommit, complete metadata visibility and direct ALTER, PROCESS and LOCK TABLES grants."},
		Risks:         []string{mariaDBDDLRisk, "COPY needs space to rebuild the table. The owner compares up to 100,000 rows and 32 MiB of exact retained values while competing readers and writers can be blocked."},
		Consequences:  []tableedit.Consequence{{Kind: "storageEngine", Object: draft.Intent.Engine, Message: consequence}},
	}, nil
}

func (s *Session) applyMariaDBStorageConversion(ctx context.Context, plan tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	evidence, ok := plan.Evidence.(mariaDBStorageConversionEvidence)
	if !ok || len(plan.SQL) != 1 || plan.EvidenceDigest != tableedit.Fingerprint(evidence) || evidence.TableID != evidence.Baseline.NativeTargetID {
		return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
	}
	before := evidence.Baseline
	sql, columns, err := mariaDBStorageConversionSQL(before, plan.Draft)
	if err != nil || sql != plan.SQL[0] {
		return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
	}
	target := plan.Draft.Intent.Engine
	dispatched, acknowledged, originalPreserved := false, false, false
	var observation *tableedit.PhysicalObject
	message := ""
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		locked := false
		defer func() {
			if locked && !s.releaseMariaDBStructureLock() && acknowledged {
				message = "MariaDB acknowledged the storage COPY, but the owner could not verify lock release. Reconcile before further work."
				observation = nil
			}
		}()
		sameOriginal := func(current tableedit.Baseline, err error) bool {
			if err != nil || current.Fingerprint != before.Fingerprint {
				return false
			}
			if evidence.TableID != "" {
				id, err := s.readMariaDBTableIdentity(before.Target)
				return err == nil && id == evidence.TableID
			}
			return true
		}
		unpartitioned := before
		unpartitioned.Advanced = nil
		var rows *mariaDBStructureRows
		execute := func() error {
			if err := s.acquireMariaDBStructureLock(before, false); err != nil {
				return err
			}
			locked = true
			fresh, err := s.readLockedMariaDBStructure(ctx, before.Target)
			if !sameOriginal(fresh, err) {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
			if err := s.readMariaDBExplicitCreateEngine(target); err != nil {
				return err
			}
			rows, err = s.captureMariaDBStructureRows(unpartitioned)
			if err != nil {
				return err
			}
			if progress != nil {
				progress(0, "running")
			}
			if ctx.Err() != nil {
				return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before storage COPY dispatch."}
			}
			dispatched = true
			result, err := s.work.client.Execute(sql)
			if result != nil {
				if result.Warnings != 0 {
					message = "MariaDB acknowledged the storage COPY with warnings. Reconcile before further work."
				}
				result.Close()
			}
			return err
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(execute)
		} else {
			err = execute()
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && errors.As(err, &native) && ctx.Err() == nil && !s.closed.Load() {
				fresh, readErr := s.readLockedMariaDBStructure(ctx, before.Target)
				if sameOriginal(fresh, readErr) {
					after, captureErr := s.captureMariaDBStructureRows(unpartitioned)
					originalPreserved = captureErr == nil && rows.preserved(after)
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		fresh, err := s.readLockedMariaDBStructure(ctx, before.Target)
		facts := before.Facts.Table
		if err != nil || !tableedit.ValidBaseline(fresh) ||
			!mariaDBPlainStorageDefinition(fresh, target, columns, *facts.Charset.Value, facts.Collation.Value.Name) {
			message = "MariaDB acknowledged the storage COPY, but the reviewed engine and exact native definition could not be verified."
			return err
		}
		if target == "InnoDB" {
			if _, err := s.readMariaDBTableIdentity(before.Target); err != nil {
				message = "MariaDB acknowledged the storage COPY, but the new InnoDB dictionary identity could not be verified."
				return err
			}
		}
		after, err := s.captureMariaDBStructureRows(unpartitioned)
		if err != nil || !rows.preserved(after) {
			message = "MariaDB acknowledged the storage COPY, but the exact retained rows could not be verified."
			return err
		}
		if message == "" {
			object := mariaDBPhysicalObject(fresh)
			observation = &object
		}
		return nil
	})
	if acknowledged {
		return tableedit.Execution{State: "applied", Message: message, PhysicalObservation: observation}
	}
	if !dispatched {
		return tableedit.Execution{State: "notStarted", Message: "No native storage COPY was sent (" + response.Category + "). Reconcile and preview again."}
	}
	if originalPreserved && response.Connected && !response.OutcomeUnknown {
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected storage COPY and preserved the locked original rows and metadata."}
	}
	return tableedit.Execution{State: "unknown", Message: "The storage COPY outcome could not be verified. Reconcile without retrying."}
}
