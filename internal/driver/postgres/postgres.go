package postgres

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dhub/internal/driver"
	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// PostgresDriver keeps one connection pool per database. PostgreSQL cannot
// switch databases within a single connection, so every database the user
// browses or queries gets its own lazily-created pool derived from the same
// connection string (and therefore the same SSH tunnel / credentials).
const maxExtraPools = 8

type pgExecEntry struct {
	pid int
	db  string
}

type PostgresDriver struct {
	db        *sql.DB // pool for the default database
	connStr   string
	defaultDB string

	mu        sync.Mutex
	pools     map[string]*sql.DB // extra metadata pools keyed by database name
	poolOrder []string           // LRU order of extra pool keys
	tabPools  map[string]*sql.DB // dedicated pools for pinned tab sessions

	execMu      sync.Mutex
	activeExecs map[string]pgExecEntry
	tabPIDs     map[string]pgExecEntry

	tabSessOnce sync.Once
	tabSess     *driver.TabSessionManager
}

func (p *PostgresDriver) tabSessionMgr() *driver.TabSessionManager {
	p.tabSessOnce.Do(func() {
		p.tabSess = driver.NewTabSessionManager(p.tabPoolFor)
		p.tabSess.SetCleanup(func(ctx context.Context, conn *sql.Conn) {
			_, _ = conn.ExecContext(ctx, "DISCARD ALL")
		})
	})
	return p.tabSess
}

func openPool(connStr string) (*sql.DB, error) {
	db, err := sql.Open("pgx", connStr)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(6)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

func openTabPool(connStr string) (*sql.DB, error) {
	db, err := sql.Open("pgx", connStr)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(0)
	db.SetMaxIdleConns(0)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

func NewPostgresDriver(connStr string) (*PostgresDriver, error) {
	db, err := openPool(connStr)
	if err != nil {
		return nil, err
	}
	defaultDB := ""
	if u, perr := url.Parse(connStr); perr == nil {
		defaultDB = strings.TrimPrefix(u.Path, "/")
	}
	return &PostgresDriver{
		db:        db,
		connStr:   connStr,
		defaultDB: defaultDB,
		pools:     make(map[string]*sql.DB),
		tabPools:  make(map[string]*sql.DB),
		tabPIDs:   make(map[string]pgExecEntry),
	}, nil
}

func (p *PostgresDriver) connStrFor(database string) (string, error) {
	database = strings.TrimSpace(database)
	if database == "" || database == "main" || database == p.defaultDB {
		return p.connStr, nil
	}
	u, err := url.Parse(p.connStr)
	if err != nil {
		return "", fmt.Errorf("invalid connection string: %w", err)
	}
	u.Path = "/" + database
	u.RawPath = ""
	return u.String(), nil
}

// dbFor returns the metadata pool for the requested database, creating it on first use.
// Empty names, "main" (UI placeholder) and the default database use the default pool.
func (p *PostgresDriver) dbFor(database string) (*sql.DB, error) {
	database = strings.TrimSpace(database)
	if database == "" || database == "main" || database == p.defaultDB {
		return p.db, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if pool, ok := p.pools[database]; ok {
		// Move to most-recently-used position
		for i, name := range p.poolOrder {
			if name == database {
				p.poolOrder = append(p.poolOrder[:i], p.poolOrder[i+1:]...)
				break
			}
		}
		p.poolOrder = append(p.poolOrder, database)
		return pool, nil
	}

	connStr, err := p.connStrFor(database)
	if err != nil {
		return nil, err
	}

	pool, err := openPool(connStr)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(p.poolOrder) && len(p.poolOrder) >= maxExtraPools; {
		evict := p.poolOrder[i]
		oldPool, exists := p.pools[evict]
		if !exists {
			p.poolOrder = append(p.poolOrder[:i], p.poolOrder[i+1:]...)
			continue
		}
		if oldPool.Stats().InUse > 0 {
			i++
			continue
		}
		p.poolOrder = append(p.poolOrder[:i], p.poolOrder[i+1:]...)
		_ = oldPool.Close()
		delete(p.pools, evict)
	}
	p.pools[database] = pool
	p.poolOrder = append(p.poolOrder, database)
	return pool, nil
}

// tabPoolFor returns a dedicated pool for tab sessions targeting database,
// separate from the metadata pool (p.db / p.pools) so pinned tab connections
// never starve metadata or explorer queries.
func (p *PostgresDriver) tabPoolFor(database string) (*sql.DB, error) {
	database = strings.TrimSpace(database)
	key := database
	if key == "" || key == "main" {
		key = p.defaultDB
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.tabPools == nil {
		p.tabPools = make(map[string]*sql.DB)
	}
	if pool, ok := p.tabPools[key]; ok {
		return pool, nil
	}

	connStr, err := p.connStrFor(key)
	if err != nil {
		return nil, err
	}
	pool, err := openTabPool(connStr)
	if err != nil {
		return nil, err
	}
	p.tabPools[key] = pool
	return pool, nil
}

func (p *PostgresDriver) Ping(ctx context.Context) error {
	return p.db.PingContext(ctx)
}

// CopyToWriter streams a PostgreSQL COPY (...) TO STDOUT query directly into w.
func (p *PostgresDriver) CopyToWriter(ctx context.Context, database, copySQL string, w io.Writer) (int64, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return 0, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	var rowsCopied int64
	err = conn.Raw(func(driverConn any) error {
		stdConn, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("unexpected driver connection type %T", driverConn)
		}
		tag, cErr := stdConn.Conn().PgConn().CopyTo(ctx, w, copySQL)
		if cErr == nil {
			rowsCopied = tag.RowsAffected()
		}
		return cErr
	})
	return rowsCopied, err
}

// CopyFromRows streams rows into a PostgreSQL table using the native COPY FROM STDIN protocol.
func (p *PostgresDriver) CopyFromRows(ctx context.Context, database, schema, table string, columns []string, rows [][]any) (int64, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return 0, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	var ident pgx.Identifier
	if schema != "" && schema != "main" {
		ident = pgx.Identifier{schema, table}
	} else {
		ident = pgx.Identifier{table}
	}

	var copied int64
	err = conn.Raw(func(driverConn any) error {
		stdConn, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("unexpected driver connection type %T", driverConn)
		}
		n, cErr := stdConn.Conn().CopyFrom(ctx, ident, columns, pgx.CopyFromRows(rows))
		copied = n
		return cErr
	})
	return copied, err
}

// ServerVersion returns the PostgreSQL server version string.
func (p *PostgresDriver) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := p.db.QueryRowContext(ctx, `SHOW server_version;`).Scan(&ver); err != nil {
		return "", err
	}
	return strings.TrimSpace(ver), nil
}

var (
	_ driver.QueryCanceller     = (*PostgresDriver)(nil)
	_ driver.ServerInfoProvider = (*PostgresDriver)(nil)
	_ driver.RowStreamer        = (*PostgresDriver)(nil)
	_ driver.TabSessionDriver   = (*PostgresDriver)(nil)
)

// ServerInfo returns structured PostgreSQL server metadata.
func (p *PostgresDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error) {
	ver, err := p.ServerVersion(ctx)
	if err != nil {
		return nil, err
	}
	var tz string
	_ = p.db.QueryRowContext(ctx, `SHOW TimeZone;`).Scan(&tz)
	maj, min, pat := driver.ParseVersionTriplet(ver)
	return &driver.ServerInfo{
		Flavor:                   "postgres",
		Version:                  ver,
		Major:                    maj,
		Minor:                    min,
		Patch:                    pat,
		TimeZone:                 strings.TrimSpace(tz),
		SupportsExplainAnalyze:   true,
		SupportsCheckConstraints: true,
		SupportsRoles:            true,
		SupportsSequences:        true,
		SupportsReturning:        true,
	}, nil
}

// CloseDatabasePool closes and evicts any cached connection pool for the given database
// so administrative operations such as DROP DATABASE are not blocked by DHub's own pool.
func (p *PostgresDriver) CloseDatabasePool(database string) {
	database = strings.TrimSpace(database)
	if database == "" || database == p.defaultDB {
		return
	}
	if p.tabSess != nil {
		p.tabSess.CloseSessionsForDatabase(database)
	}
	p.execMu.Lock()
	for tabID, entry := range p.tabPIDs {
		if strings.EqualFold(entry.db, database) {
			delete(p.tabPIDs, tabID)
		}
	}
	p.execMu.Unlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	if pool, ok := p.pools[database]; ok {
		_ = pool.Close()
		delete(p.pools, database)
	}
	if pool, ok := p.tabPools[database]; ok {
		_ = pool.Close()
		delete(p.tabPools, database)
	}
	for i := 0; i < len(p.poolOrder); i++ {
		if p.poolOrder[i] == database {
			p.poolOrder = append(p.poolOrder[:i], p.poolOrder[i+1:]...)
			break
		}
	}
}

func (p *PostgresDriver) Close() error {
	if p.tabSess != nil {
		p.tabSess.CloseAll()
	}
	p.execMu.Lock()
	clear(p.tabPIDs)
	clear(p.activeExecs)
	p.execMu.Unlock()

	p.mu.Lock()
	for name, pool := range p.pools {
		_ = pool.Close()
		delete(p.pools, name)
	}
	for name, pool := range p.tabPools {
		_ = pool.Close()
		delete(p.tabPools, name)
	}
	p.mu.Unlock()

	if p.db != nil {
		return p.db.Close()
	}
	return nil
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func qualifiedName(schema, table string) string {
	if schema == "" {
		return quoteIdent(table)
	}
	return quoteIdent(schema) + "." + quoteIdent(table)
}

func (p *PostgresDriver) ListDatabases(ctx context.Context) ([]string, error) {
	query := `SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname;`
	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var dbs []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			dbs = append(dbs, name)
		}
	}
	return dbs, nil
}

