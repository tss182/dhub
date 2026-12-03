package postgres

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"

	"dhub/internal/driver"
)

func TestQuoteIdentEscapesQuotes(t *testing.T) {
	if got := quoteIdent(`we"ird`); got != `"we""ird"` {
		t.Fatalf("got %s", got)
	}
}

func TestDbForSelectsPools(t *testing.T) {
	drv, err := NewPostgresDriver("postgres://u:p@localhost:5432/appdb?sslmode=disable")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer drv.Close()

	// sql.Open is lazy, so no server is needed to verify pool routing.
	for _, name := range []string{"", "main", "appdb"} {
		db, err := drv.dbFor(name)
		if err != nil || db != drv.db {
			t.Fatalf("dbFor(%q) should use the default pool (err=%v)", name, err)
		}
	}

	other, err := drv.dbFor("analytics")
	if err != nil || other == drv.db {
		t.Fatalf("dbFor(analytics) should create a separate pool (err=%v)", err)
	}
	again, _ := drv.dbFor("analytics")
	if again != other {
		t.Fatalf("pool for the same database must be reused")
	}
}

func TestGeneratePostgresDDLIncludesIndexesAndFKRules(t *testing.T) {
	s := &driver.TableStructure{
		Columns: []driver.ColumnMeta{
			{Name: "id", DataType: "integer"},
			{Name: "user_id", DataType: "integer", IsNullable: true},
		},
		PrimaryKeys: []string{"id"},
		ForeignKeys: []driver.ForeignKeyMeta{{
			ConstraintName: "posts_user_fk", ColumnName: "user_id",
			RefSchema: "public", RefTable: "users", RefColumn: "id",
			OnUpdate: "NO ACTION", OnDelete: "CASCADE",
		}},
		CheckConstraints: []driver.CheckConstraintMeta{
			{Name: "posts_user_id_positive", Clause: "user_id > 0"},
		},
		Comment: "User posts table",
		Indexes: []driver.IndexMeta{
			{Name: "posts_pkey", Columns: []string{"id"}, IsPrimary: true, Method: "btree"},
			{Name: "idx_posts_user", Columns: []string{"user_id"}, IsUnique: true, Method: "btree"},
			{Name: "idx_posts_gin", Columns: []string{"user_id"}, Method: "gin"},
		},
	}
	ddl := generatePostgresDDL("public", "posts", s)

	for _, want := range []string{
		`ON DELETE CASCADE`,
		`CONSTRAINT "posts_user_id_positive" CHECK (user_id > 0)`,
		`COMMENT ON TABLE "posts" IS 'User posts table';`,
		`CREATE UNIQUE INDEX "idx_posts_user" ON "posts" ("user_id");`,
		`CREATE INDEX "idx_posts_gin" ON "posts" USING gin ("user_id");`,
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %q\n%s", want, ddl)
		}
	}
	if strings.Contains(ddl, "ON UPDATE NO ACTION") {
		t.Errorf("NO ACTION rule should be omitted\n%s", ddl)
	}
	if strings.Contains(ddl, `INDEX "posts_pkey"`) {
		t.Errorf("primary key index must not be emitted separately\n%s", ddl)
	}
}

func TestGeneratePostgresDDLIncludesPgvectorColumnsAndIndexes(t *testing.T) {
	s := &driver.TableStructure{
		Columns: []driver.ColumnMeta{
			{Name: "id", DataType: "bigint"},
			{Name: "embedding", DataType: "vector(1536)", IsNullable: true},
			{Name: "half_emb", DataType: "halfvec(768)", IsNullable: true},
		},
		PrimaryKeys: []string{"id"},
		Indexes: []driver.IndexMeta{
			{Name: "docs_pkey", Columns: []string{"id"}, IsPrimary: true, Method: "btree"},
			{
				Name:       "idx_docs_embedding_hnsw",
				Columns:    []string{"embedding"},
				Method:     "hnsw",
				Definition: "CREATE INDEX idx_docs_embedding_hnsw ON public.docs USING hnsw (embedding vector_cosine_ops) WITH (m='16', ef_construction='64')",
			},
			{
				Name:       "idx_docs_half_ivf",
				Columns:    []string{"half_emb"},
				Method:     "ivfflat",
				Definition: "CREATE INDEX idx_docs_half_ivf ON public.docs USING ivfflat (half_emb halfvec_l2_ops) WITH (lists='100')",
			},
		},
	}

	ddl := generatePostgresDDL("public", "docs", s)

	for _, want := range []string{
		`"embedding" vector(1536)`,
		`"half_emb" halfvec(768)`,
		`CREATE INDEX idx_docs_embedding_hnsw ON public.docs USING hnsw (embedding vector_cosine_ops) WITH (m='16', ef_construction='64');`,
		`CREATE INDEX idx_docs_half_ivf ON public.docs USING ivfflat (half_emb halfvec_l2_ops) WITH (lists='100');`,
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %q\n%s", want, ddl)
		}
	}
}

