package oracle

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dhub/internal/driver"
	_ "github.com/sijms/go-ora/v2"
)

type oracleExecEntry struct {
	tabID     string
	sid       int
	serial    int
	cancel    context.CancelFunc
	cancelled bool
	done      chan struct{}
}

type OracleDriver struct {
	db        *sql.DB
	tabDB     *sql.DB
	connStr   string
	defaultDB string
	readOnly  bool

	execMu      sync.Mutex
	activeExecs map[string]*oracleExecEntry

	tabSessOnce sync.Once
	tabSess     *driver.TabSessionManager

	serverMajorMu   sync.Mutex
	serverMajorDone bool
	serverMajor     int
}

func (o *OracleDriver) tabSessionMgr() *driver.TabSessionManager {
	o.tabSessOnce.Do(func() {
		o.tabSess = driver.NewTabSessionManager(func(string) (*sql.DB, error) {
			if o.tabDB != nil {
				return o.tabDB, nil
			}
			return o.db, nil
		})
		o.tabSess.SetCleanup(func(ctx context.Context, conn *sql.Conn) {
			_, _ = conn.ExecContext(ctx, `BEGIN DBMS_SESSION.RESET_PACKAGE; END;`)
		})
	})
	return o.tabSess
}

func NewOracleDriver(connStr, defaultDB string) (*OracleDriver, error) {
	return NewOracleDriverWithOptions(connStr, defaultDB, false)
}

func NewOracleDriverWithOptions(connStr, defaultDB string, readOnly bool) (*OracleDriver, error) {
	db, err := sql.Open("oracle", connStr)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)

	tabDB, err := sql.Open("oracle", connStr)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	tabDB.SetMaxOpenConns(32)
	tabDB.SetMaxIdleConns(4)
	tabDB.SetConnMaxIdleTime(2 * time.Minute)
	tabDB.SetConnMaxLifetime(30 * time.Minute)

	if strings.TrimSpace(defaultDB) == "" {
		defaultDB = "ORCL"
	}

	return &OracleDriver{
		db:        db,
		tabDB:     tabDB,
		connStr:   connStr,
		defaultDB: strings.TrimSpace(defaultDB),
		readOnly:  readOnly,
	}, nil
}

func (o *OracleDriver) Ping(ctx context.Context) error {
	return o.db.PingContext(ctx)
}

