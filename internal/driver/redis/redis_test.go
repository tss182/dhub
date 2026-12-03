package redis

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dhub/internal/driver"
	goredis "github.com/redis/go-redis/v9"
)

func TestParseRedisCommandArgs(t *testing.T) {
	tests := []struct {
		input    string
		expected []any
	}{
		{
			input:    "PING",
			expected: []any{"PING"},
		},
		{
			input:    `SET "my key" "hello world"`,
			expected: []any{"SET", "my key", "hello world"},
		},
		{
			input:    `HSET user:1 name 'John Doe' age 30`,
			expected: []any{"HSET", "user:1", "name", "John Doe", "age", "30"},
		},
		{
			input:    `KEYS *`,
			expected: []any{"KEYS", "*"},
		},
	}

	for _, tt := range tests {
		actual := ParseRedisCommandArgs(tt.input)
		if !reflect.DeepEqual(actual, tt.expected) {
			t.Errorf("ParseRedisCommandArgs(%q) = %v, expected %v", tt.input, actual, tt.expected)
		}
	}
}

func TestSplitRedisStatements(t *testing.T) {
	input := `# Comment line
-- Another comment
SET foo 1; GET foo

# End comment
KEYS *`

	expected := []string{"SET foo 1", "GET foo", "KEYS *"}
	actual := splitRedisStatements(input)

	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("splitRedisStatements() = %v, expected %v", actual, expected)
	}
}

func TestExtractKeyName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{input: `"users"`, expected: "users"},
		{input: "`db0`.`users`", expected: "users"},
		{input: `"db0"."my_key"`, expected: "my_key"},
		{input: "users", expected: "users"},
	}

	for _, tt := range tests {
		actual := extractKeyName(tt.input)
		if actual != tt.expected {
			t.Errorf("extractKeyName(%q) = %q, expected %q", tt.input, actual, tt.expected)
		}
	}
}

func TestGenerateDMLPreview(t *testing.T) {
	r := &RedisDriver{}
	changes := []driver.RowChange{
		{
			Type: "insert",
			Changes: map[string]any{
				"value": "bar",
			},
		},
		{
			Type: "delete",
			PrimaryKey: map[string]any{
				"field": "age",
			},
		},
	}

	stmts, err := r.GenerateDMLPreview("db0", "db0", "mykey", changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d", len(stmts))
	}
	if stmts[0] != `SET mykey "bar"` {
		t.Errorf("expected SET mykey \"bar\", got %q", stmts[0])
	}
	if stmts[1] != `HDEL mykey age` {
		t.Errorf("expected HDEL mykey age, got %q", stmts[1])
	}
}

func TestRedisTTLHandling(t *testing.T) {
	// 1. parseRedisTTL test
	dur, isPersist, err := parseRedisTTL("no ttl")
	if err != nil || !isPersist {
		t.Errorf("parseRedisTTL('no ttl') error = %v, isPersist = %v", err, isPersist)
	}

	dur, isPersist, err = parseRedisTTL("60")
	if err != nil || isPersist || dur.Seconds() != 60 {
		t.Errorf("parseRedisTTL('60') dur = %v, want 60s", dur)
	}

	dur, isPersist, err = parseRedisTTL("1h")
	if err != nil || isPersist || dur.Hours() != 1 {
		t.Errorf("parseRedisTTL('1h') dur = %v, want 1h", dur)
	}

	dur, isPersist, err = parseRedisTTL("2d")
	if err != nil || isPersist || dur.Hours() != 48 {
		t.Errorf("parseRedisTTL('2d') dur = %v, want 48h", dur)
	}

	// 2. GenerateDMLPreview with TTL
	r := &RedisDriver{}
	changes := []driver.RowChange{
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"key": "user_session",
			},
			Changes: map[string]any{
				"ttl": "3600",
			},
		},
		{
			Type: "update",
			PrimaryKey: map[string]any{
				"key": "persistent_key",
			},
			Changes: map[string]any{
				"ttl": "no ttl",
			},
		},
	}

	stmts, err := r.GenerateDMLPreview("db0", "db0", "keys", changes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 stmts, got %d", len(stmts))
	}
	if stmts[0] != "EXPIRE user_session 3600" {
		t.Errorf("expected 'EXPIRE user_session 3600', got %q", stmts[0])
	}
	if stmts[1] != "PERSIST persistent_key" {
		t.Errorf("expected 'PERSIST persistent_key', got %q", stmts[1])
	}
}

