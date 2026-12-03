package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dhub/internal/driver"
)

func newTestDriver(t *testing.T) *SQLiteDriver {
	t.Helper()
	drv, err := NewSQLiteDriver(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	return drv
}

func TestGetTableStructureIndexesAndForeignKeys(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	_, err := drv.Execute(ctx, driver.QueryRequest{SQL: `
		CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL, org TEXT);
		CREATE TABLE posts (
			id INTEGER PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			title TEXT
		);
		CREATE UNIQUE INDEX idx_users_email ON users(email);
		CREATE INDEX idx_users_org_email ON users(org, email);
	`})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	users, err := drv.GetTableStructure(ctx, "main", "main", "users")
	if err != nil {
		t.Fatalf("users structure: %v", err)
	}

	idx := map[string]driver.IndexMeta{}
	for _, i := range users.Indexes {
		idx[i.Name] = i
	}
	if u, ok := idx["idx_users_email"]; !ok || !u.IsUnique || len(u.Columns) != 1 || u.Columns[0] != "email" {
		t.Fatalf("unexpected unique index: %+v (found=%v)", u, ok)
	}
	if c, ok := idx["idx_users_org_email"]; !ok || c.IsUnique || len(c.Columns) != 2 || c.Columns[0] != "org" || c.Columns[1] != "email" {
		t.Fatalf("unexpected composite index: %+v (found=%v)", c, ok)
	}
	if !users.Columns[0].IsAutoIncr {
		t.Fatalf("expected users.id to be auto-increment")
	}

	posts, err := drv.GetTableStructure(ctx, "main", "main", "posts")
	if err != nil {
		t.Fatalf("posts structure: %v", err)
	}
	if posts.Columns[0].IsAutoIncr {
		t.Fatalf("expected posts.id (INTEGER PRIMARY KEY without AUTOINCREMENT) not to be auto-increment")
	}
	if len(posts.ForeignKeys) != 1 || posts.ForeignKeys[0].RefTable != "users" || posts.ForeignKeys[0].OnDelete != "CASCADE" {
		t.Fatalf("unexpected foreign keys: %+v", posts.ForeignKeys)
	}
}

func TestGetTableStructureQuotedTableName(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: `CREATE TABLE "it's" (id INTEGER PRIMARY KEY, v TEXT);`}); err != nil {
		t.Fatalf("setup: %v", err)
	}
	st, err := drv.GetTableStructure(ctx, "main", "main", "it's")
	if err != nil {
		t.Fatalf("structure: %v", err)
	}
	if len(st.Columns) != 2 {
		t.Fatalf("expected 2 columns, got %d", len(st.Columns))
	}
}

func TestDeepPagingReturnsCorrectPage(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	var sb strings.Builder
	sb.WriteString("CREATE TABLE n (v INTEGER);\nINSERT INTO n VALUES ")
	for i := 1; i <= 250; i++ {
		if i > 1 {
			sb.WriteString(",")
		}
		sb.WriteString(fmt.Sprintf("(%d)", i))
	}
	sb.WriteString(";")
	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: sb.String()}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	res, err := drv.Execute(ctx, driver.QueryRequest{SQL: "SELECT v FROM n ORDER BY v", Limit: 100, Offset: 200})
	if err != nil {
		t.Fatalf("paged query: %v", err)
	}
	if len(res.Rows) != 50 {
		t.Fatalf("expected 50 rows on last page, got %d", len(res.Rows))
	}
	if first, _ := res.Rows[0][0].(int64); first != 201 {
		t.Fatalf("first row of page = %v, want 201", res.Rows[0][0])
	}
	if res.HasMore {
		t.Fatalf("last page must not report HasMore")
	}

	mid, err := drv.Execute(ctx, driver.QueryRequest{SQL: "SELECT v FROM n ORDER BY v", Limit: 100, Offset: 100})
	if err != nil {
		t.Fatalf("mid page: %v", err)
	}
	if len(mid.Rows) != 100 || !mid.HasMore {
		t.Fatalf("mid page rows=%d hasMore=%v, want 100/true", len(mid.Rows), mid.HasMore)
	}
}

