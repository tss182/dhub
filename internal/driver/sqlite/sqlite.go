package sqlite

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"dhub/internal/driver"
	"modernc.org/sqlite"
)

type SQLiteDriver struct {
	db       *sql.DB
	metaDB   *sql.DB
	filePath string
}

func NewSQLiteDriver(filePath string) (*SQLiteDriver, error) {
	return NewSQLiteDriverWithOptions(filePath, false)
}

type sqliteConnector struct {
	d   *sqlite.Driver
	dsn string
}

func (c sqliteConnector) Connect(context.Context) (sqldriver.Conn, error) { return c.d.Open(c.dsn) }
func (c sqliteConnector) Driver() sqldriver.Driver                        { return c.d }

var readOnlyInfoPragmas = map[string]bool{
	"table_info": true, "table_xinfo": true, "table_list": true, "index_list": true,
	"index_info": true, "index_xinfo": true, "foreign_key_list": true,
	"foreign_key_check": true, "integrity_check": true, "quick_check": true,
	"database_list": true, "compile_options": true, "collation_list": true,
	"function_list": true, "module_list": true, "pragma_list": true,
}

func readOnlyAuthorizer(action sqlite.AuthorizerActionCode, a1, a2, db, tv string) sqlite.AuthorizerReturnCode {
	switch action {
	case sqlite.AuthSelect, sqlite.AuthRead, sqlite.AuthFunction,
		sqlite.AuthTransaction, sqlite.AuthSavepoint, sqlite.AuthRecursive:
		return sqlite.AuthorizerOK
	case sqlite.AuthPragma:
		name := strings.ToLower(a1)
		if a2 == "" {
			return sqlite.AuthorizerOK
		}
		if readOnlyInfoPragmas[name] {
			return sqlite.AuthorizerOK
		}
		return sqlite.AuthorizerDeny
	}
	return sqlite.AuthorizerDeny
}

// buildFileURI converts a local filesystem path into a file: URI so SQLite honors query params like mode=ro.
func buildFileURI(path string, params url.Values) (string, error) {
	if strings.HasPrefix(path, "file:") {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		encoded := params.Encode()
		if encoded == "" {
			return path, nil
		}
		return path + sep + encoded, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if runtime.GOOS == "windows" && !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: params.Encode()}
	return u.String(), nil
}

func openReadOnlySQLiteDB(cleanPath string, isMemory bool) (*sql.DB, error) {
	params := url.Values{}
	if !isMemory && !strings.Contains(cleanPath, "mode=") {
		params.Set("mode", "ro")
	}
	params.Add("_pragma", "query_only(ON)")
	params.Add("_pragma", "busy_timeout(10000)")
	var dsn string
	if isMemory {
		sep := "?"
		if strings.Contains(cleanPath, "?") {
			sep = "&"
		}
		dsn = cleanPath + sep + params.Encode()
	} else {
		var err error
		dsn, err = buildFileURI(cleanPath, params)
		if err != nil {
			return nil, err
		}
	}
	d := &sqlite.Driver{}
	d.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
		return c.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(readOnlyAuthorizer)
	})
	return sql.OpenDB(sqliteConnector{d: d, dsn: dsn}), nil
}

func NewSQLiteDriverWithOptions(filePath string, readOnly bool) (*SQLiteDriver, error) {
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath == "" {
		return nil, fmt.Errorf("sqlite database file path cannot be empty")
	}

	isMemory := cleanPath == ":memory:" || strings.HasPrefix(cleanPath, "file::memory:")
	isFileURI := strings.HasPrefix(cleanPath, "file:")
	if readOnly && !isMemory && !isFileURI {
		if _, err := os.Stat(cleanPath); err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("sqlite database file does not exist: %s", cleanPath)
			}
			return nil, fmt.Errorf("sqlite database file %s: %w", cleanPath, err)
		}
	}

	var db *sql.DB
	var err error
	if readOnly {
		db, err = openReadOnlySQLiteDB(cleanPath, isMemory)
		if err != nil {
			return nil, err
		}
	} else {
		dsn := cleanPath
		if !isMemory {
			if !strings.Contains(cleanPath, "?") {
				dsn = cleanPath + "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(ON)"
			} else if !strings.Contains(cleanPath, "busy_timeout") {
				dsn = cleanPath + "&_pragma=busy_timeout(10000)"
			}
		}
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
	}
	// SQLite embedded single-file storage requires serializing transactions on a single connection to eliminate SQLITE_BUSY
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	var metaDB *sql.DB
	if !isMemory {
		metaDB, err = openReadOnlySQLiteDB(cleanPath, false)
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		metaDB.SetMaxOpenConns(2)
		metaDB.SetMaxIdleConns(2)
		metaDB.SetConnMaxLifetime(0)
	}

	return &SQLiteDriver{db: db, metaDB: metaDB, filePath: cleanPath}, nil
}