type mockRedisServer struct {
	ln       net.Listener
	mu       sync.Mutex
	commands [][]string
	lists    map[string][]string
	types    map[string]string
	kv       map[string]string
	scanKeys []string
	rejectDB bool
}

func newMockRedisServer(t *testing.T) *mockRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &mockRedisServer{
		ln:    ln,
		lists: make(map[string][]string),
		types: make(map[string]string),
		kv:    make(map[string]string),
	}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *mockRedisServer) addr() string {
	return s.ln.Addr().String()
}

func (s *mockRedisServer) recorded() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.commands))
	copy(out, s.commands)
	return out
}

func (s *mockRedisServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func readRESPCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if !strings.HasPrefix(hdr, "$") {
			return nil, fmt.Errorf("unexpected resp hdr %q", hdr)
		}
		sz, err := strconv.Atoi(hdr[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:sz]))
	}
	return args, nil
}

func (s *mockRedisServer) handleConn(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	inMulti := false
	queuedCount := 0

	for {
		args, err := readRESPCommand(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])

		s.mu.Lock()
		s.commands = append(s.commands, args)
		s.mu.Unlock()

		// Handle connection handshake/maintenance commands
		switch cmd {
		case "HELLO":
			// Force RESP2 fallback or reply with simple error so go-redis uses RESP2
			_, _ = c.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
			continue
		case "CLIENT":
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		case "PING":
			_, _ = c.Write([]byte("+PONG\r\n"))
			continue
		case "QUIT":
			_, _ = c.Write([]byte("+OK\r\n"))
			return
		case "SELECT":
			if s.rejectDB {
				_, _ = c.Write([]byte("-ERR SELECT is not allowed in cluster mode\r\n"))
				continue
			}
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		case "MULTI":
			inMulti = true
			queuedCount = 0
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		case "EXEC":
			inMulti = false
			_, _ = fmt.Fprintf(c, "*%d\r\n", queuedCount)
			for i := 0; i < queuedCount; i++ {
				_, _ = c.Write([]byte(":1\r\n"))
			}
			queuedCount = 0
			continue
		case "DISCARD":
			inMulti = false
			queuedCount = 0
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		}

		if inMulti {
			queuedCount++
			_, _ = c.Write([]byte("+QUEUED\r\n"))
			continue
		}

		switch cmd {
		case "SCAN":
			var typeOpt string
			for i := 2; i+1 < len(args); i++ {
				if strings.EqualFold(args[i], "TYPE") {
					typeOpt = args[i+1]
				}
			}
			s.mu.Lock()
			var matched []string
			for _, k := range s.scanKeys {
				if typeOpt != "" {
					kt := s.types[k]
					if kt == "" {
						kt = "string"
					}
					if !strings.EqualFold(kt, typeOpt) {
						continue
					}
				}
				matched = append(matched, k)
			}
			s.mu.Unlock()
			_, _ = fmt.Fprintf(c, "*2\r\n$1\r\n0\r\n*%d\r\n", len(matched))
			for _, k := range matched {
				_, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(k), k)
			}
		case "TYPE":
			s.mu.Lock()
			t := s.types[args[1]]
			s.mu.Unlock()
			if t == "" {
				t = "string"
			}
			_, _ = fmt.Fprintf(c, "+%s\r\n", t)
		case "GET":
			s.mu.Lock()
			val, ok := s.kv[args[1]]
			s.mu.Unlock()
			if !ok {
				_, _ = c.Write([]byte("$-1\r\n"))
			} else {
				_, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(val), val)
			}
		case "HGET":
			_, _ = c.Write([]byte("$3\r\nval\r\n"))
		case "ZSCORE":
			_, _ = c.Write([]byte("$3\r\n100\r\n"))
		case "XADD":
			_, _ = c.Write([]byte("$3\r\n1-0\r\n"))
		case "SET":
			_, _ = c.Write([]byte("+OK\r\n"))
		case "PTTL", "TTL":
			_, _ = c.Write([]byte(":-1\r\n"))
		case "HSET", "HDEL", "RPUSH", "SADD", "SREM", "ZADD", "ZREM", "XDEL", "JSON.DEL", "DEL", "PEXPIRE", "EXPIRE", "PERSIST":
			_, _ = c.Write([]byte(":1\r\n"))
		case "FT._LIST":
			_, _ = c.Write([]byte("*0\r\n"))
		case "EVALSHA":
			_, _ = c.Write([]byte("-NOSCRIPT No matching script. Please use EVAL.\r\n"))
		case "EVAL":
			// EVAL <script> 1 <key> <idx> <sentinel>
			if len(args) >= 6 {
				key := args[3]
				idx, _ := strconv.Atoi(args[4])
				s.mu.Lock()
				lst := s.lists[key]
				var removed int
				if idx >= 0 && idx < len(lst) {
					s.lists[key] = append(lst[:idx], lst[idx+1:]...)
					removed = 1
				}
				s.mu.Unlock()
				_, _ = fmt.Fprintf(c, ":%d\r\n", removed)
			} else {
				_, _ = c.Write([]byte(":0\r\n"))
			}
		default:
			_, _ = c.Write([]byte("+OK\r\n"))
		}
	}
}