func TestSQLiteApplyChangesAndDMLPreview(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	_, err := drv.Execute(ctx, driver.QueryRequest{SQL: `
		CREATE TABLE products (id INTEGER PRIMARY KEY, name TEXT, price REAL);
		INSERT INTO products (id, name, price) VALUES (1, 'Book', 12.50), (2, 'Pen', 1.50);
	`})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	changes := []driver.RowChange{
		{
			Type: "insert",
			Changes: map[string]any{
				"id":    3,
				"name":  "Notebook",
				"price": 5.0,
			},
		},
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"id": 1,
			},
			Changes: map[string]any{
				"price": 15.0,
			},
		},
		{
			Type: "delete",
			PrimaryKey: map[string]any{
				"id": 2,
			},
		},
	}

	// 1. GenerateDMLPreview
	preview, err := drv.GenerateDMLPreview("main", "main", "products", changes)
	if err != nil {
		t.Fatalf("GenerateDMLPreview failed: %v", err)
	}
	if len(preview) != 3 {
		t.Fatalf("expected 3 statements in preview, got %d", len(preview))
	}

	// 2. ApplyChanges
	affected, err := drv.ApplyChanges(ctx, "main", "main", "products", changes)
	if err != nil {
		t.Fatalf("ApplyChanges failed: %v", err)
	}
	if affected != 3 {
		t.Errorf("expected 3 rows affected, got %d", affected)
	}

	// 3. Verify final table state
	res, err := drv.Execute(ctx, driver.QueryRequest{SQL: "SELECT id, name, price FROM products ORDER BY id;"})
	if err != nil {
		t.Fatalf("query products: %v", err)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("expected 2 remaining rows, got %d", len(res.Rows))
	}
	// Row 1: id=1, price=15.0
	if res.Rows[0][0].(int64) != 1 || res.Rows[0][2].(float64) != 15.0 {
		t.Errorf("unexpected updated row: %+v", res.Rows[0])
	}
	// Row 2: id=3, name=Notebook
	if res.Rows[1][0].(int64) != 3 || res.Rows[1][1].(string) != "Notebook" {
		t.Errorf("unexpected inserted row: %+v", res.Rows[1])
	}
}

func TestSQLite_ServerInfo_ViewDDL_GeneratedColumns_StreamQuery(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	info, err := drv.ServerInfo(ctx)
	if err != nil {
		t.Fatalf("ServerInfo failed: %v", err)
	}
	if info.Flavor != "sqlite" || info.Major < 3 || info.Version == "" {
		t.Fatalf("unexpected ServerInfo: %+v", info)
	}

	_, err = drv.Execute(ctx, driver.QueryRequest{
		SQL: `CREATE TABLE items (
			id INTEGER PRIMARY KEY,
			price INTEGER NOT NULL,
			qty INTEGER NOT NULL,
			total INTEGER GENERATED ALWAYS AS (price * qty) STORED
		);
		INSERT INTO items (id, price, qty) VALUES (1, 10, 3), (2, 20, 2);
		CREATE VIEW item_totals AS SELECT id, total FROM items;`,
	})
	if err != nil {
		t.Fatalf("setup schema failed: %v", err)
	}

	tblStruct, err := drv.GetTableStructure(ctx, "main", "main", "items")
	if err != nil {
		t.Fatalf("GetTableStructure(items) failed: %v", err)
	}
	var foundGenerated bool
	for _, c := range tblStruct.Columns {
		if c.Name == "total" {
			foundGenerated = true
			if c.ColumnKind != "STORED" || c.DefaultKind != "GENERATED_STORED" {
				t.Errorf("expected generated STORED column, got ColumnKind=%q DefaultKind=%q", c.ColumnKind, c.DefaultKind)
			}
		}
	}
	if !foundGenerated {
		t.Fatalf("expected generated column 'total' in table_xinfo output")
	}

	viewStruct, err := drv.GetTableStructure(ctx, "main", "main", "item_totals")
	if err != nil {
		t.Fatalf("GetTableStructure(item_totals) failed: %v", err)
	}
	if !strings.Contains(strings.ToUpper(viewStruct.DDL), "CREATE VIEW") {
		t.Errorf("expected CREATE VIEW DDL, got %q", viewStruct.DDL)
	}

	var streamedRows int
	err = drv.StreamQuery(ctx, driver.QueryRequest{SQL: "SELECT id, total FROM item_totals ORDER BY id;"}, func(cols []driver.ColumnMeta, row []any) error {
		streamedRows++
		return nil
	})
	if err != nil {
		t.Fatalf("StreamQuery failed: %v", err)
	}
	if streamedRows != 2 {
		t.Errorf("expected 2 streamed rows, got %d", streamedRows)
	}
}

