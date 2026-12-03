package clickhouse

import (
	"encoding/json"
	"math/big"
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
		{"users", "`users`"},
		{"user`name", "`user``name`"},
		{"my table", "`my table`"},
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
		{"default", "users", "`users`"},
		{"", "users", "`users`"},
		{"analytics", "events", "`analytics`.`events`"},
	}

	for _, tt := range tests {
		got := qualifiedName(tt.schema, tt.table)
		if got != tt.expected {
			t.Errorf("qualifiedName(%q, %q) = %q; want %q", tt.schema, tt.table, got, tt.expected)
		}
	}
}

func TestGenerateClickHouseDDL(t *testing.T) {
	ts := &driver.TableStructure{
		Schema: "analytics",
		Name:   "events",
		Columns: []driver.ColumnMeta{
			{Name: "id", DataType: "UInt64", IsPrimaryKey: true},
			{Name: "event_name", DataType: "String", IsNullable: false},
			{Name: "timestamp", DataType: "DateTime", DefaultValue: "now()"},
		},
		PrimaryKeys: []string{"id"},
	}

	ddl := generateClickHouseDDL("analytics", "events", ts)

	if !strings.Contains(ddl, "CREATE TABLE `analytics`.`events`") {
		t.Errorf("expected CREATE TABLE statement, got: %s", ddl)
	}
	if !strings.Contains(ddl, "ENGINE = MergeTree()") {
		t.Errorf("expected MergeTree engine, got: %s", ddl)
	}
	if !strings.Contains(ddl, "ORDER BY (`id`);") {
		t.Errorf("expected ORDER BY clause, got: %s", ddl)
	}
}

func TestGenerateDMLPreview(t *testing.T) {
	drv := &ClickHouseDriver{}

	changes := []driver.RowChange{
		{
			Type: "insert",
			Changes: map[string]any{
				"name": "Clicky",
				"age":  10,
			},
		},
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"id": 1,
			},
			Changes: map[string]any{
				"name": "Clicky Updated",
			},
		},
		{
			Type: "delete",
			PrimaryKey: map[string]any{
				"id": 2,
			},
		},
	}

	stmts, err := drv.GenerateDMLPreview("default", "default", "users", changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(stmts) != 3 {
		t.Fatalf("expected 3 statements, got %d", len(stmts))
	}

	if !strings.HasPrefix(stmts[0], "INSERT INTO `default`.`users`") {
		t.Errorf("statement 0 mismatch: %s", stmts[0])
	}
	if !strings.HasPrefix(stmts[1], "ALTER TABLE `default`.`users` UPDATE `name` = 'Clicky Updated' WHERE `id` = 1") {
		t.Errorf("statement 1 mismatch: %s", stmts[1])
	}
	if !strings.HasPrefix(stmts[2], "ALTER TABLE `default`.`users` DELETE WHERE `id` = 2") {
		t.Errorf("statement 2 mismatch: %s", stmts[2])
	}
}

func TestNormalizeClickHouseValue(t *testing.T) {
	// 1. Multi-level pointers (LowCardinality(Nullable(T)))
	strVal := "abc\x00\x00"
	strPtr := &strVal
	strPtrPtr := &strPtr
	if got := normalizeClickHouseValue(strPtrPtr, "LowCardinality(Nullable(FixedString(5)))"); got != "abc" {
		t.Fatalf("expected 'abc' for **string FixedString, got %#v", got)
	}

	var nilInner *string
	nilOuter := &nilInner
	if got := normalizeClickHouseValue(nilOuter, "LowCardinality(Nullable(String))"); got != nil {
		t.Fatalf("expected nil for *(*string)(nil), got %#v", got)
	}

	bigNum := big.NewInt(0)
	bigNum.SetString("170141183460469231731687303715884105727", 10)
	bigPtrPtr := &bigNum
	if got := normalizeClickHouseValue(bigPtrPtr, "LowCardinality(Nullable(Int128))"); got != "170141183460469231731687303715884105727" {
		t.Fatalf("expected big.Int string for **big.Int, got %#v", got)
	}

	largeInt := int64(9007199254740993)
	largeIntPtr := &largeInt
	largeIntPtrPtr := &largeIntPtr
	if got := normalizeClickHouseValue(largeIntPtrPtr, "LowCardinality(Nullable(Int64))"); got != "9007199254740993" {
		t.Fatalf("expected string for **int64 > 2^53-1, got %#v", got)
	}

	ts := time.Date(2026, 12, 2, 7, 30, 0, 123456789, time.UTC)
	tsPtr := &ts
	tsPtrPtr := &tsPtr
	if got := normalizeClickHouseValue(tsPtrPtr, "Nullable(DateTime64(9))"); got != "2026-12-02 07:30:00.123456789" {
		t.Fatalf("expected formatted timestamp for **time.Time, got %#v", got)
	}

	// 2. FixedString trailing NUL trimming for []byte and non-FixedString preservation
	if got := normalizeClickHouseValue([]byte("hi\x00\x00\x00"), "FixedString(5)"); got != "hi" {
		t.Fatalf("expected 'hi' for FixedString []byte, got %#v", got)
	}
	if got := normalizeClickHouseValue("hi\x00", "String"); got != "hi\x00" {
		t.Fatalf("expected regular String to preserve NUL byte, got %#v", got)
	}

	// 3. Nested Array, Map, Tuple with *big.Int, time.Time, []byte, FixedString
	arrIn := []any{bigNum, ts, []byte("raw"), "pad\x00\x00"}
	arrGot := normalizeClickHouseValue(arrIn, "Array(FixedString(5))")
	arrWant := []any{"170141183460469231731687303715884105727", "2026-12-02 07:30:00.123456789", "raw", "pad"}
	if !reflect.DeepEqual(arrGot, arrWant) {
		t.Fatalf("Array normalization mismatch:\n got: %#v\nwant: %#v", arrGot, arrWant)
	}

	mapIn := map[int64]any{
		9007199254740993: []any{bigNum, []byte("val\x00")},
	}
	mapGot := normalizeClickHouseValue(mapIn, "Map(Int64, Array(FixedString(4)))")
	rawMapJSON, err := json.Marshal(mapGot)
	if err != nil {
		t.Fatalf("json.Marshal(mapGot) failed: %v", err)
	}
	expectedMapJSON := `{"9007199254740993":["170141183460469231731687303715884105727","val"]}`
	if string(rawMapJSON) != expectedMapJSON {
		t.Fatalf("Map JSON mismatch:\n got: %s\nwant: %s", rawMapJSON, expectedMapJSON)
	}

	tupleIn := []any{int64(9007199254740993), "code\x00\x00", ts, bigNum}
	tupleGot := normalizeClickHouseValue(tupleIn, "Tuple(id Int64, code FixedString(6), created_at DateTime64(9), big Int128)")
	rawTupleJSON, err := json.Marshal(tupleGot)
	if err != nil {
		t.Fatalf("json.Marshal(tupleGot) failed: %v", err)
	}
	expectedTupleJSON := `["9007199254740993","code","2026-12-02 07:30:00.123456789","170141183460469231731687303715884105727"]`
	if string(rawTupleJSON) != expectedTupleJSON {
		t.Fatalf("Tuple JSON mismatch:\n got: %s\nwant: %s", rawTupleJSON, expectedTupleJSON)
	}
}

