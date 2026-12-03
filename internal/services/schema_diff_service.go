package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"dhub/internal/driver"
	"dhub/internal/driver/sqlfmt"
)

type ColumnDiff struct {
	ColumnName string `json:"columnName"`
	Status     string `json:"status"` // "added" | "removed" | "modified"
	SourceType string `json:"sourceType"`
	TargetType string `json:"targetType"`
	Detail     string `json:"detail"`
}

type TableDiff struct {
	TableName   string       `json:"tableName"`
	Status      string       `json:"status"` // "missing_in_target" | "extra_in_target" | "modified" | "identical"
	ColumnDiffs []ColumnDiff `json:"columnDiffs,omitempty"`
	Migration   string       `json:"migration,omitempty"`
}

type SchemaDiffResult struct {
	SourceLabel   string      `json:"sourceLabel"`
	TargetLabel   string      `json:"targetLabel"`
	Identical     int         `json:"identical"`
	Modified      int         `json:"modified"`
	MissingTarget int         `json:"missingTarget"`
	ExtraTarget   int         `json:"extraTarget"`
	TableDiffs    []TableDiff `json:"tableDiffs"`
	MigrationSQL  string      `json:"migrationSql"`
}

func qualifyDiffTable(driverType, schema, table string) string {
	qTable := quoteIdentifier(driverType, table)
	d := strings.ToLower(strings.TrimSpace(driverType))
	if (d == "postgres" || d == "mssql" || d == "sqlserver" || d == "oracle" || d == "mysql" || d == "mariadb") && schema != "" && schema != "main" {
		return quoteIdentifier(driverType, schema) + "." + qTable
	}
	return qTable
}

func rewritePostgresSchemaPrefix(sqlText, srcSchema, dstSchema, tableName string) string {
	if srcSchema == "" || dstSchema == "" || srcSchema == dstSchema {
		return sqlText
	}
	qSrc := quoteIdentifier("postgres", srcSchema)
	qDst := quoteIdentifier("postgres", dstSchema)
	qTbl := quoteIdentifier("postgres", tableName)
	sqlText = strings.ReplaceAll(sqlText, qSrc+"."+qTbl, qDst+"."+qTbl)
	sqlText = strings.ReplaceAll(sqlText, srcSchema+"."+tableName, qDst+"."+qTbl)
	return sqlText
}

func normalizePGDefault(col driver.ColumnMeta) string {
	if col.DefaultKind == "IDENTITY_ALWAYS" || col.DefaultKind == "IDENTITY_BY_DEFAULT" || col.DefaultKind == "GENERATED_STORED" {
		return ""
	}
	return strings.TrimSpace(col.DefaultValue)
}

