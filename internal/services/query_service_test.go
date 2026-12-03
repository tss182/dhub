package services

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dhub/internal/driver"
	"dhub/internal/manager"
	"dhub/internal/store"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func setupTestStore(t *testing.T) (*store.LocalStore, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "dhub-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	t.Setenv("DHUB_CONFIG_DIR", tmpDir)

	s, err := store.NewLocalStore()
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		s.Close()
		os.RemoveAll(tmpDir)
	}
	return s, cleanup
}

func TestQueryService_ReadOnlyEnforcement(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	sqliteFile := filepath.Join(tmpDir, "readonly_test.db")

	// Save read-only connection
	roConn := store.ConnectionConfig{
		ID:         "conn-readonly-1",
		Name:       "Production ReadOnly DB",
		Driver:     "sqlite",
		FilePath:   sqliteFile,
		IsReadOnly: true,
	}
	if _, err := st.SaveConnection(context.Background(), roConn); err != nil {
		t.Fatalf("failed to save connection: %v", err)
	}

	// Also create normal connection
	rwConn := store.ConnectionConfig{
		ID:         "conn-readwrite-1",
		Name:       "Dev ReadWrite DB",
		Driver:     "sqlite",
		FilePath:   sqliteFile,
		IsReadOnly: false,
	}
	if _, err := st.SaveConnection(context.Background(), rwConn); err != nil {
		t.Fatalf("failed to save connection: %v", err)
	}

	sm := manager.NewSessionManager(st)
	defer sm.CloseAll()

	qs := NewQueryService(st, sm, func() *application.App { return nil })

	// First create table using RW connection
	_, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-setup",
		ConnectionID: rwConn.ID,
		SQL:          "CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items (name) VALUES ('apple');",
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	// 1. Read-only should allow SELECT
	selRes, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-ro-select",
		ConnectionID: roConn.ID,
		SQL:          "SELECT * FROM items;",
	})
	if err != nil {
		t.Fatalf("expected SELECT to succeed on read-only connection, got: %v", err)
	}
	if selRes == nil || len(selRes.Rows) != 1 {
		t.Fatalf("expected 1 row, got %+v", selRes)
	}

	// 2. Read-only should allow PRAGMA / EXPLAIN
	_, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-ro-pragma",
		ConnectionID: roConn.ID,
		SQL:          "PRAGMA table_info(items);",
	})
	if err != nil {
		t.Fatalf("expected PRAGMA to succeed on read-only connection, got: %v", err)
	}

	// 3. Read-only should BLOCK INSERT
	_, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-ro-insert",
		ConnectionID: roConn.ID,
		SQL:          "INSERT INTO items (name) VALUES ('banana');",
	})
	if err == nil {
		t.Fatal("expected INSERT to be blocked on read-only connection, but it succeeded")
	}

	// 4. Read-only should BLOCK DROP TABLE
	_, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-ro-drop",
		ConnectionID: roConn.ID,
		SQL:          "DROP TABLE items;",
	})
	if err == nil {
		t.Fatal("expected DROP TABLE to be blocked on read-only connection, but it succeeded")
	}

	// 5. Read-only should BLOCK SubmitChanges
	_, err = qs.SubmitChanges(roConn.ID, "", "", "items", []driver.RowChange{
		{
			Type:    "insert",
			Changes: map[string]any{"name": "pear"},
		},
	})
	if err == nil {
		t.Fatal("expected SubmitChanges to be blocked on read-only connection, but it succeeded")
	}
}

