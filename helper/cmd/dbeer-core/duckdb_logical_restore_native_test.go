//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/protocol"
)

const restoreTestChild = "DBEER_LOGICAL_RESTORE_TEST_CHILD"

type loseRestoreReceipt struct{ out io.Writer }

func (w loseRestoreReceipt) Write(frame []byte) (int, error) {
	if bytes.Contains(frame, []byte(protocol.DuckDBLogicalRestoreApplyReply)) {
		// The native operation has returned, but the app sees only EOF.
		os.Exit(17)
	}
	return w.out.Write(frame)
}

func TestDuckDBLogicalRestoreWorkerSubprocess(t *testing.T) {
	mode := os.Getenv(restoreTestChild)
	if mode == "" {
		t.Skip("restore worker subprocess entry point")
	}
	var output io.Writer = os.Stdout
	if mode == "drop-receipt" {
		output = loseRestoreReceipt{out: output}
	}
	if err := runCommand([]string{"--duckdb-logical-restore-worker"}, os.Stdin, output, "", "", ""); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type restoreProcess struct {
	command *exec.Cmd
	input   io.WriteCloser
	encoder *json.Encoder
	replies *json.Decoder
	settled bool
}

func startRestoreProcess(t *testing.T, mode string) *restoreProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDuckDBLogicalRestoreWorkerSubprocess$")
	cmd.Env = append(os.Environ(), restoreTestChild+"="+mode)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	read, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	worker := &restoreProcess{command: cmd, input: input, encoder: json.NewEncoder(input), replies: json.NewDecoder(read)}
	t.Cleanup(func() {
		if !worker.settled {
			_ = worker.input.Close()
			_ = worker.command.Process.Kill()
			_ = worker.command.Wait()
		}
	})
	hello := worker.frame(t, protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if hello.Type != "hello.ack" || hello.ProtocolVersion != protocol.Version ||
		!slices.Equal(hello.Capabilities, []string{protocol.DuckDBLogicalRestoreCapability}) {
		t.Fatal("dedicated file worker negotiated another authority")
	}
	return worker
}

func (w *restoreProcess) frame(t *testing.T, command protocol.Command) protocol.Response {
	t.Helper()
	if err := w.encoder.Encode(command); err != nil {
		t.Fatal(err)
	}
	var reply protocol.Response
	if err := w.replies.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.RequestID != command.RequestID || reply.SessionID != "" || reply.QueryID != "" {
		t.Fatal("worker returned an uncorrelated or session-owned frame")
	}
	return reply
}

func (w *restoreProcess) review(t *testing.T, path string) protocol.DuckDBLogicalRestoreReview {
	t.Helper()
	reply := w.frame(t, protocol.Command{Type: protocol.DuckDBLogicalRestoreReviewType, RequestID: "review",
		DuckDBLogicalRestore: &protocol.DuckDBLogicalRestoreRequest{PackagePath: path}})
	if reply.Type != protocol.DuckDBLogicalRestoreReviewReply || reply.DuckDBLogicalRestoreReview == nil ||
		!reply.DuckDBLogicalRestoreReview.Valid() {
		t.Fatal("native worker did not retain the selected package")
	}
	return *reply.DuckDBLogicalRestoreReview
}

func (w *restoreProcess) wait(t *testing.T, code int) {
	t.Helper()
	_ = w.input.Close()
	err := w.command.Wait()
	w.settled = true
	if code == 0 && err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != code {
			t.Fatalf("worker exited with unexpected state: %v", err)
		}
	}
}

func logicalRestoreApply(id, approval, path string) protocol.Command {
	return protocol.Command{Type: protocol.DuckDBLogicalRestoreApplyType, RequestID: id,
		DuckDBLogicalRestore: &protocol.DuckDBLogicalRestoreRequest{ReviewID: approval, DestinationPath: path}}
}