func TestNoSelectSentForDB0(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.rejectDB = true

	drv, err := NewRedisDriverWithOptions(&goredis.Options{
		Addr:     srv.addr(),
		PoolSize: 2,
	}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	if _, err := drv.ListObjects(ctx, "db0", "db0"); err != nil {
		t.Fatalf("ListObjects(db0) failed: %v", err)
	}
	if _, err := drv.GetTableStructure(ctx, "db0", "db0", "mykey"); err != nil {
		t.Fatalf("GetTableStructure(db0) failed: %v", err)
	}
	if _, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: "GET foo"}); err != nil {
		t.Fatalf("Execute(db0) failed: %v", err)
	}
	if _, err := drv.ApplyChanges(ctx, "db0", "db0", "keys", []driver.RowChange{
		{Type: "insert", PrimaryKey: map[string]any{"key": "k1"}, Changes: map[string]any{"value": "v1"}},
	}); err != nil {
		t.Fatalf("ApplyChanges(db0) failed: %v", err)
	}

	for _, cmd := range srv.recorded() {
		if strings.EqualFold(cmd[0], "SELECT") {
			t.Fatalf("unexpected SELECT command sent for db0: %v", cmd)
		}
	}
}

func TestMultiWithoutExecDoesNotPoisonPool(t *testing.T) {
	srv := newMockRedisServer(t)
	drv, err := NewRedisDriverWithOptions(&goredis.Options{
		Addr:     srv.addr(),
		PoolSize: 1,
	}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	res, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: "MULTI"})
	if err != nil {
		t.Fatalf("Execute(MULTI) failed: %v", err)
	}
	if len(res.Results) < 2 || !strings.Contains(res.Results[len(res.Results)-1].Error, "not committed") {
		t.Fatalf("expected uncommitted MULTI warning in Results, got %+v", res.Results)
	}

	// PoolSize is 1; subsequent ApplyChanges and ListObjects must NOT receive +QUEUED
	affected, err := drv.ApplyChanges(ctx, "db0", "db0", "keys", []driver.RowChange{
		{Type: "insert", PrimaryKey: map[string]any{"key": "k1"}, Changes: map[string]any{"value": "v1"}},
	})
	if err != nil || affected != 1 {
		t.Fatalf("ApplyChanges after MULTI failed: affected=%d err=%v", affected, err)
	}
	if _, err := drv.ListObjects(ctx, "db0", "db0"); err != nil {
		t.Fatalf("ListObjects after MULTI failed: %v", err)
	}
}

func TestBlockingMonitorAndSubscribeRejectedInConsole(t *testing.T) {
	srv := newMockRedisServer(t)
	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for _, cmd := range []string{"MONITOR", "SUBSCRIBE ch", "PSUBSCRIBE ch:*"} {
		if _, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: cmd}); err == nil {
			t.Fatalf("expected error for blocking command %q, got nil", cmd)
		}
	}
}