func (p *PostgresDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return nil, err
	}
	query := `SELECT nspname FROM pg_catalog.pg_namespace
		WHERE nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
			AND nspname NOT LIKE 'pg_temp_%'
			AND nspname NOT LIKE 'pg_toast_temp_%'
		ORDER BY nspname;`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var schemas []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			schemas = append(schemas, name)
		}
	}
	return schemas, nil
}

func (p *PostgresDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return nil, err
	}

	var objects []driver.ObjectSummary

	// 1. Tables, Views, Materialized Views, and Partitioned Tables with row estimates, size, and comments
	classQuery := `
		SELECT
			c.relname,
			CASE c.relkind
				WHEN 'r' THEN 'table'
				WHEN 'v' THEN 'view'
				WHEN 'm' THEN 'materialized_view'
				WHEN 'p' THEN 'table'
				WHEN 'f' THEN 'foreign_table'
				ELSE 'other'
			END as obj_type,
			GREATEST(COALESCE(c.reltuples::bigint, -1), -1) as row_estimate,
			pg_size_pretty(pg_total_relation_size(c.oid)) as size_pretty,
			COALESCE(d.description, '') as comment
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_description d ON d.objoid = c.oid AND d.objsubid = 0
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'v', 'm', 'p', 'f')
		ORDER BY c.relname;`

	rows, err := db.QueryContext(ctx, classQuery, schema)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var name, objType, sizePretty, comment string
			var rowEstimate int64
			if err := rows.Scan(&name, &objType, &rowEstimate, &sizePretty, &comment); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        name,
					Type:        objType,
					RowEstimate: rowEstimate,
					SizePretty:  sizePretty,
					Comment:     comment,
				})
			}
		}
	} else {
		// Fallback for limited permissions
		fallbackQuery := `
			SELECT
				table_name,
				CASE table_type
					WHEN 'BASE TABLE' THEN 'table'
					WHEN 'VIEW' THEN 'view'
					ELSE 'other'
				END as obj_type
			FROM information_schema.tables
			WHERE table_schema = $1
			ORDER BY table_name;`
		if fbRows, fbErr := db.QueryContext(ctx, fallbackQuery, schema); fbErr == nil {
			defer fbRows.Close()
			for fbRows.Next() {
				var name, objType string
				if err := fbRows.Scan(&name, &objType); err == nil {
					objects = append(objects, driver.ObjectSummary{
						Schema:      schema,
						Name:        name,
						Type:        objType,
						RowEstimate: -1,
					})
				}
			}
		}
	}

	// 2. Sequences
	seqQuery := `
		SELECT c.relname, COALESCE(d.description, '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_description d ON d.objoid = c.oid AND d.objsubid = 0
		WHERE n.nspname = $1 AND c.relkind = 'S'
		ORDER BY c.relname;`
	if seqRows, sErr := db.QueryContext(ctx, seqQuery, schema); sErr == nil {
		defer seqRows.Close()
		for seqRows.Next() {
			var sName, sComment string
			if err := seqRows.Scan(&sName, &sComment); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        sName,
					Type:        "sequence",
					RowEstimate: -1,
					Comment:     sComment,
				})
			}
		}
	}

	// 3. Routines (Functions & Stored Procedures with signature & kind)
	routineQuery := `
		SELECT
			p.proname,
			CASE p.prokind WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END AS kind,
			pg_catalog.pg_get_function_identity_arguments(p.oid) AS args,
			COALESCE(d.description, '') AS comment
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		LEFT JOIN pg_catalog.pg_description d ON d.objoid = p.oid AND d.classoid = 'pg_proc'::regclass
		WHERE n.nspname = $1
		ORDER BY p.proname, args;`
	if routineRows, rErr := db.QueryContext(ctx, routineQuery, schema); rErr == nil {
		defer routineRows.Close()
		for routineRows.Next() {
			var rName, kind, args, rComment string
			if err := routineRows.Scan(&rName, &kind, &args, &rComment); err == nil {
				sig := fmt.Sprintf("[%s] (%s)", kind, args)
				if rComment != "" {
					sig += " " + rComment
				}
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        rName,
					Type:        "routine",
					RowEstimate: -1,
					Comment:     strings.TrimSpace(sig),
				})
			}
		}
	}

	// 4. Triggers (with parent table resolved)
	triggerQuery := `
		SELECT t.tgname, c.relname, COALESCE(d.description, '')
		FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_description d ON d.objoid = t.oid AND d.objsubid = 0
		WHERE n.nspname = $1 AND NOT t.tgisinternal
		ORDER BY t.tgname;`
	if triggerRows, tErr := db.QueryContext(ctx, triggerQuery, schema); tErr == nil {
		defer triggerRows.Close()
		for triggerRows.Next() {
			var tName, pTable, tComment string
			if err := triggerRows.Scan(&tName, &pTable, &tComment); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        tName,
					Type:        "trigger",
					RowEstimate: -1,
					ParentTable: pTable,
					Comment:     tComment,
				})
			}
		}
	}

	// 5. Extensions (schema-specific or public)
	extQuery := `
		SELECT e.extname, e.extversion, COALESCE(d.description, '')
		FROM pg_extension e
		JOIN pg_namespace n ON n.oid = e.extnamespace
		LEFT JOIN pg_description d ON d.objoid = e.oid
		WHERE n.nspname = $1
		ORDER BY e.extname;`
	if extRows, xErr := db.QueryContext(ctx, extQuery, schema); xErr == nil {
		defer extRows.Close()
		for extRows.Next() {
			var xName, xVer, xComment string
			if err := extRows.Scan(&xName, &xVer, &xComment); err == nil {
				desc := "v" + xVer
				if xComment != "" {
					desc += " - " + xComment
				}
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        xName,
					Type:        "extension",
					RowEstimate: -1,
					Comment:     desc,
				})
			}
		}
	}

	// 6. Custom Types (Enums, Domains, Ranges)
	typeQuery := `
		SELECT t.typname,
			CASE t.typtype WHEN 'e' THEN 'ENUM' WHEN 'd' THEN 'DOMAIN' WHEN 'r' THEN 'RANGE' ELSE 'TYPE' END AS kind,
			COALESCE(d.description, '')
		FROM pg_type t
		JOIN pg_namespace n ON n.oid = t.typnamespace
		LEFT JOIN pg_description d ON d.objoid = t.oid
		WHERE n.nspname = $1 AND t.typtype IN ('e', 'd', 'r')
		ORDER BY t.typname;`
	if typeRows, tErr := db.QueryContext(ctx, typeQuery, schema); tErr == nil {
		defer typeRows.Close()
		for typeRows.Next() {
			var tName, tKind, tComment string
			if err := typeRows.Scan(&tName, &tKind, &tComment); err == nil {
				desc := "[" + tKind + "]"
				if tComment != "" {
					desc += " " + tComment
				}
				objects = append(objects, driver.ObjectSummary{
					Schema:      schema,
					Name:        tName,
					Type:        "type",
					RowEstimate: -1,
					Comment:     desc,
				})
			}
		}
	}

	return objects, nil
}