func (s *SQLiteDriver) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("cannot open sqlite database at %q: %w", s.filePath, err)
	}
	return nil
}

func (s *SQLiteDriver) Close() error {
	var err error
	if s.metaDB != nil {
		err = s.metaDB.Close()
	}
	if s.db != nil {
		if dbErr := s.db.Close(); dbErr != nil && err == nil {
			err = dbErr
		}
	}
	return err
}

func resolveSQLiteDB(database, schema string) string {
	if db := strings.TrimSpace(database); db != "" {
		return db
	}
	if sc := strings.TrimSpace(schema); sc != "" {
		return sc
	}
	return "main"
}

func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

const sqliteBusyTimeout = 2 * time.Second

func isMainSQLiteDB(targetDB string) bool {
	return targetDB == "" || strings.EqualFold(targetDB, "main")
}

func (s *SQLiteDriver) metadataDB(targetDB string) (*sql.DB, bool) {
	if isMainSQLiteDB(targetDB) && s.metaDB != nil {
		return s.metaDB, false
	}
	return s.db, !isMainSQLiteDB(targetDB)
}

func withMainDBTimeout(ctx context.Context, useShortTimeout bool) (context.Context, context.CancelFunc) {
	if !useShortTimeout {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= sqliteBusyTimeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, sqliteBusyTimeout)
}

func mapSQLiteBusyError(parentCtx context.Context, err error, usedMainPool bool) error {
	if err == nil {
		return nil
	}
	if usedMainPool && parentCtx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("connection busy: a transaction is open in another tab")
	}
	return err
}

func (s *SQLiteDriver) ListDatabases(ctx context.Context) ([]string, error) {
	qdb := s.metaDB
	if qdb == nil {
		qdb = s.db
	}
	rows, err := qdb.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return []string{"main"}, nil
	}
	defer rows.Close()

	var dbs []string
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err == nil && name != "" {
			dbs = append(dbs, name)
		}
	}
	if len(dbs) == 0 {
		return []string{"main"}, nil
	}
	return dbs, nil
}

func (s *SQLiteDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	return []string{resolveSQLiteDB(database, "")}, nil
}

func (s *SQLiteDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	targetDB := resolveSQLiteDB(database, schema)
	qdb, useShortTimeout := s.metadataDB(targetDB)
	queryCtx, cancel := withMainDBTimeout(ctx, useShortTimeout)
	defer cancel()

	query := fmt.Sprintf(`SELECT name, type FROM %s.sqlite_master WHERE type IN ('table', 'view', 'trigger') AND name NOT LIKE 'sqlite_%%' ORDER BY name`, quoteSQLiteIdent(targetDB))
	rows, err := qdb.QueryContext(queryCtx, query)
	if err != nil {
		return nil, mapSQLiteBusyError(ctx, err, useShortTimeout)
	}
	defer rows.Close()

	var objects []driver.ObjectSummary
	for rows.Next() {
		var name, objType string
		if err := rows.Scan(&name, &objType); err != nil {
			continue
		}
		objects = append(objects, driver.ObjectSummary{
			Schema:      targetDB,
			Name:        name,
			Type:        objType,
			RowEstimate: -1,
		})
	}
	return objects, nil
}

