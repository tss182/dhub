package driver

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestWrapSelectForPagingMSSQL(t *testing.T) {
	tests := []struct {
		name    string
		stmt    string
		limit   int
		offset  int
		dialect string
		wantOK  bool
		wantSQL string
	}{
		{
			name:    "standard postgres/mysql",
			stmt:    "SELECT * FROM users;",
			limit:   50,
			offset:  100,
			dialect: "",
			wantOK:  true,
			wantSQL: "SELECT * FROM (SELECT * FROM users) AS dhub_page LIMIT 51 OFFSET 100",
		},
		{
			name:    "mssql without order by",
			stmt:    "SELECT id, name FROM users;",
			limit:   25,
			offset:  50,
			dialect: "mssql",
			wantOK:  true,
			wantSQL: "SELECT * FROM (SELECT id, name FROM users) AS dhub_page ORDER BY (SELECT NULL) OFFSET 50 ROWS FETCH NEXT 26 ROWS ONLY",
		},
		{
			name:    "mssql with order by skips wrapper",
			stmt:    "SELECT id FROM users ORDER BY id DESC",
			limit:   25,
			offset:  50,
			dialect: "mssql",
			wantOK:  false,
		},
		{
			name:    "zero offset skips wrapper",
			stmt:    "SELECT * FROM users",
			limit:   50,
			offset:  0,
			dialect: "mssql",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotSQL, gotOK := wrapSelectForPaging(tc.stmt, tc.limit, tc.offset, tc.dialect)
			if gotOK != tc.wantOK {
				t.Fatalf("expected ok=%v, got %v (sql=%q)", tc.wantOK, gotOK, gotSQL)
			}
			if tc.wantOK && gotSQL != tc.wantSQL {
				t.Fatalf("expected sql %q, got %q", tc.wantSQL, gotSQL)
			}
		})
	}
}

func TestWrapSelectForPagingMSSQL_ForClausesSkipped(t *testing.T) {
	for _, stmt := range []string{
		"SELECT * FROM t FOR JSON PATH",
		"SELECT * FROM t FOR XML AUTO",
		"SELECT * FROM t FOR BROWSE",
	} {
		if got, ok := wrapSelectForPaging(stmt, 50, 100, "mssql"); ok {
			t.Fatalf("expected %q to skip wrapper, got (%q, %v)", stmt, got, ok)
		}
	}
}

type fakeResultSet struct {
	cols []string
	rows [][]sqldriver.Value
}

type fakeMSSQLConnector struct {
	queryFn func(query string) ([]fakeResultSet, error)
}

func (c *fakeMSSQLConnector) Connect(context.Context) (sqldriver.Conn, error) {
	return &fakeMSSQLConn{queryFn: c.queryFn}, nil
}
func (c *fakeMSSQLConnector) Driver() sqldriver.Driver { return nil }

type fakeMSSQLConn struct {
	queryFn func(query string) ([]fakeResultSet, error)
}

func (c *fakeMSSQLConn) Prepare(string) (sqldriver.Stmt, error) { return nil, nil }
func (c *fakeMSSQLConn) Close() error                         { return nil }
func (c *fakeMSSQLConn) Begin() (sqldriver.Tx, error)         { return nil, nil }
func (c *fakeMSSQLConn) QueryContext(_ context.Context, query string, _ []sqldriver.NamedValue) (sqldriver.Rows, error) {
	sets, err := c.queryFn(query)
	if err != nil {
		return nil, err
	}
	return &fakeMSSQLRows{sets: sets}, nil
}

type fakeMSSQLRows struct {
	sets []fakeResultSet
	set  int
	pos  int
}

func (r *fakeMSSQLRows) Columns() []string {
	if r.set >= len(r.sets) {
		return nil
	}
	return r.sets[r.set].cols
}
func (r *fakeMSSQLRows) Close() error { return nil }
func (r *fakeMSSQLRows) Next(dest []sqldriver.Value) error {
	if r.set >= len(r.sets) || r.pos >= len(r.sets[r.set].rows) {
		return io.EOF
	}
	copy(dest, r.sets[r.set].rows[r.pos])
	r.pos++
	return nil
}
func (r *fakeMSSQLRows) HasNextResultSet() bool {
	return r.set+1 < len(r.sets)
}
func (r *fakeMSSQLRows) NextResultSet() error {
	if r.set+1 >= len(r.sets) {
		return io.EOF
	}
	r.set++
	r.pos = 0
	return nil
}