func (p *PostgresDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return nil, err
	}

	structure := &driver.TableStructure{
		Schema:      schema,
		Name:        table,
		Columns:     []driver.ColumnMeta{},
		PrimaryKeys: []string{},
		ForeignKeys: []driver.ForeignKeyMeta{},
		Indexes:     []driver.IndexMeta{},
	}

	// 1. Get Primary Keys (ordered by position in the key via pg_constraint)
	pkQuery := `
		SELECT a.attname
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class cl ON cl.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = cl.relnamespace
		JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord) ON true
		JOIN pg_catalog.pg_attribute a ON a.attrelid = cl.oid AND a.attnum = k.attnum
		WHERE con.contype = 'p' AND n.nspname = $1 AND cl.relname = $2
		ORDER BY k.ord;`
	pkRows, err := db.QueryContext(ctx, pkQuery, schema, table)
	if err == nil {
		defer pkRows.Close()
		for pkRows.Next() {
			var pkCol string
			if err := pkRows.Scan(&pkCol); err == nil {
				structure.PrimaryKeys = append(structure.PrimaryKeys, pkCol)
			}
		}
	}

	pkSet := make(map[string]bool)
	for _, pk := range structure.PrimaryKeys {
		pkSet[pk] = true
	}

	// 2. Get Columns via pg_catalog (preserves exact format_type, identity/generated flags, and enum labels)
	colQuery := `
		SELECT
			a.attname,
			pg_catalog.format_type(a.atttypid, a.atttypmod) AS formatted_type,
			t.typname AS udt_name,
			NOT a.attnotnull AS is_nullable,
			COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') AS column_default,
			a.attidentity::text,
			a.attgenerated::text,
			COALESCE(pg_catalog.col_description(cl.oid, a.attnum), '') AS col_comment,
			COALESCE((
				SELECT string_agg(e.enumlabel, E'\x1f' ORDER BY e.enumsortorder)
				FROM pg_catalog.pg_enum e
				WHERE e.enumtypid = a.atttypid
			), '') AS enum_labels
		FROM pg_catalog.pg_attribute a
		JOIN pg_catalog.pg_class cl ON cl.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = cl.relnamespace
		JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE n.nspname = $1 AND cl.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attnum;`
	rows, err := db.QueryContext(ctx, colQuery, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var name, formattedType, udtName, defVal, attIdentity, attGenerated, colComment, enumLabelsRaw string
		var isNullable bool
		if err := rows.Scan(&name, &formattedType, &udtName, &isNullable, &defVal, &attIdentity, &attGenerated, &colComment, &enumLabelsRaw); err == nil {
			defaultKind := ""
			switch attIdentity {
			case "a":
				defaultKind = "IDENTITY_ALWAYS"
			case "d":
				defaultKind = "IDENTITY_BY_DEFAULT"
			}
			if attGenerated == "s" {
				defaultKind = "GENERATED_STORED"
			} else if defaultKind == "" && defVal != "" {
				defaultKind = "DEFAULT"
			}
			isAuto := strings.HasPrefix(strings.ToLower(defVal), "nextval(") ||
				attIdentity == "a" || attIdentity == "d"

			var enumValues []string
			if enumLabelsRaw != "" {
				enumValues = strings.Split(enumLabelsRaw, "\x1f")
			}

			structure.Columns = append(structure.Columns, driver.ColumnMeta{
				Name:         name,
				DataType:     formattedType,
				RawType:      udtName,
				IsNullable:   isNullable,
				IsPrimaryKey: pkSet[name],
				IsAutoIncr:   isAuto,
				DefaultValue: defVal,
				DefaultKind:  defaultKind,
				EnumValues:   enumValues,
				Comment:      colComment,
			})
		}
	}

	// 2b. Table comment
	var tblComment *string
	_ = db.QueryRowContext(ctx, `
		SELECT pg_catalog.obj_description(c.oid, 'pg_class')
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2;`, schema, table).Scan(&tblComment)
	if tblComment != nil {
		structure.Comment = *tblComment
	}

	// 3. Get Foreign Keys via pg_constraint (supports cross-schema and composite FKs accurately)
	fkQuery := `
		SELECT
			con.conname,
			src_a.attname AS col_name,
			ref_n.nspname AS ref_schema,
			ref_c.relname AS ref_table,
			ref_a.attname AS ref_column,
			CASE con.confupdtype
				WHEN 'a' THEN 'NO ACTION'
				WHEN 'r' THEN 'RESTRICT'
				WHEN 'c' THEN 'CASCADE'
				WHEN 'n' THEN 'SET NULL'
				WHEN 'd' THEN 'SET DEFAULT'
				ELSE 'NO ACTION'
			END AS on_update,
			CASE con.confdeltype
				WHEN 'a' THEN 'NO ACTION'
				WHEN 'r' THEN 'RESTRICT'
				WHEN 'c' THEN 'CASCADE'
				WHEN 'n' THEN 'SET NULL'
				WHEN 'd' THEN 'SET DEFAULT'
				ELSE 'NO ACTION'
			END AS on_delete
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class src_c ON src_c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace src_n ON src_n.oid = src_c.relnamespace
		JOIN pg_catalog.pg_class ref_c ON ref_c.oid = con.confrelid
		JOIN pg_catalog.pg_namespace ref_n ON ref_n.oid = ref_c.relnamespace
		JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(src_attnum, ref_attnum, ord) ON true
		JOIN pg_catalog.pg_attribute src_a ON src_a.attrelid = src_c.oid AND src_a.attnum = k.src_attnum
		JOIN pg_catalog.pg_attribute ref_a ON ref_a.attrelid = ref_c.oid AND ref_a.attnum = k.ref_attnum
		WHERE con.contype = 'f' AND src_n.nspname = $1 AND src_c.relname = $2
		ORDER BY con.conname, k.ord;`
	fkRows, err := db.QueryContext(ctx, fkQuery, schema, table)
	if err == nil {
		defer fkRows.Close()
		for fkRows.Next() {
			var cName, col, fSchema, fTable, fCol, onUpdate, onDelete string
			if err := fkRows.Scan(&cName, &col, &fSchema, &fTable, &fCol, &onUpdate, &onDelete); err == nil {
				structure.ForeignKeys = append(structure.ForeignKeys, driver.ForeignKeyMeta{
					ConstraintName: cName,
					ColumnName:     col,
					RefSchema:      fSchema,
					RefTable:       fTable,
					RefColumn:      fCol,
					OnUpdate:       onUpdate,
					OnDelete:       onDelete,
				})
			}
		}
	}

	// 4. Get Indexes (includes expression indexes where attnum = 0 via LEFT JOIN)
	idxQuery := `
		SELECT i.relname, ix.indisunique, ix.indisprimary, am.amname, COALESCE(a.attname, ''), COALESCE(pg_catalog.pg_get_indexdef(i.oid), '')
		FROM pg_catalog.pg_class t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_catalog.pg_index ix ON ix.indrelid = t.oid
		JOIN pg_catalog.pg_class i ON i.oid = ix.indexrelid
		JOIN pg_catalog.pg_am am ON am.oid = i.relam
		JOIN LATERAL unnest(ix.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum AND k.attnum > 0
		WHERE n.nspname = $1 AND t.relname = $2
		ORDER BY i.relname, k.ord;`
	if idxRows, idxErr := db.QueryContext(ctx, idxQuery, schema, table); idxErr == nil {
		defer idxRows.Close()
		idxPos := make(map[string]int)
		for idxRows.Next() {
			var idxName, method, colName, idxDef string
			var isUnique, isPrimary bool
			if err := idxRows.Scan(&idxName, &isUnique, &isPrimary, &method, &colName, &idxDef); err != nil {
				continue
			}
			pos, exists := idxPos[idxName]
			if !exists {
				pos = len(structure.Indexes)
				idxPos[idxName] = pos
				structure.Indexes = append(structure.Indexes, driver.IndexMeta{
					Name:       idxName,
					Columns:    []string{},
					IsUnique:   isUnique,
					IsPrimary:  isPrimary,
					Type:       method,
					Method:     method,
					Definition: idxDef,
				})
			}
			if colName != "" {
				structure.Indexes[pos].Columns = append(structure.Indexes[pos].Columns, colName)
			}
		}
	}

	// 4b. Get Check Constraints
	chkQuery := `
		SELECT c.conname, pg_get_constraintdef(c.oid)
		FROM pg_constraint c
		JOIN pg_namespace n ON n.oid = c.connamespace
		JOIN pg_class cl ON cl.oid = c.conrelid
		WHERE n.nspname = $1 AND cl.relname = $2 AND c.contype = 'c';`
	if chkRows, chkErr := db.QueryContext(ctx, chkQuery, schema, table); chkErr == nil {
		defer chkRows.Close()
		for chkRows.Next() {
			var cName, cDef string
			if err := chkRows.Scan(&cName, &cDef); err == nil {
				structure.CheckConstraints = append(structure.CheckConstraints, driver.CheckConstraintMeta{
					Name:   cName,
					Clause: cDef,
				})
			}
		}
	}

	// 4c. Get Triggers
	trgQuery := `
		SELECT trigger_name, action_timing, string_agg(event_manipulation, ' OR '), action_statement
		FROM information_schema.triggers
		WHERE event_object_schema = $1 AND event_object_table = $2
		GROUP BY trigger_name, action_timing, action_statement
		ORDER BY trigger_name;`
	if trgRows, trgErr := db.QueryContext(ctx, trgQuery, schema, table); trgErr == nil {
		defer trgRows.Close()
		for trgRows.Next() {
			var tName, timing, event, stmt string
			if err := trgRows.Scan(&tName, &timing, &event, &stmt); err == nil {
				structure.Triggers = append(structure.Triggers, driver.TriggerMeta{
					Name:      tName,
					Timing:    timing,
					Event:     event,
					Statement: stmt,
				})
			}
		}
	}

	// 4d. Get Partition Key (for partitioned tables)
	var partKey string
	_ = db.QueryRowContext(ctx, `
		SELECT COALESCE(pg_get_partkeydef(c.oid), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_partitioned_table pt ON pt.partrelid = c.oid
		WHERE n.nspname = $1 AND c.relname = $2
		LIMIT 1`, schema, table).Scan(&partKey)
	if strings.TrimSpace(partKey) != "" {
		structure.PartitionKey = strings.TrimSpace(partKey)
	}

	// 5. Generate DDL
	var relKind, viewDef string
	_ = db.QueryRowContext(ctx, `
		SELECT c.relkind::text, COALESCE(pg_get_viewdef(c.oid, true), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2
		LIMIT 1`, schema, table).Scan(&relKind, &viewDef)
	if (relKind == "v" || relKind == "m") && strings.TrimSpace(viewDef) != "" {
		prefix := qualifiedName(schema, table)
		if schema == "" || schema == "public" {
			prefix = quoteIdent(table)
		}
		if relKind == "m" {
			structure.DDL = fmt.Sprintf("CREATE MATERIALIZED VIEW %s AS\n%s;", prefix, strings.TrimRight(strings.TrimSpace(viewDef), ";"))
		} else {
			structure.DDL = fmt.Sprintf("CREATE OR REPLACE VIEW %s AS\n%s;", prefix, strings.TrimRight(strings.TrimSpace(viewDef), ";"))
		}
	} else {
		structure.DDL = generatePostgresDDL(schema, table, structure)
	}

	return structure, nil
}