func TestFormatSQLVal(t *testing.T) {
	if got := formatSQLVal(nil); got != "NULL" {
		t.Errorf("nil = %q, want NULL", got)
	}
	if got := formatSQLVal("O'Reilly"); got != "'O''Reilly'" {
		t.Errorf("string = %q, want 'O''Reilly'", got)
	}
	if got := formatSQLVal(true); got != "TRUE" {
		t.Errorf("bool = %q, want TRUE", got)
	}
	if got := formatSQLVal(int64(42)); got != "42" {
		t.Errorf("int64 = %q, want 42", got)
	}
	if got := formatSQLVal([]byte{0xde, 0xad, 0xbe, 0xef}); got != `'\xdeadbeef'::bytea` {
		t.Errorf("bytes = %q, want '\\xdeadbeef'::bytea", got)
	}
}

func TestGeneratePostgresDDL_IdentityGeneratedCompositeFKAndGinIndex(t *testing.T) {
	s := &driver.TableStructure{
		Columns: []driver.ColumnMeta{
			{Name: "tenant_id", DataType: "bigint"},
			{Name: "id", DataType: "bigint", DefaultKind: "IDENTITY_ALWAYS"},
			{Name: "full_name", DataType: "text", DefaultKind: "GENERATED_STORED", DefaultValue: "(first_name || ' ' || last_name)", IsNullable: true},
			{Name: "status", DataType: "order_status", EnumValues: []string{"pending", "paid"}},
		},
		PrimaryKeys: []string{"tenant_id", "id"},
		ForeignKeys: []driver.ForeignKeyMeta{
			{
				ConstraintName: "fk_orders_customer",
				ColumnName:     "tenant_id",
				RefSchema:      "crm",
				RefTable:       "customers",
				RefColumn:      "tenant_id",
				OnDelete:       "CASCADE",
			},
			{
				ConstraintName: "fk_orders_customer",
				ColumnName:     "id",
				RefSchema:      "crm",
				RefTable:       "customers",
				RefColumn:      "id",
				OnDelete:       "CASCADE",
			},
		},
		Indexes: []driver.IndexMeta{
			{
				Name:       "idx_orders_lower_status",
				Method:     "gin",
				Definition: "CREATE INDEX idx_orders_lower_status ON public.orders USING gin (payload) WHERE (deleted_at IS NULL)",
			},
		},
	}

	ddl := generatePostgresDDL("public", "orders", s)
	for _, want := range []string{
		`"id" bigint NOT NULL GENERATED ALWAYS AS IDENTITY`,
		`"full_name" text GENERATED ALWAYS AS ((first_name || ' ' || last_name)) STORED`,
		`"status" order_status NOT NULL`,
		`PRIMARY KEY ("tenant_id", "id")`,
		`CONSTRAINT "fk_orders_customer" FOREIGN KEY ("tenant_id", "id") REFERENCES "crm"."customers" ("tenant_id", "id") ON DELETE CASCADE`,
		`CREATE INDEX idx_orders_lower_status ON public.orders USING gin (payload) WHERE (deleted_at IS NULL);`,
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %q\n%s", want, ddl)
		}
	}
}

