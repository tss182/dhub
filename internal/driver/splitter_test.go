package driver

import (
	"reflect"
	"testing"
)

func TestSplitStatements_CompoundAndDelimiter(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "standalone transaction begin and commit",
			sql:  "BEGIN; INSERT INTO t VALUES (1); COMMIT;",
			want: []string{"BEGIN", "INSERT INTO t VALUES (1)", "COMMIT"},
		},
		{
			name: "create procedure with compound BEGIN END without delimiter",
			sql: `CREATE PROCEDURE test_proc(IN p_id INT)
BEGIN
  IF p_id > 0 THEN
    SELECT * FROM users WHERE id = p_id;
  END IF;
  INSERT INTO logs(msg) VALUES ('ok');
END;
SELECT 1;`,
			want: []string{
				`CREATE PROCEDURE test_proc(IN p_id INT)
BEGIN
  IF p_id > 0 THEN
    SELECT * FROM users WHERE id = p_id;
  END IF;
  INSERT INTO logs(msg) VALUES ('ok');
END`,
				"SELECT 1",
			},
		},
		{
			name: "client DELIMITER directive",
			sql: `DELIMITER $$
CREATE TRIGGER trg_audit AFTER INSERT ON orders
FOR EACH ROW
BEGIN
  INSERT INTO audit(order_id) VALUES (NEW.id);
END$$
DELIMITER ;
SELECT 2;`,
			want: []string{
				`CREATE TRIGGER trg_audit AFTER INSERT ON orders
FOR EACH ROW
BEGIN
  INSERT INTO audit(order_id) VALUES (NEW.id);
END`,
				"SELECT 2",
			},
		},
		{
			name: "nested CASE inside compound BEGIN END",
			sql: `CREATE FUNCTION fn_label(x INT) RETURNS VARCHAR(10)
BEGIN
  DECLARE res VARCHAR(10);
  SET res = CASE WHEN x > 0 THEN 'pos' ELSE 'neg' END;
  RETURN res;
END;`,
			want: []string{
				`CREATE FUNCTION fn_label(x INT) RETURNS VARCHAR(10)
BEGIN
  DECLARE res VARCHAR(10);
  SET res = CASE WHEN x > 0 THEN 'pos' ELSE 'neg' END;
  RETURN res;
END`,
			},
		},
		{
			name: "postgres dollar-quoted block with semicolons",
			sql: `DO $$
BEGIN
  PERFORM 1;
  PERFORM 2;
END $$;
SELECT 3;`,
			want: []string{
				`DO $$
BEGIN
  PERFORM 1;
  PERFORM 2;
END $$`,
				"SELECT 3",
			},
		},
		{
			name: "mssql bracketed identifier with semicolon",
			sql:  "SELECT [col;name] FROM [dbo].[users]; SELECT 1;",
			want: []string{"SELECT [col;name] FROM [dbo].[users]", "SELECT 1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitStatements(tc.sql)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("SplitStatements() =\n%#v\nwant:\n%#v", got, tc.want)
			}
		})
	}
}

func TestIsQueryReturningRows(t *testing.T) {
	returning := []string{
		"SELECT 1",
		"  -- comment\nANALYZE SELECT * FROM users",
		"ANALYZE FORMAT=JSON SELECT 1",
		"VALUES (1, 2)",
		"WITH cte AS (SELECT 1) SELECT * FROM cte",
		"SHOW CREATE SEQUENCE s1",
		"OPTIMIZE TABLE users",
		"CHECK TABLE users",
		"REPAIR TABLE users",
	}
	for _, q := range returning {
		if !IsQueryReturningRows(q) {
			t.Errorf("expected IsQueryReturningRows(%q) = true", q)
		}
	}

	nonReturning := []string{
		"INSERT INTO users VALUES (1)",
		"UPDATE users SET a = 1",
		"CREATE TABLE t (id INT)",
		"DESCRIPTION_SOMETHING",
	}
	for _, q := range nonReturning {
		if IsQueryReturningRows(q) {
			t.Errorf("expected IsQueryReturningRows(%q) = false", q)
		}
	}
}