func generatePostgresDDL(schema, table string, s *driver.TableStructure) string {
	var sb strings.Builder
	prefix := qualifiedName(schema, table)
	if schema == "" || schema == "public" {
		prefix = quoteIdent(table)
	}
	sb.WriteString(fmt.Sprintf("CREATE TABLE %s (\n", prefix))

	var defs []string
	for _, c := range s.Columns {
		def := fmt.Sprintf("  %s %s", quoteIdent(c.Name), c.DataType)
		if c.DefaultKind == "GENERATED_STORED" && c.DefaultValue != "" {
			def += fmt.Sprintf(" GENERATED ALWAYS AS (%s) STORED", c.DefaultValue)
		} else {
			if !c.IsNullable {
				def += " NOT NULL"
			}
			if c.DefaultKind == "IDENTITY_ALWAYS" {
				def += " GENERATED ALWAYS AS IDENTITY"
			} else if c.DefaultKind == "IDENTITY_BY_DEFAULT" {
				def += " GENERATED BY DEFAULT AS IDENTITY"
			} else if c.DefaultValue != "" {
				def += " DEFAULT " + c.DefaultValue
			}
		}
		defs = append(defs, def)
	}

	if len(s.PrimaryKeys) > 0 {
		var pkCols []string
		for _, pk := range s.PrimaryKeys {
			pkCols = append(pkCols, quoteIdent(pk))
		}
		defs = append(defs, fmt.Sprintf("  CONSTRAINT %s PRIMARY KEY (%s)", quoteIdent(table+"_pkey"), strings.Join(pkCols, ", ")))
	}

	// Group composite Foreign Keys by constraint name while preserving order
	type fkGroup struct {
		name     string
		cols     []string
		refCols  []string
		refSch   string
		refTbl   string
		onUpdate string
		onDelete string
	}
	var fkGroups []*fkGroup
	fkByName := make(map[string]*fkGroup)
	for _, fk := range s.ForeignKeys {
		cName := fk.ConstraintName
		if cName == "" {
			cName = fmt.Sprintf("%s_%s_fkey", table, fk.ColumnName)
		}
		g, ok := fkByName[cName]
		if !ok {
			g = &fkGroup{
				name:     cName,
				refSch:   fk.RefSchema,
				refTbl:   fk.RefTable,
				onUpdate: fk.OnUpdate,
				onDelete: fk.OnDelete,
			}
			fkByName[cName] = g
			fkGroups = append(fkGroups, g)
		}
		g.cols = append(g.cols, quoteIdent(fk.ColumnName))
		g.refCols = append(g.refCols, quoteIdent(fk.RefColumn))
	}
	for _, g := range fkGroups {
		def := fmt.Sprintf("  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			quoteIdent(g.name), strings.Join(g.cols, ", "), qualifiedName(g.refSch, g.refTbl), strings.Join(g.refCols, ", "))
		if g.onUpdate != "" && !strings.EqualFold(g.onUpdate, "NO ACTION") {
			def += " ON UPDATE " + g.onUpdate
		}
		if g.onDelete != "" && !strings.EqualFold(g.onDelete, "NO ACTION") {
			def += " ON DELETE " + g.onDelete
		}
		defs = append(defs, def)
	}

	for _, chk := range s.CheckConstraints {
		clause := chk.Clause
		if strings.HasPrefix(strings.ToUpper(clause), "CHECK ") {
			defs = append(defs, fmt.Sprintf("  CONSTRAINT %s %s", quoteIdent(chk.Name), clause))
		} else {
			defs = append(defs, fmt.Sprintf("  CONSTRAINT %s CHECK (%s)", quoteIdent(chk.Name), clause))
		}
	}

	sb.WriteString(strings.Join(defs, ",\n"))
	sb.WriteString("\n);")

	if s.Comment != "" {
		sb.WriteString(fmt.Sprintf("\n\nCOMMENT ON TABLE %s IS '%s';", prefix, strings.ReplaceAll(s.Comment, "'", "''")))
	}
	for _, col := range s.Columns {
		if col.Comment != "" {
			sb.WriteString(fmt.Sprintf("\nCOMMENT ON COLUMN %s.%s IS '%s';", prefix, quoteIdent(col.Name), strings.ReplaceAll(col.Comment, "'", "''")))
		}
	}

	for _, idx := range s.Indexes {
		if idx.IsPrimary {
			continue
		}
		if idx.Definition != "" {
			def := strings.TrimRight(strings.TrimSpace(idx.Definition), ";")
			sb.WriteString(fmt.Sprintf("\n\n%s;", def))
			continue
		}
		var cols []string
		for _, c := range idx.Columns {
			cols = append(cols, quoteIdent(c))
		}
		unique := ""
		if idx.IsUnique {
			unique = "UNIQUE "
		}
		method := ""
		if idx.Method != "" && !strings.EqualFold(idx.Method, "btree") {
			method = " USING " + idx.Method
		}
		sb.WriteString(fmt.Sprintf("\n\nCREATE %sINDEX %s ON %s%s (%s);", unique, quoteIdent(idx.Name), prefix, method, strings.Join(cols, ", ")))
	}

	return sb.String()
}

func (p *PostgresDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	var conn *sql.Conn
	var sessionReset bool
	var err error
	if req.TabID != "" {
		var release func()
		conn, release, sessionReset, err = p.tabSessionMgr().Acquire(ctx, req.TabID, req.Database)
		if err != nil {
			return nil, err
		}
		defer release()
	} else {
		db, dErr := p.dbFor(req.Database)
		if dErr != nil {
			return nil, dErr
		}
		conn, err = db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
	}

	if req.Schema != "" && req.Schema != "main" {
		if sErr := setSchemaSearchPath(ctx, conn, req.Schema); sErr != nil {
			return nil, fmt.Errorf("failed to set search_path to %q: %w", req.Schema, sErr)
		}
		if req.TabID == "" {
			defer func() {
				_, _ = conn.ExecContext(context.Background(), `RESET search_path`)
			}()
		}
	}

	if req.ExecutionID != "" || req.TabID != "" {
		needPID := req.ExecutionID != ""
		if !needPID && req.TabID != "" {
			p.execMu.Lock()
			tabEntry, hasTabPID := p.tabPIDs[req.TabID]
			p.execMu.Unlock()
			needPID = !hasTabPID || sessionReset || tabEntry.db != req.Database
		}
		if needPID {
			var pid int
			if pErr := conn.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); pErr == nil && pid > 0 {
				entry := pgExecEntry{pid: pid, db: req.Database}
				p.execMu.Lock()
				if req.TabID != "" {
					if p.tabPIDs == nil {
						p.tabPIDs = make(map[string]pgExecEntry)
					}
					p.tabPIDs[req.TabID] = entry
				}
				if req.ExecutionID != "" {
					if p.activeExecs == nil {
						p.activeExecs = make(map[string]pgExecEntry)
					}
					p.activeExecs[req.ExecutionID] = entry
				}
				p.execMu.Unlock()
				if req.ExecutionID != "" {
					defer func() {
						p.execMu.Lock()
						delete(p.activeExecs, req.ExecutionID)
						p.execMu.Unlock()
					}()
				}
			}
		}
	}

	res, execErr := driver.ExecuteStatementsWithDialect(ctx, conn, req, "postgres")
	if res != nil {
		normalizePGQueryResult(res)
		if sessionReset {
			res.SessionReset = true
		}
	}
	return res, execErr
}