func TestApplyChangesStreamDeleteUsesXDel(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.types["mystream"] = "stream"
	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	n, err := drv.ApplyChanges(ctx, "db0", "db0", "mystream", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"id": "1-0"}},
	})
	if err != nil || n != 1 {
		t.Fatalf("ApplyChanges stream delete failed: n=%d err=%v", n, err)
	}

	var sawXDel bool
	for _, cmd := range srv.recorded() {
		if strings.EqualFold(cmd[0], "DEL") {
			t.Fatalf("unexpected DEL command on stream delete: %v", cmd)
		}
		if strings.EqualFold(cmd[0], "XDEL") && len(cmd) == 3 && cmd[1] == "mystream" && cmd[2] == "1-0" {
			sawXDel = true
		}
	}
	if !sawXDel {
		t.Fatalf("expected XDEL mystream 1-0, recorded: %v", srv.recorded())
	}
}

func TestApplyChangesJSONDeleteUsesJSONDel(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.types["myjson"] = "ReJSON-RL"
	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	n, err := drv.ApplyChanges(ctx, "db0", "db0", "myjson", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"path": "$.a"}},
	})
	if err != nil || n != 1 {
		t.Fatalf("ApplyChanges json delete failed: n=%d err=%v", n, err)
	}
	if _, err := drv.ApplyChanges(ctx, "db0", "db0", "myjson", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"path": "$"}},
	}); err == nil {
		t.Fatalf("expected error when deleting root JSON path '$'")
	}

	var sawJSONDel bool
	for _, cmd := range srv.recorded() {
		if strings.EqualFold(cmd[0], "DEL") {
			t.Fatalf("unexpected DEL command on JSON delete: %v", cmd)
		}
		if strings.EqualFold(cmd[0], "JSON.DEL") && len(cmd) == 3 && cmd[1] == "myjson" && cmd[2] == "$.a" {
			sawJSONDel = true
		}
	}
	if !sawJSONDel {
		t.Fatalf("expected JSON.DEL myjson $.a, recorded: %v", srv.recorded())
	}
}

func TestApplyChangesListMultiDeleteDescendingAndAtomic(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.types["mylist"] = "list"
	srv.lists["mylist"] = []string{"a", "b", "c", "d"}
	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	// Delete index 1 ("b") and index 2 ("c") in ascending input order
	n, err := drv.ApplyChanges(ctx, "db0", "db0", "mylist", []driver.RowChange{
		{Type: "delete", PrimaryKey: map[string]any{"index": 1}},
		{Type: "delete", PrimaryKey: map[string]any{"index": 2}},
	})
	if err != nil || n != 2 {
		t.Fatalf("ApplyChanges list multi-delete failed: n=%d err=%v", n, err)
	}

	srv.mu.Lock()
	got := append([]string(nil), srv.lists["mylist"]...)
	srv.mu.Unlock()
	want := []string{"a", "d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list after multi-delete = %v, want %v", got, want)
	}
}