func (o *OracleDriver) Close() error {
	if o.tabSess != nil {
		o.tabSess.CloseAll()
	}
	var firstErr error
	if o.tabDB != nil {
		if err := o.tabDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if o.db != nil {
		if err := o.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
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

func (o *OracleDriver) currentSchema(ctx context.Context) string {
	var schema string
	if err := o.db.QueryRowContext(ctx, `SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL`).Scan(&schema); err == nil && schema != "" {
		return schema
	}
	return ""
}

func (o *OracleDriver) ListDatabases(ctx context.Context) ([]string, error) {
	var dbName sql.NullString
	err := o.db.QueryRowContext(ctx, `SELECT SYS_CONTEXT('USERENV', 'DB_NAME') FROM DUAL`).Scan(&dbName)
	if err == nil && dbName.Valid && strings.TrimSpace(dbName.String) != "" {
		return []string{strings.TrimSpace(dbName.String)}, nil
	}
	return []string{o.defaultDB}, nil
}

func (o *OracleDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	// Oracle 12c+ supports ORACLE_MAINTAINED = 'N'; fall back to an explicit exclusion list for 11g.
	query12c := `SELECT USERNAME FROM ALL_USERS WHERE ORACLE_MAINTAINED = 'N' ORDER BY USERNAME`
	rows, err := o.db.QueryContext(ctx, query12c)
	if err != nil {
		query11g := `
			SELECT USERNAME FROM ALL_USERS
			WHERE USERNAME NOT IN (
				'SYS', 'SYSTEM', 'OUTLN', 'DBSNMP', 'WMSYS', 'XDB', 'CTXSYS',
				'MDSYS', 'ORDSYS', 'ORDDATA', 'OLAPSYS', 'ANONYMOUS',
				'APEX_PUBLIC_USER', 'FLOWS_FILES', 'SI_INFORMTN_SCHEMA', 'DIP', 'MDDATA'
			)
			ORDER BY USERNAME`
		rows, err = o.db.QueryContext(ctx, query11g)
		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()

	var schemas []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			schemas = append(schemas, name)
		}
	}
	if len(schemas) == 0 {
		if cur := o.currentSchema(ctx); cur != "" {
			schemas = []string{cur}
		}
	}
	return schemas, nil
}

func (o *OracleDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	targetSchema := strings.TrimSpace(schema)
	if targetSchema == "" {
		targetSchema = o.currentSchema(ctx)
	}

	var objects []driver.ObjectSummary

	// Tables
	tblQuery := `
		SELECT OWNER, TABLE_NAME, NVL(NUM_ROWS, 0)
		FROM ALL_TABLES
		WHERE (:1 IS NULL OR OWNER = :2)
		ORDER BY OWNER, TABLE_NAME`
	if rows, err := o.db.QueryContext(ctx, tblQuery, targetSchema, targetSchema); err == nil {
		defer rows.Close()
		for rows.Next() {
			var oSum driver.ObjectSummary
			if err := rows.Scan(&oSum.Schema, &oSum.Name, &oSum.RowEstimate); err == nil {
				oSum.Type = "table"
				objects = append(objects, oSum)
			}
		}
	} else {
		return nil, err
	}

	// Views
	viewQuery := `
		SELECT OWNER, VIEW_NAME
		FROM ALL_VIEWS
		WHERE (:1 IS NULL OR OWNER = :2)
		ORDER BY OWNER, VIEW_NAME`
	if vRows, vErr := o.db.QueryContext(ctx, viewQuery, targetSchema, targetSchema); vErr == nil {
		defer vRows.Close()
		for vRows.Next() {
			var vSchema, vName string
			if err := vRows.Scan(&vSchema, &vName); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: vSchema,
					Name:   vName,
					Type:   "view",
				})
			}
		}
	}

	// Materialized Views
	mvQuery := `
		SELECT OWNER, MVIEW_NAME
		FROM ALL_MVIEWS
		WHERE (:1 IS NULL OR OWNER = :2)
		ORDER BY OWNER, MVIEW_NAME`
	if mvRows, mvErr := o.db.QueryContext(ctx, mvQuery, targetSchema, targetSchema); mvErr == nil {
		defer mvRows.Close()
		for mvRows.Next() {
			var mvSchema, mvName string
			if err := mvRows.Scan(&mvSchema, &mvName); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: mvSchema,
					Name:   mvName,
					Type:   "materialized_view",
				})
			}
		}
	}

	// Routines (Procedures, Functions, Packages)
	routineQuery := `
		SELECT OWNER, OBJECT_NAME
		FROM ALL_OBJECTS
		WHERE (:1 IS NULL OR OWNER = :2)
		  AND OBJECT_TYPE IN ('PROCEDURE', 'FUNCTION', 'PACKAGE')
		ORDER BY OWNER, OBJECT_NAME`
	if rRows, rErr := o.db.QueryContext(ctx, routineQuery, targetSchema, targetSchema); rErr == nil {
		defer rRows.Close()
		for rRows.Next() {
			var rSchema, rName string
			if err := rRows.Scan(&rSchema, &rName); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: rSchema,
					Name:   rName,
					Type:   "routine",
				})
			}
		}
	}

	// Sequences
	seqQuery := `
		SELECT SEQUENCE_OWNER, SEQUENCE_NAME
		FROM ALL_SEQUENCES
		WHERE (:1 IS NULL OR SEQUENCE_OWNER = :2)
		ORDER BY SEQUENCE_OWNER, SEQUENCE_NAME`
	if sRows, sErr := o.db.QueryContext(ctx, seqQuery, targetSchema, targetSchema); sErr == nil {
		defer sRows.Close()
		for sRows.Next() {
			var sSchema, sName string
			if err := sRows.Scan(&sSchema, &sName); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: sSchema,
					Name:   sName,
					Type:   "sequence",
				})
			}
		}
	}

	// Triggers
	trigQuery := `
		SELECT OWNER, TRIGGER_NAME, TABLE_NAME
		FROM ALL_TRIGGERS
		WHERE (:1 IS NULL OR OWNER = :2)
		ORDER BY OWNER, TRIGGER_NAME`
	if tRows, tErr := o.db.QueryContext(ctx, trigQuery, targetSchema, targetSchema); tErr == nil {
		defer tRows.Close()
		for tRows.Next() {
			var tSchema, tName, tTable string
			if err := tRows.Scan(&tSchema, &tName, &tTable); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema:      tSchema,
					Name:        tName,
					Type:        "trigger",
					ParentTable: tTable,
				})
			}
		}
	}

	return objects, nil
}

