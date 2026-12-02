package driver

import (
	"math/big"
	"testing"
	"time"
)

func TestWrapSelectForPaging_Dialects(t *testing.T) {
	if got, ok := wrapSelectForPaging("SELECT * FROM emp", 50, 0, "oracle"); !ok || got != "SELECT * FROM (SELECT * FROM emp) dhub_page FETCH NEXT 51 ROWS ONLY" {
		t.Fatalf("oracle offset 0 = (%q, %v)", got, ok)
	}
	if got, ok := wrapSelectForPaging("SELECT * FROM emp", 50, 100, "oracle"); !ok || got != "SELECT * FROM (SELECT * FROM emp) dhub_page OFFSET 100 ROWS FETCH NEXT 51 ROWS ONLY" {
		t.Fatalf("oracle offset 100 = (%q, %v)", got, ok)
	}
	if got, ok := wrapSelectForPaging("-- comment\nWITH x AS (SELECT 1) SELECT * FROM x", 25, 0, "clickhouse"); !ok || got != "SELECT * FROM (WITH x AS (SELECT 1) SELECT * FROM x) AS dhub_page LIMIT 26" {
		t.Fatalf("clickhouse CTE = (%q, %v)", got, ok)
	}
}

func TestNormalizeScannedValue_Dialects(t *testing.T) {
	if got := normalizeScannedValue([]byte{0xde, 0xad}, "", "sqlite"); got != "0xdead" {
		t.Fatalf("sqlite blob = %#v, want 0xdead", got)
	}
	if got := normalizeScannedValue([]byte{0xca, 0xfe}, "LongRaw", "oracle"); got != "0xcafe" {
		t.Fatalf("oracle LongRaw = %#v, want 0xcafe", got)
	}
	tz := time.Date(2026, 12, 2, 7, 30, 0, 123000000, time.FixedZone("UTC+7", 7*3600))
	if got := normalizeScannedValue(tz, "TimeStampTZ_DTY", "oracle"); got != "2026-12-02 07:30:00.123+07:00" {
		t.Fatalf("oracle TimeStampTZ_DTY = %#v", got)
	}
	ns := time.Date(2026, 12, 2, 7, 30, 0, 123456789, time.UTC)
	if got := normalizeScannedValue(ns, "DateTime64(9)", "clickhouse"); got != "2026-12-02 07:30:00.123456789" {
		t.Fatalf("clickhouse DateTime64 = %#v", got)
	}
	bi := big.NewInt(0)
	bi.SetString("170141183460469231731687303715884105727", 10)
	if got := normalizeScannedValue(*bi, "Int128", "clickhouse"); got != "170141183460469231731687303715884105727" {
		t.Fatalf("clickhouse big.Int = %#v", got)
	}
}

func TestWrapSelectForPaging(t *testing.T) {
	cases := []struct {
		name   string
		sql    string
		limit  int
		offset int
		wantOK bool
		want   string
	}{
		{"plain select", "SELECT * FROM users;", 100, 200, true,
			"SELECT * FROM (SELECT * FROM users) AS dhub_page LIMIT 101 OFFSET 200"},
		{"no offset needs no wrap", "SELECT * FROM users", 100, 0, false, ""},
		{"already has limit", "SELECT * FROM users LIMIT 10", 100, 50, false, ""},
		{"already has offset", "SELECT * FROM users OFFSET 5", 100, 50, false, ""},
		{"cte not wrapped", "WITH a AS (SELECT 1) SELECT * FROM a", 100, 50, false, ""},
		{"show not wrapped", "SHOW TABLES", 100, 50, false, ""},
		{"line comment not wrapped", "SELECT * FROM users -- c", 100, 50, false, ""},
		{"select into not wrapped", "SELECT * INTO t2 FROM t1", 100, 50, false, ""},
		{"invalid limit", "SELECT 1", 0, 50, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := wrapSelectForPaging(tc.sql, tc.limit, tc.offset, "")
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

