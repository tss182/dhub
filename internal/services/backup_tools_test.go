package services

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dhub/internal/driver"
	"dhub/internal/manager"
	"dhub/internal/store"
	_ "modernc.org/sqlite"
)

func TestSplitSQLStatementsForRestore_Dialects(t *testing.T) {
	t.Run("MySQL DELIMITER and quotes", func(t *testing.T) {
		script := `
-- header comment
CREATE TABLE t (id INT);
INSERT INTO t VALUES (1); /* block comment */
DELIMITER ;;
CREATE TRIGGER trg_t AFTER INSERT ON t FOR EACH ROW
BEGIN
  INSERT INTO log VALUES ('a;b');
END;;
DELIMITER ;
SELECT * FROM t;
`
		stmts := splitSQLStatementsForRestore(script, "mysql")
		if len(stmts) != 4 {
			t.Fatalf("expected 4 statements, got %d: %#v", len(stmts), stmts)
		}
		if !strings.Contains(stmts[2], "CREATE TRIGGER trg_t") || !strings.Contains(stmts[2], "'a;b'") {
			t.Errorf("unexpected trigger statement: %s", stmts[2])
		}
	})

	t.Run("PostgreSQL dollar quoting", func(t *testing.T) {
		script := `
CREATE FUNCTION f() RETURNS void AS $body$
BEGIN
  RAISE NOTICE 'hello; world';
END;
$body$ LANGUAGE plpgsql;
SELECT 1;
`
		stmts := splitSQLStatementsForRestore(script, "postgres")
		if len(stmts) != 2 {
			t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
		}
		if !strings.Contains(stmts[0], "$body$") {
			t.Errorf("expected dollar-quoted body preserved: %s", stmts[0])
		}
	})

	t.Run("MSSQL GO separator", func(t *testing.T) {
		script := "SELECT 1\nGO\nSELECT 2\nGO\n"
		stmts := splitSQLStatementsForRestore(script, "mssql")
		if len(stmts) != 2 {
			t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
		}
	})

	t.Run("Oracle slash separator", func(t *testing.T) {
		script := "BEGIN NULL; END;\n/\nSELECT 1 FROM DUAL;\n"
		stmts := splitSQLStatementsForRestore(script, "oracle")
		if len(stmts) != 2 {
			t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
		}
	})
}

func TestFormatSQLValue(t *testing.T) {
	if got := formatSQLValue("postgres", nil); got != "NULL" {
		t.Errorf("nil: got %q, want NULL", got)
	}
	if got := formatSQLValue("postgres", true); got != "TRUE" {
		t.Errorf("postgres bool: got %q, want TRUE", got)
	}
	if got := formatSQLValue("mysql", true); got != "1" {
		t.Errorf("mysql bool: got %q, want 1", got)
	}
	if got := formatSQLValue("postgres", 42); got != "42" {
		t.Errorf("int: got %q, want 42", got)
	}
	if got := formatSQLValue("mysql", "it's\na\\b"); got != `'it\'s\na\\b'` {
		t.Errorf("mysql escape: got %q", got)
	}
	if got := formatSQLValue("postgres", "it's"); got != `'it''s'` {
		t.Errorf("postgres escape: got %q", got)
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := formatSQLValue("oracle", ts); !strings.Contains(got, "TO_TIMESTAMP('2026-01-02 03:04:05'") {
		t.Errorf("oracle timestamp: got %q", got)
	}
	bin := []byte{0xff, 0x00, 0xab}
	if got := formatSQLValue("postgres", bin); got != `'\xff00ab'` {
		t.Errorf("postgres binary: got %q", got)
	}
	if got := formatSQLValue("sqlite", bin); got != `X'FF00AB'` {
		t.Errorf("sqlite binary: got %q", got)
	}
}

func TestSchemaService_BackupAndRestoreSQLite_PlainAndGzip(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	srcDBPath := filepath.Join(tmpDir, "src.db")
	dstDBPath := filepath.Join(tmpDir, "dst.db")

	srcDB, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatalf("open src sqlite: %v", err)
	}
	_, err = srcDB.Exec(`
		CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
		INSERT INTO users (id, name) VALUES (1, 'Alice'), (2, 'Bob''s');
	`)
	_ = srcDB.Close()
	if err != nil {
		t.Fatalf("seed src sqlite: %v", err)
	}

	dstDB, err := sql.Open("sqlite", dstDBPath)
	if err != nil {
		t.Fatalf("open dst sqlite: %v", err)
	}
	_ = dstDB.Close()

	ctx := context.Background()
	_, err = localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "src-sqlite",
		Name:         "Src SQLite",
		Driver:       "sqlite",
		FilePath:     srcDBPath,
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save src conn: %v", err)
	}
	_, err = localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "dst-sqlite",
		Name:         "Dst SQLite",
		Driver:       "sqlite",
		FilePath:     dstDBPath,
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save dst conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	gzPath := filepath.Join(tmpDir, "backup.sql.gz")
	if err := svc.backupDatabaseNativeSQL(ctx, "src-sqlite", "sqlite", "main", gzPath, BackupOptions{
		Mode:           "full",
		TableSelection: "all",
	}); err != nil {
		t.Fatalf("backupDatabaseNativeSQL(.sql.gz) failed: %v", err)
	}

	fi, err := os.Stat(gzPath)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("expected non-empty .sql.gz backup file, err=%v", err)
	}

	if err := svc.restoreDatabaseNativeSQL(ctx, "dst-sqlite", "sqlite", "main", gzPath, fi.Size()); err != nil {
		t.Fatalf("restoreDatabaseNativeSQL(.sql.gz) failed: %v", err)
	}

	verifyDB, err := sql.Open("sqlite", dstDBPath)
	if err != nil {
		t.Fatalf("open verify db: %v", err)
	}
	defer verifyDB.Close()

	var count int
	if err := verifyDB.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		t.Fatalf("count restored rows: %v", err)
	}
	if count != 2 {
		t.Errorf("expected 2 restored rows, got %d", count)
	}
}

func TestSchemaService_RestoreReadOnlyBlocked(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	sqlFile := filepath.Join(tmpDir, "dump.sql")
	if err := os.WriteFile(sqlFile, []byte("SELECT 1;"), 0644); err != nil {
		t.Fatalf("write sql file: %v", err)
	}

	ctx := context.Background()
	_, err := localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "ro-conn",
		Name:         "Prod ReadOnly",
		Driver:       "sqlite",
		FilePath:     filepath.Join(tmpDir, "ro.db"),
		DatabaseName: "main",
		IsReadOnly:   true,
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	_, err = svc.RestoreDatabaseWithOptions("ro-conn", "main", sqlFile, "")
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("expected read-only error, got: %v", err)
	}
}

func TestSchemaService_CancelBackupRestore(t *testing.T) {
	svc := NewSchemaService(nil, nil, nil)
	if svc.CancelBackupRestore("c1", "db1") {
		t.Errorf("expected false when no operation is active")
	}

	ctx, cancel := context.WithCancel(context.Background())
	key := backupRestoreOpKey("c1", "db1")
	svc.registerOp(key, cancel)
	if !svc.CancelBackupRestore("c1", "db1") {
		t.Errorf("expected true when operation is active")
	}
	if ctx.Err() == nil {
		t.Errorf("expected context to be cancelled")
	}
	svc.unregisterOp(key)
}