func TestExecuteMSSQLBatches_PagingRetryAndOrdering(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		errOnWrap string
	}{
		{
			name:      "join duplicate column error 8156",
			sql:       "SELECT * FROM sys.objects o JOIN sys.schemas s ON o.schema_id = s.schema_id",
			errOnWrap: "mssql: The column 'name' was specified multiple times for 'dhub_page'.",
		},
		{
			name:      "unnamed column error 8155",
			sql:       "SELECT 1, COUNT(*) FROM sys.objects",
			errOnWrap: "mssql: No column name was specified for column 1 of 'dhub_page'.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			db := sql.OpenDB(&fakeMSSQLConnector{
				queryFn: func(q string) ([]fakeResultSet, error) {
					queries = append(queries, q)
					if strings.Contains(q, "dhub_page") {
						return nil, errors.New(tc.errOnWrap)
					}
					return []fakeResultSet{{
						cols: []string{"val"},
						rows: [][]sqldriver.Value{{int64(1)}, {int64(2)}, {int64(3)}},
					}}, nil
				},
			})
			defer db.Close()

			res, err := ExecuteMSSQLBatches(context.Background(), db, QueryRequest{
				SQL:    tc.sql,
				Limit:  2,
				Offset: 1,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(queries) != 2 {
				t.Fatalf("expected wrapped attempt + fallback retry (2 queries), got %d: %v", len(queries), queries)
			}
			if len(res.Rows) != 2 || res.Rows[0][0] != int64(2) || res.Rows[1][0] != int64(3) {
				t.Fatalf("unexpected paged rows after retry: %#v", res.Rows)
			}
		})
	}
}

func TestExecuteMSSQLBatches_MultiResultAndProcedural(t *testing.T) {
	t.Run("multiple result sets via NextResultSet", func(t *testing.T) {
		db := sql.OpenDB(&fakeMSSQLConnector{
			queryFn: func(q string) ([]fakeResultSet, error) {
				return []fakeResultSet{
					{cols: []string{"Name"}, rows: [][]sqldriver.Value{{"users"}}},
					{cols: []string{"Column_name", "Type"}, rows: [][]sqldriver.Value{{"id", "int"}}},
				}, nil
			},
		})
		defer db.Close()

		res, err := ExecuteMSSQLBatches(context.Background(), db, QueryRequest{
			SQL:   "EXEC sp_help 'dbo.users'",
			Limit: 100,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res.Results) != 2 {
			t.Fatalf("expected 2 result sets, got %d", len(res.Results))
		}
		if res.Results[0].Columns[0].Name != "Name" || res.Results[1].Columns[0].Name != "Column_name" {
			t.Fatalf("unexpected result set columns: %+v", res.Results)
		}
	})

	for _, tc := range []struct {
		name string
		sql  string
		col  string
		val  any
	}{
		{"OUTPUT clause", "INSERT INTO dbo.t1 OUTPUT inserted.id VALUES (5)", "id", int64(5)},
		{"sp_who2", "sp_who2", "SPID", int64(52)},
		{"DECLARE batch", "DECLARE @x INT = 42; SELECT @x AS x;", "x", int64(42)},
		{"SET NOCOUNT batch", "SET NOCOUNT ON; SELECT 7 AS n;", "n", int64(7)},
		{"WITH CTE", "WITH c AS (SELECT 9 AS v) SELECT v FROM c", "v", int64(9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(&fakeMSSQLConnector{
				queryFn: func(q string) ([]fakeResultSet, error) {
					return []fakeResultSet{{
						cols: []string{tc.col},
						rows: [][]sqldriver.Value{{tc.val}},
					}}, nil
				},
			})
			defer db.Close()

			res, err := ExecuteMSSQLBatches(context.Background(), db, QueryRequest{
				SQL:   tc.sql,
				Limit: 100,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(res.Columns) != 1 || res.Columns[0].Name != tc.col {
				t.Fatalf("unexpected columns: %+v", res.Columns)
			}
			if len(res.Rows) != 1 || res.Rows[0][0] != tc.val {
				t.Fatalf("unexpected rows: %#v", res.Rows)
			}
		})
	}
}
