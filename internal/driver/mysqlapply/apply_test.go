package mysqlapply

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	drv "dhub/internal/driver"
)

// fakeDB is a tiny database/sql driver that records statements and replies from a script.
type fakeDB struct {
	mu       sync.Mutex
	log      []string
	args     [][]driver.Value
	affected map[string]int64 // statement prefix -> rows affected
	types    map[string]string
	commit   int
	rollback int
}

type fakeConnector struct{ db *fakeDB }

func (c *fakeConnector) Connect(context.Context) (driver.Conn, error) { return &fakeConn{c.db}, nil }
func (c *fakeConnector) Driver() driver.Driver                        { return nil }

type fakeConn struct{ db *fakeDB }

func (c *fakeConn) Prepare(q string) (driver.Stmt, error) { return &fakeStmt{c.db, q}, nil }
func (c *fakeConn) Close() error                          { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)             { return &fakeTx{c.db}, nil }

type fakeTx struct{ db *fakeDB }

func (t *fakeTx) Commit() error   { t.db.mu.Lock(); t.db.commit++; t.db.mu.Unlock(); return nil }
func (t *fakeTx) Rollback() error { t.db.mu.Lock(); t.db.rollback++; t.db.mu.Unlock(); return nil }

type fakeStmt struct {
	db *fakeDB
	q  string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.log = append(s.db.log, s.q)
	s.db.args = append(s.db.args, args)
	for prefix, n := range s.db.affected {
		if strings.HasPrefix(s.q, prefix) {
			return driver.RowsAffected(n), nil
		}
	}
	return driver.RowsAffected(1), nil
}
func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	if strings.Contains(s.q, "information_schema.columns") {
		return &fakeRows{cols: []string{"column_name", "data_type"}, db: s.db}, nil
	}
	return &fakeRows{cols: []string{"x"}}, nil
}

type fakeRows struct {
	cols []string
	db   *fakeDB
	i    int
	keys []string
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.db == nil {
		return io.EOF
	}
	if r.keys == nil {
		for k := range r.db.types {
			r.keys = append(r.keys, k)
		}
	}
	if r.i >= len(r.keys) {
		return io.EOF
	}
	dest[0], dest[1] = r.keys[r.i], r.db.types[r.keys[r.i]]
	r.i++
	return nil
}

func newDB(t *testing.T, f *fakeDB) *sql.DB {
	t.Helper()
	db := sql.OpenDB(&fakeConnector{f})
	t.Cleanup(func() { db.Close() })
	return db
}

func quote(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func TestApply_RefusesEmptyKey(t *testing.T) {
	for _, typ := range []string{"update", "delete"} {
		f := &fakeDB{}
		_, err := Apply(context.Background(), newDB(t, f), quote, "db", "t",
			[]drv.RowChange{{Type: typ, PrimaryKey: map[string]any{}, Changes: map[string]any{"a": 1}}})
		if !errors.Is(err, ErrNoRowKey) {
			t.Fatalf("%s: err = %v, want ErrNoRowKey", typ, err)
		}
		for _, q := range f.log {
			if strings.HasPrefix(q, "UPDATE") || strings.HasPrefix(q, "DELETE") {
				t.Fatalf("%s: statement was sent without a key: %s", typ, q)
			}
		}
		if f.commit != 0 {
			t.Fatalf("%s: transaction was committed", typ)
		}
	}
}

func TestApply_RollsBackWhenRowIsGone(t *testing.T) {
	f := &fakeDB{affected: map[string]int64{"UPDATE": 0}}
	_, err := Apply(context.Background(), newDB(t, f), quote, "db", "t", []drv.RowChange{
		{Type: "insert", Changes: map[string]any{"a": 1}},
		{Type: "update", PrimaryKey: map[string]any{"id": 1}, Changes: map[string]any{"a": 2}},
	})
	if !errors.Is(err, ErrRowChanged) {
		t.Fatalf("err = %v, want ErrRowChanged", err)
	}
	if f.commit != 0 || f.rollback == 0 {
		t.Fatalf("commit=%d rollback=%d, want the batch rolled back", f.commit, f.rollback)
	}
}

func TestApply_RejectsAmbiguousKey(t *testing.T) {
	f := &fakeDB{affected: map[string]int64{"DELETE": 2}}
	_, err := Apply(context.Background(), newDB(t, f), quote, "db", "t",
		[]drv.RowChange{{Type: "delete", PrimaryKey: map[string]any{"id": 1}}})
	if err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("err = %v, want a not-unique error", err)
	}
}