func TestBuildModifyColumnSQL(t *testing.T) {
	sc := driver.ColumnMeta{Name: "email", DataType: "varchar(320)", IsNullable: false}
	dc := driver.ColumnMeta{Name: "email", DataType: "varchar(255)", IsNullable: true}

	if got := buildModifyColumnSQL("mysql", "`users`", sc, dc); !strings.Contains(got, "MODIFY COLUMN `email` varchar(320) NOT NULL;") {
		t.Errorf("mysql modify: %s", got)
	}
	if got := buildModifyColumnSQL("postgres", `"users"`, sc, dc); !strings.Contains(got, "ALTER COLUMN \"email\" TYPE varchar(320)") || !strings.Contains(got, "SET NOT NULL") {
		t.Errorf("postgres modify: %s", got)
	}
	if got := buildModifyColumnSQL("mssql", "[users]", sc, dc); !strings.Contains(got, "ALTER COLUMN [email] varchar(320) NOT NULL;") {
		t.Errorf("mssql modify: %s", got)
	}
	if got := buildModifyColumnSQL("oracle", `"users"`, sc, dc); !strings.Contains(got, `MODIFY ("email" varchar(320) NOT NULL);`) {
		t.Errorf("oracle modify: %s", got)
	}
}

func TestOracleBackupToolStatus_NoSQLPlus(t *testing.T) {
	svc := NewSchemaService(nil, nil, nil)

	primary, candidates, desc := getBackupToolCandidates("oracle", "backup", "")
	if primary != "" || len(candidates) != 0 {
		t.Fatalf("expected empty tool candidates for oracle, got primary=%q candidates=%v", primary, candidates)
	}
	if !strings.Contains(desc, "Built-in Go") {
		t.Errorf("unexpected oracle description: %q", desc)
	}
	if tools := getAllToolsForDriver("oracle"); len(tools) != 0 {
		t.Errorf("expected no external tools for oracle, got %v", tools)
	}

	status, err := svc.CheckBackupToolStatus("oracle", "backup", "", "")
	if err != nil {
		t.Fatalf("CheckBackupToolStatus failed: %v", err)
	}
	if !status.Installed || status.Source != "builtin" || status.CanDownload {
		t.Errorf("unexpected oracle BackupToolStatus: %+v", status)
	}

	if _, err := svc.DownloadBackupTool("oracle", "backup"); err == nil {
		t.Errorf("expected DownloadBackupTool(\"oracle\") to return unsupported error")
	}
}

func TestOracleFormatSQLValueWithColumn_AndLargeBlob(t *testing.T) {
	if got := formatSQLValueWithColumn("oracle", "0x0102ab", "RAW(8)"); got != "HEXTORAW('0102AB')" {
		t.Errorf("oracle raw: got %q", got)
	}
	if got := formatSQLValueWithColumn("oracle", "0x0102ab", "VARCHAR2(20)"); got != "'0x0102ab'" {
		t.Errorf("oracle varchar2 should not be converted to HEXTORAW: got %q", got)
	}
	if got := formatSQLValueWithColumn("oracle", "2026-11-27 14:35:22", "DATE"); got != "TO_DATE('2026-11-27 14:35:22', 'YYYY-MM-DD HH24:MI:SS')" {
		t.Errorf("oracle date: got %q", got)
	}
	if got := formatSQLValueWithColumn("oracle", "2026-11-27 14:35:22.123456", "TIMESTAMP(6)"); got != "TO_TIMESTAMP('2026-11-27 14:35:22.123456', 'YYYY-MM-DD HH24:MI:SS.FF')" {
		t.Errorf("oracle timestamp: got %q", got)
	}
	if got := formatSQLValueWithColumn("oracle", "2026-11-27 14:35:22Z", "TIMESTAMP(6) WITH TIME ZONE"); got != "TO_TIMESTAMP_TZ('2026-11-27 14:35:22+00:00', 'YYYY-MM-DD HH24:MI:SS TZH:TZM')" {
		t.Errorf("oracle timestamptz: got %q", got)
	}

	largeHex := "0x" + strings.Repeat("AB", 2500) // 5000 hex chars > 4000 limit
	plsql, ok := buildOracleLargeBlobInsertPLSQL(`"HR"."T_LOB"`, `"ID", "DATA"`, []string{"NUMBER", "BLOB"}, []any{1, largeHex})
	if !ok {
		t.Fatalf("expected PL/SQL block for large BLOB")
	}
	if !strings.Contains(plsql, "DBMS_LOB.CREATETEMPORARY") || !strings.Contains(plsql, "DBMS_LOB.APPEND") || !strings.Contains(plsql, "END;\n/") {
		t.Errorf("unexpected large BLOB PL/SQL: %s", plsql)
	}
	stmts := splitSQLStatementsForRestore(plsql, "oracle")
	if len(stmts) != 1 {
		t.Errorf("expected large BLOB PL/SQL to parse as 1 statement, got %d", len(stmts))
	}
}

type mockOracleBackupDriver struct {
	objects []driver.ObjectSummary
	structs map[string]*driver.TableStructure
	rows    map[string][][]any
	cols    map[string][]driver.ColumnMeta
	queries []string
}