func (p *PostgresDriver) BeginTxForTab(ctx context.Context, tabID, database string) (*sql.Tx, error) {
	conn, release, _, err := p.tabSessionMgr().Acquire(ctx, tabID, database)
	if err != nil {
		return nil, err
	}
	var pid int
	if pErr := conn.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); pErr == nil && pid > 0 {
		p.execMu.Lock()
		if p.tabPIDs == nil {
			p.tabPIDs = make(map[string]pgExecEntry)
		}
		p.tabPIDs[tabID] = pgExecEntry{pid: pid, db: database}
		p.execMu.Unlock()
	}
	release()
	return p.tabSessionMgr().BeginTxForTab(ctx, tabID, database)
}

func (p *PostgresDriver) TxEnded(tabID string) {
	p.tabSessionMgr().TxEnded(tabID)
}

// TabTxStatus returns the PostgreSQL wire transaction status for the tab's pinned connection:
// 'I' (idle), 'T' (in transaction), or 'E' (failed/aborted transaction).
func (p *PostgresDriver) TabTxStatus(tabID string) (byte, error) {
	var st byte
	err := p.tabSessionMgr().WithRawConn(tabID, func(dc any) error {
		c, ok := dc.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("unexpected driver conn %T", dc)
		}
		st = c.Conn().PgConn().TxStatus()
		return nil
	})
	return st, err
}