func (s *SQLiteDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	targetDB := resolveSQLiteDB(database, schema)
	qdb, useShortTimeout := s.metadataDB(targetDB)
	queryCtx, cancel := withMainDBTimeout(ctx, useShortTimeout)
	defer cancel()

	quotedDB := quoteSQLiteIdent(targetDB)
	structure := &driver.TableStructure{
		Schema:      targetDB,
		Name:        table,
		Columns:     []driver.ColumnMeta{},
		PrimaryKeys: []string{},
		ForeignKeys: []driver.ForeignKeyMeta{},
		Indexes:     []driver.IndexMeta{},
	}

	quotedTable := quoteLiteral(table)

	// 1. Get Columns via PRAGMA table_xinfo (supports generated columns; hidden=2 virtual, hidden=3 stored)
	rows, err := qdb.QueryContext(queryCtx, fmt.Sprintf("PRAGMA %s.table_xinfo(%s)", quotedDB, quotedTable))
	if err != nil {
		return nil, mapSQLiteBusyError(ctx, err, useShortTimeout)
	}
	defer rows.Close()

	for rows.Next() {
		var cid, notnull, pk, hidden int
		var name, typeStr string
		var dfltValue *string
		if err := rows.Scan(&cid, &name, &typeStr, &notnull, &dfltValue, &pk, &hidden); err != nil {
			continue
		}
		if hidden == 1 {
			continue
		}
		dflt := ""
		if dfltValue != nil {
			dflt = *dfltValue
		}
		isPk := pk > 0
		if isPk {
			structure.PrimaryKeys = append(structure.PrimaryKeys, name)
		}
		colMeta := driver.ColumnMeta{
			Name:         name,
			DataType:     typeStr,
			RawType:      strings.ToLower(typeStr),
			IsNullable:   notnull == 0,
			IsPrimaryKey: isPk,
			DefaultValue: dflt,
		}
		switch hidden {
		case 2:
			colMeta.ColumnKind = "VIRTUAL"
			colMeta.DefaultKind = "GENERATED_VIRTUAL"
		case 3:
			colMeta.ColumnKind = "STORED"
			colMeta.DefaultKind = "GENERATED_STORED"
		}
		structure.Columns = append(structure.Columns, colMeta)
	}

	// 2. Get Foreign Keys via PRAGMA foreign_key_list
	fkRows, err := qdb.QueryContext(queryCtx, fmt.Sprintf("PRAGMA %s.foreign_key_list(%s)", quotedDB, quotedTable))
	if err == nil {
		defer fkRows.Close()
		for fkRows.Next() {
			var id, seq int
			var refTable, fromCol, toCol, onUpdate, onDelete, match string
			if err := fkRows.Scan(&id, &seq, &refTable, &fromCol, &toCol, &onUpdate, &onDelete, &match); err == nil {
				structure.ForeignKeys = append(structure.ForeignKeys, driver.ForeignKeyMeta{
					ConstraintName: fmt.Sprintf("fk_%s_%s", table, fromCol),
					ColumnName:     fromCol,
					RefSchema:      targetDB,
					RefTable:       refTable,
					RefColumn:      toCol,
					OnUpdate:       onUpdate,
					OnDelete:       onDelete,
				})
			}
		}
	}

	// 2c. Get Indexes via PRAGMA index_list + index_info
	idxRows, idxErr := qdb.QueryContext(queryCtx, fmt.Sprintf("PRAGMA %s.index_list(%s)", quotedDB, quotedTable))
	if idxErr == nil {
		type rawIdx struct {
			name   string
			unique bool
			origin string
		}
		var rawIdxs []rawIdx
		for idxRows.Next() {
			var seq, unique, partial int
			var name, origin string
			if err := idxRows.Scan(&seq, &name, &unique, &origin, &partial); err == nil {
				rawIdxs = append(rawIdxs, rawIdx{name: name, unique: unique == 1, origin: origin})
			}
		}
		idxRows.Close()

		for _, ri := range rawIdxs {
			cols := []string{}
			if infoRows, err := qdb.QueryContext(queryCtx, fmt.Sprintf("PRAGMA %s.index_info(%s)", quotedDB, quoteLiteral(ri.name))); err == nil {
				for infoRows.Next() {
					var seqno, cid int
					var colName *string
					if err := infoRows.Scan(&seqno, &cid, &colName); err == nil && colName != nil {
						cols = append(cols, *colName)
					}
				}
				infoRows.Close()
			}
			structure.Indexes = append(structure.Indexes, driver.IndexMeta{
				Name:      ri.name,
				Columns:   cols,
				IsUnique:  ri.unique,
				IsPrimary: ri.origin == "pk",
				Type:      "BTREE",
				Method:    "BTREE",
			})
		}
	}

	// 2d. Get Triggers from sqlite_master
	if trgRows, trgErr := qdb.QueryContext(queryCtx, fmt.Sprintf("SELECT name, COALESCE(sql, '') FROM %s.sqlite_master WHERE type='trigger' AND tbl_name=? ORDER BY name", quotedDB), table); trgErr == nil {
		defer trgRows.Close()
		for trgRows.Next() {
			var tName, tSQL string
			if err := trgRows.Scan(&tName, &tSQL); err == nil {
				timing, event, body := parseSQLiteTriggerSQL(tSQL)
				structure.Triggers = append(structure.Triggers, driver.TriggerMeta{
					Name:       tName,
					Timing:     timing,
					Event:      event,
					Statement:  body,
					Definition: tSQL,
				})
			}
		}
	}

	// 3. Get DDL (tables and views)
	var ddl string
	_ = qdb.QueryRowContext(queryCtx, fmt.Sprintf("SELECT sql FROM %s.sqlite_master WHERE type IN ('table', 'view') AND name=?", quotedDB), table).Scan(&ddl)
	structure.DDL = ddl
	structure.CheckConstraints = extractSQLiteCheckConstraints(ddl)

	// 4. Detect AUTOINCREMENT from CREATE TABLE DDL so plain INTEGER PRIMARY KEY is not falsely marked.
	if len(structure.PrimaryKeys) == 1 && ddl != "" {
		for i := range structure.Columns {
			c := &structure.Columns[i]
			if c.IsPrimaryKey && hasSQLiteAutoIncrement(ddl, c.Name) {
				c.IsAutoIncr = true
			}
		}
	}

	return structure, nil
}

