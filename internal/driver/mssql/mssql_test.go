package mssql

import (
	"bytes"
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