func (p *PostgresDriver) CloseSession(tabID string) {
	p.tabSessionMgr().CloseSession(tabID)
	p.execMu.Lock()
	delete(p.tabPIDs, tabID)
	p.execMu.Unlock()
}

func (p *PostgresDriver) TrackExecution(executionID, tabID string) func() {
	p.execMu.Lock()
	entry, ok := p.tabPIDs[tabID]
	if ok && executionID != "" {
		if p.activeExecs == nil {
			p.activeExecs = make(map[string]pgExecEntry)
		}
		p.activeExecs[executionID] = entry
	}
	p.execMu.Unlock()
	return func() {
		if executionID == "" {
			return
		}
		p.execMu.Lock()
		delete(p.activeExecs, executionID)
		p.execMu.Unlock()
	}
}

func (p *PostgresDriver) CancelExecution(executionID string) (bool, error) {
	p.execMu.Lock()
	entry, ok := p.activeExecs[executionID]
	p.execMu.Unlock()
	if !ok || entry.pid <= 0 {
		return false, nil
	}
	connStr, err := p.connStrFor(entry.db)
	if err != nil {
		return false, err
	}
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(cctx, connStr)
	if err != nil {
		return false, err
	}
	defer conn.Close(context.Background())
	var cancelled bool
	if err := conn.QueryRow(cctx, `SELECT pg_cancel_backend($1)`, entry.pid).Scan(&cancelled); err != nil {
		return false, err
	}
	return cancelled, nil
}