// hasSQLiteAutoIncrement reports whether the CREATE TABLE DDL defines colName with the AUTOINCREMENT keyword.
func hasSQLiteAutoIncrement(ddl, colName string) bool {
	openIdx := strings.IndexByte(ddl, '(')
	if openIdx < 0 {
		return false
	}
	for _, item := range splitSQLiteCreateItems(ddl[openIdx+1:]) {
		name, rest := parseSQLiteLeadingIdent(item)
		if name == "" || !strings.EqualFold(name, colName) {
			continue
		}
		if containsSQLiteKeyword(rest, "AUTOINCREMENT") {
			return true
		}
	}
	return false
}

// splitSQLiteCreateItems splits the body of a CREATE TABLE (...) at top-level commas,
// stopping at the matching closing parenthesis.
func splitSQLiteCreateItems(body string) []string {
	var items []string
	depth := 1
	start := 0
	for i := 0; i < len(body); i++ {
		ch := body[i]
		switch ch {
		case '\'', '"', '`':
			i = skipSQLiteQuoted(body, i, ch)
		case '[':
			if end := strings.IndexByte(body[i+1:], ']'); end >= 0 {
				i += end + 1
			}
		case '-':
			if i+1 < len(body) && body[i+1] == '-' {
				if nl := strings.IndexByte(body[i+2:], '\n'); nl >= 0 {
					i += nl + 2
				} else {
					i = len(body) - 1
				}
			}
		case '/':
			if i+1 < len(body) && body[i+1] == '*' {
				if end := strings.Index(body[i+2:], "*/"); end >= 0 {
					i += end + 3
				} else {
					i = len(body) - 1
				}
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				if item := strings.TrimSpace(body[start:i]); item != "" {
					items = append(items, item)
				}
				return items
			}
		case ',':
			if depth == 1 {
				if item := strings.TrimSpace(body[start:i]); item != "" {
					items = append(items, item)
				}
				start = i + 1
			}
		}
	}
	return items
}

func skipSQLiteQuoted(s string, start int, quote byte) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			return i
		}
	}
	return len(s) - 1
}