func (s *SchemaService) CompareSchemas(srcConnID, srcDB, srcSchema, dstConnID, dstDB, dstSchema string) (*SchemaDiffResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	srcDrv, err := s.sessions.GetOrConnect(ctx, srcConnID)
	if err != nil {
		return nil, fmt.Errorf("source connection failed: %w", err)
	}
	dstDrv, err := s.sessions.GetOrConnect(ctx, dstConnID)
	if err != nil {
		return nil, fmt.Errorf("target connection failed: %w", err)
	}

	srcDriverType := ""
	if srcConn, cErr := s.store.GetConnection(ctx, srcConnID); cErr == nil && srcConn != nil {
		srcDriverType = strings.ToLower(strings.TrimSpace(srcConn.Driver))
	}
	dstDriverType := ""
	if dstConn, cErr := s.store.GetConnection(ctx, dstConnID); cErr == nil && dstConn != nil {
		dstDriverType = strings.ToLower(strings.TrimSpace(dstConn.Driver))
	}
	effectiveDstSchema := dstSchema
	if (dstDriverType == "mysql" || dstDriverType == "mariadb") && effectiveDstSchema == "" {
		effectiveDstSchema = dstDB
	}
	crossEngineMySQL := (srcDriverType == "mysql" && dstDriverType == "mariadb") || (srcDriverType == "mariadb" && dstDriverType == "mysql")

	var srcObjs, dstObjs []driver.ObjectSummary
	var srcErr, dstErr error
	var listWg sync.WaitGroup
	listWg.Add(2)
	go func() {
		defer listWg.Done()
		srcObjs, srcErr = srcDrv.ListObjects(ctx, srcDB, srcSchema)
	}()
	go func() {
		defer listWg.Done()
		dstObjs, dstErr = dstDrv.ListObjects(ctx, dstDB, dstSchema)
	}()
	listWg.Wait()

	if srcErr != nil {
		return nil, fmt.Errorf("failed to list source objects: %w", srcErr)
	}
	if dstErr != nil {
		return nil, fmt.Errorf("failed to list target objects: %w", dstErr)
	}

	srcTables := make(map[string]driver.ObjectSummary)
	for _, o := range srcObjs {
		if o.Type == "table" {
			srcTables[o.Name] = o
		}
	}
	dstTables := make(map[string]driver.ObjectSummary)
	for _, o := range dstObjs {
		if o.Type == "table" {
			dstTables[o.Name] = o
		}
	}

	allNamesMap := make(map[string]struct{})
	for name := range srcTables {
		allNamesMap[name] = struct{}{}
	}
	for name := range dstTables {
		allNamesMap[name] = struct{}{}
	}
	allNames := make([]string, 0, len(allNamesMap))
	for name := range allNamesMap {
		allNames = append(allNames, name)
	}
	sort.Strings(allNames)

	type tableDiffOutcome struct {
		status        string // "identical" | "modified" | "missing_in_target" | "extra_in_target" | "skip"
		diff          TableDiff
		migrationPart string
	}

	outcomes := make([]tableDiffOutcome, len(allNames))
	const diffConcurrency = 4
	sem := make(chan struct{}, diffConcurrency)
	var diffWg sync.WaitGroup

	for idx, name := range allNames {
		_, inSrc := srcTables[name]
		_, inDst := dstTables[name]

		if !inSrc && inDst {
			qTable := qualifyDiffTable(dstDriverType, effectiveDstSchema, name)
			mig := fmt.Sprintf("-- Table %s exists only in target (review before dropping):\n-- DROP TABLE %s;", name, qTable)
			if dstDriverType == "qdrant" {
				mig = fmt.Sprintf("-- Collection %s exists only in target (review before deleting):\n-- DELETE /collections/%s", name, url.PathEscape(name))
			} else if dstDriverType == "elasticsearch" || dstDriverType == "es" {
				mig = fmt.Sprintf("-- Index %s exists only in target (review before deleting):\n-- DELETE /%s", name, url.PathEscape(name))
			} else if dstDriverType == "mongodb" || dstDriverType == "mongo" {
				mig = fmt.Sprintf("// Collection %s exists only in target (review before dropping):\n// db.getCollection(%q).drop();", name, name)
			}
			outcomes[idx] = tableDiffOutcome{
				status: "extra_in_target",
				diff: TableDiff{
					TableName: name,
					Status:    "extra_in_target",
					Migration: mig,
				},
			}
			continue
		}

		diffWg.Add(1)
		go func(i int, tblName string, existsInSrc, existsInDst bool) {
			defer diffWg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if ctx.Err() != nil {
				outcomes[i].status = "skip"
				return
			}

			if existsInSrc && !existsInDst {
				mig := fmt.Sprintf("-- Create missing table %s in target", tblName)
				if st, sErr := srcDrv.GetTableStructure(ctx, srcDB, srcSchema, tblName); sErr == nil {
					if dstDriverType == "elasticsearch" || dstDriverType == "es" {
						if (srcDriverType == "elasticsearch" || srcDriverType == "es") && strings.HasPrefix(strings.TrimSpace(st.DDL), "{") {
							mig = buildElasticsearchIndexMigration(tblName, st.DDL)
						} else if len(st.Columns) > 0 {
							mig = buildElasticsearchIndexMigrationFromColumns(tblName, st.Columns)
						} else if st.DDL != "" {
							mig = buildElasticsearchIndexMigration(tblName, st.DDL)
						}
					} else if st.DDL != "" {
						if dstDriverType == "qdrant" {
							mig = buildQdrantCollectionMigration(tblName, st.DDL)
						} else if dstDriverType == "mongodb" || dstDriverType == "mongo" {
							mig = strings.TrimSpace(st.DDL)
						} else {
							mig = strings.TrimSpace(st.DDL)
							if dstDriverType == "postgres" {
								mig = rewritePostgresSchemaPrefix(mig, srcSchema, dstSchema, tblName)
							}
							if !strings.HasSuffix(mig, ";") {
								mig += ";"
							}
						}
					}
				}
				outcomes[i] = tableDiffOutcome{
					status: "missing_in_target",
					diff: TableDiff{
						TableName: tblName,
						Status:    "missing_in_target",
						Migration: mig,
					},
					migrationPart: mig,
				}
				return
			}

			var srcStruct, dstStruct *driver.TableStructure
			var sErr, dErr error
			var pairWg sync.WaitGroup
			pairWg.Add(2)
			go func() {
				defer pairWg.Done()
				srcStruct, sErr = srcDrv.GetTableStructure(ctx, srcDB, srcSchema, tblName)
			}()
			go func() {
				defer pairWg.Done()
				dstStruct, dErr = dstDrv.GetTableStructure(ctx, dstDB, dstSchema, tblName)
			}()
			pairWg.Wait()

			if sErr != nil || dErr != nil {
				outcomes[i].status = "skip"
				return
			}

			srcCols := make(map[string]driver.ColumnMeta, len(srcStruct.Columns))
			for _, c := range srcStruct.Columns {
				srcCols[c.Name] = c
			}
			dstCols := make(map[string]driver.ColumnMeta, len(dstStruct.Columns))
			for _, c := range dstStruct.Columns {
				dstCols[c.Name] = c
			}

			var colDiffs []ColumnDiff
			var alterStmts []string
			qTable := qualifyDiffTable(dstDriverType, effectiveDstSchema, tblName)

			if dstDriverType == "qdrant" {
				// Qdrant payloads are schemaless; compare vector columns and payload indexes symmetrically.
				for _, sc := range srcStruct.Columns {
					if sc.Name != "vector" && !strings.HasPrefix(sc.Name, "vector.") {
						continue
					}
					dc, exists := dstCols[sc.Name]
					if !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "added",
							SourceType: sc.DataType,
							Detail:     fmt.Sprintf("Missing vector in target (%s)", sc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Missing vector %s (%s) in target collection %s (recreate collection to add named vectors)", sc.Name, sc.DataType, tblName))
					} else if !strings.EqualFold(sc.DataType, dc.DataType) {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "modified",
							SourceType: sc.DataType,
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Vector config differs: %s -> %s", dc.DataType, sc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Vector %s differs in %s: target=%s, source=%s (recreate collection to change vector dimensions/distance)", sc.Name, tblName, dc.DataType, sc.DataType))
					}
				}
				for _, dc := range dstStruct.Columns {
					if dc.Name != "vector" && !strings.HasPrefix(dc.Name, "vector.") {
						continue
					}
					if _, exists := srcCols[dc.Name]; !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: dc.Name,
							Status:     "removed",
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Extra vector in target (%s)", dc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra vector %s (%s) in target collection %s", dc.Name, dc.DataType, tblName))
					}
				}
			} else if dstDriverType == "elasticsearch" || dstDriverType == "es" {
				addedProps := make(map[string]any)
				for _, sc := range srcStruct.Columns {
					if sc.Name == "_id" || sc.Name == "_score" {
						continue
					}
					dc, exists := dstCols[sc.Name]
					if !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "added",
							SourceType: sc.DataType,
							Detail:     fmt.Sprintf("Missing mapping field in target (%s)", sc.DataType),
						})
						setNestedESProperty(addedProps, sc.Name, buildESFieldMappingFromColumn(sc))
					} else if !strings.EqualFold(sc.DataType, dc.DataType) {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "modified",
							SourceType: sc.DataType,
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Mapping type differs: %s -> %s", dc.DataType, sc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Mapping field %s differs in %s: target=%s, source=%s (reindex required in Elasticsearch to change existing field types)", sc.Name, tblName, dc.DataType, sc.DataType))
					}
				}
				if len(addedProps) > 0 {
					bodyBytes, _ := json.MarshalIndent(map[string]any{"properties": addedProps}, "", "  ")
					alterStmts = append(alterStmts, fmt.Sprintf("PUT /%s/_mapping\n%s", url.PathEscape(tblName), string(bodyBytes)))
				}
				for _, dc := range dstStruct.Columns {
					if dc.Name == "_id" || dc.Name == "_score" {
						continue
					}
					if _, exists := srcCols[dc.Name]; !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: dc.Name,
							Status:     "removed",
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Extra mapping field in target (%s)", dc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra mapping field %s (%s) in target index %s (reindex required to remove field from mapping)", dc.Name, dc.DataType, tblName))
					}
				}
			} else if dstDriverType == "mongodb" || dstDriverType == "mongo" {
				// MongoDB collections are schemaless; compare sampled fields as informational diffs without ALTER TABLE SQL.
				for _, sc := range srcStruct.Columns {
					dc, exists := dstCols[sc.Name]
					if !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "added",
							SourceType: sc.DataType,
							Detail:     fmt.Sprintf("Field present in source sample (%s), absent in target sample", sc.DataType),
						})
					} else if !strings.EqualFold(sc.DataType, dc.DataType) {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "modified",
							SourceType: sc.DataType,
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Sampled BSON type differs: %s -> %s", dc.DataType, sc.DataType),
						})
					}
				}
				for _, dc := range dstStruct.Columns {
					if _, exists := srcCols[dc.Name]; !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: dc.Name,
							Status:     "removed",
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Field present in target sample (%s), absent in source sample", dc.DataType),
						})
					}
				}
			} else {
				for _, sc := range srcStruct.Columns {
					dc, exists := dstCols[sc.Name]
					if !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "added",
							SourceType: sc.DataType,
							Detail:     fmt.Sprintf("Missing in target (%s)", sc.DataType),
						})
						if dstDriverType == "clickhouse" {
							alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", qTable, quoteIdentifier(dstDriverType, sc.Name), sc.DataType))
						} else if dstDriverType == "mysql" || dstDriverType == "mariadb" {
							alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", qTable, buildMySQLColumnDefinitionWithOpts(dstDriverType, sc, srcStruct.Collation, crossEngineMySQL)))
						} else if dstDriverType == "mssql" || dstDriverType == "sqlserver" {
							alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD %s;", qTable, formatColumnDef(dstDriverType, sc)))
						} else if dstDriverType == "oracle" {
							prefix := ""
							if !sc.IsNullable && strings.TrimSpace(sc.DefaultValue) == "" {
								prefix = "-- Warning: Adding NOT NULL column without DEFAULT fails (ORA-01758) if table is non-empty\n"
							}
							alterStmts = append(alterStmts, fmt.Sprintf("%sALTER TABLE %s ADD (%s);", prefix, qTable, formatColumnDef(dstDriverType, sc)))
						} else {
							alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", qTable, formatColumnDef(dstDriverType, sc)))
						}
					} else if columnsDifferWithOpts(dstDriverType, sc, dc, srcStruct.Collation, dstStruct.Collation, crossEngineMySQL) {
						detail := fmt.Sprintf("Type: %s -> %s, Nullable: %v -> %v", dc.DataType, sc.DataType, dc.IsNullable, sc.IsNullable)
						if dstDriverType == "postgres" && normalizePGDefault(sc) != normalizePGDefault(dc) {
							detail += fmt.Sprintf(", Default: %q -> %q", normalizePGDefault(dc), normalizePGDefault(sc))
						} else if dstDriverType == "oracle" && strings.TrimSpace(sc.DefaultValue) != strings.TrimSpace(dc.DefaultValue) {
							detail += fmt.Sprintf(", Default: %q -> %q", strings.TrimSpace(dc.DefaultValue), strings.TrimSpace(sc.DefaultValue))
						} else if dstDriverType == "mysql" || dstDriverType == "mariadb" {
							srcDef := buildMySQLColumnDefinitionWithOpts(dstDriverType, sc, srcStruct.Collation, crossEngineMySQL)
							dstDef := buildMySQLColumnDefinitionWithOpts(dstDriverType, dc, dstStruct.Collation, crossEngineMySQL)
							if srcDef != dstDef {
								detail = fmt.Sprintf("%s -> %s", dstDef, srcDef)
							}
						}
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: sc.Name,
							Status:     "modified",
							SourceType: sc.DataType,
							TargetType: dc.DataType,
							Detail:     detail,
						})
						alterStmts = append(alterStmts, buildModifyColumnSQLWithOpts(dstDriverType, qTable, sc, dc, srcStruct.Collation, crossEngineMySQL))
					}
				}

				for _, dc := range dstStruct.Columns {
					if _, exists := srcCols[dc.Name]; !exists {
						colDiffs = append(colDiffs, ColumnDiff{
							ColumnName: dc.Name,
							Status:     "removed",
							TargetType: dc.DataType,
							Detail:     fmt.Sprintf("Extra in target (%s)", dc.DataType),
						})
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra column in target: ALTER TABLE %s DROP COLUMN %s;", qTable, quoteIdentifier(dstDriverType, dc.Name)))
					}
				}
			}

			// Compare Indexes (excluding primary keys)
			srcIdxs := make(map[string]driver.IndexMeta)
			for _, ix := range srcStruct.Indexes {
				if !ix.IsPrimary && !strings.EqualFold(ix.Name, "PRIMARY") {
					srcIdxs[strings.ToLower(ix.Name)] = ix
				}
			}
			dstIdxs := make(map[string]driver.IndexMeta)
			for _, ix := range dstStruct.Indexes {
				if !ix.IsPrimary && !strings.EqualFold(ix.Name, "PRIMARY") {
					dstIdxs[strings.ToLower(ix.Name)] = ix
				}
			}
			for key, sIdx := range srcIdxs {
				dIdx, exists := dstIdxs[key]
				sColsStr := strings.Join(sIdx.Columns, ", ")
				if !exists {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "INDEX " + sIdx.Name,
						Status:     "added",
						SourceType: sColsStr,
						Detail:     fmt.Sprintf("Missing index in target (%s)", sColsStr),
					})
					if dstDriverType == "qdrant" && len(sIdx.Columns) > 0 {
						fieldName := sIdx.Columns[0]
						fieldType := sIdx.Type
						if fieldType == "" {
							fieldType = "keyword"
						}
						idxBody, _ := json.Marshal(map[string]any{"field_name": fieldName, "field_schema": fieldType})
						alterStmts = append(alterStmts, fmt.Sprintf("PUT /collections/%s/index?wait=true\n%s", url.PathEscape(tblName), string(idxBody)))
					} else if dstDriverType == "mongodb" || dstDriverType == "mongo" {
						alterStmts = append(alterStmts, fmt.Sprintf("db.getCollection(%q).createIndex(%s, { name: %q, unique: %v });", tblName, buildMongoIndexKeysJSON(sIdx.Columns), sIdx.Name, sIdx.IsUnique))
					} else if dstDriverType == "clickhouse" {
						expr := sIdx.Expression
						if expr == "" {
							expr = strings.Join(sIdx.Columns, ", ")
						}
						gran := sIdx.Granularity
						if gran <= 0 {
							gran = 4
						}
						idxType := sIdx.Type
						if idxType == "" {
							idxType = "minmax"
						}
						alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD INDEX %s %s TYPE %s GRANULARITY %d;", qTable, quoteIdentifier(dstDriverType, sIdx.Name), expr, idxType, gran))
					} else if dstDriverType == "postgres" && sIdx.Definition != "" {
						def := strings.TrimSpace(rewritePostgresSchemaPrefix(sIdx.Definition, srcSchema, dstSchema, tblName))
						if !strings.HasSuffix(def, ";") {
							def += ";"
						}
						alterStmts = append(alterStmts, def)
					} else if dstDriverType == "mysql" || dstDriverType == "mariadb" {
						alterStmts = append(alterStmts, buildMySQLCreateIndexSQL(dstDriverType, qTable, sIdx))
					} else {
						qIdxCols := make([]string, len(sIdx.Columns))
						for k, col := range sIdx.Columns {
							qIdxCols[k] = quoteIdentifier(dstDriverType, col)
						}
						uniqueKw := ""
						if sIdx.IsUnique {
							uniqueKw = "UNIQUE "
						}
						alterStmts = append(alterStmts, fmt.Sprintf("CREATE %sINDEX %s ON %s (%s);", uniqueKw, quoteIdentifier(dstDriverType, sIdx.Name), qTable, strings.Join(qIdxCols, ", ")))
					}
				} else if indexesDiffer(dstDriverType, sIdx, dIdx) {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "INDEX " + sIdx.Name,
						Status:     "modified",
						SourceType: fmt.Sprintf("%s (%s)", sColsStr, sIdx.Type),
						TargetType: fmt.Sprintf("%s (%s)", strings.Join(dIdx.Columns, ", "), dIdx.Type),
						Detail:     fmt.Sprintf("Index differs: (%s:%s) -> (%s:%s)", strings.Join(dIdx.Columns, ", "), dIdx.Type, sColsStr, sIdx.Type),
					})
					if dstDriverType == "qdrant" && len(sIdx.Columns) > 0 {
						fieldName := sIdx.Columns[0]
						fieldType := sIdx.Type
						if fieldType == "" {
							fieldType = "keyword"
						}
						idxBody, _ := json.Marshal(map[string]any{"field_name": fieldName, "field_schema": fieldType})
						alterStmts = append(alterStmts, fmt.Sprintf("DELETE /collections/%s/index/%s?wait=true\nPUT /collections/%s/index?wait=true\n%s", url.PathEscape(tblName), url.PathEscape(fieldName), url.PathEscape(tblName), string(idxBody)))
					} else if dstDriverType == "postgres" && sIdx.Definition != "" {
						def := strings.TrimSpace(rewritePostgresSchemaPrefix(sIdx.Definition, srcSchema, dstSchema, tblName))
						if !strings.HasSuffix(def, ";") {
							def += ";"
						}
						alterStmts = append(alterStmts, fmt.Sprintf("DROP INDEX IF EXISTS %s;\n%s", qualifyDiffTable(dstDriverType, effectiveDstSchema, dIdx.Name), def))
					} else if dstDriverType == "mysql" || dstDriverType == "mariadb" {
						alterStmts = append(alterStmts, buildMySQLModifyIndexSQL(dstDriverType, qTable, dIdx.Name, sIdx))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Index %s.%s differs: target=(%s), source=(%s)", tblName, sIdx.Name, strings.Join(dIdx.Columns, ", "), sColsStr))
					}
				}
			}
			for key, dIdx := range dstIdxs {
				if _, exists := srcIdxs[key]; !exists {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "INDEX " + dIdx.Name,
						Status:     "removed",
						TargetType: strings.Join(dIdx.Columns, ", "),
						Detail:     fmt.Sprintf("Extra index in target (%s)", strings.Join(dIdx.Columns, ", ")),
					})
					if dstDriverType == "qdrant" && len(dIdx.Columns) > 0 {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra payload index in target: DELETE /collections/%s/index/%s?wait=true", url.PathEscape(tblName), url.PathEscape(dIdx.Columns[0])))
					} else if dstDriverType == "mongodb" || dstDriverType == "mongo" {
						alterStmts = append(alterStmts, fmt.Sprintf("// Extra index in target:\n// db.getCollection(%q).dropIndex(%q);", tblName, dIdx.Name))
					} else if dstDriverType == "mysql" || dstDriverType == "mariadb" || dstDriverType == "clickhouse" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra index in target: ALTER TABLE %s DROP INDEX %s;", qTable, quoteIdentifier(dstDriverType, dIdx.Name)))
					} else if dstDriverType == "mssql" || dstDriverType == "sqlserver" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra index in target: DROP INDEX %s ON %s;", quoteIdentifier(dstDriverType, dIdx.Name), qTable))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra index in target: DROP INDEX %s;", qualifyDiffTable(dstDriverType, effectiveDstSchema, dIdx.Name)))
					}
				}
			}

			// Compare Check Constraints
			srcChecks := make(map[string]driver.CheckConstraintMeta)
			for _, cc := range srcStruct.CheckConstraints {
				srcChecks[strings.ToLower(cc.Name)] = cc
			}
			dstChecks := make(map[string]driver.CheckConstraintMeta)
			for _, cc := range dstStruct.CheckConstraints {
				dstChecks[strings.ToLower(cc.Name)] = cc
			}
			for key, sCC := range srcChecks {
				if dCC, exists := dstChecks[key]; !exists {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "CHECK " + sCC.Name,
						Status:     "added",
						SourceType: sCC.Clause,
						Detail:     fmt.Sprintf("Missing check constraint (%s)", sCC.Clause),
					})
					if dstDriverType == "sqlite" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- SQLite does not support ALTER TABLE ADD CONSTRAINT for check %s (%s)", sCC.Name, sCC.Clause))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);", qTable, quoteIdentifier(dstDriverType, sCC.Name), sCC.Clause))
					}
				} else if strings.TrimSpace(sCC.Clause) != strings.TrimSpace(dCC.Clause) {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "CHECK " + sCC.Name,
						Status:     "modified",
						SourceType: sCC.Clause,
						TargetType: dCC.Clause,
						Detail:     fmt.Sprintf("Check clause differs: %s -> %s", dCC.Clause, sCC.Clause),
					})
					if dstDriverType == "mysql" {
						alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;\nALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);", qTable, quoteIdentifier(dstDriverType, sCC.Name), qTable, quoteIdentifier(dstDriverType, sCC.Name), sCC.Clause))
					} else if dstDriverType == "oracle" {
						alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;\nALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);", qTable, quoteIdentifier(dstDriverType, sCC.Name), qTable, quoteIdentifier(dstDriverType, sCC.Name), sCC.Clause))
					} else if dstDriverType == "sqlite" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- SQLite requires table rebuild to modify check constraint %s (%s)", sCC.Name, sCC.Clause))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT IF EXISTS %s;\nALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);", qTable, quoteIdentifier(dstDriverType, sCC.Name), qTable, quoteIdentifier(dstDriverType, sCC.Name), sCC.Clause))
					}
				}
			}
			for key, dCC := range dstChecks {
				if _, exists := srcChecks[key]; !exists {
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "CHECK " + dCC.Name,
						Status:     "removed",
						TargetType: dCC.Clause,
						Detail:     fmt.Sprintf("Extra check constraint in target (%s)", dCC.Clause),
					})
					if dstDriverType == "mysql" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra check constraint in target: ALTER TABLE %s DROP CHECK %s;", qTable, quoteIdentifier(dstDriverType, dCC.Name)))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra check constraint in target: ALTER TABLE %s DROP CONSTRAINT %s;", qTable, quoteIdentifier(dstDriverType, dCC.Name)))
					}
				}
			}

			// Compare Foreign Keys (supporting composite keys via Columns/RefColumns)
			fkColsOf := func(fk driver.ForeignKeyMeta) ([]string, []string) {
				cols := fk.Columns
				if len(cols) == 0 && fk.ColumnName != "" {
					cols = []string{fk.ColumnName}
				}
				refs := fk.RefColumns
				if len(refs) == 0 && fk.RefColumn != "" {
					refs = []string{fk.RefColumn}
				}
				return cols, refs
			}
			srcFKs := make(map[string]driver.ForeignKeyMeta)
			for _, fk := range srcStruct.ForeignKeys {
				cols, refs := fkColsOf(fk)
				fkKey := strings.ToLower(strings.Join(cols, ",") + "->" + fk.RefTable + "." + strings.Join(refs, ","))
				srcFKs[fkKey] = fk
			}
			dstFKs := make(map[string]driver.ForeignKeyMeta)
			for _, fk := range dstStruct.ForeignKeys {
				cols, refs := fkColsOf(fk)
				fkKey := strings.ToLower(strings.Join(cols, ",") + "->" + fk.RefTable + "." + strings.Join(refs, ","))
				dstFKs[fkKey] = fk
			}
			for key, sFk := range srcFKs {
				if _, exists := dstFKs[key]; !exists {
					cols, refs := fkColsOf(sFk)
					fkName := sFk.ConstraintName
					if fkName == "" {
						fkName = fmt.Sprintf("fk_%s_%s", tblName, strings.Join(cols, "_"))
					}
					colList := strings.Join(cols, ", ")
					refList := strings.Join(refs, ", ")
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "FK " + fkName,
						Status:     "added",
						SourceType: fmt.Sprintf("(%s) -> %s(%s)", colList, sFk.RefTable, refList),
						Detail:     fmt.Sprintf("Missing FK in target ((%s) -> %s(%s))", colList, sFk.RefTable, refList),
					})
					alterStmts = append(alterStmts, buildAddForeignKeyStatement(dstDriverType, qTable, tblName, sFk))
				}
			}
			for key, dFk := range dstFKs {
				if _, exists := srcFKs[key]; !exists {
					cols, refs := fkColsOf(dFk)
					fkName := dFk.ConstraintName
					if fkName == "" {
						fkName = fmt.Sprintf("fk_%s_%s", tblName, strings.Join(cols, "_"))
					}
					colDiffs = append(colDiffs, ColumnDiff{
						ColumnName: "FK " + fkName,
						Status:     "removed",
						TargetType: fmt.Sprintf("(%s) -> %s(%s)", strings.Join(cols, ", "), dFk.RefTable, strings.Join(refs, ", ")),
						Detail:     fmt.Sprintf("Extra FK in target ((%s) -> %s(%s))", strings.Join(cols, ", "), dFk.RefTable, strings.Join(refs, ", ")),
					})
					if dstDriverType == "mysql" || dstDriverType == "mariadb" {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra FK in target: ALTER TABLE %s DROP FOREIGN KEY %s;", qTable, quoteIdentifier(dstDriverType, fkName)))
					} else {
						alterStmts = append(alterStmts, fmt.Sprintf("-- Extra FK in target: ALTER TABLE %s DROP CONSTRAINT %s;", qTable, quoteIdentifier(dstDriverType, fkName)))
					}
				}
			}

			if len(colDiffs) == 0 {
				outcomes[i].status = "identical"
			} else {
				mig := strings.Join(alterStmts, "\n")
				outcomes[i] = tableDiffOutcome{
					status: "modified",
					diff: TableDiff{
						TableName:   tblName,
						Status:      "modified",
						ColumnDiffs: colDiffs,
						Migration:   mig,
					},
					migrationPart: mig,
				}
			}
		}(idx, name, inSrc, inDst)
	}
	diffWg.Wait()

	res := &SchemaDiffResult{
		SourceLabel: fmt.Sprintf("%s.%s", srcDB, srcSchema),
		TargetLabel: fmt.Sprintf("%s.%s", dstDB, dstSchema),
		TableDiffs:  make([]TableDiff, 0),
	}
	var migrationParts []string

	for _, out := range outcomes {
		switch out.status {
		case "identical":
			res.Identical++
		case "missing_in_target":
			res.MissingTarget++
			res.TableDiffs = append(res.TableDiffs, out.diff)
		case "extra_in_target":
			res.ExtraTarget++
			res.TableDiffs = append(res.TableDiffs, out.diff)
		case "modified":
			res.Modified++
			res.TableDiffs = append(res.TableDiffs, out.diff)
		}
		if out.migrationPart != "" {
			migrationParts = append(migrationParts, out.migrationPart)
		}
	}

	// F8 / M13: Compare views (and MariaDB sequences) for MySQL / MariaDB schemas.
	if dstDriverType == "mysql" || dstDriverType == "mariadb" {
		srcViews := make(map[string]driver.ObjectSummary)
		for _, o := range srcObjs {
			if o.Type == "view" && !o.IsInternal {
				srcViews[o.Name] = o
			}
		}
		dstViews := make(map[string]driver.ObjectSummary)
		for _, o := range dstObjs {
			if o.Type == "view" && !o.IsInternal {
				dstViews[o.Name] = o
			}
		}
		viewNames := make([]string, 0, len(srcViews)+len(dstViews))
		seenV := make(map[string]bool)
		for n := range srcViews {
			seenV[n] = true
			viewNames = append(viewNames, n)
		}
		for n := range dstViews {
			if !seenV[n] {
				viewNames = append(viewNames, n)
			}
		}
		sort.Strings(viewNames)
		for _, vName := range viewNames {
			_, inS := srcViews[vName]
			_, inD := dstViews[vName]
			qView := qualifyDiffTable(dstDriverType, effectiveDstSchema, vName)
			if !inS && inD {
				mig := fmt.Sprintf("-- Extra view in target: DROP VIEW %s;", qView)
				res.ExtraTarget++
				res.TableDiffs = append(res.TableDiffs, TableDiff{
					TableName: "VIEW " + vName,
					Status:    "extra_in_target",
					Migration: mig,
				})
				migrationParts = append(migrationParts, mig)
				continue
			}
			sSt, sErr := srcDrv.GetTableStructure(ctx, srcDB, srcSchema, vName)
			if sErr != nil || sSt == nil {
				continue
			}
			sDDL := normalizeMySQLDDL(sSt.DDL)
			if inS && !inD {
				mig := strings.TrimSpace(sDDL)
				if !strings.HasSuffix(mig, ";") {
					mig += ";"
				}
				res.MissingTarget++
				res.TableDiffs = append(res.TableDiffs, TableDiff{
					TableName: "VIEW " + vName,
					Status:    "missing_in_target",
					Migration: mig,
				})
				migrationParts = append(migrationParts, mig)
				continue
			}
			dSt, dErr := dstDrv.GetTableStructure(ctx, dstDB, dstSchema, vName)
			if dErr != nil || dSt == nil {
				continue
			}
			if sDDL != normalizeMySQLDDL(dSt.DDL) {
				mig := ensureMySQLCreateOrReplaceView(strings.TrimSpace(sDDL))
				if !strings.HasSuffix(mig, ";") {
					mig += ";"
				}
				res.Modified++
				res.TableDiffs = append(res.TableDiffs, TableDiff{
					TableName: "VIEW " + vName,
					Status:    "modified",
					ColumnDiffs: []ColumnDiff{{
						ColumnName: "DEFINITION",
						Status:     "modified",
						Detail:     "View DDL differs",
					}},
					Migration: mig,
				})
				migrationParts = append(migrationParts, mig)
			} else {
				res.Identical++
			}
		}

		if dstDriverType == "mariadb" {
			srcSeqs := make(map[string]bool)
			for _, o := range srcObjs {
				if o.Type == "sequence" {
					srcSeqs[o.Name] = true
				}
			}
			dstSeqs := make(map[string]bool)
			for _, o := range dstObjs {
				if o.Type == "sequence" {
					dstSeqs[o.Name] = true
				}
			}
			seqNames := make([]string, 0, len(srcSeqs)+len(dstSeqs))
			seenSeq := make(map[string]bool)
			for n := range srcSeqs {
				seenSeq[n] = true
				seqNames = append(seqNames, n)
			}
			for n := range dstSeqs {
				if !seenSeq[n] {
					seqNames = append(seqNames, n)
				}
			}
			sort.Strings(seqNames)
			for _, seqName := range seqNames {
				inS := srcSeqs[seqName]
				inD := dstSeqs[seqName]
				qSeq := qualifyDiffTable(dstDriverType, effectiveDstSchema, seqName)
				if !inS && inD {
					mig := fmt.Sprintf("-- Extra sequence in target: DROP SEQUENCE IF EXISTS %s;", qSeq)
					res.ExtraTarget++
					res.TableDiffs = append(res.TableDiffs, TableDiff{
						TableName: "SEQUENCE " + seqName,
						Status:    "extra_in_target",
						Migration: mig,
					})
					migrationParts = append(migrationParts, mig)
					continue
				}
				sDDL, sErr := s.GetObjectDDL(srcConnID, srcDB, srcSchema, "sequence", seqName)
				if inS && !inD {
					mig := strings.TrimSpace(sDDL)
					if sErr != nil || mig == "" {
						mig = fmt.Sprintf("CREATE SEQUENCE IF NOT EXISTS %s;", qSeq)
					} else if !strings.HasSuffix(mig, ";") {
						mig += ";"
					}
					res.MissingTarget++
					res.TableDiffs = append(res.TableDiffs, TableDiff{
						TableName: "SEQUENCE " + seqName,
						Status:    "missing_in_target",
						Migration: mig,
					})
					migrationParts = append(migrationParts, mig)
					continue
				}
				dDDL, dErr := s.GetObjectDDL(dstConnID, dstDB, dstSchema, "sequence", seqName)
				if sErr == nil && dErr == nil && strings.TrimSpace(sDDL) != "" {
					if normalizeMySQLDDL(sDDL) != normalizeMySQLDDL(dDDL) {
						mig := strings.TrimSpace(sDDL)
						if !strings.HasSuffix(mig, ";") {
							mig += ";"
						}
						mig = fmt.Sprintf("DROP SEQUENCE IF EXISTS %s;\n%s", qSeq, mig)
						res.Modified++
						res.TableDiffs = append(res.TableDiffs, TableDiff{
							TableName: "SEQUENCE " + seqName,
							Status:    "modified",
							ColumnDiffs: []ColumnDiff{{
								ColumnName: "DEFINITION",
								Status:     "modified",
								Detail:     "Sequence DDL differs",
							}},
							Migration: mig,
						})
						migrationParts = append(migrationParts, mig)
					} else {
						res.Identical++
					}
				}
			}
		}
	}

	res.MigrationSQL = strings.Join(migrationParts, "\n\n")
	return res, nil
}