func (p *PostgresDriver) StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	db, err := p.dbFor(req.Database)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if req.Schema != "" && req.Schema != "main" {
		if sErr := setSchemaSearchPath(ctx, conn, req.Schema); sErr != nil {
			return fmt.Errorf("failed to set search_path to %q: %w", req.Schema, sErr)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), `RESET search_path`)
		}()
	}

	return driver.StreamQueryWithDialect(ctx, conn, req, "postgres", func(cols []driver.ColumnMeta, row []any) error {
		normalizePGResultRow(cols, row)
		return onRow(cols, row)
	})
}

// setSchemaSearchPath prepends schema to the existing session search_path without dropping
// database-level schemas such as extensions or public.
func setSchemaSearchPath(ctx context.Context, conn *sql.Conn, schema string) error {
	var curPath string
	if err := conn.QueryRowContext(ctx, `SELECT current_setting('search_path')`).Scan(&curPath); err != nil {
		_, execErr := conn.ExecContext(ctx, fmt.Sprintf(`SET search_path TO %s, public`, quoteIdent(schema)))
		return execErr
	}
	_, err := conn.ExecContext(ctx, buildSearchPathSQL(curPath, schema))
	return err
}

func buildSearchPathSQL(curPath, schema string) string {
	qSchema := quoteIdent(schema)
	parts := []string{qSchema}
	for _, raw := range strings.Split(curPath, ",") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.EqualFold(trimmed, schema) || strings.EqualFold(trimmed, qSchema) {
			continue
		}
		parts = append(parts, trimmed)
	}
	return fmt.Sprintf(`SET search_path TO %s`, strings.Join(parts, ", "))
}

func (p *PostgresDriver) BeginTx(ctx context.Context, database string) (*sql.Tx, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return nil, err
	}
	return db.BeginTx(ctx, nil)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (p *PostgresDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	var statements []string
	prefix := qualifiedName(schema, table)

	for _, c := range changes {
		switch c.Type {
		case "insert":
			cols := []string{}
			vals := []string{}
			for _, k := range sortedKeys(c.Changes) {
				cols = append(cols, quoteIdent(k))
				vals = append(vals, formatSQLVal(c.Changes[k]))
			}
			stmt := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s);`, prefix, strings.Join(cols, ", "), strings.Join(vals, ", "))
			if len(cols) == 0 {
				stmt = fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES;`, prefix)
			}
			statements = append(statements, stmt)
		case "update":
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
			statements = append(statements, fmt.Sprintf(`UPDATE %s SET %s WHERE %s;`, prefix, strings.Join(sets, ", "), strings.Join(where, " AND ")))
		case "delete":
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = %s`, quoteIdent(k), formatSQLVal(c.PrimaryKey[k])))
				}
			}
			statements = append(statements, fmt.Sprintf(`DELETE FROM %s WHERE %s;`, prefix, strings.Join(where, " AND ")))
		}
	}
	return statements, nil
}

// InsertOptions controls PostgreSQL-specific INSERT clauses for batch imports.
type InsertOptions struct {
	OnConflictDoNothing   bool
	OverridingSystemValue bool
}

const insertBatchSize = 100
const maxPGParams = 65535

// buildInsertBatchStmt builds a parameterized multi-row INSERT statement for consecutive
// homogeneous "insert" RowChanges starting at startIdx, returning the SQL, bound values,
// and the exclusive end index of the batch.
func buildInsertBatchStmt(prefix string, changes []driver.RowChange, startIdx, maxBatch int, opts InsertOptions) (string, []any, int) {
	c := changes[startIdx]
	cols := sortedKeys(c.Changes)
	if len(cols) == 0 {
		stmt := fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES`, prefix)
		if opts.OnConflictDoNothing {
			stmt += " ON CONFLICT DO NOTHING"
		}
		return stmt, nil, startIdx + 1
	}

	batchEnd := startIdx + 1
	for batchEnd < len(changes) && (batchEnd-startIdx) < maxBatch {
		if (batchEnd-startIdx+1)*len(cols) > maxPGParams {
			break
		}
		next := changes[batchEnd]
		if next.Type != "insert" {
			break
		}
		nextCols := sortedKeys(next.Changes)
		if len(nextCols) != len(cols) {
			break
		}
		same := true
		for k := range cols {
			if cols[k] != nextCols[k] {
				same = false
				break
			}
		}
		if !same {
			break
		}
		batchEnd++
	}

	qCols := make([]string, len(cols))
	for k, col := range cols {
		qCols[k] = quoteIdent(col)
	}
	tupleStrs := make([]string, 0, batchEnd-startIdx)
	vals := make([]any, 0, (batchEnd-startIdx)*len(cols))
	paramIdx := 1
	for b := startIdx; b < batchEnd; b++ {
		rowChanges := changes[b].Changes
		placeholders := make([]string, len(cols))
		for k, col := range cols {
			placeholders[k] = fmt.Sprintf("$%d", paramIdx)
			vals = append(vals, rowChanges[col])
			paramIdx++
		}
		tupleStrs = append(tupleStrs, "("+strings.Join(placeholders, ", ")+")")
	}

	overriding := ""
	if opts.OverridingSystemValue {
		overriding = " OVERRIDING SYSTEM VALUE"
	}
	onConflict := ""
	if opts.OnConflictDoNothing {
		onConflict = " ON CONFLICT DO NOTHING"
	}
	stmt := fmt.Sprintf(`INSERT INTO %s (%s)%s VALUES %s%s`, prefix, strings.Join(qCols, ", "), overriding, strings.Join(tupleStrs, ", "), onConflict)
	return stmt, vals, batchEnd
}