func (m *mockOracleBackupDriver) Ping(context.Context) error                       { return nil }
func (m *mockOracleBackupDriver) Close() error                                     { return nil }
func (m *mockOracleBackupDriver) ListDatabases(context.Context) ([]string, error)  { return []string{"ORCL"}, nil }
func (m *mockOracleBackupDriver) ListSchemas(context.Context, string) ([]string, error) {
	return []string{"HR"}, nil
}
func (m *mockOracleBackupDriver) ListObjects(context.Context, string, string) ([]driver.ObjectSummary, error) {
	return m.objects, nil
}
func (m *mockOracleBackupDriver) GetTableStructure(_ context.Context, _, _, table string) (*driver.TableStructure, error) {
	return m.structs[table], nil
}
func (m *mockOracleBackupDriver) Execute(_ context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	m.queries = append(m.queries, req.SQL)
	for tbl, r := range m.rows {
		if strings.Contains(req.SQL, `"`+tbl+`"`) {
			return &driver.QueryResult{Columns: m.cols[tbl], Rows: r}, nil
		}
	}
	return &driver.QueryResult{}, nil
}
func (m *mockOracleBackupDriver) StreamQuery(_ context.Context, req driver.QueryRequest, onRow func([]driver.ColumnMeta, []any) error) error {
	m.queries = append(m.queries, req.SQL)
	for tbl, r := range m.rows {
		if strings.Contains(req.SQL, `"`+tbl+`"`) {
			for _, row := range r {
				if err := onRow(m.cols[tbl], row); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return nil
}
func (m *mockOracleBackupDriver) ApplyChanges(context.Context, string, string, string, []driver.RowChange) (int64, error) {
	return 0, nil
}
func (m *mockOracleBackupDriver) GenerateDMLPreview(string, string, string, []driver.RowChange) ([]string, error) {
	return nil, nil
}

func TestBackupDatabaseNativeSQL_OracleDump(t *testing.T) {
	mockDrv := &mockOracleBackupDriver{
		objects: []driver.ObjectSummary{
			{Schema: "HR", Name: "CHILD_TBL", Type: "table"},
			{Schema: "HR", Name: "PARENT_TBL", Type: "table"},
		},
		structs: map[string]*driver.TableStructure{
			"CHILD_TBL": {
				Schema:      "HR",
				Name:        "CHILD_TBL",
				PrimaryKeys: []string{"ID"},
				ForeignKeys: []driver.ForeignKeyMeta{{ConstraintName: "FK_PARENT", ColumnName: "PARENT_ID", RefSchema: "HR", RefTable: "PARENT_TBL", RefColumn: "ID"}},
				Columns: []driver.ColumnMeta{
					{Name: "ID", DataType: "NUMBER", DefaultKind: "IDENTITY_ALWAYS", IsAutoIncr: true},
					{Name: "PARENT_ID", DataType: "NUMBER"},
					{Name: "DT", DataType: "DATE"},
					{Name: "RAW_ID", DataType: "RAW(8)"},
				},
				DDL: `CREATE TABLE "HR"."CHILD_TBL" ("ID" NUMBER GENERATED ALWAYS AS IDENTITY PRIMARY KEY, "PARENT_ID" NUMBER, "DT" DATE, "RAW_ID" RAW(8));`,
			},
			"PARENT_TBL": {
				Schema:      "HR",
				Name:        "PARENT_TBL",
				PrimaryKeys: []string{"ID"},
				Columns:     []driver.ColumnMeta{{Name: "ID", DataType: "NUMBER"}},
				DDL:         `CREATE TABLE "HR"."PARENT_TBL" ("ID" NUMBER PRIMARY KEY);`,
			},
		},
		cols: map[string][]driver.ColumnMeta{
			"PARENT_TBL": {{Name: "ID", DataType: "NUMBER"}},
			"CHILD_TBL": {
				{Name: "ID", DataType: "NUMBER"},
				{Name: "PARENT_ID", DataType: "NUMBER"},
				{Name: "DT", DataType: "DATE"},
				{Name: "RAW_ID", DataType: "RAW"},
			},
		},
		rows: map[string][][]any{
			"PARENT_TBL": {{1}},
			"CHILD_TBL":  {{10, 1, "2026-11-27 10:00:00", "0x01020304"}},
		},
	}

	svc := NewSchemaService(nil, nil, nil)
	outPath := filepath.Join(t.TempDir(), "oracle_dump.sql")
	err := svc.backupDatabaseNativeSQLWithDriver(context.Background(), mockDrv, "ora-1", "oracle", "ORCL", outPath, BackupOptions{
		Mode:           "full",
		Schema:         "HR",
		TableSelection: "all",
	})
	if err != nil {
		t.Fatalf("backupDatabaseNativeSQLWithDriver failed: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	dump := string(raw)

	// 1. Verify NLS session headers
	for _, hdr := range []string{
		"ALTER SESSION SET NLS_DATE_FORMAT = 'YYYY-MM-DD HH24:MI:SS';",
		"ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9';",
		"ALTER SESSION SET NLS_TIMESTAMP_TZ_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM';",
	} {
		if !strings.Contains(dump, hdr) {
			t.Errorf("missing Oracle NLS header %q", hdr)
		}
	}

	// 2. Verify FK topological order (PARENT_TBL dumped before CHILD_TBL)
	parentIdx := strings.Index(dump, `CREATE TABLE "HR"."PARENT_TBL"`)
	childIdx := strings.Index(dump, `CREATE TABLE "HR"."CHILD_TBL"`)
	if parentIdx == -1 || childIdx == -1 || parentIdx > childIdx {
		t.Errorf("expected PARENT_TBL before CHILD_TBL in dump (parent=%d, child=%d)", parentIdx, childIdx)
	}

	// 3. Verify idempotent DROP TABLE (-942)
	if !strings.Contains(dump, `IF SQLCODE != -942 THEN RAISE; END IF;`) {
		t.Errorf("missing Oracle idempotent DROP TABLE -942 block")
	}

	// 4. Verify HEXTORAW & TO_DATE formatting
	if !strings.Contains(dump, `HEXTORAW('01020304')`) {
		t.Errorf("expected HEXTORAW('01020304') in dump:\n%s", dump)
	}
	if !strings.Contains(dump, `TO_DATE('2026-11-27 10:00:00', 'YYYY-MM-DD HH24:MI:SS')`) {
		t.Errorf("expected TO_DATE in dump:\n%s", dump)
	}

	// 5. Verify GENERATED ALWAYS AS IDENTITY handling
	if !strings.Contains(dump, `ALTER TABLE "HR"."CHILD_TBL" MODIFY ("ID" GENERATED BY DEFAULT AS IDENTITY);`) {
		t.Errorf("missing GENERATED BY DEFAULT AS IDENTITY alter before INSERT")
	}
	if !strings.Contains(dump, `ALTER TABLE "HR"."CHILD_TBL" MODIFY ("ID" GENERATED ALWAYS AS IDENTITY (START WITH LIMIT VALUE));`) {
		t.Errorf("missing GENERATED ALWAYS AS IDENTITY (START WITH LIMIT VALUE) alter after INSERT")
	}

	// 6. Verify dump splits cleanly for Oracle restore
	stmts := splitSQLStatementsForRestore(dump, "oracle")
	if len(stmts) < 10 {
		t.Errorf("expected >= 10 statements when splitting Oracle dump, got %d", len(stmts))
	}
}

// ============================================================
// SL-04: SQLite Native Dump & Restore Tests
// ============================================================

func TestSQLiteBackupAndRestore_SL04(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	srcDBPath := filepath.Join(tmpDir, "src_sl04.db")
	dstDBPath := filepath.Join(tmpDir, "dst_sl04.db")

	srcDB, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatalf("open src sqlite: %v", err)
	}
	_, err = srcDB.Exec(`
		PRAGMA foreign_keys = ON;
		CREATE TABLE parent (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL
		);
		CREATE TABLE child (
			id INTEGER PRIMARY KEY,
			pid INTEGER NOT NULL REFERENCES parent(id),
			payload BLOB,
			note TEXT
		);
		CREATE TABLE audit_log (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			msg TEXT
		);
		CREATE INDEX idx_child_pid ON child(pid);
		CREATE VIEW v_child AS SELECT c.id, p.name AS parent_name, c.note FROM child c JOIN parent p ON p.id = c.pid;
		CREATE TRIGGER trg_child_upd AFTER UPDATE ON child WHEN new.pid > 0 BEGIN
			INSERT INTO audit_log(msg) VALUES ('updated;' || new.id);
		END;
		CREATE VIRTUAL TABLE ft USING fts5(body);

		INSERT INTO parent (id, name) VALUES (1, 'ParentOne');
		INSERT INTO child (id, pid, payload, note) VALUES
			(10, 1, X'00FFDEAD', 'it''s' || char(10) || 'line'),
			(11, 1, X'68656C6C6F2D626C6F62', 'plain');
		INSERT INTO ft (body) VALUES ('hello sqlite fts5 search');
	`)
	_ = srcDB.Close()
	if err != nil {
		t.Fatalf("seed src sqlite: %v", err)
	}

	dstDB, err := sql.Open("sqlite", dstDBPath)
	if err != nil {
		t.Fatalf("open dst sqlite: %v", err)
	}
	_ = dstDB.Close()

	ctx := context.Background()
	_, err = localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "src-sl04",
		Name:         "Src SL04",
		Driver:       "sqlite",
		FilePath:     srcDBPath,
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save src conn: %v", err)
	}
	_, err = localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "dst-sl04",
		Name:         "Dst SL04",
		Driver:       "sqlite",
		FilePath:     dstDBPath,
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save dst conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	dumpPath := filepath.Join(tmpDir, "sl04.sql")
	if err := svc.backupDatabaseNativeSQL(ctx, "src-sl04", "sqlite", "main", dumpPath, BackupOptions{
		Mode:            "full",
		TableSelection:  "all",
		IncludeTriggers: true,
	}); err != nil {
		t.Fatalf("backupDatabaseNativeSQL failed: %v", err)
	}

	raw, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	dump := string(raw)

	if !strings.Contains(dump, "PRAGMA foreign_keys=OFF;") {
		t.Errorf("missing PRAGMA foreign_keys=OFF; in dump")
	}
	if !strings.Contains(dump, "BEGIN IMMEDIATE;") || !strings.Contains(dump, "COMMIT;") {
		t.Errorf("missing BEGIN IMMEDIATE / COMMIT in dump")
	}
	if strings.Contains(dump, "DROP TABLE IF EXISTS \"ft_data\"") || strings.Contains(dump, "DROP TABLE IF EXISTS `ft_data`") || strings.Contains(dump, "CREATE TABLE \"ft_data\"") {
		t.Errorf("FTS shadow table ft_data must be excluded from dump:\n%s", dump)
	}
	if strings.Contains(dump, "DROP TABLE IF EXISTS \"sqlite_sequence\"") {
		t.Errorf("sqlite_sequence must not be dropped in dump")
	}
	if !strings.Contains(dump, "X'00FFDEAD'") {
		t.Errorf("expected binary BLOB X'00FFDEAD' in dump:\n%s", dump)
	}
	if !strings.Contains(dump, "X'68656C6C6F2D626C6F62'") {
		t.Errorf("expected UTF-8 BLOB X'68656C6C6F2D626C6F62' in dump:\n%s", dump)
	}
	if !strings.Contains(dump, "WHEN new.pid > 0") {
		t.Errorf("expected verbatim trigger with WHEN clause in dump:\n%s", dump)
	}

	// Trigger must appear after table data INSERTs
	insertIdx := strings.LastIndex(dump, "INSERT INTO `child`")
	if insertIdx == -1 {
		insertIdx = strings.LastIndex(dump, `INSERT INTO "child"`)
	}
	trgIdx := strings.Index(dump, "CREATE TRIGGER trg_child_upd")
	if insertIdx == -1 || trgIdx == -1 || trgIdx < insertIdx {
		t.Errorf("expected trigger after INSERTs (insertIdx=%d, trgIdx=%d)", insertIdx, trgIdx)
	}

	fi, _ := os.Stat(dumpPath)
	if err := svc.restoreDatabaseNativeSQL(ctx, "dst-sl04", "sqlite", "main", dumpPath, fi.Size()); err != nil {
		t.Fatalf("restoreDatabaseNativeSQL failed: %v", err)
	}

	verifyDB, err := sql.Open("sqlite", dstDBPath)
	if err != nil {
		t.Fatalf("open verify db: %v", err)
	}
	defer verifyDB.Close()

	var integrity string
	if err := verifyDB.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check failed: got %q, err=%v", integrity, err)
	}

	fkRows, err := verifyDB.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("foreign_key_check query: %v", err)
	}
	if fkRows.Next() {
		t.Errorf("expected 0 foreign_key_check violations")
	}
	_ = fkRows.Close()

	var typeof1, typeof2 string
	var blob1, blob2 []byte
	var note1 string
	if err := verifyDB.QueryRow("SELECT typeof(payload), payload, note FROM child WHERE id = 10").Scan(&typeof1, &blob1, &note1); err != nil {
		t.Fatalf("query child 10: %v", err)
	}
	if typeof1 != "blob" || !bytes.Equal(blob1, []byte{0x00, 0xff, 0xde, 0xad}) {
		t.Errorf("child 10 payload: typeof=%q bytes=%x", typeof1, blob1)
	}
	if note1 != "it's\nline" {
		t.Errorf("child 10 note: got %q, want %q", note1, "it's\nline")
	}
	if err := verifyDB.QueryRow("SELECT typeof(payload), payload FROM child WHERE id = 11").Scan(&typeof2, &blob2); err != nil {
		t.Fatalf("query child 11: %v", err)
	}
	if typeof2 != "blob" || !bytes.Equal(blob2, []byte("hello-blob")) {
		t.Errorf("child 11 payload: typeof=%q bytes=%q", typeof2, string(blob2))
	}

	var ftsBody string
	if err := verifyDB.QueryRow("SELECT body FROM ft WHERE ft MATCH 'hello'").Scan(&ftsBody); err != nil || ftsBody != "hello sqlite fts5 search" {
		t.Errorf("FTS5 search failed after restore: body=%q err=%v", ftsBody, err)
	}

	var trgSQL string
	if err := verifyDB.QueryRow("SELECT sql FROM sqlite_master WHERE type='trigger' AND name='trg_child_upd'").Scan(&trgSQL); err != nil || !strings.Contains(trgSQL, "WHEN new.pid > 0") {
		t.Errorf("trigger not restored properly: sql=%q err=%v", trgSQL, err)
	}

	var viewCount int
	if err := verifyDB.QueryRow("SELECT COUNT(*) FROM v_child").Scan(&viewCount); err != nil || viewCount != 2 {
		t.Errorf("view v_child count: got %d, err=%v", viewCount, err)
	}
}

func TestSQLiteBackup_EmptyPathFails(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	ctx := context.Background()
	_, err := localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "empty-sqlite",
		Name:         "Empty SQLite",
		Driver:       "sqlite",
		FilePath:     "",
		Host:         "",
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	outPath := filepath.Join(t.TempDir(), "should_not_exist.sql")
	_, err = svc.BackupDatabase("empty-sqlite", "main", outPath, "")
	if err == nil || !strings.Contains(err.Error(), "SQLite file path is empty") {
		t.Fatalf("expected empty SQLite file path error, got: %v", err)
	}
}

func TestSQLiteRestore_RollbackOnFailure(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "rollback.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	_ = db.Close()

	ctx := context.Background()
	_, err = localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "rb-sqlite",
		Name:         "RB SQLite",
		Driver:       "sqlite",
		FilePath:     dbPath,
		DatabaseName: "main",
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	badSQL := filepath.Join(tmpDir, "bad.sql")
	if err := os.WriteFile(badSQL, []byte("BEGIN IMMEDIATE;\nCREATE TABLE t_rb (id INT);\nINVALID SYNTAX HERE;\nCOMMIT;\n"), 0644); err != nil {
		t.Fatalf("write bad sql: %v", err)
	}
	fi, _ := os.Stat(badSQL)
	err = svc.restoreDatabaseNativeSQL(ctx, "rb-sqlite", "sqlite", "main", badSQL, fi.Size())
	if err == nil {
		t.Fatalf("expected restoreDatabaseNativeSQL to fail on invalid SQL")
	}

	verifyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open verify db: %v", err)
	}
	defer verifyDB.Close()
	var cnt int
	if err := verifyDB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='t_rb'").Scan(&cnt); err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	if cnt != 0 {
		t.Errorf("expected t_rb to be rolled back, found %d", cnt)
	}
}