func nativeRestorePackage(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "seed.duckdb")
	db, err := sql.Open("duckdb", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE demo(id BIGINT PRIMARY KEY, amount DECIMAL(38,4), payload BLOB);"+
		"INSERT INTO demo VALUES (1, 9007199254740993.1200, NULL),(2, -9007199254740993.0001, from_hex('00ff'));"+
		"CREATE TABLE empty(id BIGINT PRIMARY KEY); CHECKPOINT;"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := duckdb.Open(t.Context(), protocol.Connection{Engine: "duckdb", SSLMode: "disable",
		DuckDB: &protocol.DuckDBSettings{Path: source}, Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	pack := filepath.Join(root, "explicitly selected package")
	if unknown, err := owner.(*duckdb.Session).BackupDuckDBLogical(t.Context(), pack); unknown || err != nil {
		t.Fatalf("native source package unavailable: %v", err)
	}
	return root, pack
}

func verifyRestoreOutput(t *testing.T, path string) {
	t.Helper()
	owner, err := duckdb.Open(t.Context(), protocol.Connection{Engine: "duckdb", SSLMode: "disable",
		DuckDB: &protocol.DuckDBSettings{Path: path}, Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	result := owner.Execute(t.Context(), protocol.Command{Type: "execute", SQL: "SELECT amount, payload FROM demo ORDER BY id"})
	if result.Type != "query.result" || len(result.Rows) != 2 || result.Rows[0][0] == nil ||
		*result.Rows[0][0] != "9007199254740993.1200" || result.Rows[0][1] != nil ||
		*result.Rows[1][0] != "-9007199254740993.0001" || *result.Rows[1][1] != "AP8=" {
		t.Fatal("ordinary reopen lost the reviewed native rows")
	}
}

func TestDuckDBLogicalRestoreWorkerUsesOneReviewAndPublishesExactFile(t *testing.T) {
	root, pack := nativeRestorePackage(t)
	worker := startRestoreProcess(t, "run")
	review := worker.review(t, pack)
	body, err := os.ReadFile(filepath.Join(pack, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	if review.PackageSHA256 != hex.EncodeToString(digest[:]) ||
		!slices.Equal(review.Tables, []protocol.DuckDBLogicalRestoreTable{{Name: "demo", RowCount: 2}, {Name: "empty"}}) {
		t.Fatal("the returned review was detached from the exact manifest")
	}
	path := filepath.Join(root, "owner's restored.duckdb")
	terminal := worker.frame(t, logicalRestoreApply("apply", review.ID, path))
	if terminal.Type != protocol.DuckDBLogicalRestoreApplyReply || terminal.DuckDBLogicalRestoreReceipt == nil ||
		*terminal.DuckDBLogicalRestoreReceipt != (protocol.DuckDBLogicalRestoreReceipt{
			ReviewID: review.ID, PackageSHA256: review.PackageSHA256, DestinationPath: path,
		}) || terminal.OutcomeUnknown {
		t.Fatal("the worker did not acknowledge exactly the original receipt")
	}
	verifyRestoreOutput(t, path)
	secondPath := filepath.Join(root, "replay.duckdb")
	if reply := worker.frame(t, logicalRestoreApply("replay", review.ID, secondPath)); reply.Type != "error" || reply.OutcomeUnknown {
		t.Fatal("same worker replay did not fail before publication")
	}
	worker.wait(t, 0)
	if _, err := os.Lstat(secondPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("worker reused a consumed review")
	}
}

func TestDuckDBLogicalRestoreWorkerRefusesForeignStaleAndOccupiedRequests(t *testing.T) {
	root, pack := nativeRestorePackage(t)
	originalWorker := startRestoreProcess(t, "run")
	original := originalWorker.review(t, pack)
	if shutdown := originalWorker.frame(t, protocol.Command{Type: "shutdown", RequestID: "shutdown"}); shutdown.Type != "shutdown.ack" {
		t.Fatal("closing review did not end its authority without publication")
	}
	originalWorker.wait(t, 0)

	for _, scenario := range []string{"wrong-owner", "no-review", "stale-artifact", "occupied", "general-SQL"} {
		t.Run(scenario, func(t *testing.T) {
			worker := startRestoreProcess(t, "run")
			output := filepath.Join(root, scenario+".duckdb")
			token := original.ID
			if scenario != "no-review" && scenario != "general-SQL" {
				review := worker.review(t, pack)
				if review.ID == original.ID {
					t.Fatal("distinct workers shared a review token")
				}
				if scenario != "wrong-owner" {
					token = review.ID
				}
			}
			switch scenario {
			case "stale-artifact":
				changed := filepath.Join(pack, "demo.parquet")
				body, err := os.ReadFile(changed)
				if err != nil {
					t.Fatal(err)
				}
				defer os.WriteFile(changed, body, 0600)
				if err := os.WriteFile(changed, append(bytes.Clone(body), 'x'), 0600); err != nil {
					t.Fatal(err)
				}
			case "occupied":
				if err := os.WriteFile(output, []byte("peer's data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			command := logicalRestoreApply("apply", token, output)
			if scenario == "general-SQL" {
				// This is valid in the ordinary helper, so the dedicated
				// worker must reject it after parsing the framed command.
				if err := worker.encoder.Encode(protocol.Command{Type: "execute", RequestID: "execute",
					SessionID: "some-owner", QueryID: "some-query", SQL: "SELECT 1"}); err != nil {
					t.Fatal(err)
				}
				var errorReply protocol.Response
				if err := worker.replies.Decode(&errorReply); err != nil || errorReply.Type != "error" || errorReply.Category != "capability" ||
					errorReply.RequestID != "execute" || errorReply.SessionID != "" || errorReply.QueryID != "" {
					t.Fatal("the standalone worker accepted ordinary SQL")
				}
			} else if reply := worker.frame(t, command); reply.Type != "error" || reply.OutcomeUnknown || reply.DuckDBLogicalRestoreReceipt != nil {
				t.Fatalf("expected known pre-publication refusal: %s", scenario)
			}
			worker.wait(t, 0)
			if scenario == "occupied" {
				if body, err := os.ReadFile(output); err != nil || string(body) != "peer's data" {
					t.Fatal("existing file was not preserved")
				}
			} else if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused standalone worker published a new file")
			}
		})
	}
}

func TestDuckDBLogicalRestoreWorkerEOFDoesNotImplyFileWasUnpublished(t *testing.T) {
	root, pack := nativeRestorePackage(t)
	worker := startRestoreProcess(t, "drop-receipt")
	review := worker.review(t, pack)
	path := filepath.Join(root, "lost acknowledgment.duckdb")
	if err := worker.encoder.Encode(logicalRestoreApply("apply", review.ID, path)); err != nil {
		t.Fatal(err)
	}
	var reply protocol.Response
	if err := worker.replies.Decode(&reply); !errors.Is(err, io.EOF) {
		t.Fatalf("expected loss of the terminal after publication: %v", err)
	}
	worker.wait(t, 17)
	verifyRestoreOutput(t, path)

	next := startRestoreProcess(t, "run")
	next.review(t, pack)
	unknownPath := filepath.Join(root, "must not replay.duckdb")
	if reply := next.frame(t, logicalRestoreApply("retry", review.ID, unknownPath)); reply.Type != "error" ||
		reply.OutcomeUnknown || !strings.Contains(reply.Message, "another") {
		t.Fatal("lost acknowledgement could be replayed automatically")
	}
	next.wait(t, 0)
	if _, err := os.Lstat(unknownPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fresh worker accepted another worker's review")
	}
}
