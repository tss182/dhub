package mssql

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"dhub/internal/driver"
	_ "github.com/microsoft/go-mssqldb"
)

const maxExtraPools = 8

type MSSQLDriver struct {
	db        *sql.DB
	tabDB     *sql.DB
	connStr   string
	defaultDB string

	mu           sync.Mutex
	pools        map[string]*sql.DB
	poolOrder    []string
	tabPools     map[string]*sql.DB
	tabPoolOrder []string

	tabSessOnce sync.Once
	tabSess     *driver.TabSessionManager
}

func (m *MSSQLDriver) tabSessionMgr() *driver.TabSessionManager {
	m.tabSessOnce.Do(func() {
		m.tabSess = driver.NewTabSessionManager(m.tabDBFor)
	})
	return m.tabSess
}

func openPoolWithLimits(connStr string, maxOpen, maxIdle int) (*sql.DB, error) {
	db, err := sql.Open("sqlserver", connStr)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

func openPool(connStr string) (*sql.DB, error) {
	return openPoolWithLimits(connStr, 4, 1)
}

func NewMSSQLDriver(connStr string) (*MSSQLDriver, error) {
	db, err := openPool(connStr)
	if err != nil {
		return nil, err
	}
	tabDB, err := openPoolWithLimits(connStr, 0, 0)
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	defaultDB := ""
	if u, perr := url.Parse(connStr); perr == nil {
		defaultDB = u.Query().Get("database")
	}
	if defaultDB == "" {
		defaultDB = "master"
	}

	return &MSSQLDriver{
		db:        db,
		tabDB:     tabDB,
		connStr:   connStr,
		defaultDB: defaultDB,
		pools:     make(map[string]*sql.DB),
		tabPools:  make(map[string]*sql.DB),
	}, nil
}

func (m *MSSQLDriver) dbFor(database string) (*sql.DB, error) {
	return m.resolvePool(database, m.db, &m.pools, &m.poolOrder, 4, 1)
}

func (m *MSSQLDriver) tabDBFor(database string) (*sql.DB, error) {
	if m.tabDB == nil {
		return m.dbFor(database)
	}
	return m.resolvePool(database, m.tabDB, &m.tabPools, &m.tabPoolOrder, 0, 0)
}

func (m *MSSQLDriver) resolvePool(database string, defaultPool *sql.DB, poolsPtr *map[string]*sql.DB, orderPtr *[]string, maxOpen, maxIdle int) (*sql.DB, error) {
	database = strings.TrimSpace(database)
	if database == "" || database == "main" || database == m.defaultDB {
		return defaultPool, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if *poolsPtr == nil {
		*poolsPtr = make(map[string]*sql.DB)
	}
	pools := *poolsPtr
	order := *orderPtr

	if pool, ok := pools[database]; ok {
		for i, name := range order {
			if name == database {
				order = append(order[:i], order[i+1:]...)
				break
			}
		}
		order = append(order, database)
		*orderPtr = order
		return pool, nil
	}

	u, err := url.Parse(m.connStr)
	if err != nil {
		return nil, fmt.Errorf("invalid connection string: %w", err)
	}
	q := u.Query()
	q.Set("database", database)
	u.RawQuery = q.Encode()

	pool, err := openPoolWithLimits(u.String(), maxOpen, maxIdle)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(order) && len(order) >= maxExtraPools; {
		evict := order[i]
		oldPool, exists := pools[evict]
		if !exists {
			order = append(order[:i], order[i+1:]...)
			continue
		}
		if oldPool.Stats().InUse > 0 {
			i++
			continue
		}
		order = append(order[:i], order[i+1:]...)
		_ = oldPool.Close()
		delete(pools, evict)
	}
	pools[database] = pool
	order = append(order, database)
	*orderPtr = order
	return pool, nil
}

func (m *MSSQLDriver) Ping(ctx context.Context) error {
	return m.db.PingContext(ctx)
}

func (m *MSSQLDriver) Close() error {
	if m.tabSess != nil {
		m.tabSess.CloseAll()
	}
	m.mu.Lock()
	for name, pool := range m.pools {
		_ = pool.Close()
		delete(m.pools, name)
	}
	for name, pool := range m.tabPools {
		_ = pool.Close()
		delete(m.tabPools, name)
	}
	m.mu.Unlock()

	if m.tabDB != nil {
		_ = m.tabDB.Close()
	}
	if m.db != nil {
		return m.db.Close()
	}
	return nil
}

func quoteIdent(s string) string {
	return "[" + strings.ReplaceAll(s, "]", "]]") + "]"
}

func qualifiedName(schema, table string) string {
	if schema == "" {
		return quoteIdent(table)
	}
	return quoteIdent(schema) + "." + quoteIdent(table)
}

func (m *MSSQLDriver) ListDatabases(ctx context.Context) ([]string, error) {
	query := `SELECT name FROM sys.databases WHERE state_desc = 'ONLINE' ORDER BY name;`
	rows, err := m.db.QueryContext(ctx, query)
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

func (m *MSSQLDriver) ListSchemas(ctx context.Context, database string) ([]string, error) {
	db, err := m.dbFor(database)
	if err != nil {
		return nil, err
	}

	query := `SELECT schema_name FROM information_schema.schemata
		WHERE schema_name NOT IN ('guest', 'INFORMATION_SCHEMA', 'sys', 'db_owner', 'db_accessadmin', 'db_securityadmin', 'db_ddladmin', 'db_backupoperator', 'db_datareader', 'db_datawriter', 'db_denydatareader', 'db_denydatawriter')
		ORDER BY schema_name;`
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
	if len(schemas) == 0 {
		schemas = []string{"dbo"}
	}
	return schemas, nil
}

func (m *MSSQLDriver) ListObjects(ctx context.Context, database, schema string) ([]driver.ObjectSummary, error) {
	db, err := m.dbFor(database)
	if err != nil {
		return nil, err
	}

	query := `
		SELECT 
			s.name AS [schema],
			t.name AS [name],
			CASE WHEN t.type = 'V' THEN 'view' ELSE 'table' END AS [type],
			ISNULL(p.row_count, 0) AS [row_estimate]
		FROM (
			SELECT schema_id, name, type, object_id FROM sys.tables
			UNION ALL
			SELECT schema_id, name, type, object_id FROM sys.views
		) t
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		LEFT JOIN (
			SELECT object_id, SUM(rows) AS row_count
			FROM sys.partitions
			WHERE index_id IN (0, 1)
			GROUP BY object_id
		) p ON t.object_id = p.object_id
		WHERE (@p1 = '' OR s.name = @p1)
		ORDER BY s.name, t.name;`

	rows, err := db.QueryContext(ctx, query, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var objects []driver.ObjectSummary
	for rows.Next() {
		var o driver.ObjectSummary
		if err := rows.Scan(&o.Schema, &o.Name, &o.Type, &o.RowEstimate); err == nil {
			objects = append(objects, o)
		}
	}

	// Add stored procedures and functions
	routineQuery := `
		SELECT ROUTINE_SCHEMA, ROUTINE_NAME, ROUTINE_TYPE
		FROM INFORMATION_SCHEMA.ROUTINES
		WHERE (@p1 = '' OR ROUTINE_SCHEMA = @p1)
		ORDER BY ROUTINE_SCHEMA, ROUTINE_NAME;`
	if rRows, rErr := db.QueryContext(ctx, routineQuery, schema); rErr == nil {
		defer rRows.Close()
		for rRows.Next() {
			var rSchema, rName, rType string
			if err := rRows.Scan(&rSchema, &rName, &rType); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: rSchema,
					Name:   rName,
					Type:   "routine",
				})
			}
		}
	}

	// Add sequences (SQL Server 2012+)
	seqQuery := `
		SELECT s.name AS [schema], seq.name AS [name]
		FROM sys.sequences seq
		JOIN sys.schemas s ON seq.schema_id = s.schema_id
		WHERE (@p1 = '' OR s.name = @p1)
		ORDER BY s.name, seq.name;`
	if seqRows, seqErr := db.QueryContext(ctx, seqQuery, schema); seqErr == nil {
		defer seqRows.Close()
		for seqRows.Next() {
			var sName, seqName string
			if err := seqRows.Scan(&sName, &seqName); err == nil {
				objects = append(objects, driver.ObjectSummary{
					Schema: sName,
					Name:   seqName,
					Type:   "sequence",
				})
			}
		}
	}

	return objects, nil
}

func (m *MSSQLDriver) GetTableStructure(ctx context.Context, database, schema, table string) (*driver.TableStructure, error) {
	db, err := m.dbFor(database)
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

	// 1. Columns
	colQuery := `
		SELECT 
			c.COLUMN_NAME,
			c.DATA_TYPE,
			c.CHARACTER_MAXIMUM_LENGTH,
			c.NUMERIC_PRECISION,
			c.NUMERIC_SCALE,
			c.IS_NULLABLE,
			c.COLUMN_DEFAULT,
			COALESCE(CAST(sc.is_identity AS INT), COLUMNPROPERTY(OBJECT_ID(QUOTENAME(c.TABLE_SCHEMA) + '.' + QUOTENAME(c.TABLE_NAME)), c.COLUMN_NAME, 'IsIdentity')) AS is_identity,
			CAST(ep.value AS NVARCHAR(MAX)) AS comment,
			CAST(sc.is_computed AS INT) AS is_computed,
			cc.definition AS computed_definition,
			CAST(cc.is_persisted AS INT) AS is_persisted
		FROM INFORMATION_SCHEMA.COLUMNS c
		LEFT JOIN sys.columns sc
			ON sc.object_id = OBJECT_ID(QUOTENAME(c.TABLE_SCHEMA) + '.' + QUOTENAME(c.TABLE_NAME))
			AND sc.name = c.COLUMN_NAME
		LEFT JOIN sys.computed_columns cc
			ON cc.object_id = sc.object_id
			AND cc.column_id = sc.column_id
		LEFT JOIN sys.extended_properties ep 
			ON ep.major_id = OBJECT_ID(QUOTENAME(c.TABLE_SCHEMA) + '.' + QUOTENAME(c.TABLE_NAME))
			AND ep.minor_id = COALESCE(sc.column_id, c.ORDINAL_POSITION)
			AND ep.name = 'MS_Description'
		WHERE c.TABLE_SCHEMA = @p1 AND c.TABLE_NAME = @p2
		ORDER BY c.ORDINAL_POSITION;`

	rows, err := db.QueryContext(ctx, colQuery, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var colName, dataType, isNullableStr string
		var charLen sql.NullInt64
		var numPrec, numScale, isIdentity, isComputed, isPersisted sql.NullInt64
		var colDef, comment, computedDef sql.NullString

		if err := rows.Scan(&colName, &dataType, &charLen, &numPrec, &numScale, &isNullableStr, &colDef, &isIdentity, &comment, &isComputed, &computedDef, &isPersisted); err != nil {
			continue
		}

		rawType := strings.ToLower(dataType)
		fullType := dataType

		switch rawType {
		case "char", "varchar", "nchar", "nvarchar", "binary", "varbinary":
			if charLen.Valid {
				if charLen.Int64 == -1 {
					fullType = fmt.Sprintf("%s(max)", dataType)
				} else if charLen.Int64 > 0 {
					fullType = fmt.Sprintf("%s(%d)", dataType, charLen.Int64)
				}
			}
		case "decimal", "numeric":
			if numPrec.Valid && numScale.Valid {
				fullType = fmt.Sprintf("%s(%d,%d)", dataType, numPrec.Int64, numScale.Int64)
			}
		}

		isNullable := strings.EqualFold(isNullableStr, "YES")
		isAutoIncr := isIdentity.Valid && isIdentity.Int64 == 1

		defaultValue := ""
		if colDef.Valid {
			defaultValue = colDef.String
		}

		commentVal := ""
		if comment.Valid {
			commentVal = comment.String
		}

		var columnKind, generationExpr string
		var isGenerated bool
		if isComputed.Valid && isComputed.Int64 == 1 {
			isGenerated = true
			if isPersisted.Valid && isPersisted.Int64 == 1 {
				columnKind = "STORED"
			} else {
				columnKind = "VIRTUAL"
			}
			if computedDef.Valid {
				generationExpr = computedDef.String
			}
		}

		structure.Columns = append(structure.Columns, driver.ColumnMeta{
			Name:                 colName,
			DataType:             fullType,
			RawType:              rawType,
			IsNullable:           isNullable,
			IsAutoIncr:           isAutoIncr,
			DefaultValue:         defaultValue,
			Comment:              commentVal,
			ColumnKind:           columnKind,
			GenerationExpression: generationExpr,
			IsGenerated:          isGenerated,
		})
	}

	// 2. Primary Keys
	pkQuery := `
		SELECT 
			kcu.COLUMN_NAME
		FROM INFORMATION_SCHEMA.TABLE_CONSTRAINTS tc
		JOIN INFORMATION_SCHEMA.KEY_COLUMN_USAGE kcu 
			ON tc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
			AND tc.TABLE_SCHEMA = kcu.TABLE_SCHEMA
			AND tc.TABLE_NAME = kcu.TABLE_NAME
		WHERE tc.CONSTRAINT_TYPE = 'PRIMARY KEY'
		  AND tc.TABLE_SCHEMA = @p1
		  AND tc.TABLE_NAME = @p2
		ORDER BY kcu.ORDINAL_POSITION;`

	if pkRows, pkErr := db.QueryContext(ctx, pkQuery, schema, table); pkErr == nil {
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
			fk.name AS constraint_name,
			col.name AS column_name,
			ref_schema.name AS ref_schema,
			ref_table.name AS ref_table,
			ref_col.name AS ref_column,
			fk.update_referential_action_desc AS on_update,
			fk.delete_referential_action_desc AS on_delete
		FROM sys.foreign_keys fk
		JOIN sys.foreign_key_columns fkc ON fk.object_id = fkc.constraint_object_id
		JOIN sys.tables t ON fk.parent_object_id = t.object_id
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		JOIN sys.columns col ON fkc.parent_object_id = col.object_id AND fkc.parent_column_id = col.column_id
		JOIN sys.tables ref_table ON fk.referenced_object_id = ref_table.object_id
		JOIN sys.schemas ref_schema ON ref_table.schema_id = ref_schema.schema_id
		JOIN sys.columns ref_col ON fkc.referenced_object_id = ref_col.object_id AND fkc.referenced_column_id = ref_col.column_id
		WHERE s.name = @p1 AND t.name = @p2
		ORDER BY fk.name, fkc.constraint_column_id;`

	if fkRows, fkErr := db.QueryContext(ctx, fkQuery, schema, table); fkErr == nil {
		defer fkRows.Close()
		for fkRows.Next() {
			var cName, colName, refSch, refTbl, refCol, onUpd, onDel string
			if err := fkRows.Scan(&cName, &colName, &refSch, &refTbl, &refCol, &onUpd, &onDel); err == nil {
				structure.ForeignKeys = append(structure.ForeignKeys, driver.ForeignKeyMeta{
					ConstraintName: cName,
					ColumnName:     colName,
					RefSchema:      refSch,
					RefTable:       refTbl,
					RefColumn:      refCol,
					OnUpdate:       strings.ReplaceAll(onUpd, "_", " "),
					OnDelete:       strings.ReplaceAll(onDel, "_", " "),
				})
			}
		}
	}

	// 4. Indexes
	idxQuery := `
		SELECT 
			i.name AS index_name,
			c.name AS column_name,
			i.is_unique,
			i.is_primary_key,
			i.type_desc,
			ic.is_included_column,
			ic.is_descending_key,
			COALESCE(i.filter_definition, '') AS filter_definition
		FROM sys.indexes i
		JOIN sys.index_columns ic ON i.object_id = ic.object_id AND i.index_id = ic.index_id
		JOIN sys.columns c ON ic.object_id = c.object_id AND ic.column_id = c.column_id
		JOIN sys.tables t ON i.object_id = t.object_id
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		WHERE s.name = @p1 AND t.name = @p2 AND i.is_hypothetical = 0 AND i.name IS NOT NULL
		ORDER BY i.name, ic.is_included_column, ic.key_ordinal, ic.index_column_id;`

	if idxRows, idxErr := db.QueryContext(ctx, idxQuery, schema, table); idxErr == nil {
		defer idxRows.Close()
		structure.Indexes = scanMSSQLIndexRows(idxRows)
	}

	// 4b. Check Constraints
	chkQuery := `
		SELECT cc.name, cc.definition
		FROM sys.check_constraints cc
		JOIN sys.tables t ON cc.parent_object_id = t.object_id
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		WHERE s.name = @p1 AND t.name = @p2
		ORDER BY cc.name;`
	if chkRows, chkErr := db.QueryContext(ctx, chkQuery, schema, table); chkErr == nil {
		defer chkRows.Close()
		for chkRows.Next() {
			var cName, cDef string
			if err := chkRows.Scan(&cName, &cDef); err == nil {
				structure.CheckConstraints = append(structure.CheckConstraints, driver.CheckConstraintMeta{
					Name:   cName,
					Clause: strings.TrimSpace(cDef),
				})
			}
		}
	}

	// 4c. Triggers
	trgQuery := `
		SELECT tr.name,
			CASE WHEN tr.is_instead_of_trigger = 1 THEN 'INSTEAD OF' ELSE 'AFTER' END AS timing,
			COALESCE(STUFF((
				SELECT ', ' + te.type_desc
				FROM sys.trigger_events te
				WHERE te.object_id = tr.object_id
				FOR XML PATH('')
			), 1, 2, ''), '') AS events,
			COALESCE(OBJECT_DEFINITION(tr.object_id), '')
		FROM sys.triggers tr
		JOIN sys.tables t ON tr.parent_id = t.object_id
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		WHERE s.name = @p1 AND t.name = @p2
		ORDER BY tr.name;`
	if trgRows, trgErr := db.QueryContext(ctx, trgQuery, schema, table); trgErr == nil {
		defer trgRows.Close()
		for trgRows.Next() {
			var tName, timing, event, stmt string
			if err := trgRows.Scan(&tName, &timing, &event, &stmt); err == nil {
				structure.Triggers = append(structure.Triggers, driver.TriggerMeta{
					Name:      tName,
					Timing:    timing,
					Event:     event,
					Statement: strings.TrimSpace(stmt),
				})
			}
		}
	}

	// 4d. Table Comment (MS_Description)
	var tblComment sql.NullString
	_ = db.QueryRowContext(ctx, `
		SELECT CAST(ep.value AS NVARCHAR(MAX))
		FROM sys.extended_properties ep
		JOIN sys.tables t ON ep.major_id = t.object_id AND ep.minor_id = 0
		JOIN sys.schemas s ON t.schema_id = s.schema_id
		WHERE ep.class = 1 AND ep.name = 'MS_Description' AND s.name = @p1 AND t.name = @p2`, schema, table).Scan(&tblComment)
	if tblComment.Valid {
		structure.Comment = strings.TrimSpace(tblComment.String)
	}

	// 5. Generate DDL (use view definition for views)
	var viewDef sql.NullString
	_ = db.QueryRowContext(ctx, `
		SELECT OBJECT_DEFINITION(v.object_id)
		FROM sys.views v
		JOIN sys.schemas s ON s.schema_id = v.schema_id
		WHERE s.name = @p1 AND v.name = @p2`, schema, table).Scan(&viewDef)
	if viewDef.Valid && strings.TrimSpace(viewDef.String) != "" {
		structure.DDL = strings.TrimSpace(viewDef.String)
	} else {
		structure.DDL = generateMSSQLDDL(schema, table, structure)
	}

	return structure, nil
}

func generateMSSQLDDL(schema, table string, s *driver.TableStructure) string {
	var sb strings.Builder
	prefix := qualifiedName(schema, table)
	sb.WriteString(fmt.Sprintf("CREATE TABLE %s (\n", prefix))

	var defs []string
	for _, c := range s.Columns {
		def := fmt.Sprintf("  %s %s", quoteIdent(c.Name), c.DataType)
		if c.IsAutoIncr {
			def += " IDENTITY(1,1)"
		}
		if !c.IsNullable {
			def += " NOT NULL"
		} else {
			def += " NULL"
		}
		if c.DefaultValue != "" {
			def += " DEFAULT " + c.DefaultValue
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
		onUpdate  string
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
				onUpdate:  fk.OnUpdate,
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
		if g.onUpdate != "" && !strings.EqualFold(g.onUpdate, "NO ACTION") {
			def += " ON UPDATE " + g.onUpdate
		}
		if g.onDelete != "" && !strings.EqualFold(g.onDelete, "NO ACTION") {
			def += " ON DELETE " + g.onDelete
		}
		defs = append(defs, def)
	}

	sb.WriteString(strings.Join(defs, ",\n"))
	sb.WriteString("\n);")

	for _, idx := range s.Indexes {
		if idx.IsPrimary {
			continue
		}
		var cols []string
		for i, c := range idx.Columns {
			colExpr := quoteIdent(c)
			if i < len(idx.Descending) && idx.Descending[i] {
				colExpr += " DESC"
			}
			cols = append(cols, colExpr)
		}
		unique := ""
		if idx.IsUnique {
			unique = "UNIQUE "
		}
		stmt := fmt.Sprintf("\n\nCREATE %sINDEX %s ON %s (%s)", unique, quoteIdent(idx.Name), prefix, strings.Join(cols, ", "))
		if len(idx.IncludedColumns) > 0 {
			var incCols []string
			for _, c := range idx.IncludedColumns {
				incCols = append(incCols, quoteIdent(c))
			}
			stmt += fmt.Sprintf(" INCLUDE (%s)", strings.Join(incCols, ", "))
		}
		if idx.Filter != "" {
			stmt += fmt.Sprintf(" WHERE %s", idx.Filter)
		}
		stmt += ";"
		sb.WriteString(stmt)
	}

	return sb.String()
}

func scanMSSQLIndexRows(idxRows *sql.Rows) []driver.IndexMeta {
	var indexes []driver.IndexMeta
	idxPos := make(map[string]int)
	for idxRows.Next() {
		var idxName, colName, typeDesc, filterDef string
		var isUnique, isPrimary, isIncluded, isDesc bool
		if err := idxRows.Scan(&idxName, &colName, &isUnique, &isPrimary, &typeDesc, &isIncluded, &isDesc, &filterDef); err != nil {
			continue
		}
		pos, exists := idxPos[idxName]
		if !exists {
			pos = len(indexes)
			idxPos[idxName] = pos
			indexes = append(indexes, driver.IndexMeta{
				Name:      idxName,
				Columns:   []string{},
				IsUnique:  isUnique,
				IsPrimary: isPrimary,
				Type:      typeDesc,
				Filter:    strings.TrimSpace(filterDef),
			})
		}
		if isIncluded {
			indexes[pos].IncludedColumns = append(indexes[pos].IncludedColumns, colName)
		} else {
			indexes[pos].Columns = append(indexes[pos].Columns, colName)
			indexes[pos].Descending = append(indexes[pos].Descending, isDesc)
		}
	}
	for i := range indexes {
		hasDesc := false
		for _, d := range indexes[i].Descending {
			if d {
				hasDesc = true
				break
			}
		}
		if !hasDesc {
			indexes[i].Descending = nil
		}
	}
	return indexes
}

func (m *MSSQLDriver) Execute(ctx context.Context, req driver.QueryRequest) (*driver.QueryResult, error) {
	var conn *sql.Conn
	var sessionReset bool
	if req.TabID != "" {
		var release func()
		var err error
		conn, release, sessionReset, err = m.tabSessionMgr().Acquire(ctx, req.TabID, req.Database)
		if err != nil {
			return nil, err
		}
		defer release()
	} else {
		db, err := m.dbFor(req.Database)
		if err != nil {
			return nil, err
		}
		conn, err = db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
	}

	cleanExplain := strings.TrimSpace(driver.StripLeadingComments(req.SQL))
	if len(cleanExplain) > 7 && strings.EqualFold(cleanExplain[:7], "EXPLAIN") && unicode.IsSpace(rune(cleanExplain[7])) {
		innerSQL := strings.TrimSpace(cleanExplain[7:])
		if _, sErr := conn.ExecContext(ctx, "SET SHOWPLAN_XML ON"); sErr != nil {
			return nil, fmt.Errorf("failed to enable SHOWPLAN_XML: %w", sErr)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), "SET SHOWPLAN_XML OFF")
		}()
		explainReq := req
		explainReq.SQL = innerSQL
		explainReq.Offset = 0
		res, err := driver.ExecuteStatementsWithDialect(ctx, conn, explainReq, "mssql")
		if res != nil && sessionReset {
			res.SessionReset = true
		}
		return res, err
	}

	res, err := driver.ExecuteMSSQLBatches(ctx, conn, req)
	if res != nil && sessionReset {
		res.SessionReset = true
	}
	return res, err
}

func (m *MSSQLDriver) BeginTxForTab(ctx context.Context, tabID, database string) (*sql.Tx, error) {
	return m.tabSessionMgr().BeginTxForTab(ctx, tabID, database)
}

func (m *MSSQLDriver) TxEnded(tabID string) {
	m.tabSessionMgr().TxEnded(tabID)
}

func (m *MSSQLDriver) CloseSession(tabID string) {
	m.tabSessionMgr().CloseSession(tabID)
}

var (
	_ driver.RowStreamer        = (*MSSQLDriver)(nil)
	_ driver.ServerInfoProvider = (*MSSQLDriver)(nil)
	_ driver.TabSessionDriver   = (*MSSQLDriver)(nil)
)

func (m *MSSQLDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error) {
	var ver string
	if err := m.db.QueryRowContext(ctx, `SELECT CAST(SERVERPROPERTY('ProductVersion') AS NVARCHAR(128))`).Scan(&ver); err != nil {
		return nil, err
	}
	ver = strings.TrimSpace(ver)
	maj, min, pat := driver.ParseVersionTriplet(ver)
	return &driver.ServerInfo{
		Flavor:                   "mssql",
		Version:                  ver,
		Major:                    maj,
		Minor:                    min,
		Patch:                    pat,
		SupportsCheckConstraints: true,
		SupportsSequences:        maj >= 11, // SQL Server 2012+
	}, nil
}

func (m *MSSQLDriver) StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func(cols []driver.ColumnMeta, row []any) error) error {
	db, err := m.dbFor(req.Database)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	return driver.StreamQueryWithDialect(ctx, conn, req, "mssql", onRow)
}

func (m *MSSQLDriver) BeginTx(ctx context.Context, database string) (*sql.Tx, error) {
	db, err := m.dbFor(database)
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

func (m *MSSQLDriver) GenerateDMLPreview(database, schema, table string, changes []driver.RowChange) ([]string, error) {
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

func (m *MSSQLDriver) ApplyChanges(ctx context.Context, database, schema, table string, changes []driver.RowChange) (int64, error) {
	db, err := m.dbFor(database)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	prefix := qualifiedName(schema, table)

	// Fetch column types best-effort so hex binary literals and date/time strings
	// are coerced into driver-native bind values.
	colTypes := map[string]string{}
	if st, stErr := m.GetTableStructure(ctx, database, schema, table); stErr == nil && st != nil {
		for _, col := range st.Columns {
			colType := col.RawType
			if colType == "" {
				colType = col.DataType
			}
			colTypes[strings.ToLower(col.Name)] = colType
		}
	}

	var totalAffected int64
	for _, c := range changes {
		switch c.Type {
		case "insert":
			cols := []string{}
			placeholders := []string{}
			vals := []any{}
			idx := 1
			for _, k := range sortedKeys(c.Changes) {
				coerced, cErr := coerceMSSQLBindValue(colTypes[strings.ToLower(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				cols = append(cols, quoteIdent(k))
				placeholders = append(placeholders, fmt.Sprintf("@p%d", idx))
				vals = append(vals, coerced)
				idx++
			}
			var stmt string
			if len(cols) == 0 {
				stmt = fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES`, prefix)
			} else {
				stmt = fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, prefix, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			}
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
				coerced, cErr := coerceMSSQLBindValue(colTypes[strings.ToLower(k)], c.Changes[k])
				if cErr != nil {
					return 0, fmt.Errorf("column %q: %w", k, cErr)
				}
				sets = append(sets, fmt.Sprintf(`%s = @p%d`, quoteIdent(k), idx))
				vals = append(vals, coerced)
				idx++
			}
			where := []string{}
			for _, k := range sortedKeys(c.PrimaryKey) {
				if c.PrimaryKey[k] == nil {
					where = append(where, fmt.Sprintf(`%s IS NULL`, quoteIdent(k)))
				} else {
					coercedPK, cErr := coerceMSSQLBindValue(colTypes[strings.ToLower(k)], c.PrimaryKey[k])
					if cErr != nil {
						return 0, fmt.Errorf("primary key %q: %w", k, cErr)
					}
					where = append(where, fmt.Sprintf(`%s = @p%d`, quoteIdent(k), idx))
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
					coercedPK, cErr := coerceMSSQLBindValue(colTypes[strings.ToLower(k)], c.PrimaryKey[k])
					if cErr != nil {
						return 0, fmt.Errorf("primary key %q: %w", k, cErr)
					}
					where = append(where, fmt.Sprintf(`%s = @p%d`, quoteIdent(k), idx))
					vals = append(vals, coercedPK)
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

func coerceMSSQLBindValue(colType string, val any) (any, error) {
	if val == nil {
		return nil, nil
	}
	s, ok := val.(string)
	if !ok {
		return val, nil
	}
	baseType := strings.ToLower(strings.TrimSpace(colType))
	if idx := strings.IndexByte(baseType, '('); idx >= 0 {
		baseType = strings.TrimSpace(baseType[:idx])
	}
	trimmed := strings.TrimSpace(s)

	switch baseType {
	case "binary", "varbinary", "image":
		if strings.HasPrefix(trimmed, "0x") || strings.HasPrefix(trimmed, "0X") {
			b, err := hex.DecodeString(trimmed[2:])
			if err != nil {
				return nil, fmt.Errorf("invalid hex literal: %w", err)
			}
			return b, nil
		}
		return val, nil
	case "date", "datetime", "datetime2", "smalldatetime", "datetimeoffset":
		if trimmed == "" {
			return nil, nil
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05.999999999 -07:00",
			"2006-01-02 15:04:05Z07:00",
			"2006-01-02 15:04:05 -07:00",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05",
			"2006-01-02T15:04:05.999999999",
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