func TestIsReadOnlySafeQuery(t *testing.T) {
	safe := []string{
		"SELECT * FROM users",
		"SELECT updated_at, delete_flag FROM users WHERE status = 'DELETE'",
		"WITH active AS (SELECT * FROM users) SELECT * FROM active",
		"EXPLAIN SELECT * FROM users",
		"SHOW TABLES",
		"GET /collections/docs",
		"POST /collections/docs/points/search\n{\"vector\":[0.1,0.2],\"limit\":5}",
		"POST /collections/docs/points/scroll\n{\"limit\":10}",
		"POST /collections/docs/points/query\n{\"query\":[0.1,0.2]}",
		"POST /collections/docs/points/count\n{\"exact\":true}",
		"POST /my_index/_search\n{\"query\":{\"match_all\":{}}}",
	}
	for _, q := range safe {
		if !IsReadOnlySafeQuery(q) {
			t.Errorf("expected IsReadOnlySafeQuery(%q) = true", q)
		}
	}

	unsafe := []string{
		"INSERT INTO users VALUES (1)",
		"INSERT INTO users VALUES (1) RETURNING *",
		"WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d",
		"WITH u AS (UPDATE users SET a = 1 RETURNING *) SELECT * FROM u",
		"EXPLAIN ANALYZE DELETE FROM users",
		"DROP TABLE users",
		"EXEC sp_who2",
		"PUT /collections/docs/points?wait=true\n{}",
		"POST /collections/docs/points/delete?wait=true\n{}",
		"DELETE /collections/docs",
	}
	for _, q := range unsafe {
		if IsReadOnlySafeQuery(q) {
			t.Errorf("expected IsReadOnlySafeQuery(%q) = false", q)
		}
	}
}

func TestSplitHTTPOrSQLStatements_ReadOnlyBypassPrevention(t *testing.T) {
	script := "GET /collections\n\nDELETE /collections/prod"
	stmts := SplitHTTPOrSQLStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
	if !IsReadOnlySafeQuery(stmts[0]) {
		t.Fatalf("expected GET /collections to be read-only safe")
	}
	if IsReadOnlySafeQuery(stmts[1]) {
		t.Fatalf("expected DELETE /collections/prod to be blocked in read-only mode")
	}
	if !IsReadOnlySafeQuery("POST /collections/docs/facet\n{\"key\":\"category\"}") {
		t.Fatalf("expected POST /collections/docs/facet to be read-only safe")
	}
}

func TestElasticsearchReadOnlyAndSplitter(t *testing.T) {
	safeES := []string{
		"GET /_cat/indices?format=json",
		"HEAD /my_index",
		"POST /my_index/_search\n{\"query\":{\"match_all\":{}}}",
		"POST /my_index/_count\n{\"query\":{\"match_all\":{}}}",
		"POST /my_index/_analyze\n{\"analyzer\":\"standard\",\"text\":\"hello world\"}",
		"FROM logs | WHERE status == \"ok\" | LIMIT 10",
	}
	for _, q := range safeES {
		if !IsReadOnlySafeQuery(q) {
			t.Errorf("expected Elasticsearch query %q to be read-only safe", q)
		}
	}

	unsafeES := []string{
		"POST /my_index/_bulk\n{\"index\":{}}\n{\"a\":1}\n",
		"POST /_reindex\n{\"source\":{\"index\":\"a\"},\"dest\":{\"index\":\"b\"}}",
		"POST /my_index/_delete_by_query\n{\"query\":{\"match_all\":{}}}",
		"PUT /my_index\n{}",
		"DELETE /my_index",
	}
	for _, q := range unsafeES {
		if IsReadOnlySafeQuery(q) {
			t.Errorf("expected Elasticsearch mutating query %q to be blocked in read-only mode", q)
		}
	}

	script := "// list indices\nGET /_cat/indices?format=json\n\nFROM logs | LIMIT 5"
	stmts := SplitHTTPOrSQLStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %#v", len(stmts), stmts)
	}
}