func TestSQLite_CheckConstraints_And_TabSessionManager(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	_, err := drv.Execute(ctx, driver.QueryRequest{
		SQL: `CREATE TABLE orders_chk (
			id INTEGER PRIMARY KEY,
			qty INTEGER NOT NULL CONSTRAINT chk_positive_qty CHECK (qty > 0),
			status TEXT CHECK (status IN ('open', 'closed'))
		);`,
	})
	if err != nil {
		t.Fatalf("create table failed: %v", err)
	}

	st, err := drv.GetTableStructure(ctx, "main", "main", "orders_chk")
	if err != nil {
		t.Fatalf("GetTableStructure failed: %v", err)
	}
	if len(st.CheckConstraints) != 2 {
		t.Fatalf("expected 2 check constraints, got %d: %+v", len(st.CheckConstraints), st.CheckConstraints)
	}
	if st.CheckConstraints[0].Name != "chk_positive_qty" || st.CheckConstraints[0].Clause != "qty > 0" {
		t.Errorf("unexpected first check constraint: %+v", st.CheckConstraints[0])
	}

	mgr := driver.NewTabSessionManager(func(string) (*sql.DB, error) {
		return drv.db, nil
	})
	defer mgr.CloseAll()

	conn1, release1, reset1, err := mgr.Acquire(ctx, "tab-1", "main")
	if err != nil {
		t.Fatalf("Acquire 1 failed: %v", err)
	}
	if reset1 {
		t.Errorf("expected reset1=false on first acquire")
	}
	if _, err := conn1.ExecContext(ctx, `CREATE TEMP TABLE tmp_tab_session (x INT); INSERT INTO tmp_tab_session VALUES (42);`); err != nil {
		release1()
		t.Fatalf("temp table create failed: %v", err)
	}
	release1()

	// Second acquire on the same tab must see the temp table on the same pinned connection.
	conn2, release2, reset2, err := mgr.Acquire(ctx, "tab-1", "main")
	if err != nil {
		t.Fatalf("Acquire 2 failed: %v", err)
	}
	if reset2 {
		t.Errorf("expected reset2=false on healthy pinned conn")
	}
	var got int
	if err := conn2.QueryRowContext(ctx, `SELECT x FROM tmp_tab_session`).Scan(&got); err != nil {
		release2()
		t.Fatalf("expected temp table to persist across tab session acquires: %v", err)
	}
	release2()
	if got != 42 {
		t.Errorf("expected 42 from temp table, got %d", got)
	}

	mgr.CloseSession("tab-1")
}

func TestBuildFileURI(t *testing.T) {
	params := url.Values{}
	params.Set("mode", "ro")
	uri, err := buildFileURI("/tmp/a b#.db", params)
	if err != nil {
		t.Fatalf("buildFileURI failed: %v", err)
	}
	if !strings.HasPrefix(uri, "file:///") || !strings.Contains(uri, "a%20b%23.db") || !strings.Contains(uri, "mode=ro") {
		t.Fatalf("unexpected URI: %s", uri)
	}
	existing, err := buildFileURI("file:x.db?cache=shared", params)
	if err != nil {
		t.Fatalf("buildFileURI existing failed: %v", err)
	}
	if existing != "file:x.db?cache=shared&mode=ro" {
		t.Fatalf("unexpected existing URI: %s", existing)
	}
}

func TestReadOnlyRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ro_test.db")
	rw, err := NewSQLiteDriverWithOptions(dbPath, false)
	if err != nil {
		t.Fatalf("open rw: %v", err)
	}
	ctx := context.Background()
	if _, err := rw.Execute(ctx, driver.QueryRequest{SQL: "CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES(1, 'a');"}); err != nil {
		t.Fatalf("seed rw: %v", err)
	}
	_ = rw.Close()

	ro, err := NewSQLiteDriverWithOptions(dbPath, true)
	if err != nil {
		t.Fatalf("open ro: %v", err)
	}
	defer ro.Close()

	// Reads & metadata must succeed.
	if res, err := ro.Execute(ctx, driver.QueryRequest{SQL: "SELECT * FROM t"}); err != nil || res.Error != "" || len(res.Rows) != 1 {
		t.Fatalf("expected read to succeed, got res=%+v err=%v", res, err)
	}
	if _, err := ro.GetTableStructure(ctx, "main", "main", "t"); err != nil {
		t.Fatalf("GetTableStructure on ro failed: %v", err)
	}

	// Writes & state-mutating PRAGMAs must be rejected by authorizer / mode=ro.
	nPath := filepath.Join(dir, "n.db")
	vPath := filepath.Join(dir, "v.db")
	for _, stmt := range []string{
		"PRAGMA query_only(OFF)",
		"PRAGMA user_version(5)",
		"PRAGMA journal_mode(DELETE)",
		"INSERT INTO t VALUES(2, 'b')",
		fmt.Sprintf("ATTACH '%s' AS n", nPath),
		fmt.Sprintf("VACUUM INTO '%s'", vPath),
	} {
		res, err := ro.Execute(ctx, driver.QueryRequest{SQL: stmt})
		if err == nil && (res == nil || res.Error == "") {
			t.Fatalf("expected %q to fail on read-only SQLite connection, but it succeeded", stmt)
		}
	}
	if _, err := os.Stat(nPath); err == nil {
		t.Fatalf("unexpected attached db file created: %s", nPath)
	}
	if _, err := os.Stat(vPath); err == nil {
		t.Fatalf("unexpected vacuum db file created: %s", vPath)
	}
}

func TestSQLiteBlobRoundTrip(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()
	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: `CREATE TABLE blobs (id INTEGER PRIMARY KEY, data BLOB)`}); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := drv.ApplyChanges(ctx, "main", "main", "blobs", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"id": 1, "data": "0xdeadbeef"}},
	}); err != nil {
		t.Fatalf("insert blob: %v", err)
	}
	res, err := drv.Execute(ctx, driver.QueryRequest{SQL: `SELECT typeof(data), data FROM blobs WHERE id = 1`})
	if err != nil || res.Error != "" || len(res.Rows) != 1 {
		t.Fatalf("select blob failed: res=%+v err=%v", res, err)
	}
	if res.Rows[0][0] != "blob" {
		t.Fatalf("expected typeof(data)='blob', got %#v", res.Rows[0][0])
	}
	if res.Rows[0][1] != "0xdeadbeef" {
		t.Fatalf("expected data='0xdeadbeef', got %#v", res.Rows[0][1])
	}
}

func TestNewSQLiteDriverWithOptions_NoMkdirAndReadOnlyMissingFile(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "subdir")
	dbPath := filepath.Join(missingDir, "test.db")

	drv, err := NewSQLiteDriverWithOptions(dbPath, false)
	if err == nil {
		// Opening may defer until Ping; verify directory was NOT created either way.
		_ = drv.Close()
	}
	if _, statErr := os.Stat(missingDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected non-existent parent directory %q not to be created automatically", missingDir)
	}

	_, err = NewSQLiteDriverWithOptions(dbPath, true)
	if err == nil || !strings.Contains(err.Error(), "sqlite database file does not exist:") {
		t.Fatalf("expected missing file error for read-only open, got %v", err)
	}

	memRO, err := NewSQLiteDriverWithOptions(":memory:", true)
	if err != nil {
		t.Fatalf("expected :memory: read-only open to succeed, got %v", err)
	}
	_ = memRO.Close()
}