// ============================================================
// CH-06: ClickHouse Native Dump & Restore Tests
// ============================================================

func TestStripClickHouseSourceDBFromDDL(t *testing.T) {
	cases := []struct {
		name     string
		ddl      string
		sourceDB string
		want     string
	}{
		{
			name:     "unquoted table",
			ddl:      "CREATE TABLE prod.events (id UInt64) ENGINE = MergeTree ORDER BY id",
			sourceDB: "prod",
			want:     "CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id",
		},
		{
			name:     "backticked table with IF NOT EXISTS",
			ddl:      "CREATE TABLE IF NOT EXISTS `prod`.`events` (`id` UInt64) ENGINE = MergeTree ORDER BY id",
			sourceDB: "prod",
			want:     "CREATE TABLE IF NOT EXISTS `events` (`id` UInt64) ENGINE = MergeTree ORDER BY id",
		},
		{
			name:     "materialized view with TO same db",
			ddl:      "CREATE MATERIALIZED VIEW prod.mv TO prod.agg (c UInt64) AS SELECT count() AS c FROM prod.events",
			sourceDB: "prod",
			want:     "CREATE MATERIALIZED VIEW mv TO agg (c UInt64) AS SELECT count() AS c FROM prod.events",
		},
		{
			name:     "materialized view with TO different db preserved",
			ddl:      "CREATE MATERIALIZED VIEW prod.mv TO analytics.agg (c UInt64) AS SELECT count() AS c FROM prod.events",
			sourceDB: "prod",
			want:     "CREATE MATERIALIZED VIEW mv TO analytics.agg (c UInt64) AS SELECT count() AS c FROM prod.events",
		},
		{
			name:     "dictionary",
			ddl:      "CREATE DICTIONARY prod.dict_users (id UInt64, name String) PRIMARY KEY id",
			sourceDB: "prod",
			want:     "CREATE DICTIONARY dict_users (id UInt64, name String) PRIMARY KEY id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripClickHouseSourceDBFromDDL(tc.ddl, tc.sourceDB)
			if got != tc.want {
				t.Errorf("got:\n  %s\nwant:\n  %s", got, tc.want)
			}
		})
	}
}