var (
	mysqlDefinerRe         = regexp.MustCompile(`(?i)\s+DEFINER\s*=\s*` + "`[^`]+`@`[^`]+`" + `\s*`)
	mysqlAutoIncrRe        = regexp.MustCompile(`(?i)\s+AUTO_INCREMENT=\d+`)
	mysqlCreateOrReplaceRe = regexp.MustCompile(`(?i)^\s*CREATE\s+OR\s+REPLACE\b`)
	mysqlLeadingCreateRe   = regexp.MustCompile(`(?i)^\s*CREATE\b`)
)

func normalizeMySQLDDL(ddl string) string {
	out := mysqlDefinerRe.ReplaceAllString(ddl, " ")
	out = mysqlAutoIncrRe.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}

func ensureMySQLCreateOrReplaceView(ddl string) string {
	trimmed := strings.TrimSpace(ddl)
	if mysqlCreateOrReplaceRe.MatchString(trimmed) {
		return trimmed
	}
	return mysqlLeadingCreateRe.ReplaceAllString(trimmed, "CREATE OR REPLACE")
}

func normMySQLIndexType(t string) string {
	u := strings.ToUpper(strings.TrimSpace(t))
	if u == "" || u == "BTREE" {
		return "BTREE"
	}
	return u
}

func mysqlIndexSubPartAt(idx driver.IndexMeta, i int) int {
	if i < len(idx.SubParts) {
		return idx.SubParts[i]
	}
	return 0
}