func parseSQLiteLeadingIdent(item string) (name, rest string) {
	s := strings.TrimSpace(item)
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '"', '`':
		q := s[0]
		var sb strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == q {
				if i+1 < len(s) && s[i+1] == q {
					sb.WriteByte(q)
					i++
					continue
				}
				return sb.String(), s[i+1:]
			}
			sb.WriteByte(s[i])
		}
		return "", ""
	case '[':
		if end := strings.IndexByte(s[1:], ']'); end >= 0 {
			return s[1 : 1+end], s[2+end:]
		}
		return "", ""
	default:
		end := 0
		for end < len(s) {
			c := s[end]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' {
				end++
				continue
			}
			break
		}
		if end == 0 {
			return "", s
		}
		return s[:end], s[end:]
	}
}

func containsSQLiteKeyword(s, kw string) bool {
	kwLen := len(kw)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipSQLiteQuoted(s, i, s[i])
			continue
		case '[':
			if end := strings.IndexByte(s[i+1:], ']'); end >= 0 {
				i += end + 1
			}
			continue
		case '-':
			if i+1 < len(s) && s[i+1] == '-' {
				if nl := strings.IndexByte(s[i+2:], '\n'); nl >= 0 {
					i += nl + 2
				} else {
					return false
				}
				continue
			}
		case '/':
			if i+1 < len(s) && s[i+1] == '*' {
				if end := strings.Index(s[i+2:], "*/"); end >= 0 {
					i += end + 3
				} else {
					return false
				}
				continue
			}
		}
		if i+kwLen <= len(s) && strings.EqualFold(s[i:i+kwLen], kw) {
			prevOK := i == 0 || !isSQLiteIdentChar(s[i-1])
			nextOK := i+kwLen == len(s) || !isSQLiteIdentChar(s[i+kwLen])
			if prevOK && nextOK {
				return true
			}
		}
	}
	return false
}

func isSQLiteIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

func extractSQLiteCheckConstraints(ddl string) []driver.CheckConstraintMeta {
	if ddl == "" {
		return nil
	}
	var out []driver.CheckConstraintMeta
	upper := strings.ToUpper(ddl)
	searchFrom := 0
	anonIdx := 1
	for {
		idx := strings.Index(upper[searchFrom:], "CHECK")
		if idx < 0 {
			break
		}
		absIdx := searchFrom + idx
		// Ensure word boundary before CHECK
		if absIdx > 0 && ((upper[absIdx-1] >= 'A' && upper[absIdx-1] <= 'Z') || (upper[absIdx-1] >= '0' && upper[absIdx-1] <= '9') || upper[absIdx-1] == '_') {
			searchFrom = absIdx + 5
			continue
		}
		// Find opening '('
		openIdx := absIdx + 5
		for openIdx < len(ddl) && (ddl[openIdx] == ' ' || ddl[openIdx] == '\t' || ddl[openIdx] == '\n' || ddl[openIdx] == '\r') {
			openIdx++
		}
		if openIdx >= len(ddl) || ddl[openIdx] != '(' {
			searchFrom = absIdx + 5
			continue
		}
		depth := 0
		endIdx := -1
		inSingle := false
		for i := openIdx; i < len(ddl); i++ {
			ch := ddl[i]
			if ch == '\'' {
				inSingle = !inSingle
				continue
			}
			if inSingle {
				continue
			}
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 {
					endIdx = i
					break
				}
			}
		}
		if endIdx < 0 {
			break
		}
		clause := strings.TrimSpace(ddl[openIdx+1 : endIdx])
		name := fmt.Sprintf("chk_%d", anonIdx)
		// Check if preceded by CONSTRAINT <name>
		prefix := strings.TrimSpace(ddl[:absIdx])
		pUpper := strings.ToUpper(prefix)
		if cPos := strings.LastIndex(pUpper, "CONSTRAINT"); cPos >= 0 {
			cand := strings.TrimSpace(prefix[cPos+len("CONSTRAINT"):])
			if cand != "" && !strings.ContainsAny(cand, ",()\n\r") {
				name = strings.Trim(cand, "\"`[]")
			}
		}
		if name == fmt.Sprintf("chk_%d", anonIdx) {
			anonIdx++
		}
		out = append(out, driver.CheckConstraintMeta{
			Name:   name,
			Clause: clause,
		})
		searchFrom = endIdx + 1
	}
	return out
}

var (
	_ driver.RowStreamer        = (*SQLiteDriver)(nil)
	_ driver.ServerInfoProvider = (*SQLiteDriver)(nil)
)