func TestParseAndPreviewSubSecondTTL(t *testing.T) {
	dur, isPersist, err := parseRedisTTL("500ms")
	if err != nil || isPersist || dur != 500*time.Millisecond {
		t.Fatalf("parseRedisTTL('500ms') = (%v, %v, %v), want (500ms, false, nil)", dur, isPersist, err)
	}
	if _, _, err := parseRedisTTL("0"); err == nil {
		t.Fatalf("expected error for parseRedisTTL('0')")
	}

	r := &RedisDriver{}
	stmts, err := r.GenerateDMLPreview("db0", "db0", "keys", []driver.RowChange{
		{
			Type:       "update",
			PrimaryKey: map[string]any{"key": "mykey"},
			Changes:    map[string]any{"ttl": "500ms"},
		},
		{
			Type:       "update",
			PrimaryKey: map[string]any{"key": "mykey"},
			Changes:    map[string]any{"value": "bar"},
		},
	})
	if err != nil {
		t.Fatalf("GenerateDMLPreview: %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("expected 2 stmts, got %d: %v", len(stmts), stmts)
	}
	if stmts[0] != "PEXPIRE mykey 500" {
		t.Errorf("stmts[0] = %q, want 'PEXPIRE mykey 500'", stmts[0])
	}
	if stmts[1] != `SET mykey "bar" KEEPTTL` {
		t.Errorf("stmts[1] = %q, want 'SET mykey \"bar\" KEEPTTL'", stmts[1])
	}
}

func TestFormatRedisResult_RESP3Types(t *testing.T) {
	// 1. map[any]any sorted alphabetically
	cols, rows, affected, errMsg := formatRedisResult("HGETALL", map[any]any{
		"b": "2",
		"a": int64(1),
		"nested": map[any]any{
			"x": []any{"p", "q"},
		},
	}, nil)
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if len(cols) != 2 || cols[0].Name != "Key" || cols[1].Name != "Value" {
		t.Fatalf("unexpected columns: %+v", cols)
	}
	if affected != 3 || len(rows) != 3 {
		t.Fatalf("expected 3 rows, got affected=%d rows=%v", affected, rows)
	}
	if !reflect.DeepEqual(rows[0], []any{"a", "1"}) {
		t.Errorf("rows[0] = %v, want [a 1]", rows[0])
	}
	if !reflect.DeepEqual(rows[1], []any{"b", "2"}) {
		t.Errorf("rows[1] = %v, want [b 2]", rows[1])
	}
	if rows[2][0] != "nested" || rows[2][1] != `{"x":["p","q"]}` {
		t.Errorf("rows[2] = %v, want [nested {\"x\":[\"p\",\"q\"]}]", rows[2])
	}

	// 2. float64 finite, +Inf, -Inf, NaN
	_, fRows, _, _ := formatRedisResult("ZSCORE", float64(3.14), nil)
	if !reflect.DeepEqual(fRows, [][]any{{float64(3.14)}}) {
		t.Errorf("float64(3.14) = %v", fRows)
	}
	_, infRows, _, _ := formatRedisResult("ZSCORE", math.Inf(1), nil)
	if !reflect.DeepEqual(infRows, [][]any{{"+inf"}}) {
		t.Errorf("+Inf = %v", infRows)
	}
	_, negInfRows, _, _ := formatRedisResult("ZSCORE", math.Inf(-1), nil)
	if !reflect.DeepEqual(negInfRows, [][]any{{"-inf"}}) {
		t.Errorf("-Inf = %v", negInfRows)
	}
	_, nanRows, _, _ := formatRedisResult("ZSCORE", math.NaN(), nil)
	if !reflect.DeepEqual(nanRows, [][]any{{"nan"}}) {
		t.Errorf("NaN = %v", nanRows)
	}

	// 3. *big.Int
	_, bigRows, _, _ := formatRedisResult("GET", big.NewInt(999), nil)
	if !reflect.DeepEqual(bigRows, [][]any{{"999"}}) {
		t.Errorf("big.Int = %v", bigRows)
	}

	// 4. SCAN result [cursor, [k1, k2]]
	scanCols, scanRows, scanAffected, _ := formatRedisResult("SCAN", []any{"42", []any{"k1", "k2"}}, nil)
	if len(scanCols) != 3 || scanCols[0].Name != "Cursor" || scanCols[1].Name != "#" || scanCols[2].Name != "Member/Key" {
		t.Fatalf("unexpected SCAN columns: %+v", scanCols)
	}
	if scanAffected != 2 || len(scanRows) != 2 {
		t.Fatalf("expected 2 SCAN rows, got affected=%d rows=%v", scanAffected, scanRows)
	}
	if !reflect.DeepEqual(scanRows[0], []any{"42", 1, "k1"}) || !reflect.DeepEqual(scanRows[1], []any{"42", 2, "k2"}) {
		t.Errorf("unexpected SCAN rows: %v", scanRows)
	}
}

func TestExtractKeyNameWithDotsSpacesSemicolons(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{input: `"ratelimit:192.168.1.1"`, expected: "ratelimit:192.168.1.1"},
		{input: `"db0"."ratelimit:192.168.1.1"`, expected: "ratelimit:192.168.1.1"},
		{input: "`db0`.`user.keys`", expected: "user.keys"},
		{input: `"my key;v1"`, expected: "my key;v1"},
		{input: `app.config`, expected: "app.config"},
		{input: `db0.mykey`, expected: "mykey"},
		{input: `rate:1.2.3.4`, expected: "rate:1.2.3.4"},
	}
	for _, tt := range tests {
		actual := extractKeyName(tt.input)
		if actual != tt.expected {
			t.Errorf("extractKeyName(%q) = %q, expected %q", tt.input, actual, tt.expected)
		}
	}
}