func mysqlIndexDescAt(idx driver.IndexMeta, i int) bool {
	if i < len(idx.Descending) {
		return idx.Descending[i]
	}
	return false
}

func mysqlIndexInvisible(idx driver.IndexMeta) bool {
	return idx.IsVisible != nil && !*idx.IsVisible
}

func indexesDiffer(driverType string, sIdx, dIdx driver.IndexMeta) bool {
	if strings.Join(sIdx.Columns, ",") != strings.Join(dIdx.Columns, ",") || sIdx.IsUnique != dIdx.IsUnique {
		return true
	}
	drv := strings.ToLower(strings.TrimSpace(driverType))
	if drv == "qdrant" {
		return !strings.EqualFold(sIdx.Type, dIdx.Type)
	}
	if drv == "mysql" || drv == "mariadb" {
		if normMySQLIndexType(sIdx.Type) != normMySQLIndexType(dIdx.Type) {
			return true
		}
		if mysqlIndexInvisible(sIdx) != mysqlIndexInvisible(dIdx) {
			return true
		}
		for i := range sIdx.Columns {
			if mysqlIndexSubPartAt(sIdx, i) != mysqlIndexSubPartAt(dIdx, i) {
				return true
			}
			if mysqlIndexDescAt(sIdx, i) != mysqlIndexDescAt(dIdx, i) {
				return true
			}
		}
	}
	return false
}

