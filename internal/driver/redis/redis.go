package redis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dhub/internal/driver"
	"github.com/redis/go-redis/v9"
)

type RedisDriver struct {
	mu       sync.Mutex
	client   *redis.Client
	opts     *redis.Options
	readOnly bool
	clients  map[int]*redis.Client
}

func NewRedisDriver(opts *redis.Options) (*RedisDriver, error) {
	return NewRedisDriverWithOptions(opts, false)
}

func NewRedisDriverWithOptions(opts *redis.Options, readOnly bool) (*RedisDriver, error) {
	var cp redis.Options
	if opts != nil {
		cp = *opts
	}
	client := redis.NewClient(&cp)
	return &RedisDriver{
		client:   client,
		opts:     &cp,
		readOnly: readOnly,
		clients:  map[int]*redis.Client{cp.DB: client},
	}, nil
}

// clientForDB returns a dedicated *redis.Client for the given logical database
// index, avoiding manual SELECT calls on shared pooled connections.
// When dbNum == 0, go-redis does not emit SELECT 0, keeping Cluster/ACL/cloud
// proxies working.
func (r *RedisDriver) clientForDB(dbNum int) *redis.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clients == nil {
		r.clients = make(map[int]*redis.Client)
	}
	if c, ok := r.clients[dbNum]; ok && c != nil {
		return c
	}
	var cp redis.Options
	if r.opts != nil {
		cp = *r.opts
	}
	cp.DB = dbNum
	c := redis.NewClient(&cp)
	r.clients[dbNum] = c
	return c
}

func (r *RedisDriver) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