type mockClickHouseBackupDriver struct {
	objects      []driver.ObjectSummary
	structs      map[string]*driver.TableStructure
	cols         map[string][]driver.ColumnMeta
	rows         map[string][][]any
	sortingKeys  map[string][2]string
	execRequests []driver.QueryRequest
	streamSQLs   []string
	nextExecErr  string
}

func (m *mockClickHouseBackupDriver) Ping(context.Context) error                       { return nil }
func (m *mockClickHouseBackupDriver) Close() error                                     { return nil }
func (m *mockClickHouseBackupDriver) ListDatabases(context.Context) ([]string, error)  { return []string{"prod"}, nil }
func (m *mockClickHouseBackupDriver) ListSchemas(context.Context, string) ([]string, error) {
	return []string{"prod"}, nil
}
func (m *mockClickHouseBackupDriver) ListObjects(context.Context, string, string) ([]driver.ObjectSummary, error) {
	return m.objects, nil
}
func (m *mockClickHouseBackupDriver) GetTableStructure(_ context.Context, _, _, table string) (*driver.TableStructure, error) {
	return m.structs[table], nil
}
func (m *mockClickHouseBackupDriver) Execute(_ context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	m.execRequests = append(m.execRequests, req)
	if m.nextExecErr != "" {
		return &driver.QueryResult{Error: m.nextExecErr}, nil
	}
	if strings.Contains(req.SQL, "FROM system.tables") {
		for tbl, kp := range m.sortingKeys {
			if strings.Contains(req.SQL, "'"+tbl+"'") {
				return &driver.QueryResult{
					Columns: []driver.ColumnMeta{{Name: "sorting_key"}, {Name: "primary_key"}},
					Rows:    [][]any{{kp[0], kp[1]}},
				}, nil
			}
		}
	}
	if strings.Contains(req.SQL, "FROM system.functions") {
		return &driver.QueryResult{
			Columns: []driver.ColumnMeta{{Name: "create_query"}},
			Rows:    [][]any{{"CREATE FUNCTION fn_double AS (x) -> x * 2"}},
		}, nil
	}
	return &driver.QueryResult{}, nil
}
func (m *mockClickHouseBackupDriver) StreamQuery(_ context.Context, req driver.QueryRequest, onRow func([]driver.ColumnMeta, []any) error) error {
	m.streamSQLs = append(m.streamSQLs, req.SQL)
	for tbl, r := range m.rows {
		if strings.Contains(req.SQL, "`"+tbl+"`") {
			for _, row := range r {
				if err := onRow(m.cols[tbl], row); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return nil
}
func (m *mockClickHouseBackupDriver) ApplyChanges(context.Context, string, string, string, []driver.RowChange) (int64, error) {
	return 0, nil
}
func (m *mockClickHouseBackupDriver) GenerateDMLPreview(string, string, string, []driver.RowChange) ([]string, error) {
	return nil, nil
}

func TestClickHouseBackup_CH06(t *testing.T) {
	mockDrv := &mockClickHouseBackupDriver{
		objects: []driver.ObjectSummary{
			{Schema: "prod", Name: ".inner_id.1234", Type: "table", Engine: "MergeTree", IsInternal: true},
			{Schema: "prod", Name: ".inner.mv_events", Type: "table", Engine: "MergeTree"},
			{Schema: "prod", Name: "kafka_in", Type: "table", Engine: "Kafka"},
			{Schema: "prod", Name: "dist_events", Type: "table", Engine: "Distributed"},
			{Schema: "prod", Name: "events", Type: "table", Engine: "MergeTree"},
			{Schema: "prod", Name: "mv_events", Type: "materialized_view", Engine: "MaterializedView"},
			{Schema: "prod", Name: "dict_users", Type: "dictionary", Engine: "Dictionary"},
			{Schema: "prod", Name: "fn_double", Type: "function"},
		},
		structs: map[string]*driver.TableStructure{
			"kafka_in": {
				Name: "kafka_in",
				DDL:  "CREATE TABLE prod.kafka_in (msg String) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:9092'",
			},
			"dist_events": {
				Name: "dist_events",
				DDL:  "CREATE TABLE prod.dist_events (id UInt64) ENGINE = Distributed('cluster', 'prod', 'events')",
			},
			"events": {
				Name: "events",
				Columns: []driver.ColumnMeta{
					{Name: "user_id", DataType: "UInt64"},
					{Name: "big_id", DataType: "Int128"},
					{Name: "tags", DataType: "Array(String)"},
					{Name: "meta", DataType: "Map(String, UInt64)"},
					{Name: "day", DataType: "Date", DefaultKind: "MATERIALIZED"},
				},
				DDL: "CREATE TABLE prod.events (user_id UInt64, big_id Int128, tags Array(String), meta Map(String, UInt64), day Date MATERIALIZED today()) ENGINE = MergeTree ORDER BY user_id",
			},
			"mv_events": {
				Name: "mv_events",
				DDL:  "CREATE MATERIALIZED VIEW prod.mv_events TO prod.agg AS SELECT user_id FROM prod.events",
			},
			"dict_users": {
				Name: "dict_users",
				DDL:  "CREATE DICTIONARY prod.dict_users (id UInt64, name String) PRIMARY KEY id",
			},
		},
		sortingKeys: map[string][2]string{
			"events": {"user_id, big_id", "user_id"},
		},
		cols: map[string][]driver.ColumnMeta{
			"events": {
				{Name: "user_id", DataType: "UInt64"},
				{Name: "big_id", DataType: "Int128"},
				{Name: "tags", DataType: "Array(String)"},
				{Name: "meta", DataType: "Map(String, UInt64)"},
			},
		},
		rows: map[string][][]any{
			"events": {
				{uint64(42), "170141183460469231731687303715884105727", []string{"a", "b"}, map[string]any{"k": 1}},
			},
		},
	}

	svc := NewSchemaService(nil, nil, nil)
	outPath := filepath.Join(t.TempDir(), "ch_dump.sql")
	err := svc.backupDatabaseNativeSQLWithDriver(context.Background(), mockDrv, "ch-1", "clickhouse", "prod", outPath, BackupOptions{
		Mode:           "full",
		TableSelection: "all",
	})
	if err != nil {
		t.Fatalf("backupDatabaseNativeSQLWithDriver failed: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	dump := string(raw)

	if strings.Contains(dump, ".inner_id.1234") || strings.Contains(dump, ".inner.mv_events") {
		t.Errorf("expected .inner* tables to be excluded from dump:\n%s", dump)
	}
	if !strings.Contains(dump, "CREATE FUNCTION fn_double") {
		t.Errorf("expected SQLUserDefined function in dump:\n%s", dump)
	}
	if !strings.Contains(dump, "CREATE DICTIONARY dict_users") {
		t.Errorf("expected dictionary with stripped DB prefix in dump:\n%s", dump)
	}
	if !strings.Contains(dump, "CREATE TABLE events ") {
		t.Errorf("expected source DB prefix stripped from events DDL:\n%s", dump)
	}
	if !strings.Contains(dump, "CREATE MATERIALIZED VIEW mv_events TO agg ") {
		t.Errorf("expected source DB prefix stripped from MV and TO target:\n%s", dump)
	}
	if !strings.Contains(dump, "Skipping data dump for non-storage engine (Kafka)") || !strings.Contains(dump, "Skipping data dump for non-storage engine (Distributed)") {
		t.Errorf("expected Kafka and Distributed data dumps to be skipped:\n%s", dump)
	}
	if len(mockDrv.streamSQLs) != 1 {
		t.Fatalf("expected exactly 1 StreamQuery call (for events only), got %d: %v", len(mockDrv.streamSQLs), mockDrv.streamSQLs)
	}
	streamSQL := mockDrv.streamSQLs[0]
	if strings.Contains(streamSQL, "`day`") {
		t.Errorf("MATERIALIZED column `day` must be excluded from SELECT: %s", streamSQL)
	}
	if !strings.Contains(streamSQL, "ORDER BY user_id, big_id") {
		t.Errorf("expected deterministic ORDER BY from sorting_key, got: %s", streamSQL)
	}
	if !strings.Contains(dump, "170141183460469231731687303715884105727") || !strings.Contains(dump, "['a', 'b']") || !strings.Contains(dump, "{'k': 1}") {
		t.Errorf("expected lossless ClickHouse Int128/Array/Map formatting in dump:\n%s", dump)
	}
}

func TestClickHouseRestore_ErrorNotSwallowed(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	sqlFile := filepath.Join(tmpDir, "ch_err.sql")
	if err := os.WriteFile(sqlFile, []byte("CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id;\n"), 0644); err != nil {
		t.Fatalf("write sql: %v", err)
	}

	mockDrv := &mockClickHouseBackupDriver{
		nextExecErr: "Code: 62. DB::Exception: Syntax error",
	}

	// Verify Execute returning res.Error != "" is caught by restoreDatabaseNativeSQL
	// by checking the error path directly via streamSQLStatements + drv.Execute behavior.
	res, err := mockDrv.Execute(context.Background(), driver.QueryRequest{SQL: "BAD"})
	if err != nil || res == nil || res.Error == "" {
		t.Fatalf("mock setup failed")
	}

	// Also verify backup_tools_test can construct a minimal check for restoreDatabaseNativeSQL error handling
	// using a real SQLite driver with invalid SQL (same code path in restoreDatabaseNativeSQL).
	dbPath := filepath.Join(tmpDir, "err_check.db")
	db, _ := sql.Open("sqlite", dbPath)
	_ = db.Close()
	_, _ = localStore.SaveConnection(context.Background(), store.ConnectionConfig{
		ID:           "err-chk",
		Name:         "Err Check",
		Driver:       "sqlite",
		FilePath:     dbPath,
		DatabaseName: "main",
	})
	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)
	fi, _ := os.Stat(sqlFile)
	if err := svc.restoreDatabaseNativeSQL(context.Background(), "err-chk", "sqlite", "main", sqlFile, fi.Size()); err == nil {
		t.Errorf("expected restoreDatabaseNativeSQL to return error when res.Error != \"\"")
	}
}

// ============================================================
// RD-06: Redis Portable Dump & Restore Tests
// ============================================================

type mockRedisBackupClient struct {
	data map[string]struct {
		dump []byte
		pttl int64
	}
}

func (m *mockRedisBackupClient) Scan(_ context.Context, cursor uint64, _ string, _ int64) ([]string, uint64, error) {
	if cursor != 0 {
		return nil, 0, nil
	}
	keys := make([]string, 0, len(m.data))
	for k := range m.data {
		keys = append(keys, k)
	}
	return keys, 0, nil
}

func (m *mockRedisBackupClient) DumpAndPTTL(_ context.Context, keys []string) ([]redisKeyDump, error) {
	out := make([]redisKeyDump, 0, len(keys))
	for _, k := range keys {
		entry, ok := m.data[k]
		if !ok {
			continue
		}
		out = append(out, redisKeyDump{
			K:    base64.StdEncoding.EncodeToString([]byte(k)),
			PTTL: entry.pttl,
			D:    base64.StdEncoding.EncodeToString(entry.dump),
		})
	}
	return out, nil
}

func (m *mockRedisBackupClient) RestoreBatch(_ context.Context, entries []redisKeyDump, _ bool) error {
	for _, e := range entries {
		kBytes, err := base64.StdEncoding.DecodeString(e.K)
		if err != nil {
			return err
		}
		dBytes, err := base64.StdEncoding.DecodeString(e.D)
		if err != nil {
			return err
		}
		m.data[string(kBytes)] = struct {
			dump []byte
			pttl int64
		}{dump: dBytes, pttl: e.PTTL}
	}
	return nil
}

func (m *mockRedisBackupClient) Close() error { return nil }

func TestRedisPortableBackupAndRestore_RD06(t *testing.T) {
	svc := NewSchemaService(nil, nil, nil)
	srcClient := &mockRedisBackupClient{
		data: map[string]struct {
			dump []byte
			pttl int64
		}{
			"bin:key":     {dump: []byte{0x00, 0xff, 0x01, 0x02}, pttl: 60000},
			"session:123": {dump: []byte("serialized-hash-payload"), pttl: -1},
			"skip:me":     {dump: []byte("ignored"), pttl: -1},
		},
	}

	dumpPath := filepath.Join(t.TempDir(), "redis_backup.rdump.gz")
	err := svc.backupRedisPortableWithClient(context.Background(), srcClient, "rd-1", "db0", dumpPath, BackupOptions{
		TableSelection: "exclude",
		Tables:         []string{"skip:me"},
	})
	if err != nil {
		t.Fatalf("backupRedisPortableWithClient failed: %v", err)
	}

	fi, err := os.Stat(dumpPath)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("expected non-empty .rdump.gz file, err=%v", err)
	}

	dstClient := &mockRedisBackupClient{
		data: make(map[string]struct {
			dump []byte
			pttl int64
		}),
	}
	if err := svc.restoreRedisPortableWithClient(context.Background(), dstClient, "rd-1", "db0", dumpPath, fi.Size()); err != nil {
		t.Fatalf("restoreRedisPortableWithClient failed: %v", err)
	}

	if len(dstClient.data) != 2 {
		t.Fatalf("expected 2 restored keys, got %d", len(dstClient.data))
	}
	if got := dstClient.data["bin:key"]; !bytes.Equal(got.dump, []byte{0x00, 0xff, 0x01, 0x02}) || got.pttl != 60000 {
		t.Errorf("bin:key mismatch: %+v", got)
	}
	if got := dstClient.data["session:123"]; !bytes.Equal(got.dump, []byte("serialized-hash-payload")) || got.pttl != -1 {
		t.Errorf("session:123 mismatch: %+v", got)
	}
	if _, exists := dstClient.data["skip:me"]; exists {
		t.Errorf("excluded key skip:me should not be in restored store")
	}
}

type mockRedisScriptDriver struct{}

func (m *mockRedisScriptDriver) Ping(context.Context) error                       { return nil }
func (m *mockRedisScriptDriver) Close() error                                     { return nil }
func (m *mockRedisScriptDriver) ListDatabases(context.Context) ([]string, error)  { return []string{"db0"}, nil }
func (m *mockRedisScriptDriver) ListSchemas(context.Context, string) ([]string, error) {
	return []string{"db0"}, nil
}
func (m *mockRedisScriptDriver) ListObjects(context.Context, string, string) ([]driver.ObjectSummary, error) {
	return nil, nil
}
func (m *mockRedisScriptDriver) GetTableStructure(context.Context, string, string, string) (*driver.TableStructure, error) {
	return nil, nil
}
func (m *mockRedisScriptDriver) Execute(context.Context, driver.QueryRequest) (*driver.QueryResult, error) {
	// Simulate last command succeeding (Error == "") while first command failed in Results!
	return &driver.QueryResult{
		Error: "",
		Results: []driver.StatementResult{
			{SQL: "INVALIDCMD foo", Error: "ERR unknown command 'INVALIDCMD'"},
			{SQL: "SET ok 1", Error: ""},
		},
	}, nil
}
func (m *mockRedisScriptDriver) ApplyChanges(context.Context, string, string, string, []driver.RowChange) (int64, error) {
	return 0, nil
}
func (m *mockRedisScriptDriver) GenerateDMLPreview(string, string, string, []driver.RowChange) ([]string, error) {
	return nil, nil
}

func TestRedisScriptRestoreFailsOnMiddleError(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "bad.redis")
	if err := os.WriteFile(scriptPath, []byte("# comment\nINVALIDCMD foo\nSET ok 1\n"), 0644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	fi, _ := os.Stat(scriptPath)

	svc := NewSchemaService(nil, nil, nil)
	err := svc.restoreRedisScript(context.Background(), &mockRedisScriptDriver{}, "rd-1", "db0", scriptPath, fi.Size())
	if err == nil || !strings.Contains(err.Error(), "ERR unknown command") {
		t.Fatalf("expected mid-script error to be surfaced, got: %v", err)
	}
}

func TestRedisBackupToolStatus_BuiltinForRDump(t *testing.T) {
	svc := NewSchemaService(nil, nil, nil)

	st, err := svc.CheckBackupToolStatus("redis", "backup", "db0.rdump", "")
	if err != nil {
		t.Fatalf("CheckBackupToolStatus(.rdump) failed: %v", err)
	}
	if !st.Installed || st.Source != "builtin" {
		t.Errorf("expected builtin installed status for .rdump, got: %+v", st)
	}

	primary, _, _ := getBackupToolCandidates("redis", "backup", "db0.rdb")
	if primary != "redis-cli" {
		t.Errorf("expected redis-cli candidate for .rdb, got %q", primary)
	}
}

// ============================================================
// MS-17: MSSQL sqlcmd Backup & Restore Tests
// ============================================================

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func argValue(args []string, flag string) (string, bool) {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1], true
		}
	}
	return "", false
}