func buildMySQLIndexClause(driverType string, idx driver.IndexMeta) (prefix, colsSQL, visibility string) {
	qCols := make([]string, len(idx.Columns))
	for k, col := range idx.Columns {
		trimmed := strings.TrimSpace(col)
		var part string
		if strings.HasPrefix(trimmed, "(") {
			part = trimmed
		} else {
			part = quoteIdentifier(driverType, col)
		}
		if sp := mysqlIndexSubPartAt(idx, k); sp > 0 {
			part = fmt.Sprintf("%s(%d)", part, sp)
		}
		if mysqlIndexDescAt(idx, k) {
			part += " DESC"
		}
		qCols[k] = part
	}

	idxType := strings.ToUpper(strings.TrimSpace(idx.Type))
	switch {
	case idxType == "FULLTEXT":
		prefix = "FULLTEXT INDEX "
	case idxType == "SPATIAL":
		prefix = "SPATIAL INDEX "
	case idx.IsUnique || idxType == "UNIQUE":
		prefix = "UNIQUE INDEX "
	default:
		prefix = "INDEX "
	}

	if mysqlIndexInvisible(idx) {
		if strings.EqualFold(driverType, "mariadb") {
			visibility = " IGNORED"
		} else {
			visibility = " INVISIBLE"
		}
	}

	return prefix, strings.Join(qCols, ", "), visibility
}