func (r *RedisDriver) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var firstErr error
	seen := make(map[*redis.Client]bool)
	for _, c := range r.clients {
		if c != nil && !seen[c] {
			seen[c] = true
			if err := c.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if r.client != nil && !seen[r.client] {
		if err := r.client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ParseDB helper to extract database index (e.g. "db0", "3", "main" -> int)
func ParseDB(database string) int {
	trimmed := strings.TrimSpace(strings.ToLower(database))
	trimmed = strings.TrimPrefix(trimmed, "db")
	if idx, err := strconv.Atoi(trimmed); err == nil && idx >= 0 {
		return idx
	}
	return 0
}

func (r *RedisDriver) ServerVersion(ctx context.Context) (string, error) {
	info, err := r.client.Info(ctx, "server").Result()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "redis_version:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "redis_version:")), nil
		}
	}
	return "", nil
}

func (r *RedisDriver) ListDatabases(ctx context.Context) ([]string, error) {
	count := 16
	if cfg, err := r.client.ConfigGet(ctx, "databases").Result(); err == nil {
		if raw, ok := cfg["databases"]; ok {
			if n, nErr := strconv.Atoi(strings.TrimSpace(raw)); nErr == nil && n > 0 {
				if n > 256 {
					n = 256
				}
				count = n
			}
		}
	} else if info, iErr := r.client.Info(ctx, "cluster").Result(); iErr == nil {
		if strings.Contains(info, "cluster_enabled:1") {
			count = 1
		}
	}
	dbs := make([]string, 0, count)
	for i := 0; i < count; i++ {
		dbs = append(dbs, fmt.Sprintf("db%d", i))
	}
	return dbs, nil
}

func (r *RedisDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	return []string{database}, nil
}

func (r *RedisDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	dbNum := ParseDB(database)
	conn := r.clientForDB(dbNum)

	var keys []string
	var cursor uint64
	for {
		var batch []string
		var err error
		batch, cursor, err = conn.Scan(ctx, cursor, "*", 250).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		if cursor == 0 || len(keys) >= 1000 {
			break
		}
	}
	sort.Strings(keys)

	if len(keys) == 0 {
		ftObjects := r.listRediSearchIndices(ctx, conn, database)
		if len(ftObjects) > 0 {
			return ftObjects, nil
		}
		return []driver.ObjectSummary{}, nil
	}

	pipe := conn.Pipeline()
	typeCmds := make(map[string]*redis.StatusCmd, len(keys))
	ttlCmds := make(map[string]*redis.DurationCmd, len(keys))
	for _, k := range keys {
		typeCmds[k] = pipe.Type(ctx, k)
		ttlCmds[k] = pipe.PTTL(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	var objects []driver.ObjectSummary
	for _, k := range keys {
		kType := "string"
		if cmd, ok := typeCmds[k]; ok && cmd.Err() == nil && cmd.Val() != "" {
			kType = cmd.Val()
		}

		comment := ""
		if cmd, ok := ttlCmds[k]; ok && cmd.Err() == nil {
			dur := cmd.Val()
			if dur == -1 {
				comment = "no ttl"
			} else if dur == -2 {
				comment = "expired"
			} else {
				comment = fmt.Sprintf("ttl: %s", formatRedisTTL(dur))
			}
		}

		objects = append(objects, driver.ObjectSummary{
			Schema:      database,
			Name:        k,
			Type:        kType,
			RowEstimate: 1,
			Comment:     comment,
		})
	}

	ftObjects := r.listRediSearchIndices(ctx, conn, database)
	objects = append(ftObjects, objects...)

	return objects, nil
}

func (r *RedisDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	dbNum := ParseDB(database)
	conn := r.clientForDB(dbNum)

	if table == "keys" || table == "*" {
		return &driver.TableStructure{
			Schema: database,
			Name:   "keys",
			Columns: []driver.ColumnMeta{
				{Name: "key", DataType: "string", RawType: "string", IsPrimaryKey: true},
				{Name: "type", DataType: "string", RawType: "string"},
				{Name: "ttl", DataType: "string", RawType: "string"},
				{Name: "size", DataType: "integer", RawType: "integer"},
				{Name: "value", DataType: "string", RawType: "string"},
			},
			PrimaryKeys: []string{"key"},
			ForeignKeys: []driver.ForeignKeyMeta{},
			Indexes:     []driver.IndexMeta{},
			Comment:     fmt.Sprintf("Redis Keys (%s)", database),
		}, nil
	}

	kType, _ := conn.Type(ctx, table).Result()
	if kType == "" || kType == "none" {
		if ftStruct, ftErr := r.getRediSearchStructure(ctx, conn, database, table); ftErr == nil {
			return ftStruct, nil
		}
		kType = "string"
	}

	structure := &driver.TableStructure{
		Schema:      database,
		Name:        table,
		Columns:     []driver.ColumnMeta{},
		PrimaryKeys: []string{},
		ForeignKeys: []driver.ForeignKeyMeta{},
		Indexes:     []driver.IndexMeta{},
		Comment:     fmt.Sprintf("Redis Key (%s)", kType),
	}

	switch kType {
	case "hash":
		structure.Columns = []driver.ColumnMeta{
			{Name: "field", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
		}
		structure.PrimaryKeys = []string{"field"}
	case "list":
		structure.Columns = []driver.ColumnMeta{
			{Name: "index", DataType: "integer", RawType: "integer", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
		}
		structure.PrimaryKeys = []string{"index"}
	case "set":
		structure.Columns = []driver.ColumnMeta{
			{Name: "member", DataType: "string", RawType: "string", IsPrimaryKey: true},
		}
		structure.PrimaryKeys = []string{"member"}
	case "zset":
		structure.Columns = []driver.ColumnMeta{
			{Name: "member", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "score", DataType: "float", RawType: "float"},
		}
		structure.PrimaryKeys = []string{"member"}
	case "stream":
		structure.Columns = []driver.ColumnMeta{
			{Name: "id", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "fields", DataType: "json", RawType: "json"},
		}
		structure.PrimaryKeys = []string{"id"}
	case "ReJSON-RL", "json":
		structure.Columns = []driver.ColumnMeta{
			{Name: "path", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "json", RawType: "json"},
		}
		structure.PrimaryKeys = []string{"path"}
	default:
		structure.Columns = []driver.ColumnMeta{
			{Name: "key", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
			{Name: "type", DataType: "string", RawType: "string"},
			{Name: "ttl", DataType: "string", RawType: "string"},
		}
		structure.PrimaryKeys = []string{"key"}
	}

	return structure, nil
}

var (
	pseudoSelectPrefixRegex = regexp.MustCompile(`(?i)^\s*SELECT\s+(COUNT\(\*\)|\*)\s+FROM\s+`)
	redisDBPrefixRegex      = regexp.MustCompile(`(?i)^db\d+$`)
)

// scanQuotedSegment reads a leading quoted identifier ("...", `...`, or '...')
// and returns the unquoted content, the remaining string, and whether a valid
// quoted segment was found.
func scanQuotedSegment(s string) (string, string, bool) {
	if s == "" {
		return "", s, false
	}
	quote := s[0]
	if quote != '"' && quote != '`' && quote != '\'' {
		return "", s, false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if ch == quote {
			if i+1 < len(s) && s[i+1] == quote {
				b.WriteByte(quote)
				i++
				continue
			}
			return b.String(), s[i+1:], true
		}
		b.WriteByte(ch)
	}
	return "", s, false
}

// parsePseudoSelect parses a pseudo-SQL SELECT * FROM <table> or SELECT COUNT(*) FROM <table>
// while preserving dots, spaces, and semicolons inside quoted table/key identifiers.
func parsePseudoSelect(rawSQL string) (isCount bool, tableExpr string, ok bool) {
	loc := pseudoSelectPrefixRegex.FindStringSubmatchIndex(rawSQL)
	if loc == nil {
		return false, "", false
	}
	isCount = strings.EqualFold(rawSQL[loc[2]:loc[3]], "COUNT(*)")
	rest := strings.TrimSpace(rawSQL[loc[1]:])
	if rest == "" {
		return false, "", false
	}

	var expr strings.Builder
	readSegment := func(s string) (seg string, rem string) {
		if s == "" {
			return "", ""
		}
		if s[0] == '"' || s[0] == '`' || s[0] == '\'' {
			if _, after, closed := scanQuotedSegment(s); closed {
				consumed := len(s) - len(after)
				return s[:consumed], after
			}
		}
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case ' ', '\t', '\r', '\n', ';', '(', '.':
				return s[:i], s[i:]
			}
		}
		return s, ""
	}

	seg, rem := readSegment(rest)
	if seg == "" {
		return false, "", false
	}
	expr.WriteString(seg)
	for strings.HasPrefix(rem, ".") {
		nextSeg, nextRem := readSegment(rem[1:])
		if nextSeg == "" {
			break
		}
		expr.WriteByte('.')
		expr.WriteString(nextSeg)
		rem = nextRem
	}
	return isCount, expr.String(), true
}

func extractKeyName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw[0] == '"' || raw[0] == '`' || raw[0] == '\'' {
		if token, rest, ok := scanQuotedSegment(raw); ok {
			rest = strings.TrimSpace(rest)
			if rest == "" {
				return token
			}
			if strings.HasPrefix(rest, ".") && redisDBPrefixRegex.MatchString(token) {
				rem := strings.TrimSpace(rest[1:])
				if t2, _, ok2 := scanQuotedSegment(rem); ok2 {
					return t2
				}
				return strings.Trim(rem, "\"`'")
			}
			return token
		}
	}
	if dotIdx := strings.IndexByte(raw, '.'); dotIdx != -1 {
		prefix := raw[:dotIdx]
		if redisDBPrefixRegex.MatchString(prefix) {
			rem := strings.TrimSpace(raw[dotIdx+1:])
			if t2, _, ok2 := scanQuotedSegment(rem); ok2 {
				return t2
			}
			return strings.Trim(rem, "\"`'")
		}
	}
	return strings.Trim(raw, "\"`'")
}

func isBlockingConsoleCommand(cmd string) bool {
	switch cmd {
	case "SUBSCRIBE", "PSUBSCRIBE", "SSUBSCRIBE", "MONITOR", "SYNC", "PSYNC":
		return true
	default:
		return false
	}
}

func isStatefulRedisCommand(cmd string) bool {
	switch cmd {
	case "MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH",
		"SELECT", "AUTH", "HELLO", "CLIENT", "RESET", "READONLY", "READWRITE":
		return true
	default:
		return false
	}
}

func (r *RedisDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	start := time.Now()
	dbNum := ParseDB(req.Database)
	conn := r.clientForDB(dbNum)

	rawSQL := strings.TrimSpace(req.SQL)
	if rawSQL == "" {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{},
			Rows:        [][]any{},
			ElapsedMs:   0,
		}, nil
	}
	if r.readOnly {
		if unsafeStmt, safe := driver.ValidateReadOnlyScript(rawSQL, "redis"); !safe {
			return nil, fmt.Errorf("connection is in read-only mode (blocked: %s)", driver.TruncateSQL(unsafeStmt, 60))
		}
	}

	// 1. Check for Pseudo-SQL SELECT COUNT(*) FROM <table> or SELECT * FROM <table>
	if isCount, tableExpr, ok := parsePseudoSelect(rawSQL); ok {
		key := extractKeyName(tableExpr)
		if !isCount {
			return r.executeTableQuery(ctx, conn, req, key, start)
		}
		count := int64(0)
		if key == "keys" || key == "*" {
			count, _ = conn.DBSize(ctx).Result()
		} else {
			kType, _ := conn.Type(ctx, key).Result()
			switch kType {
			case "hash":
				count, _ = conn.HLen(ctx, key).Result()
			case "list":
				count, _ = conn.LLen(ctx, key).Result()
			case "set":
				count, _ = conn.SCard(ctx, key).Result()
			case "zset":
				count, _ = conn.ZCard(ctx, key).Result()
			case "stream":
				count, _ = conn.XLen(ctx, key).Result()
			case "string", "ReJSON-RL", "json":
				count = 1
			default:
				if ftCount, ok := r.countRediSearchIndex(ctx, conn, key); ok {
					count = ftCount
				}
			}
		}

		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns: []driver.ColumnMeta{
				{Name: "count", DataType: "int8", RawType: "int8"},
			},
			Rows:         [][]any{{count}},
			RowsAffected: 1,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	// 3. Otherwise treat as Redis command(s) (split by newlines or semicolons)
	lines := splitRedisStatements(rawSQL)
	if len(lines) == 0 {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{},
			Rows:        [][]any{},
			ElapsedMs:   0,
		}, nil
	}

	var execDo func(context.Context, ...any) *redis.Cmd
	execDo = conn.Do

	type parsedLine struct {
		raw  string
		args []any
	}
	hasStateful := false
	parsed := make([]parsedLine, 0, len(lines))
	for _, line := range lines {
		args := ParseRedisCommandArgs(line)
		if len(args) == 0 {
			continue
		}
		cmdName := strings.ToUpper(fmt.Sprint(args[0]))
		if isBlockingConsoleCommand(cmdName) {
			return nil, fmt.Errorf("command %s is not supported in Query Console (use the Pub/Sub or streaming panel instead)", cmdName)
		}
		if isStatefulRedisCommand(cmdName) {
			hasStateful = true
		}
		parsed = append(parsed, parsedLine{raw: line, args: args})
	}
	if len(parsed) == 0 {
		return &driver.QueryResult{
			ExecutionID: req.ExecutionID,
			Columns:     []driver.ColumnMeta{},
			Rows:        [][]any{},
			ElapsedMs:   0,
		}, nil
	}

	if hasStateful {
		// EphemeralConn discards the underlying socket on Close instead of
		// returning it to the pool, preventing MULTI/SELECT/AUTH state leaks.
		eConn := conn.EphemeralConn()
		defer eConn.Close()
		execDo = eConn.Do
	}

	var allResults []driver.StatementResult
	var lastCols []driver.ColumnMeta
	var lastRows [][]any
	var lastAffected int64
	var lastErr string
	inMulti := false

	for _, pl := range parsed {
		line := pl.raw
		args := pl.args

		cmdStart := time.Now()
		cmdName := strings.ToUpper(fmt.Sprint(args[0]))
		if cmdName == "MULTI" {
			inMulti = true
		} else if cmdName == "EXEC" || cmdName == "DISCARD" || cmdName == "RESET" {
			inMulti = false
		}
		if cmdName == "FT.SEARCH" {
			strArgs := make([]string, len(args))
			for i, a := range args {
				strArgs[i] = fmt.Sprint(a)
			}
			args = encodeVectorParamsIfPresent(strArgs)
		}

		res, err := execDo(ctx, args...).Result()
		var cols []driver.ColumnMeta
		var rows [][]any
		var affected int64
		var errMsg string
		if cmdName == "FT.SEARCH" && err == nil {
			idxName := ""
			if len(args) > 1 {
				idxName = fmt.Sprint(args[1])
			}
			qr := ftSearchResultToQueryResult(req.ExecutionID, req.Database, idxName, res, time.Since(cmdStart).Milliseconds())
			cols = qr.Columns
			rows = qr.Rows
			affected = qr.RowsAffected
		} else {
			cols, rows, affected, errMsg = formatRedisResult(args[0].(string), res, err)
		}

		stmtRes := driver.StatementResult{
			SQL:          line,
			Columns:      cols,
			Rows:         rows,
			RowsAffected: affected,
			ElapsedMs:    time.Since(cmdStart).Milliseconds(),
			Error:        errMsg,
		}
		allResults = append(allResults, stmtRes)

		lastCols = cols
		lastRows = rows
		lastAffected = affected
		lastErr = errMsg
	}

	if inMulti {
		warnMsg := "MULTI transaction was not committed (missing EXEC/DISCARD); ephemeral connection closed and queued commands were discarded"
		allResults = append(allResults, driver.StatementResult{
			SQL:   "-- transaction cleanup",
			Error: warnMsg,
		})
	}

	return &driver.QueryResult{
		ExecutionID:  req.ExecutionID,
		Columns:      lastCols,
		Rows:         lastRows,
		RowsAffected: lastAffected,
		ElapsedMs:    time.Since(start).Milliseconds(),
		Error:        lastErr,
		Results:      allResults,
	}, nil
}

func (r *RedisDriver) executeTableQuery(ctx context.Context, conn *redis.Client, req driver.QueryRequest, key string, start time.Time) (*driver.QueryResult, error) {
	if key == "keys" || key == "*" {
		return r.executeKeysListQuery(ctx, conn, req, start)
	}

	kType, _ := conn.Type(ctx, key).Result()
	if kType == "" || kType == "none" {
		if ftRes, ftErr := r.executeRediSearchBrowse(ctx, conn, req, key, start); ftErr == nil {
			return ftRes, nil
		}
	}

	var cols []driver.ColumnMeta
	var rows [][]any
	var pks []string

	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	switch kType {
	case "hash":
		cols = []driver.ColumnMeta{
			{Name: "field", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
		}
		pks = []string{"field"}
		const maxFullScanThreshold = 1000
		hLen, hLenErr := conn.HLen(ctx, key).Result()
		if hLenErr == nil && hLen > maxFullScanThreshold {
			var cursor uint64
			needed := offset + limit
			type kv struct{ k, v string }
			var collected []kv
			for {
				keysVals, nextCursor, scanErr := conn.HScan(ctx, key, cursor, "*", 250).Result()
				if scanErr != nil {
					break
				}
				for i := 0; i+1 < len(keysVals); i += 2 {
					collected = append(collected, kv{k: keysVals[i], v: keysVals[i+1]})
				}
				cursor = nextCursor
				if cursor == 0 || len(collected) >= needed {
					break
				}
			}
			end := offset + limit
			if end > len(collected) {
				end = len(collected)
			}
			if offset < len(collected) {
				for _, item := range collected[offset:end] {
					rows = append(rows, []any{item.k, item.v})
				}
			}
		} else {
			fields, err := conn.HGetAll(ctx, key).Result()
			if err == nil {
				sortedKeys := make([]string, 0, len(fields))
				for f := range fields {
					sortedKeys = append(sortedKeys, f)
				}
				sort.Strings(sortedKeys)
				end := offset + limit
				if end > len(sortedKeys) {
					end = len(sortedKeys)
				}
				if offset < len(sortedKeys) {
					for _, f := range sortedKeys[offset:end] {
						rows = append(rows, []any{f, fields[f]})
					}
				}
			}
		}

	case "list":
		cols = []driver.ColumnMeta{
			{Name: "index", DataType: "integer", RawType: "integer", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
		}
		pks = []string{"index"}
		stop := int64(offset + limit - 1)
		items, err := conn.LRange(ctx, key, int64(offset), stop).Result()
		if err == nil {
			for i, val := range items {
				rows = append(rows, []any{int64(offset + i), val})
			}
		}

	case "set":
		cols = []driver.ColumnMeta{
			{Name: "member", DataType: "string", RawType: "string", IsPrimaryKey: true},
		}
		pks = []string{"member"}
		const maxFullSetThreshold = 1000
		sCard, sCardErr := conn.SCard(ctx, key).Result()
		if sCardErr == nil && sCard > maxFullSetThreshold {
			var cursor uint64
			needed := offset + limit
			var collected []string
			for {
				batch, nextCursor, scanErr := conn.SScan(ctx, key, cursor, "*", 250).Result()
				if scanErr != nil {
					break
				}
				collected = append(collected, batch...)
				cursor = nextCursor
				if cursor == 0 || len(collected) >= needed {
					break
				}
			}
			end := offset + limit
			if end > len(collected) {
				end = len(collected)
			}
			if offset < len(collected) {
				for _, m := range collected[offset:end] {
					rows = append(rows, []any{m})
				}
			}
		} else {
			members, err := conn.SMembers(ctx, key).Result()
			if err == nil {
				sort.Strings(members)
				end := offset + limit
				if end > len(members) {
					end = len(members)
				}
				if offset < len(members) {
					for _, m := range members[offset:end] {
						rows = append(rows, []any{m})
					}
				}
			}
		}

	case "zset":
		cols = []driver.ColumnMeta{
			{Name: "member", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "score", DataType: "float", RawType: "float"},
		}
		pks = []string{"member"}
		stop := int64(offset + limit - 1)
		items, err := conn.ZRangeWithScores(ctx, key, int64(offset), stop).Result()
		if err == nil {
			for _, item := range items {
				rows = append(rows, []any{item.Member, item.Score})
			}
		}

	case "stream":
		cols = []driver.ColumnMeta{
			{Name: "id", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "fields", DataType: "json", RawType: "json"},
		}
		pks = []string{"id"}
		msgs, err := conn.XRangeN(ctx, key, "-", "+", int64(offset+limit)).Result()
		if err == nil && offset < len(msgs) {
			for _, msg := range msgs[offset:] {
				fieldsBytes, _ := json.Marshal(msg.Values)
				rows = append(rows, []any{msg.ID, string(fieldsBytes)})
			}
		}

	case "ReJSON-RL", "json":
		cols = []driver.ColumnMeta{
			{Name: "path", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "json", RawType: "json"},
		}
		pks = []string{"path"}
		jsonVal, err := conn.Do(ctx, "JSON.GET", key, "$").Text()
		if err != nil {
			jsonVal, err = conn.Do(ctx, "JSON.GET", key).Text()
		}
		if err == nil {
			rows = append(rows, []any{"$", jsonVal})
		}

	default: // string or single key view
		cols = []driver.ColumnMeta{
			{Name: "key", DataType: "string", RawType: "string", IsPrimaryKey: true},
			{Name: "value", DataType: "string", RawType: "string"},
			{Name: "type", DataType: "string", RawType: "string"},
			{Name: "ttl", DataType: "string", RawType: "string"},
		}
		pks = []string{"key"}
		val, _ := conn.Get(ctx, key).Result()
		ttl, _ := conn.PTTL(ctx, key).Result()
		ttlStr := "no ttl"
		if ttl > 0 {
			ttlStr = formatRedisTTL(ttl)
		}
		if val != "" || kType != "none" {
			rows = append(rows, []any{key, val, kType, ttlStr})
		}
	}

	return &driver.QueryResult{
		ExecutionID:  req.ExecutionID,
		Columns:      cols,
		Rows:         rows,
		RowsAffected: int64(len(rows)),
		ElapsedMs:    time.Since(start).Milliseconds(),
		IsEditable:   true,
		SourceSchema: req.Database,
		SourceTable:  key,
		PrimaryKeys:  pks,
	}, nil
}

var (
	keyWherePatternRegex  = regexp.MustCompile(`(?i)\bkey\s+(?:MATCH|LIKE|=)\s*['"]([^'"]+)['"]`)
	typeWherePatternRegex = regexp.MustCompile(`(?i)\btype\s*=\s*['"]([^'"]+)['"]`)
	scanWherePatternRegex = regexp.MustCompile(`(?i)(?:MATCH|LIKE|=)\s*['"]([^'"]+)['"]`)
	bareWherePatternRegex = regexp.MustCompile(`(?i)WHERE\s*\(\s*([^\s)]+)\s*\)`)
)

func normalizeScanGlob(p string) string {
	p = strings.ReplaceAll(p, "%", "*")
	if !strings.ContainsAny(p, "*?[") {
		p = "*" + p + "*"
	}
	return p
}

func extractScanFilters(rawSQL string) (scanPattern string, typeFilter string) {
	scanPattern = "*"
	if !strings.Contains(strings.ToUpper(rawSQL), "WHERE") {
		return scanPattern, ""
	}
	if m := typeWherePatternRegex.FindStringSubmatch(rawSQL); len(m) > 1 && m[1] != "" {
		typeFilter = strings.TrimSpace(m[1])
	}
	if m := keyWherePatternRegex.FindStringSubmatch(rawSQL); len(m) > 1 && m[1] != "" {
		return normalizeScanGlob(m[1]), typeFilter
	}
	if typeFilter == "" {
		if m := scanWherePatternRegex.FindStringSubmatch(rawSQL); len(m) > 1 && m[1] != "" {
			return normalizeScanGlob(m[1]), ""
		}
		if m := bareWherePatternRegex.FindStringSubmatch(rawSQL); len(m) > 1 && m[1] != "" {
			p := strings.Trim(m[1], `"'`)
			if p != "" && !strings.EqualFold(p, "key") && !strings.EqualFold(p, "keys") {
				return normalizeScanGlob(p), ""
			}
		}
	}
	return scanPattern, typeFilter
}

func extractScanPattern(rawSQL string) string {
	p, _ := extractScanFilters(rawSQL)
	return p
}

// matchRedisGlob matches a string against a Redis-style glob pattern (*, ?, [abc], [a-z], [^a-z], \x).
func matchRedisGlob(pattern, s string) bool {
	pRunes := []rune(pattern)
	sRunes := []rune(s)
	return matchRedisGlobRunes(pRunes, sRunes)
}

func matchRedisGlobRunes(p, s []rune) bool {
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for len(p) > 1 && p[1] == '*' {
				p = p[1:]
			}
			if len(p) == 1 {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if matchRedisGlobRunes(p[1:], s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if len(s) == 0 {
				return false
			}
			p = p[1:]
			s = s[1:]
		case '[':
			if len(s) == 0 {
				return false
			}
			end := -1
			for i := 1; i < len(p); i++ {
				if p[i] == '\\' && i+1 < len(p) {
					i++
					continue
				}
				if p[i] == ']' {
					end = i
					break
				}
			}
			if end == -1 {
				if s[0] != '[' {
					return false
				}
				p = p[1:]
				s = s[1:]
				continue
			}
			class := p[1:end]
			negated := false
			if len(class) > 0 && (class[0] == '^' || class[0] == '!') {
				negated = true
				class = class[1:]
			}
			matched := false
			ch := s[0]
			for i := 0; i < len(class); i++ {
				c := class[i]
				if c == '\\' && i+1 < len(class) {
					i++
					c = class[i]
				}
				if i+2 < len(class) && class[i+1] == '-' {
					hi := class[i+2]
					if ch >= c && ch <= hi {
						matched = true
					}
					i += 2
				} else if ch == c {
					matched = true
				}
			}
			if negated {
				matched = !matched
			}
			if !matched {
				return false
			}
			p = p[end+1:]
			s = s[1:]
		case '\\':
			if len(p) > 1 {
				p = p[1:]
			}
			if len(s) == 0 || s[0] != p[0] {
				return false
			}
			p = p[1:]
			s = s[1:]
		default:
			if len(s) == 0 || s[0] != p[0] {
				return false
			}
			p = p[1:]
			s = s[1:]
		}
	}
	return len(s) == 0
}

func (r *RedisDriver) executeKeysListQuery(ctx context.Context, conn *redis.Client, req driver.QueryRequest, start time.Time) (*driver.QueryResult, error) {
	cols := []driver.ColumnMeta{
		{Name: "key", DataType: "string", RawType: "string", IsPrimaryKey: true},
		{Name: "type", DataType: "string", RawType: "string"},
		{Name: "ttl", DataType: "string", RawType: "string"},
		{Name: "size", DataType: "integer", RawType: "integer"},
		{Name: "value", DataType: "string", RawType: "string"},
	}
	pks := []string{"key"}

	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	scanPattern, typeFilter := extractScanFilters(req.SQL)
	var allKeys []string
	var cursor uint64
	needsTypeFilter := false
	useScanType := typeFilter != ""
	for {
		var batch []string
		var err error
		if useScanType {
			batch, cursor, err = conn.ScanType(ctx, cursor, scanPattern, 500, typeFilter).Result()
			if err != nil {
				// Fallback for Redis < 6.0 or servers without SCAN TYPE support
				useScanType = false
				needsTypeFilter = true
				cursor = 0
				allKeys = nil
				continue
			}
		} else {
			batch, cursor, err = conn.Scan(ctx, cursor, scanPattern, 500).Result()
			if err != nil {
				return nil, err
			}
		}
		allKeys = append(allKeys, batch...)
		if cursor == 0 || len(allKeys) >= 10000 {
			break
		}
	}
	sort.Strings(allKeys)

	// In-memory glob filter (handles case-insensitive LIKE and servers returning a superset)
	if scanPattern != "" && scanPattern != "*" {
		lowerPattern := strings.ToLower(scanPattern)
		filtered := make([]string, 0, len(allKeys))
		for _, k := range allKeys {
			if matchRedisGlob(lowerPattern, strings.ToLower(k)) {
				filtered = append(filtered, k)
			}
		}
		allKeys = filtered
	}
	if needsTypeFilter && len(allKeys) > 0 {
		typePipe := conn.Pipeline()
		tCmds := make(map[string]*redis.StatusCmd, len(allKeys))
		for _, k := range allKeys {
			tCmds[k] = typePipe.Type(ctx, k)
		}
		_, _ = typePipe.Exec(ctx)
		filtered := make([]string, 0, len(allKeys))
		for _, k := range allKeys {
			if cmd, ok := tCmds[k]; ok && cmd.Err() == nil && strings.EqualFold(cmd.Val(), typeFilter) {
				filtered = append(filtered, k)
			}
		}
		allKeys = filtered
	}

	end := offset + limit
	if end > len(allKeys) {
		end = len(allKeys)
	}

	var pageKeys []string
	if offset < len(allKeys) {
		pageKeys = allKeys[offset:end]
	}

	if len(pageKeys) == 0 {
		return &driver.QueryResult{
			ExecutionID:  req.ExecutionID,
			Columns:      cols,
			Rows:         [][]any{},
			RowsAffected: 0,
			ElapsedMs:    time.Since(start).Milliseconds(),
			IsEditable:   true,
			SourceSchema: req.Database,
			SourceTable:  "keys",
			PrimaryKeys:  pks,
		}, nil
	}

	pipe := conn.Pipeline()
	typeCmds := make(map[string]*redis.StatusCmd, len(pageKeys))
	ttlCmds := make(map[string]*redis.DurationCmd, len(pageKeys))
	for _, k := range pageKeys {
		typeCmds[k] = pipe.Type(ctx, k)
		ttlCmds[k] = pipe.PTTL(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	pipe2 := conn.Pipeline()
	valCmds := make(map[string]*redis.StringCmd, len(pageKeys))
	hLenCmds := make(map[string]*redis.IntCmd, len(pageKeys))
	lLenCmds := make(map[string]*redis.IntCmd, len(pageKeys))
	sCardCmds := make(map[string]*redis.IntCmd, len(pageKeys))
	zCardCmds := make(map[string]*redis.IntCmd, len(pageKeys))

	for _, k := range pageKeys {
		kType := "string"
		if cmd, ok := typeCmds[k]; ok && cmd.Err() == nil && cmd.Val() != "" {
			kType = cmd.Val()
		}
		switch kType {
		case "string":
			valCmds[k] = pipe2.Get(ctx, k)
		case "hash":
			hLenCmds[k] = pipe2.HLen(ctx, k)
		case "list":
			lLenCmds[k] = pipe2.LLen(ctx, k)
		case "set":
			sCardCmds[k] = pipe2.SCard(ctx, k)
		case "zset":
			zCardCmds[k] = pipe2.ZCard(ctx, k)
		}
	}
	_, _ = pipe2.Exec(ctx)

	var rows [][]any
	for _, k := range pageKeys {
		kType := "string"
		if cmd, ok := typeCmds[k]; ok && cmd.Err() == nil && cmd.Val() != "" {
			kType = cmd.Val()
		}

		ttlStr := "no ttl"
		if cmd, ok := ttlCmds[k]; ok && cmd.Err() == nil {
			ttlStr = formatRedisTTL(cmd.Val())
		}

		size := int64(0)
		valStr := ""
		switch kType {
		case "string":
			if cmd, ok := valCmds[k]; ok && cmd.Err() == nil {
				valStr = cmd.Val()
				size = int64(len(valStr))
			}
		case "hash":
			if cmd, ok := hLenCmds[k]; ok && cmd.Err() == nil {
				size = cmd.Val()
				valStr = fmt.Sprintf("(%d fields)", size)
			}
		case "list":
			if cmd, ok := lLenCmds[k]; ok && cmd.Err() == nil {
				size = cmd.Val()
				valStr = fmt.Sprintf("(%d items)", size)
			}
		case "set":
			if cmd, ok := sCardCmds[k]; ok && cmd.Err() == nil {
				size = cmd.Val()
				valStr = fmt.Sprintf("(%d members)", size)
			}
		case "zset":
			if cmd, ok := zCardCmds[k]; ok && cmd.Err() == nil {
				size = cmd.Val()
				valStr = fmt.Sprintf("(%d members)", size)
			}
		default:
			valStr = fmt.Sprintf("(%s)", kType)
		}

		rows = append(rows, []any{k, kType, ttlStr, size, valStr})
	}

	return &driver.QueryResult{
		ExecutionID:  req.ExecutionID,
		Columns:      cols,
		Rows:         rows,
		RowsAffected: int64(len(rows)),
		ElapsedMs:    time.Since(start).Milliseconds(),
		IsEditable:   true,
		SourceSchema: req.Database,
		SourceTable:  "keys",
		PrimaryKeys:  pks,
	}, nil
}

func toJSONSafeRedisValue(v any) any {
	switch val := v.(type) {
	case nil:
		return nil
	case float64:
		if math.IsInf(val, 1) {
			return "+inf"
		}
		if math.IsInf(val, -1) {
			return "-inf"
		}
		if math.IsNaN(val) {
			return "nan"
		}
		return val
	case *big.Int:
		if val == nil {
			return nil
		}
		return val.String()
	case map[any]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[fmt.Sprint(k)] = toJSONSafeRedisValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = toJSONSafeRedisValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = toJSONSafeRedisValue(item)
		}
		return out
	default:
		return v
	}
}

func formatNestedRedisValue(v any) string {
	switch val := v.(type) {
	case nil:
		return "(nil)"
	case string:
		return val
	case []byte:
		return string(val)
	case int, int64, uint64, bool:
		return fmt.Sprint(val)
	case float64:
		if math.IsInf(val, 1) {
			return "+inf"
		}
		if math.IsInf(val, -1) {
			return "-inf"
		}
		if math.IsNaN(val) {
			return "nan"
		}
		return strconv.FormatFloat(val, 'g', -1, 64)
	case *big.Int:
		if val == nil {
			return "(nil)"
		}
		return val.String()
	case []any, map[any]any, map[string]any, map[string]string:
		if b, err := json.Marshal(toJSONSafeRedisValue(val)); err == nil {
			return string(b)
		}
		return fmt.Sprint(val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func formatRedisResult(cmd string, res any, err error) ([]driver.ColumnMeta, [][]any, int64, string) {
	if err != nil {
		if err == redis.Nil {
			return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"(nil)"}}, 0, ""
		}
		return []driver.ColumnMeta{{Name: "Error", DataType: "string"}}, nil, 0, err.Error()
	}

	switch v := res.(type) {
	case string:
		if strings.EqualFold(cmd, "INFO") {
			var rows [][]any
			lines := strings.Split(v, "\n")
			currentSection := "General"
			for _, l := range lines {
				l = strings.TrimSpace(l)
				if l == "" {
					continue
				}
				if strings.HasPrefix(l, "#") {
					currentSection = strings.TrimSpace(strings.TrimPrefix(l, "#"))
					continue
				}
				if idx := strings.Index(l, ":"); idx != -1 {
					k := strings.TrimSpace(l[:idx])
					val := strings.TrimSpace(l[idx+1:])
					rows = append(rows, []any{currentSection, k, val})
				}
			}
			return []driver.ColumnMeta{
				{Name: "Section", DataType: "string"},
				{Name: "Property", DataType: "string"},
				{Name: "Value", DataType: "string"},
			}, rows, int64(len(rows)), ""
		}
		return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{v}}, 1, ""
	case int64:
		return []driver.ColumnMeta{{Name: "Result", DataType: "int64"}}, [][]any{{v}}, v, ""
	case float64:
		if math.IsInf(v, 1) {
			return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"+inf"}}, 1, ""
		}
		if math.IsInf(v, -1) {
			return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"-inf"}}, 1, ""
		}
		if math.IsNaN(v) {
			return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"nan"}}, 1, ""
		}
		return []driver.ColumnMeta{{Name: "Result", DataType: "float64"}}, [][]any{{v}}, 1, ""
	case *big.Int:
		if v == nil {
			return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"(nil)"}}, 0, ""
		}
		return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{v.String()}}, 1, ""
	case bool:
		return []driver.ColumnMeta{{Name: "Result", DataType: "boolean"}}, [][]any{{v}}, 1, ""
	case []any:
		upperCmd := strings.ToUpper(cmd)
		if (upperCmd == "SCAN" || upperCmd == "HSCAN" || upperCmd == "SSCAN" || upperCmd == "ZSCAN") && len(v) == 2 {
			if items, ok := v[1].([]any); ok {
				cursorStr := fmt.Sprint(v[0])
				rows := make([][]any, 0, len(items))
				for i, item := range items {
					rows = append(rows, []any{cursorStr, i + 1, formatNestedRedisValue(item)})
				}
				return []driver.ColumnMeta{
					{Name: "Cursor", DataType: "string"},
					{Name: "#", DataType: "integer"},
					{Name: "Member/Key", DataType: "string"},
				}, rows, int64(len(rows)), ""
			}
		}

		// If command produces key-value pairs (like HGETALL or CONFIG GET) and even count
		if (upperCmd == "HGETALL" || upperCmd == "CONFIG") && len(v)%2 == 0 {
			var rows [][]any
			for i := 0; i < len(v); i += 2 {
				rows = append(rows, []any{formatNestedRedisValue(v[i]), formatNestedRedisValue(v[i+1])})
			}
			return []driver.ColumnMeta{
				{Name: "Key", DataType: "string"},
				{Name: "Value", DataType: "string"},
			}, rows, int64(len(rows)), ""
		}

		var rows [][]any
		for i, item := range v {
			rows = append(rows, []any{i + 1, formatNestedRedisValue(item)})
		}
		return []driver.ColumnMeta{
			{Name: "#", DataType: "integer"},
			{Name: "Value", DataType: "string"},
		}, rows, int64(len(rows)), ""

	case map[any]any:
		keys := make([]string, 0, len(v))
		strMap := make(map[string]any, len(v))
		for k, val := range v {
			ks := fmt.Sprint(k)
			keys = append(keys, ks)
			strMap[ks] = val
		}
		sort.Strings(keys)
		rows := make([][]any, 0, len(keys))
		for _, k := range keys {
			rows = append(rows, []any{k, formatNestedRedisValue(strMap[k])})
		}
		return []driver.ColumnMeta{
			{Name: "Key", DataType: "string"},
			{Name: "Value", DataType: "string"},
		}, rows, int64(len(rows)), ""

	case map[string]string:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		rows := make([][]any, 0, len(keys))
		for _, k := range keys {
			rows = append(rows, []any{k, v[k]})
		}
		return []driver.ColumnMeta{
			{Name: "Key", DataType: "string"},
			{Name: "Value", DataType: "string"},
		}, rows, int64(len(rows)), ""

	case nil:
		return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{"(nil)"}}, 0, ""
	default:
		return []driver.ColumnMeta{{Name: "Result", DataType: "string"}}, [][]any{{formatNestedRedisValue(v)}}, 1, ""
	}
}