// InsertRows executes parameterized batch INSERT statements for the given changes
// inside a single transaction, optionally applying OVERRIDING SYSTEM VALUE and
// ON CONFLICT DO NOTHING.
func (p *PostgresDriver) InsertRows(ctx context.Context, database, schema, table string, changes []driver.RowChange, opts InsertOptions) (int64, error) {
	if len(changes) == 0 {
		return 0, nil
	}
	for i, c := range changes {
		if c.Type != "insert" {
			return 0, fmt.Errorf("InsertRows only supports insert changes, got %q at index %d", c.Type, i)
		}
	}

	db, err := p.dbFor(database)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	prefix := qualifiedName(schema, table)
	var totalAffected int64
	for i := 0; i < len(changes); {
		stmt, vals, nextIdx := buildInsertBatchStmt(prefix, changes, i, insertBatchSize, opts)
		res, err := tx.ExecContext(ctx, stmt, vals...)
		if err != nil {
			return 0, err
		}
		ra, _ := res.RowsAffected()
		totalAffected += ra
		i = nextIdx
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return totalAffected, nil
}

func (p *PostgresDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	db, err := p.dbFor(database)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	prefix := qualifiedName(schema, table)

	var totalAffected int64
	for i := 0; i < len(changes); i++ {
		c := changes[i]
		switch c.Type {
		case "insert":
			stmt, vals, nextIdx := buildInsertBatchStmt(prefix, changes, i, insertBatchSize, InsertOptions{})
			res, err := tx.ExecContext(ctx, stmt, vals...)
			if err != nil {
				return 0, err
			}
			ra, _ := res.RowsAffected()
			totalAffected += ra
			i = nextIdx - 1
		case "update":
			if len(c.PrimaryKey) == 0 {
				return 0, fmt.Errorf("cannot update row without primary key")
			}
			sets := []string{}
			vals := []any{}
			idx := 1
			for _, k := range sortedKeys(c.Changes) {
				sets = append(sets, fmt.Sprintf(`%s = $%d`, quoteIdent(k), idx))
				vals = append(vals, c.Changes[k])
				idx++
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = $%d`, quoteIdent(k), idx))
					vals = append(vals, c.PrimaryKey[k])
					idx++
				}
			}
			stmt := fmt.Sprintf(`UPDATE %s SET %s WHERE %s`, prefix, strings.Join(sets, ", "), strings.Join(where, " AND "))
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
			idx := 1
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					where = append(where, fmt.Sprintf(`%s = $%d`, quoteIdent(k), idx))
					vals = append(vals, c.PrimaryKey[k])
					idx++
				}
			}
			stmt := fmt.Sprintf(`DELETE FROM %s WHERE %s`, prefix, strings.Join(where, " AND "))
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

func formatStringSQLVal(s string) string {
	if strings.Contains(s, `\`) {
		escaped := strings.ReplaceAll(s, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, "'", "''")
		return "E'" + escaped + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func formatFloatSQLVal(f float64) (string, bool) {
	if math.IsNaN(f) {
		return "'NaN'", true
	}
	if math.IsInf(f, 1) {
		return "'Infinity'", true
	}
	if math.IsInf(f, -1) {
		return "'-Infinity'", true
	}
	return "", false
}

func formatSQLVal(v any) string {
	if v == nil {
		return "NULL"
	}
	switch val := v.(type) {
	case bool:
		if val {
			return "TRUE"
		}
		return "FALSE"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprintf("%v", val)
	case float32:
		if special, ok := formatFloatSQLVal(float64(val)); ok {
			return special
		}
		return strconv.FormatFloat(float64(val), 'g', -1, 32)
	case float64:
		if special, ok := formatFloatSQLVal(val); ok {
			return special
		}
		return fmt.Sprintf("%v", val)
	case []byte:
		return fmt.Sprintf("'\\x%s'::bytea", hex.EncodeToString(val))
	case time.Time:
		return "'" + val.Format("2006-01-02 15:04:05.999999Z07:00") + "'"
	case string:
		return formatStringSQLVal(val)
	case map[string]any, []any:
		if b, err := json.Marshal(val); err == nil {
			return formatStringSQLVal(string(b))
		}
		return formatStringSQLVal(fmt.Sprintf("%v", val))
	default:
		return formatStringSQLVal(fmt.Sprintf("%v", val))
	}
}

// normalizePGFloatValue rounds float4/real values (returned by pgx stdlib as float64(float32))
// back to their shortest float32 decimal representation so 0.1::real displays as 0.1 instead of
// 0.10000000149011612, and converts IEEE-754 NaN/Infinity values to JSON-safe strings.
func normalizePGFloatValue(v any, dataType string) any {
	switch val := v.(type) {
	case float32:
		if math.IsNaN(float64(val)) {
			return "NaN"
		}
		if math.IsInf(float64(val), 1) {
			return "Infinity"
		}
		if math.IsInf(float64(val), -1) {
			return "-Infinity"
		}
		if g, err := strconv.ParseFloat(strconv.FormatFloat(float64(val), 'g', -1, 32), 64); err == nil {
			return g
		}
		return float64(val)
	case float64:
		if math.IsNaN(val) {
			return "NaN"
		}
		if math.IsInf(val, 1) {
			return "Infinity"
		}
		if math.IsInf(val, -1) {
			return "-Infinity"
		}
		if strings.EqualFold(dataType, "FLOAT4") || strings.EqualFold(dataType, "REAL") {
			if g, err := strconv.ParseFloat(strconv.FormatFloat(val, 'g', -1, 32), 64); err == nil {
				return g
			}
		}
	}
	return v
}

func normalizePGResultRow(cols []driver.ColumnMeta, row []any) {
	for i := range row {
		if i >= len(cols) {
			break
		}
		row[i] = normalizePGFloatValue(row[i], cols[i].DataType)
	}
}

func normalizePGQueryResult(res *driver.QueryResult) {
	if res == nil {
		return
	}
	for _, row := range res.Rows {
		normalizePGResultRow(res.Columns, row)
	}
	for i := range res.Results {
		for _, row := range res.Results[i].Rows {
			normalizePGResultRow(res.Results[i].Columns, row)
		}
	}
}
