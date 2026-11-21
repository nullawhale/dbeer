package mariadb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

var errMariaDBRangeExchange = errors.New("Exchange requires a reviewed finite InnoDB RANGE partition and a separate, exactly matching ordinary InnoDB table in the same schema.")

const mariaDBRangeExchangeLimitation = "The selected RANGE partition keeps its name and bounds. Its exact rows are exchanged with the reviewed ordinary table."

type mariaDBRangeExchangeEvidence struct {
	Source, Stage tableedit.Baseline
	Layout        mariaDBRangeLayout
	Partitions    map[string]mariaDBPartitionIdentity
	StageID       string
}

func mariaDBRangeExchangeSQL(source, stage tableedit.Baseline, draft tableedit.PhysicalDraft) (string, mariaDBRangeLayout, error) {
	layout, ready := mariaDBFiniteRangeRemoveSource(source)
	if !ready || !draft.Valid() || draft.Intent.Kind != tableedit.MariaDBRangeExchangeOperation ||
		draft.Target != source.Target || *draft.Intent.Child != stage.Target ||
		stage.Target.Schema != source.Target.Schema || strings.EqualFold(stage.Target.Table, source.Target.Table) {
		return "", layout, errMariaDBRangeExchange
	}
	partition := draft.Intent.Partitions[0]
	key, eligible := mariaDBFiniteRangeSource(stage)
	left, leftOK := mariaDBRangeTailNative(source, layout)
	right, rightOK := mariaDBNativeStructure(stage.NativeDefinition, mariaDBStructureMode(stage), stage.Target.Table)
	left.columnSource, right.columnSource = nil, nil
	if !eligible || key != layout.Column || !leftOK || !rightOK || !reflect.DeepEqual(left, right) ||
		!slices.EqualFunc(source.Columns, stage.Columns, func(a, b tableedit.ObservedColumn) bool { return a.Name == b.Name }) ||
		!slices.ContainsFunc(layout.Partitions, func(p mariaDBRangePartition) bool { return p.Name == partition }) {
		return "", layout, errMariaDBRangeExchange
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + qualifiedRangeExchange(source.Target) + " EXCHANGE PARTITION " +
		QuoteIdentifier(partition) + " WITH TABLE " + qualifiedRangeExchange(stage.Target) + ";", layout, nil
}

func qualifiedRangeExchange(t tableedit.Target) string {
	return QuoteIdentifier(t.Schema) + "." + QuoteIdentifier(t.Table)
}

func (e mariaDBRangeExchangeEvidence) objects() []tableedit.PhysicalObject {
	source := mariaDBFiniteRangeObject(e.Source, e.Layout, e.Partitions)
	stage := mariaDBPhysicalObject(e.Stage)
	stage.Identity = tableedit.Fingerprint(e.StageID)
	source.Limitations = []string{mariaDBRangeExchangeLimitation}
	return []tableedit.PhysicalObject{source, stage}
}

func (s *Session) prepareMariaDBRangeExchange(ctx context.Context, draft tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if !draft.Valid() || draft.Intent.Child == nil {
		return tableedit.PhysicalPlan{}, tableedit.ErrInvalid
	}
	source, err := s.StructureLoad(ctx, draft.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	stage, err := s.StructureLoad(ctx, *draft.Intent.Child)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	sql, layout, err := mariaDBRangeExchangeSQL(source, stage, draft)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	partitions, err := s.rangeTailInspection(ctx, source, layout)
	if err != nil || stage.NativeTargetID == "" || s.reviewMariaDBRenameGrants(ctx, source.Target, stage.Target) != nil {
		return tableedit.PhysicalPlan{}, errMariaDBRangeExchange
	}
	evidence := mariaDBRangeExchangeEvidence{Source: source, Stage: stage, Layout: layout,
		Partitions: partitions, StageID: stage.NativeTargetID}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: source.Facts.ServerVersion, Draft: draft, Objects: evidence.objects(),
		SQL: []string{sql}, Evidence: evidence, EvidenceDigest: tableedit.Fingerprint(evidence), TransactionMode: "implicitCommit",
		Locking:       "Apply takes an exclusive WRITE lock on both tables and a read lock on the name-grant catalogs.",
		Prerequisites: []string{"Standalone MariaDB with native defaults, complete InnoDB dictionary access, both table locks and verified absence of table- and column-specific grants on both names."},
		Risks:         []string{mariaDBDDLRisk, "Apply checks up to 8,192 rows and 2 MiB per partition and in the separate table. Every staging key must fit the selected partition. Apply can block concurrent reads and writes."},
		Consequences: []tableedit.Consequence{{Kind: "partitionLayout", Object: draft.Intent.Partitions[0],
			Message: "Swap the exact rows of the selected partition and the separate table. Keep the existing partitions and both definitions."}}}, nil
}

func (s *Session) readLockedMariaDBRangeExchange(ctx context.Context, e mariaDBRangeExchangeEvidence) (mariaDBRangeExchangeEvidence, error) {
	current := mariaDBRangeExchangeEvidence{Layout: e.Layout}
	var err error
	current.Source, err = s.readLockedMariaDBStructure(ctx, e.Source.Target)
	if err != nil || current.Source.Fingerprint != e.Source.Fingerprint {
		return current, tableedit.ErrStale
	}
	current.Stage, err = s.readLockedMariaDBStructure(ctx, e.Stage.Target)
	if err != nil || current.Stage.Fingerprint != e.Stage.Fingerprint {
		return current, tableedit.ErrStale
	}
	current.Partitions, err = s.readRangeTailIdentity(current.Source, e.Layout)
	if err != nil {
		return current, err
	}
	current.StageID, err = s.readMariaDBTableIdentity(e.Stage.Target)
	return current, err
}

func (e mariaDBRangeExchangeEvidence) keepsIdentity(current mariaDBRangeExchangeEvidence, selected string, exchanged bool) bool {
	if !exchanged {
		return e.StageID == current.StageID && reflect.DeepEqual(e.Partitions, current.Partitions)
	}
	if len(e.Partitions) != len(current.Partitions) || strconv.FormatUint(e.Partitions[selected].TableID, 10) != current.StageID ||
		strconv.FormatUint(current.Partitions[selected].TableID, 10) != e.StageID {
		return false
	}
	for name, original := range e.Partitions {
		if name != selected && current.Partitions[name] != original {
			return false
		}
	}
	return true
}

type mariaDBRangeExchangeRows struct {
	partitions map[string]*mariaDBStructureRows
	stage      *mariaDBStructureRows
}

func (s *Session) captureMariaDBRangeExchangeRows(current mariaDBRangeExchangeEvidence) (mariaDBRangeExchangeRows, error) {
	partitions, err := s.captureMariaDBPartitionRows(current.Source)
	if err != nil {
		return mariaDBRangeExchangeRows{}, err
	}
	stage, err := s.captureMariaDBStructureRowsForPartition(current.Stage, "", mariaDBFiniteRangeRowLimit, mariaDBFiniteRangeByteLimit)
	return mariaDBRangeExchangeRows{partitions: partitions, stage: stage}, err
}

func (old mariaDBRangeExchangeRows) preserves(current mariaDBRangeExchangeRows, selected string, exchanged bool) bool {
	beforeStage, beforePartition := old.stage, old.partitions[selected]
	if exchanged {
		beforeStage, beforePartition = beforePartition, beforeStage
	}
	if len(old.partitions) != len(current.partitions) || !beforeStage.preserved(current.stage) || !beforePartition.preserved(current.partitions[selected]) {
		return false
	}
	for name, rows := range old.partitions {
		if name != selected && !rows.preserved(current.partitions[name]) {
			return false
		}
	}
	return true
}

func (s *Session) mariaDBRangeExchangeLock(e mariaDBRangeExchangeEvidence, mode string) error {
	first, second := qualifiedRangeExchange(e.Source.Target), qualifiedRangeExchange(e.Stage.Target)
	if second < first {
		first, second = second, first
	}
	command := "LOCK TABLES " + first + " " + mode + ", " + second + " " + mode + mariaDBRenameGrantLocks + " WAIT 5"
	res, err := s.work.client.Execute(command)
	if res != nil {
		res.Close()
	}
	return err
}

func (s *Session) applyMariaDBRangeExchange(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	e, ok := p.Evidence.(mariaDBRangeExchangeEvidence)
	failed := tableedit.Execution{State: "notStarted", Message: "The original finite RANGE exchange could not be verified. No native ALTER was sent."}
	if !ok || p.Engine != "mariadb" || p.EvidenceDigest != tableedit.Fingerprint(e) || len(p.SQL) != 1 {
		return failed
	}
	sql, layout, err := mariaDBRangeExchangeSQL(e.Source, e.Stage, p.Draft)
	if err != nil || p.SQL[0] != sql || !reflect.DeepEqual(layout, e.Layout) {
		return failed
	}
	selected := p.Draft.Intent.Partitions[0]
	dispatched, acknowledged, rejected := false, false, false
	var observed []tableedit.PhysicalObject
	const proofFailed = "MariaDB acknowledged the exchange, but exact retained rows and both native table identities could not be verified."
	conflict := func(message string) error { return &adapter.ConnectionError{Category: "conflict", Message: message} }
	response := s.executeWith(ctx, protocol.Command{Type: "structure.physical.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" || s.rangeTailControls() != nil {
			return conflict(failed.Message)
		}
		if err := s.mariaDBRangeExchangeLock(e, "WRITE"); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				observed = nil
			}
		}()
		before, err := s.readLockedMariaDBRangeExchange(ctx, e)
		if err != nil || !e.keepsIdentity(before, selected, false) || s.requireMariaDBRenameGrantAbsence(e.Source.Target, e.Stage.Target) != nil {
			return conflict(failed.Message)
		}
		rows, err := s.captureMariaDBRangeExchangeRows(before)
		if err != nil {
			return err
		}
		classified, err := mariaDBFiniteRangeExpectedRows(rows.stage, e.Layout)
		if err != nil || !rows.stage.preserved(classified[selected]) {
			failed.Message = "The staging table contains a key outside the selected partition. No native ALTER was sent."
			return conflict(failed.Message)
		}
		warnings := false
		run := func() error {
			if progress != nil {
				progress(0, "running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			r, err := s.work.client.Execute(sql)
			if r != nil {
				warnings = r.Warnings != 0
				r.Close()
			}
			return err
		}
		if s.structureExecuteOverride == nil {
			err = run()
		} else {
			err = s.structureExecuteOverride(run)
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && ctx.Err() == nil && !s.closed.Load() && errors.As(err, &native) {
				current, readErr := s.readLockedMariaDBRangeExchange(ctx, e)
				if readErr == nil && e.keepsIdentity(current, selected, false) {
					captured, captureErr := s.captureMariaDBRangeExchangeRows(current)
					rejected = captureErr == nil && rows.preserves(captured, selected, false)
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress(0, "acknowledged")
		}
		after, err := s.readLockedMariaDBRangeExchange(ctx, e)
		if err != nil || warnings || !e.keepsIdentity(after, selected, true) {
			return conflict(proofFailed)
		}
		captured, err := s.captureMariaDBRangeExchangeRows(after)
		if err != nil || !rows.preserves(captured, selected, true) {
			return conflict(proofFailed)
		}
		observed = after.objects()
		return nil
	})
	switch {
	case acknowledged && observed != nil:
		return tableedit.Execution{State: "applied", PhysicalObservations: observed}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: proofFailed}
	case !dispatched:
		return failed
	case rejected && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the exchange and retained both original tables and their exact rows."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The exchange acknowledgement is unavailable (" + response.Category + "). Reconcile explicitly without retrying."}
	}
}

func (s *Session) observeMariaDBRangeExchange(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	e, ok := p.Evidence.(mariaDBRangeExchangeEvidence)
	if !ok || p.EvidenceDigest != tableedit.Fingerprint(e) || !p.Draft.Valid() {
		return nil, tableedit.ErrStale
	}
	selected := p.Draft.Intent.Partitions[0]
	var result []tableedit.PhysicalObject
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" || s.rangeTailControls() != nil {
			return &adapter.ConnectionError{Category: "validation", Message: "Exchange observation requires an idle owner and native lock defaults."}
		}
		if err := s.mariaDBRangeExchangeLock(e, "READ"); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				result = nil
			}
		}()
		current, err := s.readLockedMariaDBRangeExchange(ctx, e)
		if err != nil || !e.keepsIdentity(current, selected, false) && !e.keepsIdentity(current, selected, true) {
			return &adapter.ConnectionError{Category: "validation", Message: "The two original native objects could not be identified."}
		}
		result = current.objects()
		for i := range result {
			result[i].Limitations = []string{"Current catalog observation only. The original exchange acknowledgement is unchanged."}
		}
		return nil
	})
	if response.Type != "query.result" || result == nil {
		return nil, tableedit.ErrStale
	}
	return result, nil
}