func buildMySQLCreateIndexSQL(driverType, qTable string, idx driver.IndexMeta) string {
	prefix, colsSQL, visibility := buildMySQLIndexClause(driverType, idx)
	return fmt.Sprintf("CREATE %s%s ON %s (%s)%s;", prefix, quoteIdentifier(driverType, idx.Name), qTable, colsSQL, visibility)
}

func buildMySQLModifyIndexSQL(driverType, qTable, oldName string, newIdx driver.IndexMeta) string {
	prefix, colsSQL, visibility := buildMySQLIndexClause(driverType, newIdx)
	return fmt.Sprintf("ALTER TABLE %s DROP INDEX %s, ADD %s%s (%s)%s;", qTable, quoteIdentifier(driverType, oldName), prefix, quoteIdentifier(driverType, newIdx.Name), colsSQL, visibility)
}

func buildAddForeignKeyStatement(driverType, qTable, tblName string, fk driver.ForeignKeyMeta) string {
	drv := strings.ToLower(strings.TrimSpace(driverType))
	cols := fk.Columns
	if len(cols) == 0 && fk.ColumnName != "" {
		cols = []string{fk.ColumnName}
	}
	refs := fk.RefColumns
	if len(refs) == 0 && fk.RefColumn != "" {
		refs = []string{fk.RefColumn}
	}
	fkName := fk.ConstraintName
	if fkName == "" {
		fkName = fmt.Sprintf("fk_%s_%s", tblName, strings.Join(cols, "_"))
	}
	qCols := make([]string, len(cols))
	for k, c := range cols {
		qCols[k] = quoteIdentifier(drv, c)
	}
	qRefs := make([]string, len(refs))
	for k, c := range refs {
		qRefs[k] = quoteIdentifier(drv, c)
	}
	refTarget := quoteIdentifier(drv, fk.RefTable)
	if fk.RefSchema != "" && (drv == "oracle" || drv == "postgres" || drv == "mssql" || drv == "sqlserver") {
		refTarget = quoteIdentifier(drv, fk.RefSchema) + "." + refTarget
	}

	fkStmt := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
		qTable, quoteIdentifier(drv, fkName), strings.Join(qCols, ", "), refTarget, strings.Join(qRefs, ", "))

	if drv == "oracle" {
		onDel := strings.ToUpper(strings.TrimSpace(fk.OnDelete))
		if onDel == "CASCADE" || onDel == "SET NULL" {
			fkStmt += " ON DELETE " + onDel
		}
		onUpd := strings.ToUpper(strings.TrimSpace(fk.OnUpdate))
		if onUpd != "" && onUpd != "NO ACTION" && onUpd != "RESTRICT" {
			return fmt.Sprintf("-- Note: ON UPDATE %s is not supported in Oracle\n%s;", fk.OnUpdate, fkStmt)
		}
		return fkStmt + ";"
	}

	if fk.OnDelete != "" && !strings.EqualFold(fk.OnDelete, "NO ACTION") {
		fkStmt += " ON DELETE " + fk.OnDelete
	}
	if fk.OnUpdate != "" && !strings.EqualFold(fk.OnUpdate, "NO ACTION") {
		fkStmt += " ON UPDATE " + fk.OnUpdate
	}
	return fkStmt + ";"
}

func formatColumnDef(driverType string, col driver.ColumnMeta) string {
	drv := strings.ToLower(strings.TrimSpace(driverType))
	if drv == "mysql" || drv == "mariadb" {
		return buildMySQLColumnDefinition(drv, col)
	}
	parts := []string{quoteIdentifier(drv, col.Name), col.DataType}
	var defVal string
	if drv == "postgres" {
		defVal = normalizePGDefault(col)
	} else {
		defVal = strings.TrimSpace(col.DefaultValue)
	}
	if defVal != "" {
		parts = append(parts, "DEFAULT "+defVal)
	}
	if !col.IsNullable {
		parts = append(parts, "NOT NULL")
	} else if drv != "oracle" {
		parts = append(parts, "NULL")
	}
	return strings.Join(parts, " ")
}

func columnsDiffer(driverType string, sc, dc driver.ColumnMeta) bool {
	return columnsDifferWithOpts(driverType, sc, dc, "", "", false)
}

func columnsDifferWithOpts(driverType string, sc, dc driver.ColumnMeta, srcTableCollation, dstTableCollation string, crossEngine bool) bool {
	drv := strings.ToLower(strings.TrimSpace(driverType))
	if !strings.EqualFold(sc.DataType, dc.DataType) || sc.IsNullable != dc.IsNullable {
		return true
	}
	if drv == "postgres" {
		return normalizePGDefault(sc) != normalizePGDefault(dc)
	}
	if drv == "oracle" {
		return strings.TrimSpace(sc.DefaultValue) != strings.TrimSpace(dc.DefaultValue)
	}
	if drv == "mysql" || drv == "mariadb" {
		return buildMySQLColumnDefinitionWithOpts(drv, sc, srcTableCollation, crossEngine) !=
			buildMySQLColumnDefinitionWithOpts(drv, dc, dstTableCollation, crossEngine)
	}
	return false
}