func TestApply_NoUseStatementAndNullKey(t *testing.T) {
	f := &fakeDB{}
	n, err := Apply(context.Background(), newDB(t, f), quote, "my`db", "t", []drv.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"a": nil, "b": "null"}, Changes: map[string]any{"c": "x"}},
	})
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for _, q := range f.log {
		if strings.HasPrefix(strings.ToUpper(q), "USE ") {
			t.Fatalf("unexpected USE statement: %s", q)
		}
	}
	want := "UPDATE `my``db`.`t` SET `c` = ? WHERE `a` IS NULL AND `b` = ?"
	if f.log[len(f.log)-1] != want {
		t.Fatalf("statement = %q, want %q", f.log[len(f.log)-1], want)
	}
	args := f.args[len(f.args)-1]
	if len(args) != 2 || args[1] != "null" {
		t.Fatalf("args = %v, text 'null' must stay a string", args)
	}
	if f.commit != 1 {
		t.Fatalf("commit = %d", f.commit)
	}
}

func TestApply_ConvertsBinaryKeyByColumnType(t *testing.T) {
	f := &fakeDB{types: map[string]string{"id": "binary", "name": "varchar"}}
	_, err := Apply(context.Background(), newDB(t, f), quote, "db", "t", []drv.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"id": "0x0a0b"}, Changes: map[string]any{"name": "0x0a0b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	args := f.args[len(f.args)-1]
	if fmt.Sprintf("%v", args[0]) != "0x0a0b" {
		t.Errorf("varchar value was reinterpreted: %v", args[0])
	}
	if b, ok := args[1].([]byte); !ok || len(b) != 2 || b[0] != 0x0a || b[1] != 0x0b {
		t.Errorf("binary key = %#v, want bytes 0a0b", args[1])
	}
}

func TestPreviewWhere(t *testing.T) {
	lit := func(v any) string { return fmt.Sprintf("'%v'", v) }
	got, err := PreviewWhere(quote, lit, map[string]any{"b": 2, "a": nil})
	if err != nil || got != "`a` IS NULL AND `b` = '2'" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := PreviewWhere(quote, lit, nil); !errors.Is(err, ErrNoRowKey) {
		t.Fatalf("err = %v", err)
	}
}

func TestApply_CaseInsensitiveLookup_BitLiteral_And_JSON(t *testing.T) {
	f := &fakeDB{types: map[string]string{"ID": "binary", "Flag": "bit", "Meta": "json"}}
	_, err := Apply(context.Background(), newDB(t, f), quote, "db", "t", []drv.RowChange{
		{
			Type:       "update",
			PrimaryKey: map[string]any{"id": "0x0a0b"},
			Changes:    map[string]any{"flag": "b'1010'", "meta": map[string]any{"k": "v"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	args := f.args[len(f.args)-1]
	if len(args) != 3 {
		t.Fatalf("expected 3 args, got %d: %#v", len(args), args)
	}
	if args[0] != int64(10) {
		t.Errorf("expected BIT b'1010' -> int64(10), got %T(%#v)", args[0], args[0])
	}
	if args[1] != `{"k":"v"}` {
		t.Errorf("expected marshaled JSON string, got %#v", args[1])
	}
	if b, ok := args[2].([]byte); !ok || len(b) != 2 || b[0] != 0x0a || b[1] != 0x0b {
		t.Errorf("expected binary key 0a0b, got %#v", args[2])
	}
}

func TestFormatSQLVal_JSONComposite(t *testing.T) {
	if got := FormatSQLVal(map[string]any{"a": 1}); got != `'{"a":1}'` {
		t.Errorf("FormatSQLVal(map) = %q, want %q", got, `'{"a":1}'`)
	}
	if got := FormatSQLVal([]any{"x", 2}); got != `'["x",2]'` {
		t.Errorf("FormatSQLVal(slice) = %q, want %q", got, `'["x",2]'`)
	}
}

func TestInsertBatchSize(t *testing.T) {
	cases := []struct {
		numCols int
		want    int
	}{
		{0, 1},
		{1, maxPlaceholdersPerBatch},
		{200, maxPlaceholdersPerBatch / 200},
		{maxPlaceholdersPerBatch, 1},
		{maxPlaceholdersPerBatch + 5000, 1},
	}
	for _, tc := range cases {
		if got := insertBatchSize(tc.numCols); got != tc.want {
			t.Errorf("insertBatchSize(%d) = %d, want %d", tc.numCols, got, tc.want)
		}
	}
}

func TestApply_BatchesInsertsWithPlaceholderCap(t *testing.T) {
	const numCols = 200
	const numRows = 500

	changes := make([]drv.RowChange, numRows)
	for r := 0; r < numRows; r++ {
		row := make(map[string]any, numCols)
		for c := 0; c < numCols; c++ {
			row[fmt.Sprintf("c%03d", c)] = r*numCols + c
		}
		changes[r] = drv.RowChange{Type: "insert", Changes: row}
	}

	f := &fakeDB{}
	if _, err := Apply(context.Background(), newDB(t, f), quote, "db", "wide_t", changes); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if f.commit != 1 {
		t.Fatalf("commit = %d, want 1", f.commit)
	}

	var insertBatches [][]driver.Value
	for i, q := range f.log {
		if strings.HasPrefix(q, "INSERT INTO") {
			insertBatches = append(insertBatches, f.args[i])
		}
	}

	wantBatches := 2 // 300 rows (60000 placeholders) + 200 rows (40000 placeholders)
	if len(insertBatches) != wantBatches {
		t.Fatalf("got %d INSERT batches, want %d", len(insertBatches), wantBatches)
	}

	totalArgs := 0
	for i, batchArgs := range insertBatches {
		if len(batchArgs) > maxPlaceholdersPerBatch {
			t.Errorf("batch %d has %d placeholders, exceeds cap %d", i, len(batchArgs), maxPlaceholdersPerBatch)
		}
		if len(batchArgs)%numCols != 0 {
			t.Errorf("batch %d arg count %d is not a multiple of %d", i, len(batchArgs), numCols)
		}
		totalArgs += len(batchArgs)
	}
	if totalArgs != numCols*numRows {
		t.Errorf("total bind args = %d, want %d", totalArgs, numCols*numRows)
	}
}

func TestApply_SplitsNonHomogeneousInsertBatches(t *testing.T) {
	f := &fakeDB{}
	changes := []drv.RowChange{
		{Type: "insert", Changes: map[string]any{"a": 1, "b": 2}},
		{Type: "insert", Changes: map[string]any{"a": 3, "b": 4}},
		{Type: "insert", Changes: map[string]any{"a": 5}},
		{Type: "insert", Changes: map[string]any{"a": 6, "b": 7}},
	}
	if _, err := Apply(context.Background(), newDB(t, f), quote, "db", "t", changes); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	var inserts []string
	for _, q := range f.log {
		if strings.HasPrefix(q, "INSERT INTO") {
			inserts = append(inserts, q)
		}
	}
	if len(inserts) != 3 {
		t.Fatalf("got %d INSERT statements, want 3: %v", len(inserts), inserts)
	}
	want0 := "INSERT INTO `db`.`t` (`a`, `b`) VALUES (?, ?), (?, ?)"
	if inserts[0] != want0 {
		t.Errorf("inserts[0] = %q, want %q", inserts[0], want0)
	}
}
