package mariadb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBDropTableSQL(target tableedit.Target) string {
	return mariaDBDDLPrefix + "DROP TABLE " + QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table) + ";"
}

func mariaDBCheckDropTable(b tableedit.Baseline) error {
	if b.Engine != "mariadb" || b.Advanced != nil || b.Facts == nil || !b.Facts.Proof ||
		b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" || !b.Facts.Table.Dependencies.Complete ||
		!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "foreignKeyChecks", Value: "1"}) ||
		!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "ownedTriggerCount", Value: "0"}) {
		return errors.New("MariaDB table removal requires an ordinary InnoDB table without owned triggers, with complete dependency metadata and active foreign-key enforcement.")
	}
	return tableedit.CheckDropTable(b)
}

func (s *Session) readMariaDBTableIdentity(target tableedit.Target) (string, error) {
	if !tableedit.MariaDBRangeTailName(target.Schema) || !tableedit.MariaDBRangeTailName(target.Table) {
		return "", tableedit.ErrUnsupported
	}
	r, err := s.work.client.Execute("SELECT CAST(TABLE_ID AS CHAR) FROM information_schema.INNODB_SYS_TABLES WHERE BINARY NAME=BINARY ? LIMIT 2", target.Schema+"/"+target.Table)
	if err != nil {
		return "", err
	}
	defer r.Close()
	if r.RowNumber() != 1 || r.ColumnNumber() != 1 || r.Warnings != 0 {
		return "", tableedit.ErrUnsupported
	}
	id, err := r.GetString(0, 0)
	native, parseErr := strconv.ParseUint(id, 10, 64)
	if err != nil || parseErr != nil || native == 0 || strconv.FormatUint(native, 10) != id {
		return "", tableedit.ErrUnsupported
	}
	return strings.Clone(id), nil
}

func (s *Session) prepareMariaDBDropTable(ctx context.Context, b tableedit.Baseline, prepared tableedit.Prepared) (tableedit.Prepared, error) {
	if err := mariaDBCheckDropTable(b); err != nil {
		return prepared, err
	}
	if b.NativeTargetID == "" {
		return prepared, errors.New("The loaded baseline lacks a stable MariaDB InnoDB dictionary identity for this table removal.")
	}
	var identity string
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		var err error
		identity, err = s.readMariaDBTableIdentity(b.Target)
		return err
	})
	if response.Type != "query.result" || identity != b.NativeTargetID {
		return prepared, errors.New("The loaded MariaDB InnoDB dictionary identity changed or could not be verified. Load the current table before reviewing its removal.")
	}
	prepared.SQL = []string{mariaDBDropTableSQL(b.Target)}
	prepared.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "dropTable"}, NativeTargetID: identity}}
	prepared.Risks = append(prepared.Risks, "Apply requires LOCK TABLES and complete InnoDB dictionary visibility. The dedicated owner checks the reviewed native identity and dependencies under a bounded write lock before sending DROP. The server can release the removed table's lock before the absence check.")
	prepared.Consequences = []tableedit.Consequence{{Kind: "dataLoss", Object: b.Target.Table, Message: "Native acknowledgement permanently removes the complete table and its rows."}}
	return prepared, nil
}

func (s *Session) applyMariaDBDropTable(ctx context.Context, b tableedit.Baseline, sql []string, identity string, progress func(string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	if len(sql) != 1 || sql[0] != mariaDBDropTableSQL(b.Target) || identity == "" || identity != b.NativeTargetID {
		return tableedit.Execution{State: "notStarted", Message: "The retained MariaDB table removal is invalid."}
	}
	var dispatched, applied, originalStillPresent bool
	var proofMessage string
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" || mariaDBCheckDropTable(b) != nil {
			return tableedit.ErrUnsupported
		}
		if err := s.acquireMariaDBStandaloneWriteLock(b); err != nil {
			return err
		}
		defer func() {
			if s.closed.Load() {
				return
			}
			r, err := s.work.client.Execute("UNLOCK TABLES")
			if r != nil {
				r.Close()
			}
			if err != nil {
				s.Close()
				if applied {
					proofMessage = "MariaDB acknowledged DROP but release of its table lock was not verified. Reconcile on the original owner."
				}
			}
		}()
		fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
		if err != nil || fresh.Fingerprint != b.Fingerprint || mariaDBCheckDropTable(fresh) != nil {
			return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
		}
		id, err := s.readMariaDBTableIdentity(fresh.Target)
		if err != nil || identity != id {
			return &adapter.ConnectionError{Category: "conflict", Message: "The retained native MariaDB table identity has changed."}
		}
		run := func() error {
			if progress != nil {
				progress("running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			r, err := s.work.client.Execute(sql[0])
			if r != nil {
				r.Close()
			}
			return err
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(run)
		} else {
			err = run()
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && errors.As(err, &native) && !s.closed.Load() {
				current, observeErr := s.readMariaDBTableIdentity(b.Target)
				originalStillPresent = observeErr == nil && current == identity
			}
			return err
		}
		applied = true
		if progress != nil {
			progress("acknowledged")
		}
		missing := b.Target
		missing.Create = true
		observed, err := s.readMariaDBStructure(missing, s.readStructureFacts)
		if err != nil || !observed.Target.Create {
			proofMessage = "MariaDB acknowledged DROP, but the server does not confirm absence. Reconcile without replaying the removal."
		}
		return err
	})
	switch {
	case applied:
		return tableedit.Execution{State: "applied", Message: proofMessage}
	case !dispatched:
		return tableedit.Execution{State: "notStarted", Message: "The original MariaDB table identity or native dependency evidence could not be verified. No DROP was sent."}
	case !originalStillPresent || response.OutcomeUnknown || !response.Connected:
		return tableedit.Execution{State: "unknown", Message: "MariaDB did not confirm whether the reviewed DROP took effect. Reconcile without retrying."}
	default:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected DROP (SQLSTATE " + response.SQLState + ")."}
	}
}
