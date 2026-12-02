package oracle

import (
	"bytes"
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