func (o *OracleDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	targetSchema := strings.TrimSpace(schema)
	if targetSchema == "" {
		targetSchema = o.currentSchema(ctx)
	}

	structure := &driver.TableStructure{
		Schema:      targetSchema,
		Name:        table,
		Columns:     []driver.ColumnMeta{},
		PrimaryKeys: []string{},
		ForeignKeys: []driver.ForeignKeyMeta{},
		Indexes:     []driver.IndexMeta{},
	}

	// 1. Columns (try 12c+ IDENTITY_COLUMN first, fall back for 11g)
	colQuery12c := `
		SELECT
			c.COLUMN_NAME,
			c.DATA_TYPE,
			c.DATA_LENGTH,
			c.CHAR_LENGTH,
			c.CHAR_USED,
			c.DATA_PRECISION,
			c.DATA_SCALE,
			c.NULLABLE,
			c.DATA_DEFAULT,
			c.IDENTITY_COLUMN,
			cm.COMMENTS
		FROM ALL_TAB_COLUMNS c
		LEFT JOIN ALL_COL_COMMENTS cm
			ON c.OWNER = cm.OWNER AND c.TABLE_NAME = cm.TABLE_NAME AND c.COLUMN_NAME = cm.COLUMN_NAME
		WHERE c.OWNER = :1 AND c.TABLE_NAME = :2
		ORDER BY c.COLUMN_ID`

	hasIdentityCol := true
	rows, err := o.db.QueryContext(ctx, colQuery12c, targetSchema, table)
	if err != nil {
		hasIdentityCol = false
		colQuery11g := `
			SELECT
				c.COLUMN_NAME,
				c.DATA_TYPE,
				c.DATA_LENGTH,
				c.CHAR_LENGTH,
				c.CHAR_USED,
				c.DATA_PRECISION,
				c.DATA_SCALE,
				c.NULLABLE,
				c.DATA_DEFAULT,
				cm.COMMENTS
			FROM ALL_TAB_COLUMNS c
			LEFT JOIN ALL_COL_COMMENTS cm
				ON c.OWNER = cm.OWNER AND c.TABLE_NAME = cm.TABLE_NAME AND c.COLUMN_NAME = cm.COLUMN_NAME
			WHERE c.OWNER = :1 AND c.TABLE_NAME = :2
			ORDER BY c.COLUMN_ID`
		rows, err = o.db.QueryContext(ctx, colQuery11g, targetSchema, table)
		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()

	for rows.Next() {
		var colName, dataType, nullableStr string
		var dataLen, charLen, numPrec, numScale sql.NullInt64
		var charUsed, colDef, identityStr, comment sql.NullString

		if hasIdentityCol {
			if err := rows.Scan(&colName, &dataType, &dataLen, &charLen, &charUsed, &numPrec, &numScale, &nullableStr, &colDef, &identityStr, &comment); err != nil {
				continue
			}
		} else {
			if err := rows.Scan(&colName, &dataType, &dataLen, &charLen, &charUsed, &numPrec, &numScale, &nullableStr, &colDef, &comment); err != nil {
				continue
			}
		}

		rawType := strings.ToLower(dataType)
		fullType := formatOracleTypeWithCharUsed(dataType, dataLen, charLen, charUsed, numPrec, numScale)

		isNullable := strings.EqualFold(nullableStr, "Y")
		isAutoIncr := identityStr.Valid && strings.EqualFold(identityStr.String, "YES")

		defaultValue := ""
		if colDef.Valid {
			defaultValue = strings.TrimSpace(colDef.String)
		}

		commentVal := ""
		if comment.Valid {
			commentVal = comment.String
		}

		structure.Columns = append(structure.Columns, driver.ColumnMeta{
			Name:         colName,
			DataType:     fullType,
			RawType:      rawType,
			IsNullable:   isNullable,
			IsAutoIncr:   isAutoIncr,
			DefaultValue: defaultValue,
			Comment:      commentVal,
		})
	}

	// 2. Primary Keys
	pkQuery := `
		SELECT cols.COLUMN_NAME
		FROM ALL_CONSTRAINTS cons
		JOIN ALL_CONS_COLUMNS cols
			ON cons.OWNER = cols.OWNER AND cons.CONSTRAINT_NAME = cols.CONSTRAINT_NAME
		WHERE cons.CONSTRAINT_TYPE = 'P'
		  AND cons.OWNER = :1
		  AND cons.TABLE_NAME = :2
		ORDER BY cols.POSITION`
	if pkRows, pkErr := o.db.QueryContext(ctx, pkQuery, targetSchema, table); pkErr == nil {
		defer pkRows.Close()
		pkMap := make(map[string]bool)
		for pkRows.Next() {
			var pkCol string
			if err := pkRows.Scan(&pkCol); err == nil {
				structure.PrimaryKeys = append(structure.PrimaryKeys, pkCol)
				pkMap[pkCol] = true
			}
		}
		for i := range structure.Columns {
			if pkMap[structure.Columns[i].Name] {
				structure.Columns[i].IsPrimaryKey = true
			}
		}
	}

	// 3. Foreign Keys
	fkQuery := `
		SELECT
			cons.CONSTRAINT_NAME,
			cols.COLUMN_NAME,
			r_cons.OWNER AS REF_SCHEMA,
			r_cols.TABLE_NAME AS REF_TABLE,
			r_cols.COLUMN_NAME AS REF_COLUMN,
			NVL(cons.DELETE_RULE, 'NO ACTION') AS DELETE_RULE
		FROM ALL_CONSTRAINTS cons
		JOIN ALL_CONS_COLUMNS cols
			ON cons.OWNER = cols.OWNER AND cons.CONSTRAINT_NAME = cols.CONSTRAINT_NAME
		JOIN ALL_CONSTRAINTS r_cons
			ON cons.R_OWNER = r_cons.OWNER AND cons.R_CONSTRAINT_NAME = r_cons.CONSTRAINT_NAME
		JOIN ALL_CONS_COLUMNS r_cols
			ON r_cons.OWNER = r_cols.OWNER AND r_cons.CONSTRAINT_NAME = r_cols.CONSTRAINT_NAME AND cols.POSITION = r_cols.POSITION
		WHERE cons.CONSTRAINT_TYPE = 'R'
		  AND cons.OWNER = :1
		  AND cons.TABLE_NAME = :2
		ORDER BY cons.CONSTRAINT_NAME, cols.POSITION`
	if fkRows, fkErr := o.db.QueryContext(ctx, fkQuery, targetSchema, table); fkErr == nil {
		defer fkRows.Close()
		for fkRows.Next() {
			var cName, colName, refSch, refTbl, refCol, onDel string
			if err := fkRows.Scan(&cName, &colName, &refSch, &refTbl, &refCol, &onDel); err == nil {
				structure.ForeignKeys = append(structure.ForeignKeys, driver.ForeignKeyMeta{
					ConstraintName: cName,
					ColumnName:     colName,
					RefSchema:      refSch,
					RefTable:       refTbl,
					RefColumn:      refCol,
					OnUpdate:       "NO ACTION",
					OnDelete:       onDel,
				})
			}
		}
	}

	// 4. Indexes
	idxQuery := `
		SELECT
			idx.INDEX_NAME,
			icol.COLUMN_NAME,
			idx.UNIQUENESS,
			idx.INDEX_TYPE
		FROM ALL_INDEXES idx
		JOIN ALL_IND_COLUMNS icol
			ON idx.OWNER = icol.INDEX_OWNER AND idx.INDEX_NAME = icol.INDEX_NAME
		WHERE idx.TABLE_OWNER = :1 AND idx.TABLE_NAME = :2
		ORDER BY idx.INDEX_NAME, icol.COLUMN_POSITION`
	if idxRows, idxErr := o.db.QueryContext(ctx, idxQuery, targetSchema, table); idxErr == nil {
		defer idxRows.Close()
		idxPos := make(map[string]int)
		for idxRows.Next() {
			var idxName, colName, uniqueness, idxType string
			if err := idxRows.Scan(&idxName, &colName, &uniqueness, &idxType); err != nil {
				continue
			}
			pos, exists := idxPos[idxName]
			if !exists {
				pos = len(structure.Indexes)
				idxPos[idxName] = pos
				structure.Indexes = append(structure.Indexes, driver.IndexMeta{
					Name:     idxName,
					Columns:  []string{},
					IsUnique: strings.EqualFold(uniqueness, "UNIQUE"),
					Type:     idxType,
				})
			}
			structure.Indexes[pos].Columns = append(structure.Indexes[pos].Columns, colName)
		}
	}

	// 5. Check Constraints
	chkQuery := `
		SELECT CONSTRAINT_NAME, SEARCH_CONDITION
		FROM ALL_CONSTRAINTS
		WHERE CONSTRAINT_TYPE = 'C'
		  AND OWNER = :1
		  AND TABLE_NAME = :2
		  AND GENERATED = 'USER NAME'
		ORDER BY CONSTRAINT_NAME`
	if chkRows, chkErr := o.db.QueryContext(ctx, chkQuery, targetSchema, table); chkErr == nil {
		defer chkRows.Close()
		for chkRows.Next() {
			var name string
			var cond sql.NullString
			if err := chkRows.Scan(&name, &cond); err == nil && cond.Valid {
				structure.CheckConstraints = append(structure.CheckConstraints, driver.CheckConstraintMeta{
					Name:   name,
					Clause: strings.TrimSpace(cond.String),
				})
			}
		}
	}

	// 6. Generate DDL (check views / materialized views first)
	var viewDef sql.NullString
	if err := o.db.QueryRowContext(ctx, `SELECT TEXT FROM ALL_VIEWS WHERE OWNER = :1 AND VIEW_NAME = :2`, targetSchema, table).Scan(&viewDef); err == nil && strings.TrimSpace(viewDef.String) != "" {
		structure.DDL = fmt.Sprintf("CREATE OR REPLACE VIEW %s AS\n%s", qualifiedName(targetSchema, table), strings.TrimSpace(viewDef.String))
	} else if err := o.db.QueryRowContext(ctx, `SELECT QUERY FROM ALL_MVIEWS WHERE OWNER = :1 AND MVIEW_NAME = :2`, targetSchema, table).Scan(&viewDef); err == nil && strings.TrimSpace(viewDef.String) != "" {
		structure.DDL = fmt.Sprintf("CREATE MATERIALIZED VIEW %s AS\n%s", qualifiedName(targetSchema, table), strings.TrimSpace(viewDef.String))
	} else {
		structure.DDL = generateOracleDDL(targetSchema, table, structure)
	}

	return structure, nil
}

func formatOracleType(dataType string, dataLen, charLen, numPrec, numScale sql.NullInt64) string {
	return formatOracleTypeWithCharUsed(dataType, dataLen, charLen, sql.NullString{}, numPrec, numScale)
}

func formatOracleTypeWithCharUsed(dataType string, dataLen, charLen sql.NullInt64, charUsed sql.NullString, numPrec, numScale sql.NullInt64) string {
	upper := strings.ToUpper(dataType)
	switch upper {
	case "VARCHAR2", "NVARCHAR2", "CHAR", "NCHAR":
		if charUsed.Valid && strings.EqualFold(strings.TrimSpace(charUsed.String), "C") {
			if charLen.Valid && charLen.Int64 > 0 {
				return fmt.Sprintf("%s(%d CHAR)", upper, charLen.Int64)
			}
		}
		if dataLen.Valid && dataLen.Int64 > 0 {
			return fmt.Sprintf("%s(%d)", upper, dataLen.Int64)
		}
		if charLen.Valid && charLen.Int64 > 0 {
			return fmt.Sprintf("%s(%d)", upper, charLen.Int64)
		}
	case "RAW":
		if dataLen.Valid && dataLen.Int64 > 0 {
			return fmt.Sprintf("%s(%d)", upper, dataLen.Int64)
		}
	case "NUMBER":
		if numPrec.Valid {
			if numScale.Valid && numScale.Int64 != 0 {
				return fmt.Sprintf("NUMBER(%d,%d)", numPrec.Int64, numScale.Int64)
			}
			return fmt.Sprintf("NUMBER(%d)", numPrec.Int64)
		}
		if numScale.Valid && numScale.Int64 != 0 {
			return fmt.Sprintf("NUMBER(*,%d)", numScale.Int64)
		}
	case "FLOAT":
		if numPrec.Valid && numPrec.Int64 != 126 {
			return fmt.Sprintf("FLOAT(%d)", numPrec.Int64)
		}
	}
	return dataType
}

func generateOracleDDL(schema, table string, s *driver.TableStructure) string {
	var sb strings.Builder
	prefix := qualifiedName(schema, table)
	sb.WriteString(fmt.Sprintf("CREATE TABLE %s (\n", prefix))

	var defs []string
	for _, c := range s.Columns {
		def := fmt.Sprintf("  %s %s", quoteIdent(c.Name), c.DataType)
		if c.IsAutoIncr {
			def += " GENERATED ALWAYS AS IDENTITY"
		}
		if c.DefaultValue != "" && !c.IsAutoIncr {
			def += " DEFAULT " + c.DefaultValue
		}
		if !c.IsNullable {
			def += " NOT NULL"
		}
		defs = append(defs, def)
	}

	if len(s.PrimaryKeys) > 0 {
		var pkCols []string
		for _, pk := range s.PrimaryKeys {
			pkCols = append(pkCols, quoteIdent(pk))
		}
		defs = append(defs, fmt.Sprintf("  CONSTRAINT %s PRIMARY KEY (%s)", quoteIdent("PK_"+table), strings.Join(pkCols, ", ")))
	}

	type fkGroup struct {
		name      string
		cols      []string
		refCols   []string
		refSchema string
		refTable  string
		onDelete  string
	}
	var fkOrder []string
	fkMap := make(map[string]*fkGroup)
	for _, fk := range s.ForeignKeys {
		cName := fk.ConstraintName
		if cName == "" {
			cName = fmt.Sprintf("FK_%s_%s", table, fk.ColumnName)
		}
		g, exists := fkMap[cName]
		if !exists {
			g = &fkGroup{
				name:      cName,
				refSchema: fk.RefSchema,
				refTable:  fk.RefTable,
				onDelete:  fk.OnDelete,
			}
			fkMap[cName] = g
			fkOrder = append(fkOrder, cName)
		}
		if len(fk.Columns) > 0 {
			g.cols = append(g.cols, fk.Columns...)
		} else if fk.ColumnName != "" {
			g.cols = append(g.cols, fk.ColumnName)
		}
		if len(fk.RefColumns) > 0 {
			g.refCols = append(g.refCols, fk.RefColumns...)
		} else if fk.RefColumn != "" {
			g.refCols = append(g.refCols, fk.RefColumn)
		}
	}
	for _, cName := range fkOrder {
		g := fkMap[cName]
		var qCols, qRefCols []string
		for _, c := range g.cols {
			qCols = append(qCols, quoteIdent(c))
		}
		for _, c := range g.refCols {
			qRefCols = append(qRefCols, quoteIdent(c))
		}
		def := fmt.Sprintf("  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			quoteIdent(g.name), strings.Join(qCols, ", "), qualifiedName(g.refSchema, g.refTable), strings.Join(qRefCols, ", "))
		if g.onDelete != "" && !strings.EqualFold(g.onDelete, "NO ACTION") {
			def += " ON DELETE " + g.onDelete
		}
		defs = append(defs, def)
	}

	for _, chk := range s.CheckConstraints {
		defs = append(defs, fmt.Sprintf("  CONSTRAINT %s CHECK (%s)", quoteIdent(chk.Name), chk.Clause))
	}

	sb.WriteString(strings.Join(defs, ",\n"))
	sb.WriteString("\n);")

	for _, idx := range s.Indexes {
		if idx.IsPrimary {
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
		sb.WriteString(fmt.Sprintf("\n\nCREATE %sINDEX %s ON %s (%s);", unique, quoteIdent(idx.Name), prefix, strings.Join(cols, ", ")))
	}

	return sb.String()
}

func setConnSchema(ctx context.Context, conn *sql.Conn, schema string, restore bool) (func(), error) {
	if schema == "" || schema == "main" {
		return nil, nil
	}
	var prevSchema string
	if restore {
		_ = conn.QueryRowContext(ctx, `SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL`).Scan(&prevSchema)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`ALTER SESSION SET CURRENT_SCHEMA = %s`, quoteIdent(schema))); err != nil {
		return nil, fmt.Errorf("failed to set CURRENT_SCHEMA to %q: %w", schema, err)
	}
	if restore && prevSchema != "" && !strings.EqualFold(prevSchema, schema) {
		return func() {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = conn.ExecContext(rctx, fmt.Sprintf(`ALTER SESSION SET CURRENT_SCHEMA = %s`, quoteIdent(prevSchema)))
		}, nil
	}
	return nil, nil
}

var oracleFetchOffsetSuffixRe = regexp.MustCompile(`(?is)(?:\s+OFFSET\s+(\d+)\s+ROWS?)?\s+FETCH\s+(?:NEXT|FIRST)\s+(\d+)\s+ROWS?\s+ONLY\s*;?\s*$`)

// wrapOracle11gPaging wraps inner in Oracle 11g-compatible ROWNUM pagination.
func wrapOracle11gPaging(inner string, offset, maxRows int) string {
	if offset < 0 {
		offset = 0
	}
	return fmt.Sprintf(
		"SELECT * FROM (SELECT dhub_q.*, ROWNUM AS dhub_rn FROM (%s) dhub_q WHERE ROWNUM <= %d) WHERE dhub_rn > %d",
		inner, offset+maxRows, offset,
	)
}

// rewriteOracle11gPaging rewrites Oracle 12c+ OFFSET/FETCH queries (including dhub_page wrappers)
// into Oracle 11g ROWNUM pagination so 11g servers do not fail with ORA-00933.
func rewriteOracle11gPaging(query string) (string, bool) {
	trimmed := strings.TrimSpace(query)
	loc := oracleFetchOffsetSuffixRe.FindStringSubmatchIndex(trimmed)
	if loc == nil {
		return query, false
	}
	offset := 0
	if loc[2] >= 0 && loc[3] > loc[2] {
		n, err := strconv.Atoi(trimmed[loc[2]:loc[3]])
		if err != nil {
			return query, false
		}
		offset = n
	}
	maxRows, err := strconv.Atoi(trimmed[loc[4]:loc[5]])
	if err != nil || maxRows <= 0 {
		return query, false
	}

	base := strings.TrimSpace(trimmed[:loc[0]])
	inner := base
	upperBase := strings.ToUpper(base)
	const prefix = "SELECT * FROM ("
	const suffix = ") DHUB_PAGE"
	if strings.HasPrefix(upperBase, prefix) && strings.HasSuffix(upperBase, suffix) {
		inner = strings.TrimSpace(base[len(prefix) : len(base)-len(suffix)])
	}
	if inner == "" {
		return query, false
	}
	return wrapOracle11gPaging(inner, offset, maxRows), true
}

type oracle11gExecer struct {
	conn driver.QueryExecer
}

func (e *oracle11gExecer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if rewritten, ok := rewriteOracle11gPaging(query); ok {
		query = rewritten
	}
	return e.conn.QueryContext(ctx, query, args...)
}

func (e *oracle11gExecer) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.conn.ExecContext(ctx, query, args...)
}

func (o *OracleDriver) oracleMajorVersion(ctx context.Context) int {
	o.serverMajorMu.Lock()
	maj := o.serverMajor
	done := o.serverMajorDone
	o.serverMajorMu.Unlock()
	if maj > 0 || done {
		return maj
	}
	if o.db == nil {
		return 0
	}
	info, err := o.ServerInfo(ctx)
	if err != nil || info == nil {
		return 0
	}
	o.serverMajorMu.Lock()
	o.serverMajor = info.Major
	o.serverMajorDone = true
	o.serverMajorMu.Unlock()
	return info.Major
}

func (o *OracleDriver) execerForConn(ctx context.Context, conn driver.QueryExecer) driver.QueryExecer {
	if maj := o.oracleMajorVersion(ctx); maj > 0 && maj < 12 {
		return &oracle11gExecer{conn: conn}
	}
	return conn
}

func (o *OracleDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	var conn *sql.Conn
	var sessionReset bool
	if req.TabID != "" {
		var release func()
		var err error
		conn, release, sessionReset, err = o.tabSessionMgr().Acquire(ctx, req.TabID, req.Database)
		if err != nil {
			return nil, err
		}
		defer release()
	} else {
		var err error
		conn, err = o.db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
	}

	if restoreSchema, sErr := setConnSchema(ctx, conn, req.Schema, req.TabID == ""); sErr != nil {
		return nil, sErr
	} else if restoreSchema != nil {
		defer restoreSchema()
	}

	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()

	if req.ExecutionID != "" {
		var sid, serial int
		// SYS_CONTEXT('USERENV', 'SID') is unique per session (including SYSDBA where AUDSID=0).
		// V$SESSION lookup is best-effort for optional 18c+ ALTER SYSTEM CANCEL SQL fallback.
		_ = conn.QueryRowContext(execCtx, `SELECT s.SID, s.SERIAL# FROM V$SESSION s WHERE s.SID = TO_NUMBER(SYS_CONTEXT('USERENV', 'SID')) AND ROWNUM = 1`).Scan(&sid, &serial)
		untrack := o.registerExecution(req.ExecutionID, req.TabID, sid, serial, execCancel)
		defer untrack()
	}

	if o.readOnly {
		if _, roErr := conn.ExecContext(execCtx, "SET TRANSACTION READ ONLY"); roErr != nil {
			return nil, fmt.Errorf("failed to enforce read-only transaction: %w", roErr)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}()
	}

	cleanExplain := strings.TrimSpace(driver.StripLeadingComments(req.SQL))
	trimmedUpper := strings.ToUpper(cleanExplain)
	var explainInner string
	if strings.HasPrefix(trimmedUpper, "EXPLAIN PLAN FOR ") || strings.HasPrefix(trimmedUpper, "EXPLAIN PLAN FOR\t") || strings.HasPrefix(trimmedUpper, "EXPLAIN PLAN FOR\n") {
		explainInner = strings.TrimRight(strings.TrimSpace(cleanExplain[len("EXPLAIN PLAN FOR"):]), ";")
	} else if (strings.HasPrefix(trimmedUpper, "EXPLAIN ") || strings.HasPrefix(trimmedUpper, "EXPLAIN\t") || strings.HasPrefix(trimmedUpper, "EXPLAIN\n")) && !strings.HasPrefix(trimmedUpper, "EXPLAIN PLAN") {
		explainInner = strings.TrimRight(strings.TrimSpace(cleanExplain[len("EXPLAIN"):]), ";")
	}
	execer := o.execerForConn(execCtx, conn)
	if explainInner != "" {
		if _, eErr := conn.ExecContext(execCtx, "EXPLAIN PLAN FOR "+explainInner); eErr != nil {
			return nil, fmt.Errorf("EXPLAIN PLAN failed: %w", eErr)
		}
		explainReq := req
		explainReq.SQL = "SELECT PLAN_TABLE_OUTPUT FROM TABLE(DBMS_XPLAN.DISPLAY())"
		explainReq.Offset = 0
		res, err := driver.ExecuteStatementsWithDialect(execCtx, execer, explainReq, "oracle")
		if res != nil && sessionReset {
			res.SessionReset = true
		}
		return res, err
	}

	res, err := driver.ExecuteStatementsWithDialect(execCtx, execer, req, "oracle")
	if res != nil && sessionReset {
		res.SessionReset = true
	}
	return res, err
}

func (o *OracleDriver) registerExecution(executionID, tabID string, sid, serial int, cancel context.CancelFunc) func() {
	if executionID == "" {
		return func() {}
	}
	done := make(chan struct{})
	entry := &oracleExecEntry{
		tabID:  tabID,
		sid:    sid,
		serial: serial,
		cancel: cancel,
		done:   done,
	}
	o.execMu.Lock()
	if o.activeExecs == nil {
		o.activeExecs = make(map[string]*oracleExecEntry)
	}
	o.activeExecs[executionID] = entry
	o.execMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			o.execMu.Lock()
			if cur, ok := o.activeExecs[executionID]; ok && cur == entry {
				delete(o.activeExecs, executionID)
			}
			o.execMu.Unlock()
			close(done)
		})
	}
}