func TestExecuteSelectStarOnDottedAndSpacedKey(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.kv["ratelimit:192.168.1.1"] = "99"
	srv.kv["my key;v1"] = "hello"
	srv.types["user.keys"] = "string"
	srv.kv["user.keys"] = "not-the-keys-list"

	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()

	res1, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: `SELECT * FROM "ratelimit:192.168.1.1"`})
	if err != nil {
		t.Fatalf("Execute dotted key: %v", err)
	}
	if len(res1.Rows) != 1 || res1.Rows[0][0] != "ratelimit:192.168.1.1" || res1.Rows[0][1] != "99" {
		t.Fatalf("unexpected rows for dotted key: %v", res1.Rows)
	}

	res2, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: `SELECT * FROM "my key;v1"`})
	if err != nil {
		t.Fatalf("Execute spaced/semicolon key: %v", err)
	}
	if len(res2.Rows) != 1 || res2.Rows[0][0] != "my key;v1" || res2.Rows[0][1] != "hello" {
		t.Fatalf("unexpected rows for spaced/semicolon key: %v", res2.Rows)
	}

	res3, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: `SELECT COUNT(*) FROM "my key;v1"`})
	if err != nil {
		t.Fatalf("Execute COUNT(*) spaced/semicolon key: %v", err)
	}
	if len(res3.Rows) != 1 || res3.Rows[0][0] != int64(1) {
		t.Fatalf("unexpected COUNT(*) rows: %v", res3.Rows)
	}

	// Key named "user.keys" must not be treated as the database "keys" list view
	st, err := drv.GetTableStructure(ctx, "db0", "db0", "user.keys")
	if err != nil {
		t.Fatalf("GetTableStructure('user.keys'): %v", err)
	}
	if st.Name != "user.keys" || len(st.Columns) != 4 {
		t.Fatalf("GetTableStructure('user.keys') misidentified table: %+v", st)
	}
}

func TestExecuteKeysListQueryWithGlobPatterns(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.scanKeys = []string{"user:1", "apikey:abc", "my_session_1", "other"}
	srv.types["user:1"] = "hash"
	srv.types["apikey:abc"] = "string"
	srv.types["my_session_1"] = "string"
	srv.types["other"] = "string"

	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()

	ctx := context.Background()
	cases := []struct {
		sql      string
		wantKeys []string
	}{
		{sql: `SELECT * FROM keys WHERE (key LIKE 'user:*')`, wantKeys: []string{"user:1"}},
		{sql: `SELECT * FROM keys WHERE (key MATCH 'apikey:*')`, wantKeys: []string{"apikey:abc"}},
		{sql: `SELECT * FROM keys WHERE (key LIKE '*session*')`, wantKeys: []string{"my_session_1"}},
		{sql: `SELECT * FROM keys WHERE (key LIKE 'u?er:[0-9]')`, wantKeys: []string{"user:1"}},
		{sql: `SELECT * FROM keys WHERE (type = 'hash')`, wantKeys: []string{"user:1"}},
	}

	for _, tc := range cases {
		res, err := drv.Execute(ctx, driver.QueryRequest{Database: "db0", SQL: tc.sql})
		if err != nil {
			t.Fatalf("Execute(%q): %v", tc.sql, err)
		}
		var got []string
		for _, r := range res.Rows {
			got = append(got, fmt.Sprint(r[0]))
		}
		if !reflect.DeepEqual(got, tc.wantKeys) {
			t.Errorf("Execute(%q) keys = %v, want %v", tc.sql, got, tc.wantKeys)
		}
	}
}