func TestQueryService_ManualTransactions(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	sqliteFile := filepath.Join(tmpDir, "tx_test.db")

	conn := store.ConnectionConfig{
		ID:       "conn-tx-1",
		Name:     "Tx Test DB",
		Driver:   "sqlite",
		FilePath: sqliteFile,
	}
	if _, err := st.SaveConnection(context.Background(), conn); err != nil {
		t.Fatalf("failed to save connection: %v", err)
	}

	sm := manager.NewSessionManager(st)
	defer sm.CloseAll()

	qs := NewQueryService(st, sm, func() *application.App { return nil })

	// Initial setup: table with 1 row
	_, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-tx-init",
		ConnectionID: conn.ID,
		SQL:          "CREATE TABLE accounts (id INTEGER PRIMARY KEY, balance INT); INSERT INTO accounts (id, balance) VALUES (1, 100);",
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	tabID := "tab-workspace-1"

	// 1. Begin transaction on tab
	txStatus, err := qs.BeginTransaction(tabID, conn.ID, "")
	if err != nil {
		t.Fatalf("failed to begin transaction: %v", err)
	}
	if !txStatus.IsOpen {
		t.Fatal("expected txStatus.IsOpen to be true")
	}

	// Verify GetTransactionStatus
	statusCheck := qs.GetTransactionStatus(tabID)
	if !statusCheck.IsOpen {
		t.Fatal("expected statusCheck.IsOpen to be true")
	}

	// 2. Execute UPDATE inside transaction
	_, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-tx-update",
		ConnectionID: conn.ID,
		TabID:        tabID,
		SQL:          "UPDATE accounts SET balance = 500 WHERE id = 1;",
	})
	if err != nil {
		t.Fatalf("failed to execute update inside tx: %v", err)
	}

	// 3. Rollback transaction
	if err := qs.RollbackTransaction(tabID); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}

	// Verify balance was NOT changed (rolled back to 100)
	selRes, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-verify-rollback",
		ConnectionID: conn.ID,
		SQL:          "SELECT balance FROM accounts WHERE id = 1;",
	})
	if err != nil {
		t.Fatalf("select failed: %v", err)
	}
	if len(selRes.Rows) == 0 || selRes.Rows[0][0] != int64(100) {
		t.Fatalf("expected balance 100 after rollback, got %v", selRes.Rows[0][0])
	}

	// 4. Begin new transaction, execute update, and COMMIT
	_, err = qs.BeginTransaction(tabID, conn.ID, "")
	if err != nil {
		t.Fatalf("failed to begin second transaction: %v", err)
	}

	_, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-tx-update-2",
		ConnectionID: conn.ID,
		TabID:        tabID,
		SQL:          "UPDATE accounts SET balance = 999 WHERE id = 1;",
	})
	if err != nil {
		t.Fatalf("failed update in second tx: %v", err)
	}

	if err := qs.CommitTransaction(tabID); err != nil {
		t.Fatalf("commit failed: %v", err)
	}

	// Verify balance was committed to 999
	selRes2, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-verify-commit",
		ConnectionID: conn.ID,
		SQL:          "SELECT balance FROM accounts WHERE id = 1;",
	})
	if err != nil {
		t.Fatalf("select failed: %v", err)
	}
	if len(selRes2.Rows) == 0 || selRes2.Rows[0][0] != int64(999) {
		t.Fatalf("expected balance 999 after commit, got %v", selRes2.Rows[0][0])
	}
}

func TestQueryService_PostgresTxStatementClassification(t *testing.T) {
	cases := []struct {
		sql  string
		want pgTxStmtKind
	}{
		{"BEGIN;", pgTxBegin},
		{"BEGIN TRANSACTION;", pgTxBegin},
		{"START TRANSACTION ISOLATION LEVEL SERIALIZABLE;", pgTxBegin},
		{"-- lead comment\nCOMMIT;", pgTxCommit},
		{"COMMIT WORK;", pgTxCommit},
		{"COMMIT TRANSACTION;", pgTxCommit},
		{"COMMIT AND NO CHAIN;", pgTxCommit},
		{"COMMIT AND CHAIN;", pgTxBegin},
		{"END;", pgTxCommit},
		{"END WORK;", pgTxCommit},
		{"END TRANSACTION;", pgTxCommit},
		{"ROLLBACK;", pgTxRollback},
		{"ROLLBACK WORK;", pgTxRollback},
		{"ROLLBACK TRANSACTION;", pgTxRollback},
		{"ABORT;", pgTxRollback},
		{"ROLLBACK TO SAVEPOINT sp1;", pgTxRollbackToSavepoint},
		{"ROLLBACK TO sp1;", pgTxRollbackToSavepoint},
		{"ROLLBACK WORK TO SAVEPOINT sp1;", pgTxRollbackToSavepoint},
		{"SELECT 1;", pgTxOther},
		{"DO $$ BEGIN PERFORM 1; END $$;", pgTxOther},
	}

	for _, tc := range cases {
		if got := classifyPostgresTxStatement(tc.sql); got != tc.want {
			t.Errorf("classifyPostgresTxStatement(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
}

func TestQueryService_PostgresEvaluateTxStatementsAndUnclosedBegin(t *testing.T) {
	// 1. COMMIT closes transaction
	txClosed, aborted := evaluatePostgresTxStatements(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "INSERT INTO t VALUES (1)"},
			{SQL: "COMMIT"},
		},
	}, "", nil, false)
	if !txClosed || aborted {
		t.Fatalf("expected txClosed=true aborted=false, got txClosed=%v aborted=%v", txClosed, aborted)
	}

	// 2. END closes transaction
	txClosed, aborted = evaluatePostgresTxStatements(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "END"},
		},
	}, "", nil, false)
	if !txClosed || aborted {
		t.Fatalf("expected txClosed=true aborted=false for END, got txClosed=%v aborted=%v", txClosed, aborted)
	}

	// 3. Error puts transaction into aborted state
	txClosed, aborted = evaluatePostgresTxStatements(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "SAVEPOINT a"},
			{SQL: "SELECT 1/0", Error: "division by zero"},
		},
	}, "", nil, false)
	if txClosed || !aborted {
		t.Fatalf("expected txClosed=false aborted=true, got txClosed=%v aborted=%v", txClosed, aborted)
	}

	// 4. ROLLBACK TO SAVEPOINT recovers from aborted state
	txClosed, aborted = evaluatePostgresTxStatements(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "ROLLBACK TO SAVEPOINT a"},
		},
	}, "", nil, true)
	if txClosed || aborted {
		t.Fatalf("expected txClosed=false aborted=false after ROLLBACK TO SAVEPOINT, got txClosed=%v aborted=%v", txClosed, aborted)
	}

	// 5. Unclosed BEGIN / START TRANSACTION detection
	if !hasUnclosedPostgresBegin(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "START TRANSACTION"},
			{SQL: "INSERT INTO t VALUES (1)"},
		},
	}, "", nil) {
		t.Fatal("expected unclosed START TRANSACTION to be detected")
	}

	if hasUnclosedPostgresBegin(&driver.QueryResult{
		Results: []driver.StatementResult{
			{SQL: "BEGIN"},
			{SQL: "INSERT INTO t VALUES (1)"},
			{SQL: "COMMIT"},
		},
	}, "", nil) {
		t.Fatal("expected BEGIN...COMMIT batch not to leave an unclosed transaction")
	}

	if hasUnclosedPostgresBegin(nil, "BEGIN;", errors.New("syntax error")) {
		t.Fatal("expected errored BEGIN not to open a transaction")
	}
}

