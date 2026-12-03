package mssql

import (
	"bytes"
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"dhub/internal/driver"
)

func TestQuoteIdent(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"users", "[users]"},
		{"user]name", "[user]]name]"},
		{"my table", "[my table]"},
	}

	for _, tt := range tests {
		got := quoteIdent(tt.input)
		if got != tt.expected {
			t.Errorf("quoteIdent(%q) = %q; want %q", tt.input, got, tt.expected)
		}
	}
}

func TestQualifiedName(t *testing.T) {
	tests := []struct {
		schema   string
		table    string
		expected string
	}{
		{"dbo", "users", "[dbo].[users]"},
		{"", "users", "[users]"},
		{"sales", "order items", "[sales].[order items]"},
	}

	for _, tt := range tests {
		got := qualifiedName(tt.schema, tt.table)
		if got != tt.expected {
			t.Errorf("qualifiedName(%q, %q) = %q; want %q", tt.schema, tt.table, got, tt.expected)
		}
	}
}

func TestGenerateMSSQLDDL(t *testing.T) {
	ts := &driver.TableStructure{
		Schema: "dbo",
		Name:   "users",
		Columns: []driver.ColumnMeta{
			{Name: "id", DataType: "int", IsAutoIncr: true, IsNullable: false},
			{Name: "username", DataType: "nvarchar(255)", IsNullable: false},
			{Name: "email", DataType: "nvarchar(255)", IsNullable: true, DefaultValue: "('test@example.com')"},
		},
		PrimaryKeys: []string{"id"},
		Indexes: []driver.IndexMeta{
			{Name: "IX_users_username", Columns: []string{"username"}, IsUnique: true},
		},
	}

	ddl := generateMSSQLDDL("dbo", "users", ts)

	if !strings.Contains(ddl, "CREATE TABLE [dbo].[users]") {
		t.Errorf("expected CREATE TABLE statement, got: %s", ddl)
	}
	if !strings.Contains(ddl, "[id] int IDENTITY(1,1) NOT NULL") {
		t.Errorf("expected identity primary key, got: %s", ddl)
	}
	if !strings.Contains(ddl, "CONSTRAINT [PK_users] PRIMARY KEY ([id])") {
		t.Errorf("expected primary key constraint, got: %s", ddl)
	}
	if !strings.Contains(ddl, "CREATE UNIQUE INDEX [IX_users_username] ON [dbo].[users] ([username])") {
		t.Errorf("expected unique index statement, got: %s", ddl)
	}
}

func TestGenerateDMLPreview(t *testing.T) {
	drv := &MSSQLDriver{}

	changes := []driver.RowChange{
		{
			Type: "insert",
			Changes: map[string]any{
				"name": "Alice",
				"age":  30,
			},
		},
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"id": 1,
			},
			Changes: map[string]any{
				"name": "Bob",
			},
		},
		{
			Type: "delete",
			PrimaryKey: map[string]any{
				"id": 2,
			},
		},
	}

	stmts, err := drv.GenerateDMLPreview("testdb", "dbo", "users", changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d", len(stmts))
	}

	if !strings.HasPrefix(stmts[0], "INSERT INTO [dbo].[users]") {
		t.Errorf("statement 0 mismatch: %s", stmts[0])
	}
	if !strings.Contains(stmts[0], "'Alice'") || !strings.Contains(stmts[0], "30") {
		t.Errorf("insert values mismatch: %s", stmts[0])
	}

	if !strings.HasPrefix(stmts[1], "UPDATE [dbo].[users] SET [name] = 'Bob' WHERE [id] = 1") {
		t.Errorf("statement 1 mismatch: %s", stmts[1])
	}

	if !strings.HasPrefix(stmts[2], "DELETE FROM [dbo].[users] WHERE [id] = 2") {
		t.Errorf("statement 2 mismatch: %s", stmts[2])
	}
}