func splitRedisStatements(raw string) []string {
	return driver.SplitRedisStatements(raw)
}

func ParseRedisCommandArgs(cmdStr string) []any {
	rawArgs := driver.ParseRedisArgs(cmdStr)
	args := make([]any, len(rawArgs))
	for i, a := range rawArgs {
		args[i] = a
	}
	return args
}

func formatRedisPreviewArg(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\n\r\"'\\") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

func (r *RedisDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	if isRediSearchChanges(changes) {
		return generateRediSearchDML(changes), nil
	}
	var statements []string
	isKeysListView := table == "keys" || table == "*"
	isSingleKeyView := !isKeysListView
	for _, c := range changes {
		targetKey := table
		if isKeysListView {
			if k, ok := c.PrimaryKey["key"]; ok && fmt.Sprintf("%v", k) != "" {
				targetKey = fmt.Sprintf("%v", k)
			} else if k, ok := c.Changes["key"]; ok && fmt.Sprintf("%v", k) != "" {
				targetKey = fmt.Sprintf("%v", k)
			}
		}
		qKey := formatRedisPreviewArg(targetKey)

		switch c.Type {
		case "insert", "update":
			if field, okField := c.PrimaryKey["field"]; okField && isSingleKeyView {
				oldField := fmt.Sprintf("%v", field)
				newField := oldField
				if nf, okNew := c.Changes["field"]; okNew && fmt.Sprintf("%v", nf) != "" {
					newField = fmt.Sprintf("%v", nf)
				}
				valStr := ""
				if val, ok := c.Changes["value"]; ok && val != nil {
					valStr = fmt.Sprintf("%v", val)
				}
				if newField != oldField {
					statements = append(statements, fmt.Sprintf("HSET %s %s %q; HDEL %s %s", qKey, formatRedisPreviewArg(newField), valStr, qKey, formatRedisPreviewArg(oldField)))
				} else if _, ok := c.Changes["value"]; ok {
					statements = append(statements, fmt.Sprintf("HSET %s %s %q", qKey, formatRedisPreviewArg(oldField), valStr))
				}
				continue
			}
			if fieldVal, hasFieldChange := c.Changes["field"]; hasFieldChange && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("HSET %s %s %q", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", fieldVal)), fmt.Sprintf("%v", c.Changes["value"])))
				continue
			}
			if idxVal, okIdx := c.PrimaryKey["index"]; okIdx && isSingleKeyView {
				if val, ok := c.Changes["value"]; ok {
					statements = append(statements, fmt.Sprintf("LSET %s %v %q", qKey, idxVal, fmt.Sprintf("%v", val)))
				}
				continue
			}
			if _, okIdx := c.Changes["index"]; okIdx && isSingleKeyView {
				if val, ok := c.Changes["value"]; ok {
					statements = append(statements, fmt.Sprintf("RPUSH %s %q", qKey, fmt.Sprintf("%v", val)))
				}
				continue
			}
			if member, okMember := c.PrimaryKey["member"]; okMember && isSingleKeyView {
				if score, okScore := c.Changes["score"]; okScore {
					statements = append(statements, fmt.Sprintf("ZADD %s %v %s", qKey, score, formatRedisPreviewArg(fmt.Sprintf("%v", member))))
				} else if newMember, okNew := c.Changes["member"]; okNew {
					statements = append(statements, fmt.Sprintf("SREM %s %s; SADD %s %s", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", member)), qKey, formatRedisPreviewArg(fmt.Sprintf("%v", newMember))))
				}
				continue
			}
			if memberVal, okMember := c.Changes["member"]; okMember && isSingleKeyView {
				if score, okScore := c.Changes["score"]; okScore {
					statements = append(statements, fmt.Sprintf("ZADD %s %v %s", qKey, score, formatRedisPreviewArg(fmt.Sprintf("%v", memberVal))))
				} else {
					statements = append(statements, fmt.Sprintf("SADD %s %s", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", memberVal))))
				}
				continue
			}
			if pathVal, okPath := c.PrimaryKey["path"]; okPath && isSingleKeyView {
				pathStr := fmt.Sprintf("%v", pathVal)
				if np, okNP := c.Changes["path"]; okNP && fmt.Sprintf("%v", np) != "" {
					pathStr = fmt.Sprintf("%v", np)
				}
				if val, ok := c.Changes["value"]; ok {
					statements = append(statements, fmt.Sprintf("JSON.SET %s %s %q", qKey, formatRedisPreviewArg(pathStr), fmt.Sprintf("%v", val)))
				}
				continue
			}
			if pathVal, okPath := c.Changes["path"]; okPath && isSingleKeyView {
				pathStr := fmt.Sprintf("%v", pathVal)
				if pathStr == "" {
					pathStr = "$"
				}
				if val, ok := c.Changes["value"]; ok {
					statements = append(statements, fmt.Sprintf("JSON.SET %s %s %q", qKey, formatRedisPreviewArg(pathStr), fmt.Sprintf("%v", val)))
				}
				continue
			}
			if _, okID := c.PrimaryKey["id"]; okID && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("-- Redis Stream entries on %s are immutable", qKey))
				continue
			}
			if fieldsVal, okFields := c.Changes["fields"]; okFields && isSingleKeyView {
				idStr := "*"
				if idVal, okID := c.Changes["id"]; okID && fmt.Sprintf("%v", idVal) != "" {
					idStr = fmt.Sprintf("%v", idVal)
				}
				statements = append(statements, fmt.Sprintf("XADD %s %s %s", qKey, formatRedisPreviewArg(idStr), fmt.Sprintf("%v", fieldsVal)))
				continue
			}
			if val, ok := c.Changes["value"]; ok {
				if c.Type == "update" {
					if _, hasTTL := c.Changes["ttl"]; !hasTTL {
						statements = append(statements, fmt.Sprintf("SET %s %q KEEPTTL", qKey, fmt.Sprintf("%v", val)))
					} else {
						statements = append(statements, fmt.Sprintf("SET %s %q", qKey, fmt.Sprintf("%v", val)))
					}
				} else {
					statements = append(statements, fmt.Sprintf("SET %s %q", qKey, fmt.Sprintf("%v", val)))
				}
			}
			if ttlVal, ok := c.Changes["ttl"]; ok {
				dur, isPersist, err := parseRedisTTL(ttlVal)
				if isPersist {
					statements = append(statements, fmt.Sprintf("PERSIST %s", qKey))
				} else if err == nil {
					if dur < time.Second || dur%time.Second != 0 {
						statements = append(statements, fmt.Sprintf("PEXPIRE %s %d", qKey, dur.Milliseconds()))
					} else {
						statements = append(statements, fmt.Sprintf("EXPIRE %s %d", qKey, int64(dur.Seconds())))
					}
				}
			}
		case "delete":
			if field, okField := c.PrimaryKey["field"]; okField && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("HDEL %s %s", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", field))))
			} else if idxVal, okIdx := c.PrimaryKey["index"]; okIdx && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("-- remove list item at index %v from %s (atomic Lua LSET + LREM)", idxVal, qKey))
			} else if member, okMember := c.PrimaryKey["member"]; okMember && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("SREM/ZREM %s %s", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", member))))
			} else if idVal, okID := c.PrimaryKey["id"]; okID && isSingleKeyView {
				statements = append(statements, fmt.Sprintf("XDEL %s %s", qKey, formatRedisPreviewArg(fmt.Sprintf("%v", idVal))))
			} else if pathVal, okPath := c.PrimaryKey["path"]; okPath && isSingleKeyView {
				pathStr := fmt.Sprintf("%v", pathVal)
				if pathStr == "$" || pathStr == "" {
					statements = append(statements, fmt.Sprintf("-- cannot delete root JSON path '$' on %s (use Delete Key instead)", qKey))
				} else {
					statements = append(statements, fmt.Sprintf("JSON.DEL %s %s", qKey, formatRedisPreviewArg(pathStr)))
				}
			} else {
				statements = append(statements, fmt.Sprintf("DEL %s", qKey))
			}
		}
	}
	return statements, nil
}