func TestBuildSearchPathSQL(t *testing.T) {
	cases := []struct {
		name    string
		curPath string
		schema  string
		want    string
	}{
		{
			name:    "prepends new schema and preserves extensions",
			curPath: `"$user", public, extensions`,
			schema:  "analytics",
			want:    `SET search_path TO "analytics", "$user", public, extensions`,
		},
		{
			name:    "deduplicates unquoted and quoted schema case-insensitively",
			curPath: `Public, "Analytics", extensions`,
			schema:  "analytics",
			want:    `SET search_path TO "analytics", Public, extensions`,
		},
		{
			name:    "escapes quotes in schema name",
			curPath: `public`,
			schema:  `my"schema`,
			want:    `SET search_path TO "my""schema", public`,
		},
		{
			name:    "handles empty current search_path",
			curPath: "",
			schema:  "reporting",
			want:    `SET search_path TO "reporting"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildSearchPathSQL(tc.curPath, tc.schema)
			if got != tc.want {
				t.Errorf("buildSearchPathSQL(%q, %q) = %q, want %q", tc.curPath, tc.schema, got, tc.want)
			}
		})
	}
}

func TestFormatSQLVal_BackslashAndNaN(t *testing.T) {
	if got := formatSQLVal(`a\b'c`); got != `E'a\\b''c'` {
		t.Errorf("backslash string = %q, want %q", got, `E'a\\b''c'`)
	}
	if got := formatSQLVal("plain'text"); got != "'plain''text'" {
		t.Errorf("plain string = %q, want %q", got, "'plain''text'")
	}
	if got := formatSQLVal(math.NaN()); got != "'NaN'" {
		t.Errorf("NaN = %q, want 'NaN'", got)
	}
	if got := formatSQLVal(math.Inf(1)); got != "'Infinity'" {
		t.Errorf("+Inf = %q, want 'Infinity'", got)
	}
	if got := formatSQLVal(math.Inf(-1)); got != "'-Infinity'" {
		t.Errorf("-Inf = %q, want '-Infinity'", got)
	}
	if got := formatSQLVal(float32(math.NaN())); got != "'NaN'" {
		t.Errorf("float32 NaN = %q, want 'NaN'", got)
	}
	if got := formatSQLVal(float32(math.Inf(1))); got != "'Infinity'" {
		t.Errorf("float32 +Inf = %q, want 'Infinity'", got)
	}
	if got := formatSQLVal(float32(math.Inf(-1))); got != "'-Infinity'" {
		t.Errorf("float32 -Inf = %q, want '-Infinity'", got)
	}
}

func TestBuildInsertBatchStmt(t *testing.T) {
	changes := []driver.RowChange{
		{Type: "insert", Changes: map[string]any{"id": 1, "v": `a\b'; DROP TABLE x; --`}},
		{Type: "insert", Changes: map[string]any{"id": 2, "v": "ok"}},
		{Type: "insert", Changes: map[string]any{"id": 3, "other": "diff"}},
	}

	stmt, vals, nextIdx := buildInsertBatchStmt(`"public"."items"`, changes, 0, insertBatchSize, InsertOptions{
		OverridingSystemValue: true,
		OnConflictDoNothing:   true,
	})
	wantStmt := `INSERT INTO "public"."items" ("id", "v") OVERRIDING SYSTEM VALUE VALUES ($1, $2), ($3, $4) ON CONFLICT DO NOTHING`
	if stmt != wantStmt {
		t.Errorf("stmt = %q, want %q", stmt, wantStmt)
	}
	wantVals := []any{1, `a\b'; DROP TABLE x; --`, 2, "ok"}
	if !reflect.DeepEqual(vals, wantVals) {
		t.Errorf("vals = %#v, want %#v", vals, wantVals)
	}
	if nextIdx != 2 {
		t.Errorf("nextIdx = %d, want 2", nextIdx)
	}

	// Default values with ON CONFLICT DO NOTHING
	emptyStmt, emptyVals, emptyNext := buildInsertBatchStmt(`"public"."items"`, []driver.RowChange{
		{Type: "insert", Changes: map[string]any{}},
	}, 0, insertBatchSize, InsertOptions{
		OverridingSystemValue: true,
		OnConflictDoNothing:   true,
	})
	if emptyStmt != `INSERT INTO "public"."items" DEFAULT VALUES ON CONFLICT DO NOTHING` {
		t.Errorf("emptyStmt = %q", emptyStmt)
	}
	if len(emptyVals) != 0 || emptyNext != 1 {
		t.Errorf("emptyVals=%v emptyNext=%d", emptyVals, emptyNext)
	}
}

func TestInsertRows_Validation(t *testing.T) {
	drv := &PostgresDriver{}
	n, err := drv.InsertRows(context.Background(), "", "public", "items", nil, InsertOptions{})
	if err != nil || n != 0 {
		t.Fatalf("empty InsertRows = (%d, %v), want (0, nil)", n, err)
	}
	_, err = drv.InsertRows(context.Background(), "", "public", "items", []driver.RowChange{
		{Type: "update", Changes: map[string]any{"v": "x"}},
	}, InsertOptions{})
	if err == nil {
		t.Fatal("expected error for non-insert RowChange in InsertRows")
	}
}

func TestFormatSQLVal_Float32(t *testing.T) {
	if got := formatSQLVal(float32(0.1)); got != "0.1" {
		t.Errorf("formatSQLVal(float32(0.1)) = %q, want %q", got, "0.1")
	}
	if got := formatSQLVal(float32(3.14)); got != "3.14" {
		t.Errorf("formatSQLVal(float32(3.14)) = %q, want %q", got, "3.14")
	}
}

func TestTabSessionsUseSeparatePool(t *testing.T) {
	drv, err := NewPostgresDriver("postgres://u:p@localhost:5432/appdb?sslmode=disable")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer drv.Close()

	if mgr := drv.tabSessionMgr(); mgr == nil {
		t.Fatal("tabSessionMgr returned nil")
	}

	tabDefault, err := drv.tabPoolFor("appdb")
	if err != nil {
		t.Fatalf("tabPoolFor(appdb): %v", err)
	}
	if tabDefault == drv.db {
		t.Fatalf("tabPoolFor(appdb) must be separate from metadata pool drv.db")
	}
	for _, alias := range []string{"", "main"} {
		got, err := drv.tabPoolFor(alias)
		if err != nil {
			t.Fatalf("tabPoolFor(%q): %v", alias, err)
		}
		if got != tabDefault {
			t.Fatalf("tabPoolFor(%q) should share the default tab pool", alias)
		}
	}

	tabAnalytics, err := drv.tabPoolFor("analytics")
	if err != nil {
		t.Fatalf("tabPoolFor(analytics): %v", err)
	}
	metaAnalytics, err := drv.dbFor("analytics")
	if err != nil {
		t.Fatalf("dbFor(analytics): %v", err)
	}
	if tabAnalytics == metaAnalytics || tabAnalytics == tabDefault {
		t.Fatalf("tabPoolFor(analytics) must be distinct from metadata and default tab pools")
	}
	again, err := drv.tabPoolFor("analytics")
	if err != nil || again != tabAnalytics {
		t.Fatalf("tabPoolFor(analytics) must reuse pool (err=%v)", err)
	}

	drv.CloseDatabasePool("analytics")
	drv.mu.Lock()
	_, hasMeta := drv.pools["analytics"]
	_, hasTab := drv.tabPools["analytics"]
	drv.mu.Unlock()
	if hasMeta || hasTab {
		t.Fatalf("CloseDatabasePool should remove both metadata and tab pools (meta=%v, tab=%v)", hasMeta, hasTab)
	}
}

func TestConnStrFor(t *testing.T) {
	drv, err := NewPostgresDriver("postgres://u:p@localhost:5432/appdb?sslmode=disable")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer drv.Close()

	for _, name := range []string{"", "main", "appdb"} {
		got, err := drv.connStrFor(name)
		if err != nil || got != drv.connStr {
			t.Fatalf("connStrFor(%q) = (%q, %v), want %q", name, got, err, drv.connStr)
		}
	}
	got, err := drv.connStrFor("analytics")
	if err != nil {
		t.Fatalf("connStrFor(analytics): %v", err)
	}
	want := "postgres://u:p@localhost:5432/analytics?sslmode=disable"
	if got != want {
		t.Fatalf("connStrFor(analytics) = %q, want %q", got, want)
	}
}

func TestTrackExecutionLifecycle(t *testing.T) {
	drv, err := NewPostgresDriver("postgres://u:p@localhost:5432/appdb?sslmode=disable")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer drv.Close()

	// Without a registered tab PID, TrackExecution is a safe no-op and CancelExecution returns false.
	untrackMissing := drv.TrackExecution("exec-missing", "tab-unknown")
	cancelled, cErr := drv.CancelExecution("exec-missing")
	if cancelled || cErr != nil {
		t.Fatalf("CancelExecution(exec-missing) = (%v, %v), want (false, nil)", cancelled, cErr)
	}
	untrackMissing()

	// Simulate a pinned tab connection PID (as recorded by BeginTxForTab / Execute).
	drv.execMu.Lock()
	drv.tabPIDs["tab-1"] = pgExecEntry{pid: 4242, db: "appdb"}
	drv.execMu.Unlock()

	untrack := drv.TrackExecution("exec-1", "tab-1")
	drv.execMu.Lock()
	entry, ok := drv.activeExecs["exec-1"]
	drv.execMu.Unlock()
	if !ok || entry.pid != 4242 || entry.db != "appdb" {
		t.Fatalf("activeExecs[exec-1] = (%+v, %v), want {pid:4242 db:appdb}", entry, ok)
	}

	// TxEnded must preserve tabPIDs because the pinned tab connection remains open.
	drv.TxEnded("tab-1")
	drv.execMu.Lock()
	_, stillHasPID := drv.tabPIDs["tab-1"]
	drv.execMu.Unlock()
	if !stillHasPID {
		t.Fatal("TxEnded must not clear tabPIDs for pinned tab")
	}

	untrack()
	drv.execMu.Lock()
	_, stillActive := drv.activeExecs["exec-1"]
	drv.execMu.Unlock()
	if stillActive {
		t.Fatal("untrack must remove execution from activeExecs")
	}

	drv.CloseSession("tab-1")
	drv.execMu.Lock()
	_, afterClose := drv.tabPIDs["tab-1"]
	drv.execMu.Unlock()
	if afterClose {
		t.Fatal("CloseSession must remove tabPIDs entry")
	}
}