func (s *SQLiteDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error) {
	var ver string
	var err error
	if s.metaDB != nil {
		err = s.metaDB.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver)
	}
	if s.metaDB == nil || err != nil {
		queryCtx, cancel := withMainDBTimeout(ctx, s.metaDB != nil)
		defer cancel()
		err = s.db.QueryRowContext(queryCtx, "SELECT sqlite_version()").Scan(&ver)
		if err != nil {
			return nil, mapSQLiteBusyError(ctx, err, s.metaDB != nil)
		}
	}
	maj, min, pat := driver.ParseVersionTriplet(ver)
	return &driver.ServerInfo{
		Flavor:                   "sqlite",
		Version:                  ver,
		Major:                    maj,
		Minor:                    min,
		Patch:                    pat,
		SupportsCheckConstraints: true,
		SupportsReturning:        maj > 3 || (maj == 3 && min >= 35),
	}, nil
}

func (s *SQLiteDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	return driver.ExecuteStatementsWithDialect(ctx, s.db, req, "sqlite")
}

func (s *SQLiteDriver) StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	return driver.StreamQueryWithDialect(ctx, s.db, req, "sqlite", onRow)
}

func (s *SQLiteDriver) BeginTx(ctx context.Context, database string) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, nil)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func qualifySQLiteTable(schema, table string) string {
	schema = strings.TrimSpace(schema)
	if schema != "" && !strings.EqualFold(schema, "main") {
		return quoteIdent(schema) + "." + quoteIdent(table)
	}
	return quoteIdent(table)
}

func (s *SQLiteDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	var statements []string
	qTable := qualifySQLiteTable(schema, table)
	for _, c := range changes {
		switch c.Type {
		case "insert":
			cols := []string{}
			vals := []string{}
			for _, k := range sortedKeys(c.Changes) {
				cols = append(cols, quoteIdent(k))
				vals = append(vals, formatSQLVal(c.Changes[k]))
			}
			stmt := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s);`, qTable, strings.Join(cols, ", "), strings.Join(vals, ", "))
			if len(cols) == 0 {
				stmt = fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES;`, qTable)
			}
			statements = append(statements, stmt)
		case "update":
			if len(c.PrimaryKey) == 0 {
				return nil, fmt.Errorf("cannot update row without primary key")
			}
			if len(c.Changes) == 0 {
				return nil, fmt.Errorf("update has no column changes")
			}
			sets := []string{}
			for _, k := range sortedKeys(c.Changes) {
				sets = append(sets, fmt.Sprintf(`%s = %s`, quoteIdent(k), formatSQLVal(c.Changes[k])))
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = %s`, quoteIdent(k), formatSQLVal(c.PrimaryKey[k])))
				}
			}
			statements = append(statements, fmt.Sprintf(`UPDATE %s SET %s WHERE %s;`, qTable, strings.Join(sets, ", "), strings.Join(where, " AND ")))
		case "delete":
			if len(c.PrimaryKey) == 0 {
				return nil, fmt.Errorf("cannot delete row without primary key")
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = %s`, quoteIdent(k), formatSQLVal(c.PrimaryKey[k])))
				}
			}
			statements = append(statements, fmt.Sprintf(`DELETE FROM %s WHERE %s;`, qTable, strings.Join(where, " AND ")))
		}
	}
	return statements, nil
}

func coerceSQLiteBindValue(colType string, val any) (any, error) {
	if val == nil {
		return nil, nil
	}
	s, ok := val.(string)
	if !ok {
		return val, nil
	}
	upperType := strings.ToUpper(colType)
	if strings.Contains(upperType, "BLOB") || strings.Contains(upperType, "BINARY") || strings.Contains(upperType, "BYTEA") {
		trimmed := strings.TrimSpace(s)
		if strings.HasPrefix(trimmed, "0x") || strings.HasPrefix(trimmed, "0X") {
			b, err := hex.DecodeString(trimmed[2:])
			if err != nil {
				return nil, fmt.Errorf("invalid hex literal: %w", err)
			}
			return b, nil
		}
	}
	return val, nil
}