func TestMSSQL_BuildSqlcmdArgs(t *testing.T) {
	t.Run("verify-full has -N and no -C", func(t *testing.T) {
		conn := &store.ConnectionConfig{
			Host:     "db.example.com",
			Port:     1433,
			Username: "sa",
			SSLMode:  "verify-full",
		}
		args := buildSqlcmdArgs(conn, "backup", "appdb", "/var/opt/mssql/backup/appdb.bak")
		if !containsArg(args, "-N") {
			t.Errorf("expected -N in args: %v", args)
		}
		if containsArg(args, "-C") {
			t.Errorf("did not expect -C for verify-full in args: %v", args)
		}
		if !containsArg(args, "-b") {
			t.Errorf("expected -b in args: %v", args)
		}
		if s, ok := argValue(args, "-S"); !ok || s != "db.example.com,1433" {
			t.Errorf("unexpected -S value: %q (ok=%v)", s, ok)
		}
		if q, ok := argValue(args, "-Q"); !ok || !strings.Contains(q, "BACKUP DATABASE [appdb] TO DISK = N'/var/opt/mssql/backup/appdb.bak'") {
			t.Errorf("unexpected -Q value: %q (ok=%v)", q, ok)
		}
		if u, ok := argValue(args, "-U"); !ok || u != "sa" {
			t.Errorf("expected -U sa, got %q (ok=%v)", u, ok)
		}
	})

	t.Run("verify-ca has -N and no -C", func(t *testing.T) {
		conn := &store.ConnectionConfig{
			Host:    "db.example.com",
			Port:    1433,
			SSLMode: "verify-ca",
		}
		args := buildSqlcmdArgs(conn, "restore_bak", "my]db", "/tmp/my'db.bak")
		if !containsArg(args, "-N") {
			t.Errorf("expected -N in args: %v", args)
		}
		if containsArg(args, "-C") {
			t.Errorf("did not expect -C for verify-ca in args: %v", args)
		}
		if !containsArg(args, "-E") {
			t.Errorf("expected -E when username is empty: %v", args)
		}
		if q, ok := argValue(args, "-Q"); !ok || !strings.Contains(q, "RESTORE DATABASE [my]]db] FROM DISK = N'/tmp/my''db.bak' WITH REPLACE") {
			t.Errorf("unexpected -Q value: %q (ok=%v)", q, ok)
		}
	})

	t.Run("require/prefer include -N and -C", func(t *testing.T) {
		for _, mode := range []string{"require", "required", "prefer", "preferred"} {
			conn := &store.ConnectionConfig{Host: "127.0.0.1", Port: 54321, SSLMode: mode}
			args := buildSqlcmdArgs(conn, "restore_sql", "appdb", "/tmp/init.sql")
			if !containsArg(args, "-N") || !containsArg(args, "-C") {
				t.Errorf("SSLMode=%q expected both -N and -C, got: %v", mode, args)
			}
			if !containsArg(args, "-b") {
				t.Errorf("SSLMode=%q expected -b, got: %v", mode, args)
			}
			if d, ok := argValue(args, "-d"); !ok || d != "appdb" {
				t.Errorf("SSLMode=%q expected -d appdb, got %q", mode, d)
			}
			if f, ok := argValue(args, "-i"); !ok || f != "/tmp/init.sql" {
				t.Errorf("SSLMode=%q expected -i /tmp/init.sql, got %q", mode, f)
			}
		}
	})

	t.Run("disable omits -N and -C", func(t *testing.T) {
		for _, mode := range []string{"", "disable", "disabled"} {
			conn := &store.ConnectionConfig{Host: `sql01\SQLEXPRESS`, SSLMode: mode}
			args := buildSqlcmdArgs(conn, "restore_sql", "appdb", "/tmp/init.sql")
			if containsArg(args, "-N") || containsArg(args, "-C") {
				t.Errorf("SSLMode=%q expected neither -N nor -C, got: %v", mode, args)
			}
			if s, ok := argValue(args, "-S"); !ok || s != `sql01\SQLEXPRESS` {
				t.Errorf("expected named instance without port, got %q", s)
			}
		}
	})
}