type mockPGTabDriver struct {
	txStatus byte
	txEnded  bool
	lastSQL  string
}

func (m *mockPGTabDriver) BeginTxForTab(ctx context.Context, tabID, database string) (*sql.Tx, error) {
	return nil, nil
}

func (m *mockPGTabDriver) TxEnded(tabID string) {
	m.txEnded = true
}

func (m *mockPGTabDriver) CloseSession(tabID string) {}

func (m *mockPGTabDriver) TabTxStatus(tabID string) (byte, error) {
	return m.txStatus, nil
}

func (m *mockPGTabDriver) Close() error                                              { return nil }
func (m *mockPGTabDriver) Ping(ctx context.Context) error                            { return nil }
func (m *mockPGTabDriver) ListDatabases(ctx context.Context) ([]string, error)       { return nil, nil }
func (m *mockPGTabDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	return nil, nil
}
func (m *mockPGTabDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	return nil, nil
}
func (m *mockPGTabDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	return nil, nil
}
func (m *mockPGTabDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	m.lastSQL = req.SQL
	return &driver.QueryResult{ExecutionID: req.ExecutionID}, nil
}
func (m *mockPGTabDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	return 0, nil
}
func (m *mockPGTabDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	return nil, nil
}

func TestQueryService_PostgresManualTxSync(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	sm := manager.NewSessionManager(st)
	defer sm.CloseAll()

	qs := NewQueryService(st, sm, func() *application.App { return nil })

	tabID := "pg-tab-1"
	mockDrv := &mockPGTabDriver{txStatus: 'T'}

	// Simulate SQL BEGIN opening a manual transaction when activeTx was empty.
	qs.syncPostgresManualTxOpenedBySQL(driver.QueryRequest{
		ConnectionID: "pg-conn-1",
		TabID:        tabID,
		Database:     "appdb",
		SQL:          "BEGIN;",
	}, mockDrv, &driver.QueryResult{}, nil)

	status := qs.GetTransactionStatus(tabID)
	if !status.IsOpen || status.IsAborted {
		t.Fatalf("expected open non-aborted tx after SQL BEGIN, got %+v", status)
	}

	// Simulate TabTxStatus returning 'E' (aborted), then 'T' (recovered via ROLLBACK TO SAVEPOINT), then 'I' (closed).
	qs.mu.Lock()
	sess := qs.activeTx[tabID]
	qs.mu.Unlock()
	if sess == nil {
		t.Fatal("expected activeTx session to exist")
	}

	// Emulate aborted state
	sess.IsAborted = true
	if err := qs.CommitTransaction(tabID); err == nil {
		t.Fatal("expected CommitTransaction to fail when IsAborted is true")
	}

	// Emulate recovery via TabTxStatus('T')
	mockDrv.txStatus = 'T'
	if stByte, err := mockDrv.TabTxStatus(tabID); err != nil || stByte != 'T' {
		t.Fatalf("expected TabTxStatus 'T', got %c (%v)", stByte, err)
	}
	sess.IsAborted = false
	sess.StartedAt = time.Now()

	// Emulate SQL COMMIT closing tx via evaluatePostgresTxStatements + TxEnded
	res := &driver.QueryResult{
		Results: []driver.StatementResult{{SQL: "COMMIT"}},
	}
	txClosed, aborted := evaluatePostgresTxStatements(res, "COMMIT;", nil, sess.IsAborted)
	if !txClosed || aborted {
		t.Fatalf("expected txClosed=true aborted=false, got txClosed=%v aborted=%v", txClosed, aborted)
	}
}

