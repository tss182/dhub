package redis

import (
	"bufio"
	"context"
	"fmt"
	"io"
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
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		case "EXEC":
			inMulti = false
			_, _ = c.Write([]byte("*0\r\n"))
			continue
		case "DISCARD":
			inMulti = false
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		}

		if inMulti {
			_, _ = c.Write([]byte("+QUEUED\r\n"))
			continue
		}

		switch cmd {
		case "SCAN":
			// *2\r\n$1\r\n0\r\n*0\r\n
			_, _ = c.Write([]byte("*2\r\n$1\r\n0\r\n*0\r\n"))
		case "TYPE":
			s.mu.Lock()
			t := s.types[args[1]]
			s.mu.Unlock()
			if t == "" {
				t = "string"
			}
			_, _ = fmt.Fprintf(c, "+%s\r\n", t)
		case "GET":
			_, _ = c.Write([]byte("$-1\r\n"))
		case "SET":
			_, _ = c.Write([]byte("+OK\r\n"))
		case "PTTL", "TTL":
			_, _ = c.Write([]byte(":-1\r\n"))
		case "XDEL", "JSON.DEL", "DEL", "PEXPIRE", "EXPIRE", "PERSIST":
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