func formatRedisTTL(dur time.Duration) string {
	if dur == -1 {
		return "no ttl"
	}
	if dur == -2 {
		return "expired"
	}
	if dur <= 0 {
		return "0ms"
	}
	return dur.Round(time.Millisecond).String()
}

func parseRedisTTL(v any) (time.Duration, bool, error) {
	if v == nil {
		return 0, true, nil
	}
	s := strings.TrimSpace(strings.ToLower(fmt.Sprintf("%v", v)))
	s = strings.TrimPrefix(s, "ttl:")
	s = strings.TrimPrefix(s, "ttl")
	s = strings.TrimSpace(s)

	if s == "" || s == "no ttl" || s == "none" || s == "persist" || s == "-1" {
		return 0, true, nil
	}
	if s == "0" || s == "expired" || s == "-2" {
		return 0, false, fmt.Errorf("invalid ttl %q: must be > 0 or 'no ttl'/'persist'", v)
	}

	// Normalizations
	s = strings.ReplaceAll(s, "seconds", "s")
	s = strings.ReplaceAll(s, "second", "s")
	s = strings.ReplaceAll(s, "secs", "s")
	s = strings.ReplaceAll(s, "sec", "s")
	s = strings.ReplaceAll(s, "minutes", "m")
	s = strings.ReplaceAll(s, "minute", "m")
	s = strings.ReplaceAll(s, "mins", "m")
	s = strings.ReplaceAll(s, "min", "m")
	s = strings.ReplaceAll(s, "hours", "h")
	s = strings.ReplaceAll(s, "hour", "h")
	s = strings.ReplaceAll(s, "hr", "h")
	s = strings.ReplaceAll(s, " ", "")

	// Check if pure integer (seconds)
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		if secs <= 0 {
			return 0, false, fmt.Errorf("invalid ttl %q: must be > 0", v)
		}
		return time.Duration(secs) * time.Second, false, nil
	}
	// Check if float (seconds)
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if f <= 0 {
			return 0, false, fmt.Errorf("invalid ttl %q: must be > 0", v)
		}
		return time.Duration(f * float64(time.Second)), false, nil
	}

	// Check days
	if strings.HasSuffix(s, "days") || strings.HasSuffix(s, "day") || strings.HasSuffix(s, "d") {
		dStr := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(s, "days"), "day"), "d")
		if days, err := strconv.ParseFloat(dStr, 64); err == nil {
			if days <= 0 {
				return 0, false, fmt.Errorf("invalid ttl %q: must be > 0", v)
			}
			return time.Duration(days * 24 * float64(time.Hour)), false, nil
		}
	}

	// Try time.ParseDuration (supports 10s, 5m, 1h30m, 500ms, etc.)
	dur, err := time.ParseDuration(s)
	if err == nil {
		if dur <= 0 {
			return 0, false, fmt.Errorf("invalid ttl %q: must be > 0", v)
		}
		return dur, false, nil
	}

	return 0, false, fmt.Errorf("invalid ttl format: %q", v)
}