func TestSplitStatementsForDialect_Postgres(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "jsonb hash operator not treated as comment",
			sql:  "SELECT data #>> '{a,b}' FROM docs; SELECT 1;",
			want: []string{
				"SELECT data #>> '{a,b}' FROM docs",
				"SELECT 1",
			},
		},
		{
			name: "array literal brackets not treated as mssql identifier",
			sql:  "SELECT ARRAY['a;b', 'c'] FROM t; SELECT 2;",
			want: []string{
				"SELECT ARRAY['a;b', 'c'] FROM t",
				"SELECT 2",
			},
		},
		{
			name: "standard conforming string backslash before closing quote",
			sql:  `SELECT 'C:\'; SELECT 2;`,
			want: []string{
				`SELECT 'C:\'`,
				"SELECT 2",
			},
		},
		{
			name: "nested block comments",
			sql:  "/* outer /* inner ; */ still comment */ SELECT 1; /* second */ SELECT 2;",
			want: []string{
				"/* outer /* inner ; */ still comment */ SELECT 1",
				"/* second */ SELECT 2",
			},
		},
		{
			name: "dollar quoted DO block preserved",
			sql:  "DO $$ BEGIN PERFORM 1; PERFORM 2; END $$; SELECT 3;",
			want: []string{
				"DO $$ BEGIN PERFORM 1; PERFORM 2; END $$",
				"SELECT 3",
			},
		},
		{
			name: "BEGIN ISOLATION LEVEL kept as single statement",
			sql:  "BEGIN ISOLATION LEVEL SERIALIZABLE; SELECT 1; COMMIT;",
			want: []string{
				"BEGIN ISOLATION LEVEL SERIALIZABLE",
				"SELECT 1",
				"COMMIT",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitStatementsForDialect(tc.sql, "postgres")
			if len(got) != len(tc.want) {
				t.Fatalf("got %d statements (%#v), want %d (%#v)", len(got), got, len(tc.want), tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("stmt[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestIsReadOnlySafeQuery_PostgresEdgeCases(t *testing.T) {
	if !IsReadOnlySafeQuery("SELECT replace('hello', 'l', 'x')") {
		t.Errorf("expected SELECT replace(...) to be read-only safe")
	}
	if !IsReadOnlySafeQuery("TABLE public.users") {
		t.Errorf("expected TABLE public.users to be read-only safe")
	}
	for _, unsafe := range []string{
		"ANALYZE public.users",
		"SELECT pg_terminate_backend(1234)",
		"SELECT pg_reload_conf()",
	} {
		if IsReadOnlySafeQuery(unsafe) {
			t.Errorf("expected %q to be blocked in read-only mode", unsafe)
		}
	}
}

func TestReadOnlyBypassHardening_Phase1(t *testing.T) {
	// SQL dialect isolation & bypasses
	sqlBlocked := []struct {
		dialect string
		script  string
	}{
		{"mssql", `SELECT '\'; DROP TABLE users --'`},
		{"mssql", `SELECT * FROM #tmp; DROP TABLE users`},
		{"mssql", `SELECT 1 AS a$x$; DROP TABLE users`},
		{"mssql", `SELECT * INTO new_tbl FROM users`},
		{"mssql", "SELECT 1\nEXEC sp_who2"},
		{"postgres", `WITH d AS (SELECT 1 # 1) DELETE FROM users`},
		{"postgres", `SELECT ARRAY[pg_terminate_backend(12345)]`},
		{"postgres", `SELECT set_config('default_transaction_read_only', 'off', false)`},
		{"postgres", `SELECT nextval('users_id_seq')`},
		{"sqlite", `PRAGMA writable_schema = ON`},
		{"sqlite", `PRAGMA wal_checkpoint(TRUNCATE)`},
		{"elasticsearch", `POST /myindex/_delete_by_query/_explain/..`},
		{"elasticsearch", `POST /myindex/_doc/_search`},
		{"qdrant", `POST /collections/prod/points/delete/_explain/..`},
		{"redis", "GET /x\nFLUSHALL"},
		{"redis", "EXISTS k\nFLUSHALL"},
		{"redis", `SET foo bar`},
		{"redis", `CONFIG SET save ""`},
		{"redis", `EVAL "redis.call('FLUSHALL')" 0`},
	}
	for _, tc := range sqlBlocked {
		if _, ok := ValidateReadOnlyScript(tc.script, tc.dialect); ok {
			t.Errorf("expected %s script %q to be BLOCKED in read-only mode", tc.dialect, tc.script)
		}
	}

	// Legitimate reads that must be allowed
	allowed := []struct {
		dialect string
		script  string
	}{
		{"redis", "GET user:1001\nHGETALL profile\nINFO server\nSCAN 0"},
		{"redis", "SELECT * FROM keys;"},
		{"sqlite", "PRAGMA table_info('users')"},
		{"postgres", "SELECT data #>> '{a,b}' FROM docs"},
		{"elasticsearch", "POST /myindex/_search\n{\"query\":{\"match_all\":{}}}"},
	}
	for _, tc := range allowed {
		if bad, ok := ValidateReadOnlyScript(tc.script, tc.dialect); !ok {
			t.Errorf("expected %s script %q to be ALLOWED, blocked at %q", tc.dialect, tc.script, bad)
		}
	}
}

func TestSplitStatementsForDialect_MSSQLAndOracleBatch(t *testing.T) {
	mssqlScript := "CREATE TABLE t (id INT)\nGO\nSELECT * FROM t;\nGO 2\nDROP TABLE t"
	gotMSSQL := SplitStatementsForDialect(mssqlScript, "mssql")
	wantMSSQL := []string{"CREATE TABLE t (id INT)", "SELECT * FROM t", "DROP TABLE t"}
	if !reflect.DeepEqual(gotMSSQL, wantMSSQL) {
		t.Fatalf("MSSQL GO split = %#v, want %#v", gotMSSQL, wantMSSQL)
	}

	oracleScript := "CREATE OR REPLACE PROCEDURE p AS\nBEGIN\n  NULL;\nEND;\n/\nSELECT 1 FROM DUAL;"
	gotOracle := SplitStatementsForDialect(oracleScript, "oracle")
	wantOracle := []string{"CREATE OR REPLACE PROCEDURE p AS\nBEGIN\n  NULL;\nEND;", "SELECT 1 FROM DUAL"}
	if !reflect.DeepEqual(gotOracle, wantOracle) {
		t.Fatalf("Oracle / split = %#v, want %#v", gotOracle, wantOracle)
	}
}

func TestOracleReadOnlyBypassQQuoteAndWithFunction(t *testing.T) {
	blocked := []string{
		"WITH FUNCTION f RETURN NUMBER IS x VARCHAR2(10) := q'[']'; PRAGMA AUTONOMOUS_TRANSACTION; BEGIN DELETE FROM emp; COMMIT; RETURN 1; END; -- '\nSELECT f() FROM dual",
		"SELECT UTL_HTTP.REQUEST('http://127.0.0.1/') FROM dual",
		"SELECT * FROM emp FOR UPDATE",
	}
	for _, q := range blocked {
		if _, ok := ValidateReadOnlyScript(q, "oracle"); ok {
			t.Errorf("expected Oracle read-only gate to block %q", q)
		}
	}
	allowed := []string{
		"SELECT q'[DELETE FROM t]' FROM dual",
		"SELECT 'DELETE' FROM dual",
	}
	for _, q := range allowed {
		if bad, ok := ValidateReadOnlyScript(q, "oracle"); !ok {
			t.Errorf("expected Oracle read-only gate to allow %q, blocked at %q", q, bad)
		}
	}
}

func TestClickHouseReadOnlyBlocksExternalTableFunctions(t *testing.T) {
	for _, q := range []string{
		"SELECT * FROM url('http://x', 'CSV')",
		"SELECT * FROM file('passwd', 'CSV')",
		"SELECT * FROM remote('127.0.0.1:9000', 'system', 'one')",
	} {
		if _, ok := ValidateReadOnlyScript(q, "clickhouse"); ok {
			t.Errorf("expected ClickHouse read-only gate to block %q", q)
		}
	}
	for _, q := range []string{
		"SELECT url FROM events",
		"SELECT 1 SETTINGS max_threads = 2",
	} {
		if bad, ok := ValidateReadOnlyScript(q, "clickhouse"); !ok {
			t.Errorf("expected ClickHouse read-only gate to allow %q, blocked at %q", q, bad)
		}
	}
}

func TestSplitMSSQLBatches(t *testing.T) {
	script := `CREATE PROCEDURE dbo.p AS DELETE FROM a; DELETE FROM b;
GO
DECLARE @x INT = 1; SELECT @x;
GO 3
SELECT '
GO
' AS s, [
GO
] AS [col];
/*
GO
*/
-- GO
SELECT 1;
GO -- trailing comment`

	got := SplitMSSQLBatches(script)
	want := []MSSQLBatch{
		{
			SQL:    "CREATE PROCEDURE dbo.p AS DELETE FROM a; DELETE FROM b;",
			Repeat: 1,
		},
		{
			SQL:    "DECLARE @x INT = 1; SELECT @x;",
			Repeat: 3,
		},
		{
			SQL: "SELECT '\nGO\n' AS s, [\nGO\n] AS [col];\n/*\nGO\n*/\n-- GO\nSELECT 1;",
			Repeat: 1,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SplitMSSQLBatches =\n%#v\nwant:\n%#v", got, want)
	}
}

func TestReadOnlyMSSQLBlocksPassThrough(t *testing.T) {
	blocked := []string{
		"SELECT * FROM OPENQUERY(LS, 'DELETE FROM t')",
		"SELECT * FROM OPENROWSET('SQLNCLI','Server=.;Trusted_Connection=yes;','EXEC xp_cmdshell ''whoami''')",
		"SELECT * FROM OPENDATASOURCE('SQLNCLI', 'Data Source=srv;User ID=sa;Password=pw').db.dbo.t",
		"SELECT * FROM OPENXML(@idoc, '/ROOT/Customer', 1)",
		"SELECT NEXT VALUE FOR dbo.seq",
		"SELECT (NEXT /*c*/ VALUE FOR dbo.seq)",
	}
	for _, dialect := range []string{"mssql", "sqlserver"} {
		for _, q := range blocked {
			if IsReadOnlySafeQueryForDialect(q, dialect) {
				t.Errorf("expected IsReadOnlySafeQueryForDialect(%q, %q) = false", q, dialect)
			}
		}
		allowed := "SELECT * FROM dbo.t WHERE note = 'openquery' AND other = 'openrowset opendatasource'"
		if !IsReadOnlySafeQueryForDialect(allowed, dialect) {
			t.Errorf("expected IsReadOnlySafeQueryForDialect(%q, %q) = true", allowed, dialect)
		}
	}
}