func TestApplyChangesAllCollectionTypes(t *testing.T) {
	srv := newMockRedisServer(t)
	srv.types["myhash"] = "hash"
	srv.types["mylist"] = "list"
	srv.types["myset"] = "set"
	srv.types["myzset"] = "zset"
	srv.types["myjson"] = "ReJSON-RL"
	srv.types["mystream"] = "stream"

	drv, err := NewRedisDriverWithOptions(&goredis.Options{Addr: srv.addr()}, false)
	if err != nil {
		t.Fatalf("NewRedisDriverWithOptions: %v", err)
	}
	defer drv.Close()
	ctx := context.Background()

	// 1. Hash insert & update with field rename
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "myhash", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"field": "f1", "value": "v1"}},
		{Type: "update", PrimaryKey: map[string]any{"field": "f1"}, Changes: map[string]any{"field": "f2"}},
	}); err != nil || n != 2 {
		t.Fatalf("Hash ApplyChanges failed: n=%d err=%v", n, err)
	}

	// 2. List insert & update
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "mylist", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"value": "item1"}},
		{Type: "update", PrimaryKey: map[string]any{"index": 0}, Changes: map[string]any{"value": "item1_edited"}},
	}); err != nil || n != 2 {
		t.Fatalf("List ApplyChanges failed: n=%d err=%v", n, err)
	}

	// 3. Set insert & update
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "myset", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"member": "m1"}},
		{Type: "update", PrimaryKey: map[string]any{"member": "m1"}, Changes: map[string]any{"member": "m2"}},
	}); err != nil || n != 2 {
		t.Fatalf("Set ApplyChanges failed: n=%d err=%v", n, err)
	}

	// 4. ZSet insert & update
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "myzset", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"member": "alice", "score": 100}},
		{Type: "update", PrimaryKey: map[string]any{"member": "alice"}, Changes: map[string]any{"score": 250}},
	}); err != nil || n != 2 {
		t.Fatalf("ZSet ApplyChanges failed: n=%d err=%v", n, err)
	}

	// 5. JSON update (JSON.SET) and invalid JSON rejection
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "myjson", []driver.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"path": "$"}, Changes: map[string]any{"value": `{"a":1}`}},
	}); err != nil || n != 1 {
		t.Fatalf("JSON ApplyChanges failed: n=%d err=%v", n, err)
	}
	if _, err := drv.ApplyChanges(ctx, "db0", "db0", "myjson", []driver.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"path": "$"}, Changes: map[string]any{"value": `{not-json`}},
	}); err == nil {
		t.Fatalf("expected error for invalid JSON value")
	}

	// 6. Stream insert (XADD) and immutable update rejection
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "mystream", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"id": "*", "fields": `{"event":"login"}`}},
	}); err != nil || n != 1 {
		t.Fatalf("Stream insert failed: n=%d err=%v", n, err)
	}
	if _, err := drv.ApplyChanges(ctx, "db0", "db0", "mystream", []driver.RowChange{
		{Type: "update", PrimaryKey: map[string]any{"id": "1-0"}, Changes: map[string]any{"fields": `{"event":"logout"}`}},
	}); err == nil {
		t.Fatalf("expected error for stream in-place update")
	}

	// 7. RediSearch insert
	if n, err := drv.ApplyChanges(ctx, "db0", "db0", "idx:users", []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"_key": "doc:1", "name": "Alice"}},
	}); err != nil || n != 1 {
		t.Fatalf("RediSearch insert failed: n=%d err=%v", n, err)
	}

	// Verify key commands were sent
	recorded := srv.recorded()
	wantCmds := map[string]bool{
		"HSET":     false,
		"HDEL":     false,
		"RPUSH":    false,
		"LSET":     false,
		"SADD":     false,
		"SREM":     false,
		"ZADD":     false,
		"JSON.SET": false,
		"XADD":     false,
	}
	for _, cmd := range recorded {
		upper := strings.ToUpper(cmd[0])
		if _, ok := wantCmds[upper]; ok {
			wantCmds[upper] = true
		}
	}
	for k, seen := range wantCmds {
		if !seen {
			t.Errorf("expected command %s to be sent, recorded=%v", k, recorded)
		}
	}
}