func TestCoerceMSSQLBindValue(t *testing.T) {
	if got, err := coerceMSSQLBindValue("varbinary", nil); err != nil || got != nil {
		t.Fatalf("nil value = (%#v, %v); want (nil, nil)", got, err)
	}
	if got, err := coerceMSSQLBindValue("int", 42); err != nil || got != 42 {
		t.Fatalf("non-string value = (%#v, %v); want (42, nil)", got, err)
	}

	for _, colType := range []string{"binary", "binary(16)", "varbinary", "varbinary(max)", "image"} {
		b, err := coerceMSSQLBindValue(colType, "0xdeadbeef")
		if err != nil {
			t.Fatalf("%s hex failed: %v", colType, err)
		}
		if !bytes.Equal(b.([]byte), []byte{0xde, 0xad, 0xbe, 0xef}) {
			t.Fatalf("%s unexpected bytes: %x", colType, b)
		}

		upper, err := coerceMSSQLBindValue(colType, "0XCAFE")
		if err != nil {
			t.Fatalf("%s uppercase hex failed: %v", colType, err)
		}
		if !bytes.Equal(upper.([]byte), []byte{0xca, 0xfe}) {
			t.Fatalf("%s unexpected uppercase bytes: %x", colType, upper)
		}

		if _, err := coerceMSSQLBindValue(colType, "0xzzzz"); err == nil {
			t.Fatalf("%s expected error for invalid hex literal", colType)
		}
	}

	dt, err := coerceMSSQLBindValue("date", "2026-12-02")
	if err != nil {
		t.Fatalf("date parse failed: %v", err)
	}
	if parsed, ok := dt.(time.Time); !ok || parsed.Year() != 2026 || parsed.Month() != time.December || parsed.Day() != 2 {
		t.Fatalf("unexpected parsed date: %#v", dt)
	}

	for _, colType := range []string{"datetime", "datetime2", "datetime2(7)", "smalldatetime"} {
		v, err := coerceMSSQLBindValue(colType, "2026-12-02 15:04:05")
		if err != nil {
			t.Fatalf("%s parse failed: %v", colType, err)
		}
		if parsed, ok := v.(time.Time); !ok || parsed.Hour() != 15 || parsed.Minute() != 4 || parsed.Second() != 5 {
			t.Fatalf("%s unexpected parsed time: %#v", colType, v)
		}
	}

	tz, err := coerceMSSQLBindValue("datetimeoffset", "2026-12-02 07:30:00.123+07:00")
	if err != nil {
		t.Fatalf("datetimeoffset parse failed: %v", err)
	}
	if parsed, ok := tz.(time.Time); !ok || parsed.Nanosecond() != 123000000 {
		t.Fatalf("unexpected parsed datetimeoffset: %#v", tz)
	}

	tzSpace, err := coerceMSSQLBindValue("datetimeoffset(7)", "2026-12-02 07:30:00.123 +07:00")
	if err != nil {
		t.Fatalf("datetimeoffset with space parse failed: %v", err)
	}
	if parsed, ok := tzSpace.(time.Time); !ok || parsed.Nanosecond() != 123000000 {
		t.Fatalf("unexpected parsed datetimeoffset with space: %#v", tzSpace)
	}

	if empty, err := coerceMSSQLBindValue("datetime2", "   "); err != nil || empty != nil {
		t.Fatalf("empty datetime2 = (%#v, %v); want (nil, nil)", empty, err)
	}

	if plain, err := coerceMSSQLBindValue("nvarchar(255)", "0xdeadbeef"); err != nil || plain != "0xdeadbeef" {
		t.Fatalf("nvarchar should not decode hex: (%#v, %v)", plain, err)
	}
}

func TestSeparateMetadataAndTabPools(t *testing.T) {
	drv, err := NewMSSQLDriver("sqlserver://sa:pass@localhost:1433?database=appdb")
	if err != nil {
		t.Fatalf("NewMSSQLDriver failed: %v", err)
	}
	defer drv.Close()

	metaDefault, err := drv.dbFor("")
	if err != nil {
		t.Fatalf("dbFor default failed: %v", err)
	}
	tabDefault, err := drv.tabDBFor("")
	if err != nil {
		t.Fatalf("tabDBFor default failed: %v", err)
	}
	if metaDefault == tabDefault {
		t.Fatalf("expected separate *sql.DB pools for metadata and tab sessions")
	}
	if got := metaDefault.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("metadata pool MaxOpenConnections = %d, want 4", got)
	}
	if got := tabDefault.Stats().MaxOpenConnections; got != 0 {
		t.Fatalf("tab pool MaxOpenConnections = %d, want 0 (unlimited)", got)
	}

	metaOther, err := drv.dbFor("analytics")
	if err != nil {
		t.Fatalf("dbFor analytics failed: %v", err)
	}
	tabOther, err := drv.tabDBFor("analytics")
	if err != nil {
		t.Fatalf("tabDBFor analytics failed: %v", err)
	}
	if metaOther == tabOther {
		t.Fatalf("expected separate extra *sql.DB pools for metadata and tab sessions")
	}
	if got := metaOther.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("extra metadata pool MaxOpenConnections = %d, want 4", got)
	}
	if got := tabOther.Stats().MaxOpenConnections; got != 0 {
		t.Fatalf("extra tab pool MaxOpenConnections = %d, want 0", got)
	}
}