func TestGetTableStructure_AutoIncrementAndGeneratedColumns(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	_, err := drv.Execute(ctx, driver.QueryRequest{SQL: `
		CREATE TABLE plain_pk (
			id INTEGER PRIMARY KEY,
			note TEXT DEFAULT 'AUTOINCREMENT',
			vcol TEXT GENERATED ALWAYS AS (note || '_v') VIRTUAL,
			scol TEXT GENERATED ALWAYS AS (note || '_s') STORED
		);
		CREATE TABLE auto_pk (
			"id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
			name TEXT
		);
	`})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	plain, err := drv.GetTableStructure(ctx, "main", "main", "plain_pk")
	if err != nil {
		t.Fatalf("plain_pk structure: %v", err)
	}
	if plain.Columns[0].IsAutoIncr {
		t.Fatalf("plain INTEGER PRIMARY KEY should not be marked IsAutoIncr even when another column defaults to 'AUTOINCREMENT'")
	}
	if plain.Columns[2].ColumnKind != "VIRTUAL" || plain.Columns[3].ColumnKind != "STORED" {
		t.Fatalf("unexpected generated column kinds: vcol=%q scol=%q", plain.Columns[2].ColumnKind, plain.Columns[3].ColumnKind)
	}

	auto, err := drv.GetTableStructure(ctx, "main", "main", "auto_pk")
	if err != nil {
		t.Fatalf("auto_pk structure: %v", err)
	}
	if !auto.Columns[0].IsAutoIncr {
		t.Fatalf("expected quoted INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT to be marked IsAutoIncr")
	}
}

func TestMetadataDuringOpenTx(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: `CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT);`}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	tx, err := drv.BeginTx(ctx, "main")
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	metaCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	objs, err := drv.ListObjects(metaCtx, "main", "main")
	if err != nil {
		t.Fatalf("ListObjects during open tx: %v", err)
	}
	if len(objs) != 1 || objs[0].Name != "items" {
		t.Fatalf("unexpected objects: %+v", objs)
	}

	st, err := drv.GetTableStructure(metaCtx, "main", "main", "items")
	if err != nil {
		t.Fatalf("GetTableStructure during open tx: %v", err)
	}
	if len(st.Columns) != 2 {
		t.Fatalf("expected 2 columns, got %d", len(st.Columns))
	}

	if dbs, err := drv.ListDatabases(metaCtx); err != nil || len(dbs) == 0 {
		t.Fatalf("ListDatabases during open tx: dbs=%v err=%v", dbs, err)
	}
	if info, err := drv.ServerInfo(metaCtx); err != nil || info == nil || info.Flavor != "sqlite" {
		t.Fatalf("ServerInfo during open tx: info=%+v err=%v", info, err)
	}
}

func TestMetadataSeesCommittedOnly(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: `CREATE TABLE base (id INTEGER PRIMARY KEY);`}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	tx, err := drv.BeginTx(ctx, "main")
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE z (a INTEGER);`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("tx create table: %v", err)
	}

	hasObject := func(objs []driver.ObjectSummary, name string) bool {
		for _, o := range objs {
			if o.Name == name {
				return true
			}
		}
		return false
	}

	beforeCommit, err := drv.ListObjects(ctx, "main", "main")
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("ListObjects before commit: %v", err)
	}
	if hasObject(beforeCommit, "z") {
		_ = tx.Rollback()
		t.Fatalf("metadata pool should not see uncommitted table z: %+v", beforeCommit)
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	afterCommit, err := drv.ListObjects(ctx, "main", "main")
	if err != nil {
		t.Fatalf("ListObjects after commit: %v", err)
	}
	if !hasObject(afterCommit, "z") {
		t.Fatalf("metadata pool should see committed table z: %+v", afterCommit)
	}
}

func TestNonMainMetadataBusyDuringOpenTx(t *testing.T) {
	drv := newTestDriver(t)
	ctx := context.Background()

	if _, err := drv.Execute(ctx, driver.QueryRequest{SQL: `CREATE TABLE base (id INTEGER PRIMARY KEY);`}); err != nil {
		t.Fatalf("setup: %v", err)
	}

	tx, err := drv.BeginTx(ctx, "main")
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = drv.ListObjects(ctx, "temp", "temp")
	if err == nil || !strings.Contains(err.Error(), "connection busy: a transaction is open in another tab") {
		t.Fatalf("expected busy error for non-main schema during open tx, got: %v", err)
	}
}
