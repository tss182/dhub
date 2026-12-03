package oracle

import (
	"bytes"
	"database/sql"
	"testing"
	"time"
)

func TestCoerceOracleBindValue(t *testing.T) {
	b, err := coerceOracleBindValue("BLOB", "0xdeadbeef")
	if err != nil {
		t.Fatalf("blob hex failed: %v", err)
	}
	if !bytes.Equal(b.([]byte), []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("unexpected blob bytes: %x", b)
	}

	dt, err := coerceOracleBindValue("DATE", "2026-12-02 15:04:05")
	if err != nil {
		t.Fatalf("date parse failed: %v", err)
	}
	if parsed, ok := dt.(time.Time); !ok || parsed.Hour() != 15 || parsed.Minute() != 4 {
		t.Fatalf("unexpected parsed date: %#v", dt)
	}

	tz, err := coerceOracleBindValue("TIMESTAMP(6) WITH TIME ZONE", "2026-12-02 07:30:00.123+07:00")
	if err != nil {
		t.Fatalf("timestamptz parse failed: %v", err)
	}
	if parsed, ok := tz.(time.Time); !ok || parsed.Nanosecond() != 123000000 {
		t.Fatalf("unexpected parsed timestamptz: %#v", tz)
	}
}

func TestRewriteOracle11gPaging(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		wantSQL string
		wantOK  bool
	}{
		{
			name:    "dhub_page fetch only",
			query:   "SELECT * FROM (SELECT * FROM emp) dhub_page FETCH NEXT 51 ROWS ONLY",
			wantSQL: "SELECT * FROM (SELECT dhub_q.*, ROWNUM AS dhub_rn FROM (SELECT * FROM emp) dhub_q WHERE ROWNUM <= 51) WHERE dhub_rn > 0",
			wantOK:  true,
		},
		{
			name:    "dhub_page offset and fetch with parens",
			query:   "SELECT * FROM (SELECT id, (a + b) AS total FROM emp ORDER BY id) dhub_page OFFSET 100 ROWS FETCH NEXT 51 ROWS ONLY",
			wantSQL: "SELECT * FROM (SELECT dhub_q.*, ROWNUM AS dhub_rn FROM (SELECT id, (a + b) AS total FROM emp ORDER BY id) dhub_q WHERE ROWNUM <= 151) WHERE dhub_rn > 100",
			wantOK:  true,
		},
		{
			name:    "standalone 12c offset fetch",
			query:   "SELECT id, name FROM users ORDER BY id OFFSET 20 ROWS FETCH NEXT 10 ROWS ONLY;",
			wantSQL: "SELECT * FROM (SELECT dhub_q.*, ROWNUM AS dhub_rn FROM (SELECT id, name FROM users ORDER BY id) dhub_q WHERE ROWNUM <= 30) WHERE dhub_rn > 20",
			wantOK:  true,
		},
		{
			name:    "standalone fetch first row only",
			query:   "select * from dual fetch first 5 row only",
			wantSQL: "SELECT * FROM (SELECT dhub_q.*, ROWNUM AS dhub_rn FROM (select * from dual) dhub_q WHERE ROWNUM <= 5) WHERE dhub_rn > 0",
			wantOK:  true,
		},
		{
			name:    "plain select untouched",
			query:   "SELECT * FROM emp WHERE id = 1",
			wantSQL: "SELECT * FROM emp WHERE id = 1",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotSQL, gotOK := rewriteOracle11gPaging(tc.query)
			if gotOK != tc.wantOK {
				t.Fatalf("ok = %v, want %v", gotOK, tc.wantOK)
			}
			if gotSQL != tc.wantSQL {
				t.Fatalf("got SQL:\n%s\nwant:\n%s", gotSQL, tc.wantSQL)
			}
		})
	}
}

func TestFormatOracleTypeWithCharUsed(t *testing.T) {
	tests := []struct {
		name     string
		dataType string
		dataLen  sql.NullInt64
		charLen  sql.NullInt64
		charUsed sql.NullString
		numPrec  sql.NullInt64
		numScale sql.NullInt64
		want     string
	}{
		{
			name:     "varchar2 char semantics",
			dataType: "VARCHAR2",
			dataLen:  sql.NullInt64{Int64: 400, Valid: true},
			charLen:  sql.NullInt64{Int64: 100, Valid: true},
			charUsed: sql.NullString{String: "C", Valid: true},
			want:     "VARCHAR2(100 CHAR)",
		},
		{
			name:     "nvarchar2 char semantics",
			dataType: "NVARCHAR2",
			dataLen:  sql.NullInt64{Int64: 100, Valid: true},
			charLen:  sql.NullInt64{Int64: 50, Valid: true},
			charUsed: sql.NullString{String: "C", Valid: true},
			want:     "NVARCHAR2(50 CHAR)",
		},
		{
			name:     "char byte semantics",
			dataType: "CHAR",
			dataLen:  sql.NullInt64{Int64: 10, Valid: true},
			charLen:  sql.NullInt64{Int64: 10, Valid: true},
			charUsed: sql.NullString{String: "B", Valid: true},
			want:     "CHAR(10)",
		},
		{
			name:     "number precision and scale",
			dataType: "NUMBER",
			numPrec:  sql.NullInt64{Int64: 10, Valid: true},
			numScale: sql.NullInt64{Int64: 2, Valid: true},
			want:     "NUMBER(10,2)",
		},
		{
			name:     "number precision zero scale",
			dataType: "NUMBER",
			numPrec:  sql.NullInt64{Int64: 10, Valid: true},
			numScale: sql.NullInt64{Int64: 0, Valid: true},
			want:     "NUMBER(10)",
		},
		{
			name:     "number star scale",
			dataType: "NUMBER",
			numScale: sql.NullInt64{Int64: 2, Valid: true},
			want:     "NUMBER(*,2)",
		},
		{
			name:     "bare number",
			dataType: "NUMBER",
			want:     "NUMBER",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatOracleTypeWithCharUsed(tc.dataType, tc.dataLen, tc.charLen, tc.charUsed, tc.numPrec, tc.numScale)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