func isMySQLBitLiteral(v string) bool {
	s := strings.TrimSpace(v)
	if len(s) >= 3 && (strings.HasPrefix(s, "b'") || strings.HasPrefix(s, "B'")) && strings.HasSuffix(s, "'") {
		return true
	}
	return strings.HasPrefix(s, "0b") || strings.HasPrefix(s, "0B")
}

func isStandardCrossEngineMySQLCollation(coll string) bool {
	c := strings.ToLower(strings.TrimSpace(coll))
	if c == "" || strings.HasSuffix(c, "_bin") || strings.HasSuffix(c, "_cs") {
		return false
	}
	switch c {
	case "utf8mb4_0900_ai_ci", "utf8mb4_general_ci", "utf8mb4_unicode_ci", "utf8mb4_uca1400_ai_ci":
		return true
	default:
		return false
	}
}

func buildMySQLColumnDefinition(driverType string, c driver.ColumnMeta) string {
	return buildMySQLColumnDefinitionWithOpts(driverType, c, "", false)
}

func buildMySQLColumnDefinitionWithOpts(driverType string, c driver.ColumnMeta, tableCollation string, crossEngine bool) string {
	var parts []string
	parts = append(parts, quoteIdentifier(driverType, c.Name), c.DataType)
	skipCollation := false
	if c.Collation != "" {
		if tableCollation != "" && strings.EqualFold(c.Collation, tableCollation) {
			skipCollation = true
		} else if crossEngine && isStandardCrossEngineMySQLCollation(c.Collation) {
			skipCollation = true
		}
	} else if c.CharacterSet != "" && tableCollation != "" && strings.HasPrefix(strings.ToLower(tableCollation), strings.ToLower(c.CharacterSet)+"_") {
		skipCollation = true
	}
	if !skipCollation {
		if c.CharacterSet != "" {
			parts = append(parts, "CHARACTER SET "+c.CharacterSet)
		}
		if c.Collation != "" {
			parts = append(parts, "COLLATE "+c.Collation)
		}
	}
	if (c.IsGenerated || c.ColumnKind == "VIRTUAL" || c.ColumnKind == "STORED" || c.ColumnKind == "PERSISTENT") && c.GenerationExpression != "" {
		kind := c.ColumnKind
		if kind == "" {
			kind = "VIRTUAL"
		}
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", c.GenerationExpression, kind))
	}
	if !c.IsNullable {
		parts = append(parts, "NOT NULL")
	} else {
		parts = append(parts, "NULL")
	}
	if !c.IsGenerated {
		switch c.DefaultKind {
		case "null":
			parts = append(parts, "DEFAULT NULL")
		case "expression":
			if c.DefaultValue != "" {
				parts = append(parts, "DEFAULT "+c.DefaultValue)
			}
		case "literal":
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.DataType)), "bit") && isMySQLBitLiteral(c.DefaultValue) {
				parts = append(parts, "DEFAULT "+strings.TrimSpace(c.DefaultValue))
			} else {
				parts = append(parts, "DEFAULT "+sqlfmt.MySQLString(c.DefaultValue))
			}
		}
		if c.OnUpdate != "" {
			parts = append(parts, "ON UPDATE "+c.OnUpdate)
		}
		if c.IsAutoIncr {
			parts = append(parts, "AUTO_INCREMENT")
		}
	}
	if c.IsInvisible {
		parts = append(parts, "INVISIBLE")
	}
	if c.Comment != "" {
		parts = append(parts, "COMMENT "+sqlfmt.MySQLString(c.Comment))
	}
	return strings.Join(parts, " ")
}

func buildModifyColumnSQL(driverType, qTable string, sc, dc driver.ColumnMeta) string {
	return buildModifyColumnSQLWithOpts(driverType, qTable, sc, dc, "", false)
}