func (s *SQLiteDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	// Best-effort column type lookup for BLOB hex round-trip before opening write tx.
	colTypes := make(map[string]string)
	if st, stErr := s.GetTableStructure(ctx, database, schema, table); stErr == nil && st != nil {
		for _, col := range st.Columns {
			colTypes[strings.ToLower(col.Name)] = col.DataType
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	qTable := qualifySQLiteTable(schema, table)
	var totalAffected int64
	for _, c := range changes {
		switch c.Type {
		case "insert":
			cols := []string{}
			placeholders := []string{}
			vals := []any{}
			for _, k := range sortedKeys(c.Changes) {
				coerced, cErr := coerceSQLiteBindValue(colTypes[strings.ToLower(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				cols = append(cols, quoteIdent(k))
				placeholders = append(placeholders, "?")
				vals = append(vals, coerced)
			}
			stmt := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, qTable, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			if len(cols) == 0 {
				stmt = fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES`, qTable)
			}
			res, err := tx.ExecContext(ctx, stmt, vals...)
			if err != nil {
				return 0, err
			}
			ra, _ := res.RowsAffected()
			if ra != 1 {
				return 0, fmt.Errorf("insert affected %d rows (expected 1)", ra)
			}
			totalAffected += ra
		case "update":
			if len(c.PrimaryKey) == 0 {
				return 0, fmt.Errorf("cannot update row without primary key")
			}
			if len(c.Changes) == 0 {
				return 0, fmt.Errorf("update has no column changes")
			}
			sets := []string{}
			vals := []any{}
			for _, k := range sortedKeys(c.Changes) {
				coerced, cErr := coerceSQLiteBindValue(colTypes[strings.ToLower(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				sets = append(sets, fmt.Sprintf(`%s = ?`, quoteIdent(k)))
				vals = append(vals, coerced)
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = ?`, quoteIdent(k)))
					vals = append(vals, c.PrimaryKey[k])
				}
			}
			stmt := fmt.Sprintf(`UPDATE %s SET %s WHERE %s`, qTable, strings.Join(sets, ", "), strings.Join(where, " AND "))
			res, err := tx.ExecContext(ctx, stmt, vals...)
			if err != nil {
				return 0, err
			}
			ra, _ := res.RowsAffected()
			if ra != 1 {
				return 0, fmt.Errorf("update affected %d rows (expected 1); row may have changed or been deleted", ra)
			}
			totalAffected += ra
		case "delete":
			if len(c.PrimaryKey) == 0 {
				return 0, fmt.Errorf("cannot delete row without primary key")
			}
			where := []string{}
			vals := []any{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = ?`, quoteIdent(k)))
					vals = append(vals, c.PrimaryKey[k])
				}
			}
			stmt := fmt.Sprintf(`DELETE FROM %s WHERE %s`, qTable, strings.Join(where, " AND "))
			res, err := tx.ExecContext(ctx, stmt, vals...)
			if err != nil {
				return 0, err
			}
			ra, _ := res.RowsAffected()
			if ra != 1 {
				return 0, fmt.Errorf("delete affected %d rows (expected 1); row may have changed or been deleted", ra)
			}
			totalAffected += ra
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return totalAffected, nil
}

func parseSQLiteTriggerSQL(sqlStr string) (timing, event, body string) {
	upper := strings.ToUpper(sqlStr)
	for _, t := range []string{"INSTEAD OF", "BEFORE", "AFTER"} {
		if strings.Contains(upper, " "+t+" ") {
			timing = t
			break
		}
	}
	if timing == "" {
		timing = "AFTER"
	}
	for _, ev := range []string{"INSERT", "UPDATE", "DELETE"} {
		if strings.Contains(upper, " "+ev+" ") {
			event = ev
			break
		}
	}
	if event == "" {
		event = "INSERT"
	}
	if idx := strings.Index(upper, "BEGIN"); idx != -1 {
		body = strings.TrimSpace(sqlStr[idx:])
	} else {
		body = strings.TrimSpace(sqlStr)
	}
	return timing, event, body
}

// quoteLiteral returns s as a single-quoted SQL string literal with quotes escaped.
func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func formatSQLVal(v any) string {
	if v == nil {
		return "NULL"
	}
	switch val := v.(type) {
	case string:
		return "'" + strings.ReplaceAll(val, "'", "''") + "'"
	default:
		return fmt.Sprintf("%v", val)
	}
}