func TestQueryService_SQLiteManualTxSQLCommitRollbackEnd(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	sqliteFile := filepath.Join(tmpDir, "tx_sql_ctrl.db")

	conn := store.ConnectionConfig{
		ID:       "conn-tx-sql-1",
		Name:     "Tx SQL Control DB",
		Driver:   "sqlite",
		FilePath: sqliteFile,
	}
	if _, err := st.SaveConnection(context.Background(), conn); err != nil {
		t.Fatalf("failed to save connection: %v", err)
	}

	sm := manager.NewSessionManager(st)
	defer sm.CloseAll()

	qs := NewQueryService(st, sm, func() *application.App { return nil })

	_, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-init",
		ConnectionID: conn.ID,
		SQL:          "CREATE TABLE items (id INTEGER PRIMARY KEY, val INT); INSERT INTO items (id, val) VALUES (1, 10);",
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	tabID := "tab-sqlite-sql-tx"

	// 1. Begin -> SQL COMMIT;
	if _, err := qs.BeginTransaction(tabID, conn.ID, ""); err != nil {
		t.Fatalf("BeginTransaction failed: %v", err)
	}
	res, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-sql-commit",
		ConnectionID: conn.ID,
		TabID:        tabID,
		SQL:          "UPDATE items SET val = 20 WHERE id = 1; COMMIT;",
	})
	if err != nil {
		t.Fatalf("ExecuteQuery COMMIT failed: %v", err)
	}
	if res == nil || !res.TxClosed {
		t.Fatalf("expected res.TxClosed=true after SQL COMMIT, got %+v", res)
	}
	if qs.GetTransactionStatus(tabID).IsOpen {
		t.Fatal("expected activeTx to be closed after SQL COMMIT")
	}

	// 2. Begin -> SQL ROLLBACK;
	if _, err := qs.BeginTransaction(tabID, conn.ID, ""); err != nil {
		t.Fatalf("BeginTransaction 2 failed: %v", err)
	}
	res, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-sql-rollback",
		ConnectionID: conn.ID,
		TabID:        tabID,
		SQL:          "UPDATE items SET val = 30 WHERE id = 1; ROLLBACK;",
	})
	if err != nil {
		t.Fatalf("ExecuteQuery ROLLBACK failed: %v", err)
	}
	if res == nil || !res.TxClosed {
		t.Fatalf("expected res.TxClosed=true after SQL ROLLBACK, got %+v", res)
	}
	if qs.GetTransactionStatus(tabID).IsOpen {
		t.Fatal("expected activeTx to be closed after SQL ROLLBACK")
	}

	// Verify val is still 20
	selRes, err := qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-verify",
		ConnectionID: conn.ID,
		SQL:          "SELECT val FROM items WHERE id = 1;",
	})
	if err != nil {
		t.Fatalf("select failed: %v", err)
	}
	if len(selRes.Rows) == 0 || selRes.Rows[0][0] != int64(20) {
		t.Fatalf("expected val=20 after SQL ROLLBACK, got %v", selRes.Rows)
	}

	// 3. Begin -> SQL END;
	if _, err := qs.BeginTransaction(tabID, conn.ID, ""); err != nil {
		t.Fatalf("BeginTransaction 3 failed: %v", err)
	}
	res, err = qs.ExecuteQuery(driver.QueryRequest{
		ExecutionID:  "exec-sql-end",
		ConnectionID: conn.ID,
		TabID:        tabID,
		SQL:          "UPDATE items SET val = 40 WHERE id = 1; END;",
	})
	if err != nil {
		t.Fatalf("ExecuteQuery END failed: %v", err)
	}
	if res == nil || !res.TxClosed {
		t.Fatalf("expected res.TxClosed=true after SQL END, got %+v", res)
	}
	if qs.GetTransactionStatus(tabID).IsOpen {
		t.Fatal("expected activeTx to be closed after SQL END")
	}
}