func buildModifyColumnSQLWithOpts(driverType, qTable string, sc, dc driver.ColumnMeta, srcTableCollation string, crossEngine bool) string {
	drv := strings.ToLower(strings.TrimSpace(driverType))
	qCol := quoteIdentifier(drv, sc.Name)
	nullStr := "NULL"
	if !sc.IsNullable {
		nullStr = "NOT NULL"
	}

	switch drv {
	case "mysql", "mariadb":
		return fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", qTable, buildMySQLColumnDefinitionWithOpts(drv, sc, srcTableCollation, crossEngine))
	case "postgres":
		var parts []string
		if !strings.EqualFold(sc.DataType, dc.DataType) {
			parts = append(parts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s;", qTable, qCol, sc.DataType))
		}
		if sc.IsNullable != dc.IsNullable {
			action := "DROP NOT NULL"
			if !sc.IsNullable {
				action = "SET NOT NULL"
			}
			parts = append(parts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s;", qTable, qCol, action))
		}
		sDef := normalizePGDefault(sc)
		dDef := normalizePGDefault(dc)
		if sDef != dDef {
			if sDef == "" {
				parts = append(parts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT;", qTable, qCol))
			} else {
				parts = append(parts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s;", qTable, qCol, sDef))
			}
		}
		return strings.Join(parts, "\n")
	case "mssql", "sqlserver":
		return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s %s;", qTable, qCol, sc.DataType, nullStr)
	case "oracle":
		defClause := ""
		sDef := strings.TrimSpace(sc.DefaultValue)
		dDef := strings.TrimSpace(dc.DefaultValue)
		if sDef != dDef {
			if sDef == "" {
				defClause = " DEFAULT NULL"
			} else {
				defClause = " DEFAULT " + sDef
			}
		}
		nullClause := ""
		if sc.IsNullable != dc.IsNullable {
			nullClause = " " + nullStr
		}
		return fmt.Sprintf("ALTER TABLE %s MODIFY (%s %s%s%s);", qTable, qCol, sc.DataType, defClause, nullClause)
	case "clickhouse":
		return fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s %s;", qTable, qCol, sc.DataType)
	default:
		return fmt.Sprintf("-- Column %s differs: target=%s (nullable=%v), source=%s (nullable=%v)", sc.Name, dc.DataType, dc.IsNullable, sc.DataType, sc.IsNullable)
	}
}

func buildQdrantCollectionMigration(collName, ddlJSON string) string {
	var parsed struct {
		Result struct {
			Config struct {
				Params             map[string]any `json:"params"`
				HnswConfig         map[string]any `json:"hnsw_config"`
				OptimizerConfig    map[string]any `json:"optimizer_config"`
				QuantizationConfig map[string]any `json:"quantization_config"`
			} `json:"config"`
			PayloadSchema map[string]struct {
				DataType string         `json:"data_type"`
				Params   map[string]any `json:"params,omitempty"`
			} `json:"payload_schema"`
			WalConfig        map[string]any `json:"wal_config,omitempty"`
			StrictModeConfig map[string]any `json:"strict_mode_config,omitempty"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(ddlJSON), &parsed); err != nil {
		return fmt.Sprintf("-- Could not parse Qdrant collection config for %s:\n-- %s", collName, strings.TrimSpace(ddlJSON))
	}

	createBody := make(map[string]any)
	params := parsed.Result.Config.Params
	for _, key := range []string{"vectors", "sparse_vectors", "shard_number", "sharding_method", "replication_factor", "write_consistency_factor", "on_disk_payload"} {
		if v, ok := params[key]; ok && v != nil {
			createBody[key] = v
		}
	}
	if len(parsed.Result.Config.HnswConfig) > 0 {
		createBody["hnsw_config"] = parsed.Result.Config.HnswConfig
	}
	if len(parsed.Result.Config.OptimizerConfig) > 0 {
		createBody["optimizers_config"] = parsed.Result.Config.OptimizerConfig
	}
	if len(parsed.Result.Config.QuantizationConfig) > 0 {
		createBody["quantization_config"] = parsed.Result.Config.QuantizationConfig
	}
	if len(parsed.Result.WalConfig) > 0 {
		createBody["wal_config"] = parsed.Result.WalConfig
	}
	if len(parsed.Result.StrictModeConfig) > 0 {
		createBody["strict_mode_config"] = parsed.Result.StrictModeConfig
	}

	b, _ := json.MarshalIndent(createBody, "", "  ")
	stmts := []string{
		fmt.Sprintf("PUT /collections/%s\n%s", url.PathEscape(collName), string(b)),
	}

	if len(parsed.Result.PayloadSchema) > 0 {
		fields := make([]string, 0, len(parsed.Result.PayloadSchema))
		for k := range parsed.Result.PayloadSchema {
			fields = append(fields, k)
		}
		sort.Strings(fields)
		for _, f := range fields {
			ps := parsed.Result.PayloadSchema[f]
			var fieldSchema any = ps.DataType
			if len(ps.Params) > 0 {
				fieldSchema = ps.Params
			} else if ps.DataType == "" {
				fieldSchema = "keyword"
			}
			idxBody, _ := json.Marshal(map[string]any{"field_name": f, "field_schema": fieldSchema})
			stmts = append(stmts, fmt.Sprintf("PUT /collections/%s/index?wait=true\n%s", url.PathEscape(collName), string(idxBody)))
		}
	}
	return strings.Join(stmts, "\n\n")
}

func buildElasticsearchIndexMigration(indexName, ddlJSON string) string {
	trimmed := strings.TrimSpace(ddlJSON)
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err == nil {
		if idxObj, ok := raw[indexName].(map[string]any); ok {
			createBody := make(map[string]any)
			if mappings, hasM := idxObj["mappings"]; hasM {
				createBody["mappings"] = mappings
			}
			if settings, hasS := idxObj["settings"]; hasS {
				createBody["settings"] = settings
			}
			if len(createBody) > 0 {
				if b, mErr := json.MarshalIndent(createBody, "", "  "); mErr == nil {
					trimmed = string(b)
				}
			}
		}
	}
	return fmt.Sprintf("PUT /%s\n%s", url.PathEscape(indexName), trimmed)
}

func buildElasticsearchIndexMigrationFromColumns(indexName string, cols []driver.ColumnMeta) string {
	props := make(map[string]any)
	for _, sc := range cols {
		if sc.Name == "_id" || sc.Name == "_score" {
			continue
		}
		setNestedESProperty(props, sc.Name, buildESFieldMappingFromColumn(sc))
	}
	bodyBytes, _ := json.MarshalIndent(map[string]any{
		"mappings": map[string]any{
			"properties": props,
		},
	}, "", "  ")
	return fmt.Sprintf("PUT /%s\n%s", url.PathEscape(indexName), string(bodyBytes))
}

func setNestedESProperty(root map[string]any, fieldPath string, mapping map[string]any) {
	parts := strings.Split(fieldPath, ".")
	curr := root
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		existing, ok := curr[part].(map[string]any)
		if !ok {
			existing = map[string]any{"properties": map[string]any{}}
			curr[part] = existing
		}
		subProps, ok := existing["properties"].(map[string]any)
		if !ok {
			subProps = make(map[string]any)
			existing["properties"] = subProps
		}
		curr = subProps
	}
	curr[parts[len(parts)-1]] = mapping
}

func buildESFieldMappingFromColumn(sc driver.ColumnMeta) map[string]any {
	dt := strings.TrimSpace(sc.DataType)
	lowerDT := strings.ToLower(dt)
	hasKeyword := strings.Contains(sc.Comment, ".keyword") || strings.Contains(lowerDT, "+keyword")

	if strings.HasPrefix(lowerDT, "text") {
		if hasKeyword {
			return map[string]any{
				"type": "text",
				"fields": map[string]any{
					"keyword": map[string]any{"type": "keyword", "ignore_above": 256},
				},
			}
		}
		return map[string]any{"type": "text"}
	}
	if strings.HasPrefix(lowerDT, "dense_vector(") {
		inner := strings.TrimSuffix(strings.TrimPrefix(dt, "dense_vector("), ")")
		parts := strings.Split(inner, ",")
		m := map[string]any{"type": "dense_vector"}
		if len(parts) >= 1 {
			var dims int
			if _, err := fmt.Sscanf(strings.TrimSpace(parts[0]), "%d", &dims); err == nil && dims > 0 {
				m["dims"] = dims
			}
		}
		if len(parts) >= 2 {
			sim := strings.TrimSpace(parts[1])
			if sim != "" {
				m["similarity"] = sim
			}
		}
		return m
	}
	if strings.HasPrefix(lowerDT, "knn_vector(") {
		inner := strings.TrimSuffix(strings.TrimPrefix(dt, "knn_vector("), ")")
		parts := strings.Split(inner, ",")
		m := map[string]any{"type": "knn_vector"}
		if len(parts) >= 1 {
			var dims int
			if _, err := fmt.Sscanf(strings.TrimSpace(parts[0]), "%d", &dims); err == nil && dims > 0 {
				m["dimension"] = dims
			}
		}
		return m
	}
	if lowerDT == "" || lowerDT == "json" || lowerDT == "jsonb" {
		return map[string]any{"type": "object"}
	}
	// Map common SQL data types to valid Elasticsearch field types when migrating from SQL sources.
	baseType := lowerDT
	if idx := strings.Index(baseType, "("); idx > 0 {
		baseType = strings.TrimSpace(baseType[:idx])
	}
	switch baseType {
	case "varchar", "character varying", "char", "character", "nvarchar", "nchar", "varchar2", "nvarchar2", "clob", "nclob", "tinytext", "mediumtext", "longtext", "string":
		if hasKeyword {
			return map[string]any{
				"type": "text",
				"fields": map[string]any{
					"keyword": map[string]any{"type": "keyword", "ignore_above": 256},
				},
			}
		}
		return map[string]any{"type": "text"}
	case "int", "int4", "integer", "mediumint":
		return map[string]any{"type": "integer"}
	case "bigint", "int8":
		return map[string]any{"type": "long"}
	case "smallint", "int2":
		return map[string]any{"type": "short"}
	case "tinyint":
		return map[string]any{"type": "byte"}
	case "bool", "boolean":
		return map[string]any{"type": "boolean"}
	case "float", "real", "float4", "binary_float":
		return map[string]any{"type": "float"}
	case "double", "double precision", "float8", "numeric", "decimal", "number", "binary_double":
		return map[string]any{"type": "double"}
	case "date", "datetime", "datetime2", "timestamp", "timestamptz", "timestamp with time zone", "timestamp without time zone":
		return map[string]any{"type": "date"}
	case "uuid":
		return map[string]any{"type": "keyword"}
	}
	return map[string]any{"type": dt}
}

func buildESFieldMappingFromDataType(dataType string) map[string]any {
	return buildESFieldMappingFromColumn(driver.ColumnMeta{DataType: dataType})
}

func buildMongoIndexKeysJSON(cols []string) string {
	if len(cols) == 0 {
		return "{}"
	}
	parts := make([]string, 0, len(cols))
	for _, c := range cols {
		field := c
		dir := "1"
		if idx := strings.LastIndex(c, ":"); idx > 0 {
			field = c[:idx]
			rawDir := strings.TrimSpace(c[idx+1:])
			if rawDir == "-1" || rawDir == "1" {
				dir = rawDir
			} else if rawDir != "" {
				dir = fmt.Sprintf("%q", rawDir)
			}
		}
		parts = append(parts, fmt.Sprintf("%q: %s", field, dir))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}