func (o *OracleDriver) TrackExecution(executionID, tabID string) func() {
	return o.registerExecution(executionID, tabID, 0, 0, nil)
}

func (o *OracleDriver) CancelExecution(executionID string) (bool, error) {
	o.execMu.Lock()
	entry, ok := o.activeExecs[executionID]
	if !ok {
		o.execMu.Unlock()
		return false, nil
	}
	alreadyCancelled := entry.cancelled
	entry.cancelled = true
	cancelFn := entry.cancel
	sid, serial := entry.sid, entry.serial
	done := entry.done
	o.execMu.Unlock()

	if cancelFn != nil {
		if !alreadyCancelled {
			cancelFn()
			// Optional fallback for Oracle 18c+ if TNS BreakConnection has not unwound within 2s.
			if sid > 0 && serial > 0 && o.db != nil && done != nil {
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					if o.oracleMajorVersion(cctx) >= 18 {
						_, _ = o.db.ExecContext(cctx, fmt.Sprintf(`ALTER SYSTEM CANCEL SQL '%d, %d'`, sid, serial))
					}
					cancel()
				}
			}
		}
		return true, nil
	}

	if sid > 0 && serial > 0 && o.db != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if o.oracleMajorVersion(cctx) >= 18 {
			if _, err := o.db.ExecContext(cctx, fmt.Sprintf(`ALTER SYSTEM CANCEL SQL '%d, %d'`, sid, serial)); err == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

func (o *OracleDriver) BeginTxForTab(ctx context.Context, tabID, database string) (*sql.Tx, error) {
	if o.readOnly {
		return nil, fmt.Errorf("connection is in read-only mode")
	}
	return o.tabSessionMgr().BeginTxForTab(ctx, tabID, database)
}

func (o *OracleDriver) TxEnded(tabID string) {
	o.tabSessionMgr().TxEnded(tabID)
}

func (o *OracleDriver) CloseSession(tabID string) {
	o.tabSessionMgr().CloseSession(tabID)
}

var (
	_ driver.RowStreamer        = (*OracleDriver)(nil)
	_ driver.ServerInfoProvider = (*OracleDriver)(nil)
	_ driver.TabSessionDriver   = (*OracleDriver)(nil)
	_ driver.QueryCanceller     = (*OracleDriver)(nil)
)

func (o *OracleDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error) {
	var ver string
	if err := o.db.QueryRowContext(ctx, `SELECT VERSION FROM PRODUCT_COMPONENT_VERSION WHERE ROWNUM = 1`).Scan(&ver); err != nil {
		if err2 := o.db.QueryRowContext(ctx, `SELECT BANNER FROM V$VERSION WHERE ROWNUM = 1`).Scan(&ver); err2 != nil {
			return nil, err2
		}
	}
	ver = strings.TrimSpace(ver)
	maj, min, pat := driver.ParseVersionTriplet(ver)
	o.serverMajorMu.Lock()
	if maj > 0 {
		o.serverMajor = maj
		o.serverMajorDone = true
	}
	o.serverMajorMu.Unlock()
	return &driver.ServerInfo{
		Flavor:                   "oracle",
		Version:                  ver,
		Major:                    maj,
		Minor:                    min,
		Patch:                    pat,
		SupportsCheckConstraints: true,
		SupportsSequences:        true,
		SupportsReturning:        true,
	}, nil
}

func (o *OracleDriver) StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	conn, err := o.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if restoreSchema, sErr := setConnSchema(ctx, conn, req.Schema, true); sErr != nil {
		return sErr
	} else if restoreSchema != nil {
		defer restoreSchema()
	}

	if o.readOnly {
		if _, roErr := conn.ExecContext(ctx, "SET TRANSACTION READ ONLY"); roErr != nil {
			return fmt.Errorf("failed to enforce read-only transaction: %w", roErr)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}()
	}

	return driver.StreamQueryWithDialect(ctx, o.execerForConn(ctx, conn), req, "oracle", onRow)
}