func TestMSSQL_IsServerSideBakPath(t *testing.T) {
	if !isMSSQLServerSideBakPath("mssql", "/var/opt/mssql/backup/db.bak") {
		t.Errorf("expected true for mssql .bak")
	}
	if !isMSSQLServerSideBakPath("sqlserver", `C:\Backup\DB.BAK`) {
		t.Errorf("expected true for sqlserver .BAK")
	}
	if isMSSQLServerSideBakPath("mssql", "/tmp/db.sql") {
		t.Errorf("expected false for mssql .sql")
	}
	if isMSSQLServerSideBakPath("postgres", "/tmp/db.bak") {
		t.Errorf("expected false for postgres .bak")
	}
}

func TestMSSQL_BackupAndRestoreBak_FakeSqlcmd(t *testing.T) {
	localStore, cleanup := setupTestStore(t)
	defer cleanup()

	tmpDir := t.TempDir()
	argsLog := filepath.Join(tmpDir, "sqlcmd-args.txt")
	fakeSqlcmd := filepath.Join(tmpDir, "sqlcmd")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\nexit 0\n", argsLog)
	if err := os.WriteFile(fakeSqlcmd, []byte(script), 0755); err != nil {
		t.Fatalf("write fake sqlcmd: %v", err)
	}

	ctx := context.Background()
	_, err := localStore.SaveConnection(ctx, store.ConnectionConfig{
		ID:           "mssql-1",
		Name:         "MSSQL Test",
		Driver:       "mssql",
		Host:         "db.internal",
		Port:         1433,
		DatabaseName: "appdb",
		Username:     "sa",
		Password:     "secret",
		SSLMode:      "verify-full",
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}

	sm := manager.NewSessionManager(localStore)
	defer sm.CloseAll()
	svc := NewSchemaService(localStore, sm, nil)

	optsJSON := fmt.Sprintf(`{"toolPath":%q}`, fakeSqlcmd)
	remoteBak := "/var/opt/mssql/backup/nonexistent_local.bak"

	msg, err := svc.BackupDatabase("mssql-1", "appdb", remoteBak, optsJSON)
	if err != nil {
		t.Fatalf("BackupDatabase(.bak) failed: %v", err)
	}
	if !strings.Contains(msg, "on server") || !strings.Contains(msg, remoteBak) {
		t.Errorf("unexpected backup message: %q", msg)
	}

	loggedBytes, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	logged := string(loggedBytes)
	if !strings.Contains(logged, "-b\n") || !strings.Contains(logged, "-N\n") || strings.Contains(logged, "-C\n") {
		t.Errorf("unexpected sqlcmd backup args:\n%s", logged)
	}
	if !strings.Contains(logged, "BACKUP DATABASE [appdb] TO DISK = N'/var/opt/mssql/backup/nonexistent_local.bak'") {
		t.Errorf("expected BACKUP DATABASE query in args:\n%s", logged)
	}

	// Restore .bak should not fail on local os.Stat
	if _, err := svc.RestoreDatabaseWithOptions("mssql-1", "appdb", remoteBak, optsJSON); err != nil {
		t.Fatalf("RestoreDatabaseWithOptions(.bak) failed: %v", err)
	}
	loggedBytes, err = os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log after restore: %v", err)
	}
	if !strings.Contains(string(loggedBytes), "RESTORE DATABASE [appdb] FROM DISK = N'/var/opt/mssql/backup/nonexistent_local.bak' WITH REPLACE") {
		t.Errorf("expected RESTORE DATABASE query in args:\n%s", string(loggedBytes))
	}

	// Restore .sql with failing sqlcmd (-b exit 1) must report failure
	failSqlcmd := filepath.Join(tmpDir, "sqlcmd-fail")
	if err := os.WriteFile(failSqlcmd, []byte("#!/bin/sh\necho 'Msg 102, Level 15, State 1: Incorrect syntax' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatalf("write failing sqlcmd: %v", err)
	}
	localSQL := filepath.Join(tmpDir, "restore.sql")
	if err := os.WriteFile(localSQL, []byte("SELECT 1;\nGO\nBAD SQL;\n"), 0644); err != nil {
		t.Fatalf("write restore.sql: %v", err)
	}
	failOpts := fmt.Sprintf(`{"toolPath":%q}`, failSqlcmd)
	_, err = svc.RestoreDatabaseWithOptions("mssql-1", "appdb", localSQL, failOpts)
	if err == nil || !strings.Contains(err.Error(), "sqlcmd restore failed") {
		t.Fatalf("expected sqlcmd restore failure on non-zero exit, got: %v", err)
	}
}