var listDeleteScript = redis.NewScript(`
redis.call('LSET', KEYS[1], tonumber(ARGV[1]), ARGV[2])
return redis.call('LREM', KEYS[1], 1, ARGV[2])
`)

func newDeleteSentinel() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "__dhub_del_" + hex.EncodeToString(b[:]) + "__"
	}
	return fmt.Sprintf("__dhub_del_%d__", time.Now().UnixNano())
}

func deleteListIndexAtomic(ctx context.Context, conn *redis.Client, key string, idx int64) (int64, error) {
	sentinel := newDeleteSentinel()
	res, err := listDeleteScript.Run(ctx, conn, []string{key}, idx, sentinel).Int64()
	if err == nil {
		return res, nil
	}
	errLower := strings.ToLower(err.Error())
	if strings.Contains(errLower, "unknown command") || strings.Contains(errLower, "eval") || strings.Contains(errLower, "noperm") || strings.Contains(errLower, "disabled") {
		var lremCmd *redis.IntCmd
		_, txErr := conn.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.LSet(ctx, key, idx, sentinel)
			lremCmd = pipe.LRem(ctx, key, 1, sentinel)
			return nil
		})
		if txErr != nil {
			return 0, fmt.Errorf("list delete failed on %q[%d]: %w", key, idx, txErr)
		}
		return lremCmd.Val(), nil
	}
	return 0, fmt.Errorf("list delete failed on %q[%d]: %w", key, idx, err)
}