func (o *OracleDriver) BeginTx(ctx context.Context, database string) (*sql.Tx, error) {
	if o.readOnly {
		return nil, fmt.Errorf("connection is in read-only mode")
	}
	return o.db.BeginTx(ctx, nil)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func formatSQLVal(v any) string {
	if v == nil {
		return "NULL"
	}
	switch val := v.(type) {
	case string:
		return "'" + strings.ReplaceAll(val, "'", "''") + "'"
	case bool:
		if val {
			return "1"
		}
		return "0"
	default:
		return fmt.Sprintf("%v", val)
	}
}

func (o *OracleDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
	var statements []string
	prefix := qualifiedName(schema, table)

	for _, c := range changes {
		switch c.Type {
		case "insert":
			if len(c.Changes) == 0 {
				return nil, fmt.Errorf("insert has no column values")
			}
			cols := []string{}
			vals := []string{}
			for _, k := range sortedKeys(c.Changes) {
				cols = append(cols, quoteIdent(k))
				vals = append(vals, formatSQLVal(c.Changes[k]))
			}
			stmt := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s);`, prefix, strings.Join(cols, ", "), strings.Join(vals, ", "))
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

func (o *OracleDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	if o.readOnly {
		return 0, fmt.Errorf("connection is in read-only mode")
	}
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	prefix := qualifiedName(schema, table)

	// Best-effort column type lookup for hex BLOB/RAW & DATE/TIMESTAMP coercion.
	colTypes := make(map[string]string)
	if st, stErr := o.GetTableStructure(ctx, database, schema, table); stErr == nil && st != nil {
		for _, col := range st.Columns {
			colTypes[strings.ToUpper(col.Name)] = strings.ToUpper(col.DataType)
		}
	}

	var totalAffected int64
	for _, c := range changes {
		switch c.Type {
		case "insert":
			if len(c.Changes) == 0 {
				return 0, fmt.Errorf("insert has no column values")
			}
			cols := []string{}
			placeholders := []string{}
			vals := []any{}
			idx := 1
			for _, k := range sortedKeys(c.Changes) {
				coerced, cErr := coerceOracleBindValue(colTypes[strings.ToUpper(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				cols = append(cols, quoteIdent(k))
				placeholders = append(placeholders, fmt.Sprintf(":%d", idx))
				vals = append(vals, coerced)
				idx++
			}
			stmt := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, prefix, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			res, err := tx.ExecContext(ctx, stmt, vals...)
			if err != nil {
				return 0, err
			}
			ra, _ := res.RowsAffected()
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
			idx := 1
			for _, k := range sortedKeys(c.Changes) {
				coerced, cErr := coerceOracleBindValue(colTypes[strings.ToUpper(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				sets = append(sets, fmt.Sprintf(`%s = :%d`, quoteIdent(k), idx))
				vals = append(vals, coerced)
				idx++
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					coercedPK, cErr := coerceOracleBindValue(colTypes[strings.ToUpper(k)], c.PrimaryKey[k])
					if cErr != nil {
						return 0, fmt.Errorf("primary key %q: %w", k, cErr)
					}
					where = append(where, fmt.Sprintf(`%s = :%d`, quoteIdent(k), idx))
					vals = append(vals, coercedPK)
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
					where = append(where, fmt.Sprintf(`%s = :%d`, quoteIdent(k), idx))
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

func coerceOracleBindValue(colType string, val any) (any, error) {
	if val == nil {
		return nil, nil
	}
	s, ok := val.(string)
	if !ok {
		return val, nil
	}
	trimmed := strings.TrimSpace(s)
	if colType == "BLOB" || colType == "RAW" || colType == "LONG RAW" {
		if strings.HasPrefix(trimmed, "0x") || strings.HasPrefix(trimmed, "0X") {
			b, err := hex.DecodeString(trimmed[2:])
			if err != nil {
				return nil, fmt.Errorf("invalid hex literal: %w", err)
			}
			return b, nil
		}
		return val, nil
	}
	if colType == "DATE" || strings.HasPrefix(colType, "TIMESTAMP") {
		if trimmed == "" {
			return nil, nil
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05Z07:00",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05",
			"2006-01-02T15:04:05",
			"2006-01-02",
		} {
			if t, err := time.Parse(layout, trimmed); err == nil {
				return t, nil
			}
		}
	}
	return val, nil
}