func TestGenerateMSSQLDDL_IndexInclude(t *testing.T) {
	ts := &driver.TableStructure{
		Schema: "dbo",
		Name:   "t",
		Columns: []driver.ColumnMeta{
			{Name: "a", DataType: "int", IsNullable: false},
			{Name: "b", DataType: "nvarchar(100)", IsNullable: true},
			{Name: "c", DataType: "int", IsNullable: false},
		},
		Indexes: []driver.IndexMeta{
			{
				Name:            "IX_t",
				Columns:         []string{"a", "c"},
				Descending:      []bool{false, true},
				IncludedColumns: []string{"b"},
				Filter:          "([a]>(0))",
			},
		},
	}

	ddl := generateMSSQLDDL("dbo", "t", ts)
	want := "CREATE INDEX [IX_t] ON [dbo].[t] ([a], [c] DESC) INCLUDE ([b]) WHERE ([a]>(0));"
	if !strings.Contains(ddl, want) {
		t.Fatalf("expected DDL to contain %q, got:\n%s", want, ddl)
	}
}

type fakeIdxConnector struct {
	cols []string
	rows [][]sqldriver.Value
}

func (c *fakeIdxConnector) Connect(context.Context) (sqldriver.Conn, error) {
	return &fakeIdxConn{cols: c.cols, rows: c.rows}, nil
}
func (c *fakeIdxConnector) Driver() sqldriver.Driver { return nil }

type fakeIdxConn struct {
	cols []string
	rows [][]sqldriver.Value
}

func (c *fakeIdxConn) Prepare(string) (sqldriver.Stmt, error) { return nil, nil }
func (c *fakeIdxConn) Close() error                         { return nil }
func (c *fakeIdxConn) Begin() (sqldriver.Tx, error)         { return nil, nil }
func (c *fakeIdxConn) QueryContext(_ context.Context, _ string, _ []sqldriver.NamedValue) (sqldriver.Rows, error) {
	return &fakeIdxRows{cols: c.cols, rows: c.rows}, nil
}

type fakeIdxRows struct {
	cols []string
	rows [][]sqldriver.Value
	pos  int
}

func (r *fakeIdxRows) Columns() []string { return r.cols }
func (r *fakeIdxRows) Close() error      { return nil }
func (r *fakeIdxRows) Next(dest []sqldriver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

func TestScanMSSQLIndexRows_IncludeAndOrder(t *testing.T) {
	db := sql.OpenDB(&fakeIdxConnector{
		cols: []string{"index_name", "column_name", "is_unique", "is_primary_key", "type_desc", "is_included_column", "is_descending_key", "filter_definition"},
		rows: [][]sqldriver.Value{
			{"IX_t", "a", false, false, "NONCLUSTERED", false, false, "([a]>(0))"},
			{"IX_t", "c", false, false, "NONCLUSTERED", false, true, "([a]>(0))"},
			{"IX_t", "b", false, false, "NONCLUSTERED", true, false, "([a]>(0))"},
			{"IX_plain", "id", true, false, "NONCLUSTERED", false, false, ""},
		},
	})
	defer db.Close()

	rows, err := db.QueryContext(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("query failed: %v", err)
	}
	defer rows.Close()

	got := scanMSSQLIndexRows(rows)
	if len(got) != 2 {
		t.Fatalf("expected 2 indexes, got %d", len(got))
	}
	if !reflect.DeepEqual(got[0].Columns, []string{"a", "c"}) {
		t.Fatalf("IX_t Columns = %v, want [a c]", got[0].Columns)
	}
	if !reflect.DeepEqual(got[0].IncludedColumns, []string{"b"}) {
		t.Fatalf("IX_t IncludedColumns = %v, want [b]", got[0].IncludedColumns)
	}
	if !reflect.DeepEqual(got[0].Descending, []bool{false, true}) {
		t.Fatalf("IX_t Descending = %v, want [false true]", got[0].Descending)
	}
	if got[0].Filter != "([a]>(0))" {
		t.Fatalf("IX_t Filter = %q, want ([a]>(0))", got[0].Filter)
	}
	if got[1].Descending != nil {
		t.Fatalf("IX_plain Descending = %v, want nil", got[1].Descending)
	}
}