func (r *RedisDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	if r.readOnly {
		return 0, fmt.Errorf("connection is in read-only mode")
	}
	dbNum := ParseDB(database)
	conn := r.clientForDB(dbNum)

	if isRediSearchChanges(changes) {
		return applyRediSearchChanges(ctx, conn, changes)
	}

	isKeysListView := table == "keys" || table == "*"
	isSingleKeyView := !isKeysListView
	var affected int64
	listDeletes := make(map[string][]int64)
	var listDeleteKeys []string
	for _, c := range changes {
		targetKey := table
		if isKeysListView {
			if k, ok := c.PrimaryKey["key"]; ok && fmt.Sprintf("%v", k) != "" {
				targetKey = fmt.Sprintf("%v", k)
			} else if k, ok := c.Changes["key"]; ok && fmt.Sprintf("%v", k) != "" {
				targetKey = fmt.Sprintf("%v", k)
			}
		}

		switch c.Type {
		case "insert", "update":
			var rowUpdated bool
			var ttlApplied bool
			kType := ""
			if isSingleKeyView {
				kType, _ = conn.Type(ctx, targetKey).Result()
			}

			// Hash mutations
			if field, okField := c.PrimaryKey["field"]; okField && isSingleKeyView {
				oldField := fmt.Sprintf("%v", field)
				newField := oldField
				if nf, okNew := c.Changes["field"]; okNew && fmt.Sprintf("%v", nf) != "" {
					newField = fmt.Sprintf("%v", nf)
				}
				if newField != oldField {
					var valStr string
					if val, ok := c.Changes["value"]; ok && val != nil {
						valStr = fmt.Sprintf("%v", val)
					} else {
						curVal, gErr := conn.HGet(ctx, targetKey, oldField).Result()
						if gErr != nil && gErr != redis.Nil {
							return affected, fmt.Errorf("HGET failed on %q: %w", targetKey, gErr)
						}
						valStr = curVal
					}
					if _, err := conn.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
						pipe.HSet(ctx, targetKey, newField, valStr)
						pipe.HDel(ctx, targetKey, oldField)
						return nil
					}); err != nil {
						return affected, fmt.Errorf("HSET/HDEL failed on %q: %w", targetKey, err)
					}
					rowUpdated = true
				} else if val, ok := c.Changes["value"]; ok {
					if err := conn.HSet(ctx, targetKey, oldField, fmt.Sprintf("%v", val)).Err(); err != nil {
						return affected, fmt.Errorf("HSET failed on %q: %w", targetKey, err)
					}
					rowUpdated = true
				}
			} else if kType == "hash" {
				fieldVal, okField := c.Changes["field"]
				if !okField || fmt.Sprintf("%v", fieldVal) == "" {
					return affected, fmt.Errorf("hash insert requires a 'field' name")
				}
				valStr := ""
				if v, ok := c.Changes["value"]; ok && v != nil {
					valStr = fmt.Sprintf("%v", v)
				}
				if err := conn.HSet(ctx, targetKey, fmt.Sprintf("%v", fieldVal), valStr).Err(); err != nil {
					return affected, fmt.Errorf("HSET failed on %q: %w", targetKey, err)
				}
				rowUpdated = true
			} else if idxVal, okIdx := c.PrimaryKey["index"]; okIdx && isSingleKeyView {
				// List update by index
				idx, convErr := strconv.ParseInt(fmt.Sprintf("%v", idxVal), 10, 64)
				if convErr != nil {
					return affected, fmt.Errorf("invalid list index %v: %w", idxVal, convErr)
				}
				if val, ok := c.Changes["value"]; ok {
					if err := conn.LSet(ctx, targetKey, idx, fmt.Sprintf("%v", val)).Err(); err != nil {
						return affected, fmt.Errorf("LSET failed on %q[%d]: %w", targetKey, idx, err)
					}
					rowUpdated = true
				}
			} else if kType == "list" {
				// List insert
				valStr := ""
				if v, ok := c.Changes["value"]; ok && v != nil {
					valStr = fmt.Sprintf("%v", v)
				}
				if err := conn.RPush(ctx, targetKey, valStr).Err(); err != nil {
					return affected, fmt.Errorf("RPUSH failed on %q: %w", targetKey, err)
				}
				rowUpdated = true
			} else if member, okMember := c.PrimaryKey["member"]; okMember && isSingleKeyView {
				// Set or ZSet update
				oldMember := fmt.Sprintf("%v", member)
				if kType == "zset" {
					score := 0.0
					if sVal, okScore := c.Changes["score"]; okScore {
						parsed, pErr := strconv.ParseFloat(fmt.Sprintf("%v", sVal), 64)
						if pErr != nil {
							return affected, fmt.Errorf("invalid zset score %v: %w", sVal, pErr)
						}
						score = parsed
					} else {
						curScore, sErr := conn.ZScore(ctx, targetKey, oldMember).Result()
						if sErr != nil {
							return affected, fmt.Errorf("ZSCORE failed on %q: %w", targetKey, sErr)
						}
						score = curScore
					}
					newMember := oldMember
					if mVal, okNew := c.Changes["member"]; okNew && fmt.Sprintf("%v", mVal) != "" {
						newMember = fmt.Sprintf("%v", mVal)
					}
					if newMember != oldMember {
						if _, err := conn.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
							pipe.ZRem(ctx, targetKey, oldMember)
							pipe.ZAdd(ctx, targetKey, redis.Z{Score: score, Member: newMember})
							return nil
						}); err != nil {
							return affected, fmt.Errorf("ZREM/ZADD failed on %q: %w", targetKey, err)
						}
					} else {
						if err := conn.ZAdd(ctx, targetKey, redis.Z{Score: score, Member: newMember}).Err(); err != nil {
							return affected, fmt.Errorf("ZADD failed on %q: %w", targetKey, err)
						}
					}
					rowUpdated = true
				} else if kType == "set" {
					if mVal, okNew := c.Changes["member"]; okNew && fmt.Sprintf("%v", mVal) != "" && fmt.Sprintf("%v", mVal) != oldMember {
						newMember := fmt.Sprintf("%v", mVal)
						if _, err := conn.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
							pipe.SRem(ctx, targetKey, oldMember)
							pipe.SAdd(ctx, targetKey, newMember)
							return nil
						}); err != nil {
							return affected, fmt.Errorf("SREM/SADD failed on %q: %w", targetKey, err)
						}
						rowUpdated = true
					}
				}
			} else if kType == "zset" {
				mVal, okM := c.Changes["member"]
				if !okM || fmt.Sprintf("%v", mVal) == "" {
					return affected, fmt.Errorf("zset insert requires a 'member'")
				}
				score := 0.0
				if sVal, okS := c.Changes["score"]; okS && sVal != nil {
					parsed, pErr := strconv.ParseFloat(fmt.Sprintf("%v", sVal), 64)
					if pErr != nil {
						return affected, fmt.Errorf("invalid zset score %v: %w", sVal, pErr)
					}
					score = parsed
				}
				if err := conn.ZAdd(ctx, targetKey, redis.Z{Score: score, Member: fmt.Sprintf("%v", mVal)}).Err(); err != nil {
					return affected, fmt.Errorf("ZADD failed on %q: %w", targetKey, err)
				}
				rowUpdated = true
			} else if kType == "set" {
				mVal, okM := c.Changes["member"]
				if !okM || fmt.Sprintf("%v", mVal) == "" {
					return affected, fmt.Errorf("set insert requires a 'member'")
				}
				if err := conn.SAdd(ctx, targetKey, fmt.Sprintf("%v", mVal)).Err(); err != nil {
					return affected, fmt.Errorf("SADD failed on %q: %w", targetKey, err)
				}
				rowUpdated = true
			} else if kType == "ReJSON-RL" || kType == "json" {
				pathStr := "$"
				if p, okP := c.Changes["path"]; okP && fmt.Sprintf("%v", p) != "" {
					pathStr = fmt.Sprintf("%v", p)
				} else if p, okP := c.PrimaryKey["path"]; okP && fmt.Sprintf("%v", p) != "" {
					pathStr = fmt.Sprintf("%v", p)
				}
				val, okVal := c.Changes["value"]
				if !okVal {
					return affected, fmt.Errorf("JSON.SET requires a 'value' on %q (%s)", targetKey, pathStr)
				}
				valStr := fmt.Sprintf("%v", val)
				if !json.Valid([]byte(valStr)) {
					return affected, fmt.Errorf("invalid JSON value for %q (%s)", targetKey, pathStr)
				}
				if err := conn.Do(ctx, "JSON.SET", targetKey, pathStr, valStr).Err(); err != nil {
					return affected, fmt.Errorf("JSON.SET failed on %q (%s): %w", targetKey, pathStr, err)
				}
				rowUpdated = true
			} else if kType == "stream" {
				if _, hasID := c.PrimaryKey["id"]; hasID || c.Type == "update" {
					return affected, fmt.Errorf("Redis Stream entries on %q are immutable and cannot be updated in-place", targetKey)
				}
				idStr := "*"
				if idVal, okID := c.Changes["id"]; okID && fmt.Sprintf("%v", idVal) != "" {
					idStr = fmt.Sprintf("%v", idVal)
				}
				fieldsVal, okFields := c.Changes["fields"]
				if !okFields || fieldsVal == nil {
					return affected, fmt.Errorf("stream insert requires a non-empty JSON object for 'fields'")
				}
				var fieldsMap map[string]any
				switch fv := fieldsVal.(type) {
				case map[string]any:
					fieldsMap = fv
				default:
					if err := json.Unmarshal([]byte(fmt.Sprintf("%v", fv)), &fieldsMap); err != nil {
						return affected, fmt.Errorf("invalid JSON for stream 'fields': %w", err)
					}
				}
				if len(fieldsMap) == 0 {
					return affected, fmt.Errorf("stream insert requires at least one field in 'fields'")
				}
				if err := conn.XAdd(ctx, &redis.XAddArgs{
					Stream: targetKey,
					ID:     idStr,
					Values: fieldsMap,
				}).Err(); err != nil {
					return affected, fmt.Errorf("XADD failed on %q: %w", targetKey, err)
				}
				rowUpdated = true
			} else {
				// String or keys-list view: guard against overwriting structured keys with SET
				if val, ok := c.Changes["value"]; ok {
					existingType, _ := conn.Type(ctx, targetKey).Result()
					if existingType != "" && existingType != "none" && existingType != "string" {
						return affected, fmt.Errorf("cannot overwrite %s key %q with string SET; open the key directly to edit its items", existingType, targetKey)
					}
					var exp time.Duration = redis.KeepTTL
					if c.Type == "insert" {
						exp = 0
					}
					if ttlVal, okTTL := c.Changes["ttl"]; okTTL {
						dur, isPersist, err := parseRedisTTL(ttlVal)
						if err != nil {
							return affected, err
						}
						if isPersist {
							exp = 0
						} else {
							exp = dur
						}
						ttlApplied = true
					}
					if err := conn.Set(ctx, targetKey, fmt.Sprintf("%v", val), exp).Err(); err != nil {
						return affected, fmt.Errorf("SET failed on %q: %w", targetKey, err)
					}
					rowUpdated = true
				}
			}

			if ttlVal, ok := c.Changes["ttl"]; ok && !ttlApplied {
				dur, isPersist, err := parseRedisTTL(ttlVal)
				if err != nil {
					return affected, err
				}
				if isPersist {
					if err := conn.Persist(ctx, targetKey).Err(); err != nil {
						return affected, fmt.Errorf("PERSIST failed on %q: %w", targetKey, err)
					}
					rowUpdated = true
				} else {
					if err := conn.PExpire(ctx, targetKey, dur).Err(); err != nil {
						return affected, fmt.Errorf("PEXPIRE failed on %q: %w", targetKey, err)
					}
					rowUpdated = true
				}
			}

			if rowUpdated {
				affected++
			}
		case "delete":
			if field, okField := c.PrimaryKey["field"]; okField && isSingleKeyView {
				n, err := conn.HDel(ctx, targetKey, fmt.Sprintf("%v", field)).Result()
				if err != nil {
					return affected, fmt.Errorf("HDEL failed on %q: %w", targetKey, err)
				}
				affected += n
			} else if idxVal, okIdx := c.PrimaryKey["index"]; okIdx && isSingleKeyView {
				idx, convErr := strconv.ParseInt(fmt.Sprintf("%v", idxVal), 10, 64)
				if convErr != nil {
					return affected, fmt.Errorf("invalid list index %v: %w", idxVal, convErr)
				}
				if _, exists := listDeletes[targetKey]; !exists {
					listDeleteKeys = append(listDeleteKeys, targetKey)
				}
				listDeletes[targetKey] = append(listDeletes[targetKey], idx)
			} else if member, okMember := c.PrimaryKey["member"]; okMember && isSingleKeyView {
				kType, _ := conn.Type(ctx, targetKey).Result()
				memberStr := fmt.Sprintf("%v", member)
				if kType == "zset" {
					n, err := conn.ZRem(ctx, targetKey, memberStr).Result()
					if err != nil {
						return affected, fmt.Errorf("ZREM failed on %q: %w", targetKey, err)
					}
					affected += n
				} else {
					n, err := conn.SRem(ctx, targetKey, memberStr).Result()
					if err != nil {
						return affected, fmt.Errorf("SREM failed on %q: %w", targetKey, err)
					}
					affected += n
				}
			} else if idVal, okID := c.PrimaryKey["id"]; okID && isSingleKeyView {
				n, err := conn.XDel(ctx, targetKey, fmt.Sprintf("%v", idVal)).Result()
				if err != nil {
					return affected, fmt.Errorf("XDEL failed on %q: %w", targetKey, err)
				}
				affected += n
			} else if pathVal, okPath := c.PrimaryKey["path"]; okPath && isSingleKeyView {
				pathStr := fmt.Sprintf("%v", pathVal)
				if pathStr == "$" || pathStr == "" {
					return affected, fmt.Errorf("cannot delete root JSON path '$' on %q via row delete; delete the key instead", targetKey)
				}
				n, err := conn.Do(ctx, "JSON.DEL", targetKey, pathStr).Int64()
				if err != nil && err != redis.Nil {
					return affected, fmt.Errorf("JSON.DEL failed on %q (%s): %w", targetKey, pathStr, err)
				}
				affected += n
			} else {
				if isSingleKeyView {
					if _, hasKeyPK := c.PrimaryKey["key"]; !hasKeyPK {
						kType, _ := conn.Type(ctx, targetKey).Result()
						if kType != "" && kType != "none" && kType != "string" {
							return affected, fmt.Errorf("cannot delete entire %s key %q via row delete without explicit key primary key", kType, targetKey)
						}
					}
				}
				n, err := conn.Del(ctx, targetKey).Result()
				if err != nil {
					return affected, fmt.Errorf("DEL failed on %q: %w", targetKey, err)
				}
				affected += n
			}
		}
	}

	// Execute list deletions sorted by descending index so earlier removals
	// never shift subsequent indices, using an atomic Lua script.
	for _, key := range listDeleteKeys {
		indices := listDeletes[key]
		sort.Slice(indices, func(i, j int) bool { return indices[i] > indices[j] })
		for _, idx := range indices {
			n, err := deleteListIndexAtomic(ctx, conn, key, idx)
			if err != nil {
				return affected, err
			}
			affected += n
		}
	}
	return affected, nil
}

