package services

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"dhub/internal/app"
	"dhub/internal/driver"
	"dhub/internal/driver/postgres"
	"dhub/internal/manager"
	"dhub/internal/store"

	"github.com/wailsapp/wails/v3/pkg/application"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type ExportRequest struct {
	ConnectionID  string `json:"connectionId"`
	Database      string `json:"database"`
	Schema        string `json:"schema"`
	Table         string `json:"table"`
	SQL           string `json:"sql"`
	Format        string `json:"format"` // "csv" | "json" | "sql_insert"
	FilePath      string `json:"filePath"`
	Delimiter     string `json:"delimiter"`      // e.g. ",", ";", "\t"
	IncludeHeader bool   `json:"includeHeader"`
	UseNativeCopy bool   `json:"useNativeCopy,omitempty"`
}

type ExportResult struct {
	RowsExported int64  `json:"rowsExported"`
	FileSize     int64  `json:"fileSize"`
	ElapsedMs    int64  `json:"elapsedMs"`
	FilePath     string `json:"filePath"`
}

type ColumnMapping struct {
	FileColumn  string `json:"fileColumn"`
	TableColumn string `json:"tableColumn"`
}

type ImportRequest struct {
	ConnectionID          string          `json:"connectionId"`
	Database              string          `json:"database"`
	Schema                string          `json:"schema"`
	Table                 string          `json:"table"`
	FilePath              string          `json:"filePath"`
	Format                string          `json:"format"` // "csv" | "json"
	Delimiter             string          `json:"delimiter"`
	HasHeader             bool            `json:"hasHeader"`
	Mappings              []ColumnMapping `json:"mappings"`
	UseNativeCopy         bool            `json:"useNativeCopy,omitempty"`
	OnConflict            string          `json:"onConflict,omitempty"` // "" | "do_nothing"
	OverridingSystemValue bool            `json:"overridingSystemValue,omitempty"`
}

type ImportResult struct {
	RowsImported int64 `json:"rowsImported"`
	ElapsedMs    int64 `json:"elapsedMs"`
}

type FilePreview struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

type ExportService struct {
	store      *store.LocalStore
	sessions   *manager.SessionManager
	appGetter  func() *application.App
	mu         sync.Mutex
	runningOps map[string]context.CancelFunc
}

func NewExportService(s *store.LocalStore, sm *manager.SessionManager, appGetter func() *application.App) *ExportService {
	return &ExportService{
		store:      s,
		sessions:   sm,
		appGetter:  appGetter,
		runningOps: make(map[string]context.CancelFunc),
	}
}

func (e *ExportService) registerOp(opID string, cancel context.CancelFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runningOps == nil {
		e.runningOps = make(map[string]context.CancelFunc)
	}
	e.runningOps[opID] = cancel
}

func (e *ExportService) unregisterOp(opID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.runningOps, opID)
}

// CancelExportImport cancels an active export or import operation by ID (or all active ops if empty).
func (e *ExportService) CancelExportImport(operationID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if operationID != "" {
		if cancel, ok := e.runningOps[operationID]; ok && cancel != nil {
			cancel()
			return true
		}
		return false
	}
	cancelled := false
	for _, cancel := range e.runningOps {
		if cancel != nil {
			cancel()
			cancelled = true
		}
	}
	return cancelled
}

func (e *ExportService) emitProgress(opID, kind, status string, rowsDone int64, msg string) {
	if e.appGetter == nil {
		return
	}
	if a := e.appGetter(); a != nil {
		a.Event.Emit("export:progress", app.ExportProgressEvent{
			OperationID: opID,
			Kind:        kind,
			Status:      status,
			RowsDone:    rowsDone,
			Message:     msg,
		})
	}
}

// PreviewImportFile parses the first rows of a CSV, JSON, or JSONL file for column mapping preview.
func (e *ExportService) PreviewImportFile(filePath, delimiter string, hasHeader bool) (*FilePreview, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer f.Close()

	lowerPath := strings.ToLower(filePath)
	if strings.HasSuffix(lowerPath, ".jsonl") || strings.HasSuffix(lowerPath, ".ndjson") {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
		var rawList []map[string]any
		pendingBulkID := ""
		hasPendingBulkID := false
		for scanner.Scan() && len(rawList) < 100 {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var item map[string]any
			dec := json.NewDecoder(strings.NewReader(line))
			dec.UseNumber()
			if err := dec.Decode(&item); err != nil {
				return nil, fmt.Errorf("invalid JSONL line: %w", err)
			}
			if actionID, isAction := extractESBulkActionID(item); isAction {
				pendingBulkID = actionID
				hasPendingBulkID = true
				continue
			}
			flat := flattenQdrantPointRecord(item)
			if hasPendingBulkID {
				if pendingBulkID != "" && flat["_id"] == nil {
					flat["_id"] = pendingBulkID
				}
				pendingBulkID = ""
				hasPendingBulkID = false
			}
			rawList = append(rawList, flat)
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("failed to read JSONL file: %w", err)
		}
		if len(rawList) == 0 {
			return nil, fmt.Errorf("JSONL file contains no valid JSON objects")
		}
		return buildJSONFilePreview(rawList), nil
	}

	if strings.HasSuffix(lowerPath, ".json") {
		dec := json.NewDecoder(f)
		dec.UseNumber()
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("failed to read JSON file: %w", err)
		}
		var rawList []map[string]any
		if delim, ok := tok.(json.Delim); ok && delim == '[' {
			for dec.More() && len(rawList) < 100 {
				var item map[string]any
				if err := dec.Decode(&item); err != nil {
					return nil, fmt.Errorf("invalid JSON array element: %w", err)
				}
				rawList = append(rawList, flattenQdrantPointRecord(item))
			}
		} else {
			if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
				var wrapper map[string]any
				wDec := json.NewDecoder(io.LimitReader(f, 32*1024*1024))
				wDec.UseNumber()
				if err2 := wDec.Decode(&wrapper); err2 == nil {
					for _, item := range extractWrappedJSONObjects(wrapper, 100) {
						rawList = append(rawList, flattenQdrantPointRecord(item))
					}
				}
			}
		}

		if len(rawList) == 0 {
			return nil, fmt.Errorf("JSON file must contain an array of objects or an object containing an array")
		}

		return buildJSONFilePreview(rawList), nil
	}

	delimRune := ','
	if delimiter == ";" {
		delimRune = ';'
	} else if delimiter == "\t" {
		delimRune = '\t'
	}

	reader := csv.NewReader(f)
	reader.Comma = delimRune
	reader.LazyQuotes = true
	reader.FieldsPerRecord = -1

	var columns []string
	var previewRows [][]string

	count := 0
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("error reading CSV file: %w", err)
		}

		if count == 0 && hasHeader {
			columns = make([]string, len(record))
			for i, h := range record {
				columns[i] = strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
			}
		} else {
			if len(columns) == 0 {
				for i := range record {
					columns = append(columns, fmt.Sprintf("Column_%d", i+1))
				}
			}
			previewRows = append(previewRows, record)
			if len(previewRows) >= 10 {
				break
			}
		}
		count++
	}

	return &FilePreview{
		Columns: columns,
		Rows:    previewRows,
	}, nil
}

// quoteIdentifier safely quotes table/schema/column identifiers based on database driver.
func quoteIdentifier(driverType, name string) string {
	if name == "" {
		return ""
	}
	switch strings.ToLower(driverType) {
	case "mysql", "mariadb", "clickhouse":
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	case "postgres", "sqlite", "oracle":
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	case "mssql", "sqlserver":
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	case "redis":
		if strings.ContainsAny(name, " \t\r\n;\"") {
			return `"` + strings.ReplaceAll(name, `"`, `\"`) + `"`
		}
		return name
	case "mongodb", "mongo", "qdrant", "elasticsearch", "es":
		return name
	default:
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
}

// ExportToFile streams query or table rows directly into a file on disk.
func (e *ExportService) ExportToFile(req ExportRequest) (*ExportResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	opID := fmt.Sprintf("export-%d", start.UnixNano())
	e.registerOp(opID, cancel)
	defer e.unregisterOp(opID)

	cfg, cfgErr := e.store.GetConnection(context.Background(), req.ConnectionID)
	if cfgErr != nil {
		errMsg := fmt.Sprintf("export blocked: failed to verify connection permissions: %v", cfgErr)
		e.emitProgress(opID, "export", "error", 0, errMsg)
		return nil, fmt.Errorf("%s", errMsg)
	}

	var driverType string
	if cfg != nil {
		driverType = cfg.Driver
	}

	driverLower := strings.ToLower(strings.TrimSpace(driverType))
	reqFormat := strings.ToLower(strings.TrimSpace(req.Format))
	if (reqFormat == "sql_insert" || reqFormat == "sql") &&
		(driverLower == "mongodb" || driverLower == "mongo" || driverLower == "redis" || driverLower == "qdrant" || driverLower == "elasticsearch" || driverLower == "es") {
		errMsg := fmt.Sprintf("SQL INSERT export is not supported for %s; use JSON, JSONL, or CSV", driverType)
		e.emitProgress(opID, "export", "error", 0, errMsg)
		return nil, fmt.Errorf("%s", errMsg)
	}
	if cfg != nil && cfg.IsReadOnly && strings.TrimSpace(req.SQL) != "" {
		if unsafeStmt, isSafe := driver.ValidateReadOnlyScript(req.SQL, driverLower); !isSafe {
			errMsg := fmt.Sprintf("export blocked: connection %q is configured as read-only (statement: %s)", cfg.Name, driver.TruncateSQL(unsafeStmt, 60))
			e.emitProgress(opID, "export", "error", 0, errMsg)
			return nil, fmt.Errorf("%s", errMsg)
		}
	}

	drv, err := e.sessions.GetOrConnect(ctx, req.ConnectionID)
	if err != nil {
		e.emitProgress(opID, "export", "error", 0, err.Error())
		return nil, err
	}

	// Prepare query SQL
	querySQL := req.SQL
	if strings.TrimSpace(querySQL) == "" {
		if req.Table == "" {
			return nil, fmt.Errorf("either table name or SQL query must be provided for export")
		}
		quotedTable := quoteIdentifier(driverType, req.Table)
		isMultiSchema := driverLower == "postgres" || driverLower == "mssql" || driverLower == "sqlserver" || driverLower == "oracle"
		if req.Schema != "" && req.Schema != "main" && (isMultiSchema || req.Schema != req.Database) {
			quotedSchema := quoteIdentifier(driverType, req.Schema)
			querySQL = fmt.Sprintf("SELECT * FROM %s.%s", quotedSchema, quotedTable)
		} else {
			querySQL = fmt.Sprintf("SELECT * FROM %s", quotedTable)
		}
	}

	// Stream dataset in chunks to avoid loading up to 1M rows into RAM at once.
	isSchemalessExport := driverLower == "qdrant" || driverLower == "elasticsearch" || driverLower == "es" || driverLower == "mongodb" || driverLower == "mongo"
	chunkSize := 5000
	if driverLower == "qdrant" {
		chunkSize = 500
	} else if driverLower == "elasticsearch" || driverLower == "es" || driverLower == "mongodb" || driverLower == "mongo" {
		chunkSize = 1000
	}
	const maxExportRows = 1000000

	f, err := os.Create(req.FilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to create export file: %w", err)
	}
	defer f.Close()

	bw := bufio.NewWriterSize(f, 32*1024)
	format := strings.ToLower(req.Format)

	// Fast native PostgreSQL COPY TO STDOUT path for CSV exports
	if driverLower == "postgres" && format == "csv" && req.UseNativeCopy {
		if pgDrv, ok := drv.(*postgres.PostgresDriver); ok {
			delimChar := ","
			if req.Delimiter == ";" {
				delimChar = ";"
			} else if req.Delimiter == "\t" {
				delimChar = "\t"
			}
			headerOpt := "HEADER false"
			if req.IncludeHeader {
				headerOpt = "HEADER true"
			}
			cleanQ := strings.TrimSuffix(strings.TrimSpace(querySQL), ";")
			copySQL := fmt.Sprintf("COPY (%s) TO STDOUT WITH (FORMAT csv, %s, DELIMITER '%s')", cleanQ, headerOpt, strings.ReplaceAll(delimChar, "'", "''"))
			e.emitProgress(opID, "export", "running", 0, "Streaming via PostgreSQL COPY TO STDOUT...")
			copied, cErr := pgDrv.CopyToWriter(ctx, req.Database, copySQL, bw)
			if cErr != nil {
				e.emitProgress(opID, "export", "error", copied, cErr.Error())
				return nil, fmt.Errorf("PostgreSQL COPY export failed: %w", cErr)
			}
			if fErr := bw.Flush(); fErr != nil {
				return nil, fErr
			}
			fi, _ := f.Stat()
			var fSize int64
			if fi != nil {
				fSize = fi.Size()
			}
			e.emitProgress(opID, "export", "done", copied, fmt.Sprintf("Exported %d rows via COPY", copied))
			return &ExportResult{
				RowsExported: copied,
				FileSize:     fSize,
				ElapsedMs:    time.Since(start).Milliseconds(),
				FilePath:     req.FilePath,
			}, nil
		}
	}

	var csvWriter *csv.Writer
	var xlsxWriter *xlsxStreamWriter
	switch format {
	case "xlsx":
		xlsxWriter, err = newXLSXStreamWriter(f)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize xlsx writer: %w", err)
		}
	case "json", "ejson", "jsonl", "ndjson", "es_bulk", "bulk_ndjson", "sql_insert", "sql", "markdown", "md":
	default:
		delimRune := ','
		if req.Delimiter == ";" {
			delimRune = ';'
		} else if req.Delimiter == "\t" {
			delimRune = '\t'
		}
		csvWriter = csv.NewWriter(bw)
		csvWriter.Comma = delimRune
	}

	var exportedRows int64
	var colNames []string
	var sqlTargetTable string
	var sqlColsJoined string
	var jsonObj map[string]any
	headerWritten := false
	explicitLimit := hasTopLevelSQLKeyword(querySQL, "LIMIT")

	type streamChunk struct {
		res *driver.QueryResult
		err error
	}
	var chunkCh chan streamChunk
	if streamer, ok := drv.(driver.RowStreamer); ok {
		chunkCh = make(chan streamChunk, 2)
		streamCtx, streamCancel := context.WithCancel(ctx)
		defer streamCancel()
		go func() {
			defer close(chunkCh)
			var streamCols []driver.ColumnMeta
			batch := make([][]any, 0, chunkSize)
			var total int64
			qReq := driver.QueryRequest{
				ExecutionID:  "export-" + fmt.Sprintf("%d", time.Now().UnixNano()),
				ConnectionID: req.ConnectionID,
				Database:     req.Database,
				Schema:       req.Schema,
				SQL:          querySQL,
			}
			err := streamer.StreamQuery(streamCtx, qReq, func(cols []driver.ColumnMeta, row []any) error {
				if total >= int64(maxExportRows) {
					return context.Canceled
				}
				if streamCols == nil {
					streamCols = cols
				}
				batch = append(batch, row)
				total++
				if len(batch) >= chunkSize {
					out := make([][]any, len(batch))
					copy(out, batch)
					batch = batch[:0]
					select {
					case chunkCh <- streamChunk{res: &driver.QueryResult{Columns: streamCols, Rows: out, HasMore: true}}:
					case <-streamCtx.Done():
						return streamCtx.Err()
					}
				}
				return nil
			})
			if err != nil && !(err == context.Canceled && total >= int64(maxExportRows)) {
				select {
				case chunkCh <- streamChunk{err: err}:
				case <-streamCtx.Done():
				}
				return
			}
			if len(batch) > 0 || streamCols != nil {
				select {
				case chunkCh <- streamChunk{res: &driver.QueryResult{Columns: streamCols, Rows: batch}}:
				case <-streamCtx.Done():
				}
			}
		}()
	}

	offset := 0
	for exportedRows < maxExportRows {
		remaining := maxExportRows - int(exportedRows)
		limit := chunkSize
		if remaining < limit {
			limit = remaining
		}

		var res *driver.QueryResult
		var err error
		if chunkCh != nil {
			sc, ok := <-chunkCh
			if !ok {
				break
			}
			res, err = sc.res, sc.err
		} else {
			qReq := driver.QueryRequest{
				ExecutionID:  "export-" + fmt.Sprintf("%d", time.Now().UnixNano()),
				ConnectionID: req.ConnectionID,
				Database:     req.Database,
				Schema:       req.Schema,
				SQL:          querySQL,
				Limit:        limit,
				Offset:       offset,
			}
			res, err = drv.Execute(ctx, qReq)
		}
		if err != nil {
			if ctx.Err() == context.Canceled {
				e.emitProgress(opID, "export", "cancelled", exportedRows, "Export cancelled")
			} else {
				e.emitProgress(opID, "export", "error", exportedRows, err.Error())
			}
			return nil, fmt.Errorf("query execution failed: %w", err)
		}

		if !headerWritten {
			headerWritten = true
			colNames = make([]string, len(res.Columns))
			for i, col := range res.Columns {
				colNames[i] = col.Name
			}
			if isSchemalessExport && req.Table != "" {
				if ts, tsErr := drv.GetTableStructure(ctx, req.Database, req.Schema, req.Table); tsErr == nil && ts != nil && len(ts.Columns) > 0 {
					seen := make(map[string]bool, len(colNames))
					for _, cn := range colNames {
						seen[cn] = true
					}
					for _, tc := range ts.Columns {
						if !seen[tc.Name] {
							seen[tc.Name] = true
							colNames = append(colNames, tc.Name)
						}
					}
				}
			}
			switch format {
			case "json", "ejson":
				jsonObj = make(map[string]any, len(colNames))
				if _, err := bw.WriteString("[\n"); err != nil {
					return nil, fmt.Errorf("failed to write JSON export: %w", err)
				}
			case "jsonl", "ndjson", "es_bulk", "bulk_ndjson":
				jsonObj = make(map[string]any, len(colNames))
			case "sql_insert", "sql":
				sqlTargetTable = req.Table
				if sqlTargetTable == "" {
					sqlTargetTable = "exported_table"
				} else {
					sqlTargetTable = quoteIdentifier(driverType, sqlTargetTable)
					isMultiSchema := driverLower == "postgres" || driverLower == "mssql" || driverLower == "sqlserver" || driverLower == "oracle"
					if isMultiSchema && req.Schema != "" && req.Schema != "main" {
						sqlTargetTable = quoteIdentifier(driverType, req.Schema) + "." + sqlTargetTable
					}
				}
				quotedCols := make([]string, len(colNames))
				for i, colName := range colNames {
					quotedCols[i] = quoteIdentifier(driverType, colName)
				}
				sqlColsJoined = strings.Join(quotedCols, ", ")
			case "markdown", "md":
				if len(colNames) > 0 {
					headers := make([]string, len(colNames))
					seps := make([]string, len(colNames))
					for i, colName := range colNames {
						headers[i] = strings.ReplaceAll(colName, "|", "\\|")
						seps[i] = "---"
					}
					if _, err := bw.WriteString("| " + strings.Join(headers, " | ") + " |\n| " + strings.Join(seps, " | ") + " |\n"); err != nil {
						return nil, err
					}
				}
			case "xlsx":
				if req.IncludeHeader && len(colNames) > 0 {
					headers := make([]any, len(colNames))
					for i, colName := range colNames {
						headers[i] = colName
					}
					if err := xlsxWriter.writeRow(headers); err != nil {
						return nil, err
					}
				}
			default:
				if req.IncludeHeader && len(colNames) > 0 {
					if err := csvWriter.Write(colNames); err != nil {
						return nil, err
					}
				}
			}
		}

		rowCount := len(res.Rows)
		if rowCount == 0 {
			res = nil
			break
		}

		// Re-sync column names per chunk so schemaless engines (e.g. Qdrant) with varying payload keys never misalign.
		chunkColNames := make([]string, len(res.Columns))
		chunkColTypes := make([]string, len(res.Columns))
		chunkColIdx := make(map[string]int, len(res.Columns))
		for i, col := range res.Columns {
			chunkColNames[i] = col.Name
			chunkColTypes[i] = strings.ToLower(col.DataType)
			chunkColIdx[col.Name] = i
		}
		alignRow := func(row []any) []any {
			if !isSchemalessExport {
				return row
			}
			aligned := make([]any, len(colNames))
			for i, name := range colNames {
				if idx, ok := chunkColIdx[name]; ok && idx < len(row) {
					aligned[i] = row[idx]
				}
			}
			return aligned
		}

		switch format {
		case "es_bulk", "bulk_ndjson":
			for _, row := range res.Rows {
				clear(jsonObj)
				var docID any
				for i, val := range row {
					if i >= len(chunkColNames) {
						continue
					}
					col := chunkColNames[i]
					if col == "_score" {
						continue
					}
					if col == "_id" {
						docID = val
						continue
					}
					jsonObj[col] = parseJSONIfPossible(val)
				}
				meta := map[string]any{}
				if req.Table != "" {
					meta["_index"] = req.Table
				}
				if docID != nil && fmt.Sprintf("%v", docID) != "" {
					meta["_id"] = docID
				}
				actionLine, err := json.Marshal(map[string]any{"index": meta})
				if err != nil {
					return nil, fmt.Errorf("failed to encode ES bulk action: %w", err)
				}
				docLine, err := json.Marshal(jsonObj)
				if err != nil {
					return nil, fmt.Errorf("failed to encode ES bulk document: %w", err)
				}
				if _, err := bw.Write(actionLine); err != nil {
					return nil, err
				}
				if err := bw.WriteByte('\n'); err != nil {
					return nil, err
				}
				if _, err := bw.Write(docLine); err != nil {
					return nil, err
				}
				if err := bw.WriteByte('\n'); err != nil {
					return nil, err
				}
				exportedRows++
			}

		case "jsonl", "ndjson":
			for _, row := range res.Rows {
				var outRecord map[string]any
				if driverType == "qdrant" {
					pt := map[string]any{"payload": map[string]any{}}
					payload := pt["payload"].(map[string]any)
					var singleVec any
					var namedVecs map[string]any
					for i, val := range row {
						if i >= len(chunkColNames) {
							continue
						}
						col := chunkColNames[i]
						if col == "score" {
							continue
						} else if col == "id" {
							pt["id"] = val
						} else if col == "vector" {
							if val != nil {
								singleVec = parseJSONIfPossible(val)
							}
						} else if strings.HasPrefix(col, "vector.") {
							if val != nil {
								if namedVecs == nil {
									namedVecs = make(map[string]any)
								}
								namedVecs[strings.TrimPrefix(col, "vector.")] = parseJSONIfPossible(val)
							}
						} else if val != nil {
							payload[col] = parseJSONIfPossible(val)
						}
					}
					if namedVecs != nil {
						if singleVec != nil {
							namedVecs[""] = singleVec
						}
						pt["vector"] = namedVecs
					} else if singleVec != nil {
						pt["vector"] = singleVec
					}
					outRecord = pt
				} else if driverLower == "elasticsearch" || driverLower == "es" || driverLower == "mongodb" || driverLower == "mongo" {
					clear(jsonObj)
					for i, val := range row {
						if i < len(chunkColNames) {
							col := chunkColNames[i]
							if (driverLower == "elasticsearch" || driverLower == "es") && col == "_score" {
								continue
							}
							jsonObj[col] = parseJSONIfPossible(val)
						}
					}
					outRecord = jsonObj
				} else {
					clear(jsonObj)
					for i, val := range row {
						if i < len(chunkColNames) {
							if driverLower == "postgres" && (chunkColTypes[i] == "json" || chunkColTypes[i] == "jsonb") {
								jsonObj[chunkColNames[i]] = parseJSONIfPossible(val)
							} else {
								jsonObj[chunkColNames[i]] = val
							}
						}
					}
					outRecord = jsonObj
				}
				raw, err := json.Marshal(outRecord)
				if err != nil {
					return nil, fmt.Errorf("failed to encode JSONL export: %w", err)
				}
				if _, err := bw.Write(raw); err != nil {
					return nil, err
				}
				if err := bw.WriteByte('\n'); err != nil {
					return nil, err
				}
				exportedRows++
			}

		case "json", "ejson":
			isMongoExport := driverLower == "mongodb" || driverLower == "mongo"
			for _, row := range res.Rows {
				var raw []byte
				var err error
				if format == "ejson" {
					var extTarget any
					if isMongoExport {
						bsonDoc := make(bson.M, len(chunkColNames))
						for i, val := range row {
							if i < len(chunkColNames) {
								bsonDoc[chunkColNames[i]] = toMongoExtJSONValue(chunkColNames[i], chunkColTypes[i], val)
							}
						}
						extTarget = bsonDoc
					} else {
						clear(jsonObj)
						for i, val := range row {
							if i < len(chunkColNames) {
								if isSchemalessExport {
									if (driverLower == "elasticsearch" || driverLower == "es") && chunkColNames[i] == "_score" {
										continue
									}
									jsonObj[chunkColNames[i]] = normalizeJSONNumbersForBSON(parseJSONIfPossible(val))
								} else if driverLower == "postgres" && (chunkColTypes[i] == "json" || chunkColTypes[i] == "jsonb") {
									jsonObj[chunkColNames[i]] = normalizeJSONNumbersForBSON(parseJSONIfPossible(val))
								} else {
									jsonObj[chunkColNames[i]] = val
								}
							}
						}
						extTarget = jsonObj
					}
					extBytes, mErr := bson.MarshalExtJSON(extTarget, true, false)
					if mErr != nil {
						return nil, fmt.Errorf("failed to encode Extended JSON export: %w", mErr)
					}
					var indentBuf bytes.Buffer
					if iErr := json.Indent(&indentBuf, extBytes, "  ", "  "); iErr != nil {
						raw = extBytes
					} else {
						raw = indentBuf.Bytes()
					}
				} else {
					clear(jsonObj)
					for i, val := range row {
						if i < len(chunkColNames) {
							if isSchemalessExport {
								if (driverLower == "elasticsearch" || driverLower == "es") && chunkColNames[i] == "_score" {
									continue
								}
								jsonObj[chunkColNames[i]] = parseJSONIfPossible(val)
							} else if driverLower == "postgres" && (chunkColTypes[i] == "json" || chunkColTypes[i] == "jsonb") {
								jsonObj[chunkColNames[i]] = parseJSONIfPossible(val)
							} else {
								jsonObj[chunkColNames[i]] = val
							}
						}
					}
					raw, err = json.MarshalIndent(jsonObj, "  ", "  ")
					if err != nil {
						return nil, fmt.Errorf("failed to encode JSON export: %w", err)
					}
				}
				if exportedRows > 0 {
					if _, err := bw.WriteString(",\n"); err != nil {
						return nil, err
					}
				}
				if _, err := bw.WriteString("  "); err != nil {
					return nil, err
				}
				if _, err := bw.Write(raw); err != nil {
					return nil, err
				}
				exportedRows++
			}

		case "sql_insert", "sql":
			for _, row := range res.Rows {
				aRow := alignRow(row)
				valStrs := make([]string, len(aRow))
				for i, v := range aRow {
					valStrs[i] = formatSQLValue(driverType, v)
				}
				stmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);\n", sqlTargetTable, sqlColsJoined, strings.Join(valStrs, ", "))
				if _, err := bw.WriteString(stmt); err != nil {
					return nil, err
				}
				exportedRows++
			}

		case "markdown", "md":
			for _, row := range res.Rows {
				aRow := alignRow(row)
				cells := make([]string, len(aRow))
				for i, v := range aRow {
					if v == nil {
						cells[i] = "_NULL_"
					} else {
						s := strings.ReplaceAll(fmt.Sprintf("%v", v), "|", "\\|")
						s = strings.ReplaceAll(s, "\r\n", "<br>")
						s = strings.ReplaceAll(s, "\n", "<br>")
						cells[i] = s
					}
				}
				if _, err := bw.WriteString("| " + strings.Join(cells, " | ") + " |\n"); err != nil {
					return nil, err
				}
				exportedRows++
			}

		case "xlsx":
			for _, row := range res.Rows {
				if err := xlsxWriter.writeRow(alignRow(row)); err != nil {
					return nil, err
				}
				exportedRows++
			}

		default:
			for _, row := range res.Rows {
				aRow := alignRow(row)
				strRow := make([]string, len(aRow))
				for i, v := range aRow {
					if v == nil {
						strRow[i] = ""
					} else {
						strRow[i] = fmt.Sprintf("%v", v)
					}
				}
				if err := csvWriter.Write(strRow); err != nil {
					return nil, err
				}
				exportedRows++
			}
		}

		hasMore := (chunkCh != nil || !explicitLimit) && res.HasMore && rowCount >= limit
		res = nil
		e.emitProgress(opID, "export", "running", exportedRows, fmt.Sprintf("Exported %d rows...", exportedRows))
		if !hasMore {
			break
		}
		offset += rowCount
	}

	switch format {
	case "json", "ejson":
		closing := "\n]\n"
		if !headerWritten {
			closing = "[\n]\n"
		}
		if _, err := bw.WriteString(closing); err != nil {
			return nil, err
		}
		if err := bw.Flush(); err != nil {
			return nil, err
		}
	case "jsonl", "ndjson", "es_bulk", "bulk_ndjson", "sql_insert", "sql", "markdown", "md":
		if err := bw.Flush(); err != nil {
			return nil, err
		}
	case "xlsx":
		if err := xlsxWriter.Close(); err != nil {
			return nil, err
		}
	default:
		csvWriter.Flush()
		if err := csvWriter.Error(); err != nil {
			return nil, err
		}
		if err := bw.Flush(); err != nil {
			return nil, err
		}
	}

	// Release large result buffers promptly on low-memory systems.
	if exportedRows > 1000 {
		debug.FreeOSMemory()
	}

	fi, _ := f.Stat()
	var fileSize int64
	if fi != nil {
		fileSize = fi.Size()
	}

	e.emitProgress(opID, "export", "completed", exportedRows, fmt.Sprintf("Exported %d rows", exportedRows))

	return &ExportResult{
		RowsExported: exportedRows,
		FileSize:     fileSize,
		ElapsedMs:    time.Since(start).Milliseconds(),
		FilePath:     req.FilePath,
	}, nil
}

// ImportFileToTable imports CSV rows into a database table using batch inserts.
func (e *ExportService) ImportFileToTable(req ImportRequest) (*ImportResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	opID := fmt.Sprintf("import-%d", start.UnixNano())
	e.registerOp(opID, cancel)
	defer e.unregisterOp(opID)

	cfg, cfgErr := e.store.GetConnection(ctx, req.ConnectionID)
	if cfgErr != nil {
		return nil, fmt.Errorf("import blocked: failed to verify connection permissions: %w", cfgErr)
	}
	if cfg != nil && cfg.IsReadOnly {
		return nil, fmt.Errorf("import blocked: connection %q is configured as read-only", cfg.Name)
	}

	drv, err := e.sessions.GetOrConnect(ctx, req.ConnectionID)
	if err != nil {
		e.emitProgress(opID, "import", "error", 0, err.Error())
		return nil, err
	}

	f, err := os.Open(req.FilePath)
	if err != nil {
		e.emitProgress(opID, "import", "error", 0, err.Error())
		return nil, fmt.Errorf("failed to open import file: %w", err)
	}
	defer f.Close()

	var batch []driver.RowChange
	var totalImported int64
	const batchSize = 250
	pgDrv, isPgDrv := drv.(*postgres.PostgresDriver)
	useNativeCopy := isPgDrv && req.UseNativeCopy && req.OnConflict != "do_nothing"

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if useNativeCopy {
			colSet := make([]string, 0, len(req.Mappings))
			seenCol := make(map[string]bool)
			for _, m := range req.Mappings {
				if m.TableColumn != "" && !seenCol[m.TableColumn] {
					seenCol[m.TableColumn] = true
					colSet = append(colSet, m.TableColumn)
				}
			}
			if len(colSet) > 0 {
				copyRows := make([][]any, 0, len(batch))
				for _, ch := range batch {
					rowVals := make([]any, len(colSet))
					for i, col := range colSet {
						rowVals[i] = ch.Changes[col]
					}
					copyRows = append(copyRows, rowVals)
				}
				affected, cErr := pgDrv.CopyFromRows(ctx, req.Database, req.Schema, req.Table, colSet, copyRows)
				if cErr != nil {
					e.emitProgress(opID, "import", "error", totalImported, cErr.Error())
					return fmt.Errorf("PostgreSQL COPY FROM failed: %w", cErr)
				}
				totalImported += affected
				batch = batch[:0]
				e.emitProgress(opID, "import", "running", totalImported, fmt.Sprintf("Copied %d rows...", totalImported))
				return nil
			}
		}
		if isPgDrv && (req.OnConflict == "do_nothing" || req.OverridingSystemValue) {
			stmts, pErr := drv.GenerateDMLPreview(req.Database, req.Schema, req.Table, batch)
			if pErr != nil {
				e.emitProgress(opID, "import", "error", totalImported, pErr.Error())
				return fmt.Errorf("failed to build PostgreSQL import statements: %w", pErr)
			}
			if len(stmts) > 0 {
				var sb strings.Builder
				for _, st := range stmts {
					clean := strings.TrimSuffix(strings.TrimSpace(st), ";")
					if req.OverridingSystemValue {
						clean = strings.Replace(clean, ") VALUES (", ") OVERRIDING SYSTEM VALUE VALUES (", 1)
					}
					if req.OnConflict == "do_nothing" {
						clean += " ON CONFLICT DO NOTHING"
					}
					sb.WriteString(clean)
					sb.WriteString(";\n")
				}
				execRes, eErr := drv.Execute(ctx, driver.QueryRequest{
					ExecutionID:  fmt.Sprintf("import-pg-%d", time.Now().UnixNano()),
					ConnectionID: req.ConnectionID,
					Database:     req.Database,
					Schema:       req.Schema,
					SQL:          sb.String(),
				})
				if eErr != nil {
					e.emitProgress(opID, "import", "error", totalImported, eErr.Error())
					return fmt.Errorf("failed to apply PostgreSQL import batch: %w", eErr)
				}
				if execRes != nil && execRes.Error != "" {
					e.emitProgress(opID, "import", "error", totalImported, execRes.Error)
					return fmt.Errorf("failed to apply PostgreSQL import batch: %s", execRes.Error)
				}
				if execRes != nil {
					totalImported += execRes.RowsAffected
				}
				batch = batch[:0]
				e.emitProgress(opID, "import", "running", totalImported, fmt.Sprintf("Imported %d rows...", totalImported))
				return nil
			}
		}
		affected, err := drv.ApplyChanges(ctx, req.Database, req.Schema, req.Table, batch)
		if affected > 0 {
			totalImported += affected
		}
		if err != nil {
			e.emitProgress(opID, "import", "error", totalImported, err.Error())
			return fmt.Errorf("failed to apply batch of %d rows: %w", len(batch), err)
		}
		batch = batch[:0]
		e.emitProgress(opID, "import", "running", totalImported, fmt.Sprintf("Imported %d rows...", totalImported))
		return nil
	}

	isQdrantImport := cfg != nil && strings.EqualFold(cfg.Driver, "qdrant")
	isESImport := cfg != nil && (strings.EqualFold(cfg.Driver, "elasticsearch") || strings.EqualFold(cfg.Driver, "es"))
	isMongoImport := cfg != nil && (strings.EqualFold(cfg.Driver, "mongodb") || strings.EqualFold(cfg.Driver, "mongo"))
	normalizeImportedItem := func(rawItem map[string]any) map[string]any {
		if isQdrantImport || isESImport {
			return flattenQdrantPointRecord(rawItem)
		}
		return rawItem
	}
	mapItemToChanges := func(item map[string]any) map[string]any {
		if len(req.Mappings) == 0 && isMongoImport {
			changes := make(map[string]any, len(item))
			for k, v := range item {
				changes[k] = v
			}
			return changes
		}
		changes := make(map[string]any, len(req.Mappings))
		for _, m := range req.Mappings {
			if m.TableColumn == "" {
				continue
			}
			if val, ok := item[m.FileColumn]; ok {
				changes[m.TableColumn] = val
			}
		}
		return changes
	}
	appendImportedObject := func(rawItem map[string]any) error {
		item := normalizeImportedItem(rawItem)
		changes := mapItemToChanges(item)
		if len(changes) > 0 {
			batch = append(batch, driver.RowChange{
				Type:    "insert",
				Changes: changes,
			})
			if len(batch) >= batchSize {
				if err := flushBatch(); err != nil {
					return err
				}
			}
		}
		return nil
	}

	isEJSON := strings.EqualFold(req.Format, "ejson") || strings.HasSuffix(strings.ToLower(req.FilePath), ".ejson")
	isJSONL := strings.EqualFold(req.Format, "jsonl") ||
		strings.EqualFold(req.Format, "ndjson") ||
		strings.HasSuffix(strings.ToLower(req.FilePath), ".jsonl") ||
		strings.HasSuffix(strings.ToLower(req.FilePath), ".ndjson")
	if isJSONL {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
		pendingBulkID := ""
		hasPendingBulkID := false
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var rawItem map[string]any
			if isMongoImport || isEJSON {
				var bsonDoc bson.M
				if err := bson.UnmarshalExtJSON([]byte(line), false, &bsonDoc); err != nil {
					return nil, fmt.Errorf("error decoding Extended JSONL record: %w", err)
				}
				rawItem = map[string]any(bsonDoc)
			} else {
				dec := json.NewDecoder(strings.NewReader(line))
				dec.UseNumber()
				if err := dec.Decode(&rawItem); err != nil {
					return nil, fmt.Errorf("error decoding JSONL record: %w", err)
				}
			}
			if actionID, isAction := extractESBulkActionID(rawItem); isAction {
				pendingBulkID = actionID
				hasPendingBulkID = true
				continue
			}
			item := normalizeImportedItem(rawItem)
			if hasPendingBulkID {
				if pendingBulkID != "" && item["_id"] == nil {
					item["_id"] = pendingBulkID
				}
				pendingBulkID = ""
				hasPendingBulkID = false
			}
			changes := mapItemToChanges(item)
			if len(changes) > 0 {
				batch = append(batch, driver.RowChange{
					Type:    "insert",
					Changes: changes,
				})
				if len(batch) >= batchSize {
					if err := flushBatch(); err != nil {
						return nil, err
					}
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("error reading JSONL file: %w", err)
		}
		if err := flushBatch(); err != nil {
			return nil, err
		}
		e.emitProgress(opID, "import", "completed", totalImported, fmt.Sprintf("Imported %d rows", totalImported))
		return &ImportResult{
			RowsImported: totalImported,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	if isEJSON {
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, fmt.Errorf("failed to read Extended JSON file: %w", err)
		}
		trimmedData := bytes.TrimSpace(data)
		if len(trimmedData) > 0 {
			if trimmedData[0] == '[' {
				var docs []bson.M
				if err := bson.UnmarshalExtJSON(trimmedData, false, &docs); err != nil {
					return nil, fmt.Errorf("error decoding Extended JSON array: %w", err)
				}
				for _, doc := range docs {
					if err := appendImportedObject(map[string]any(doc)); err != nil {
						return nil, err
					}
				}
			} else {
				var singleDoc bson.M
				if err := bson.UnmarshalExtJSON(trimmedData, false, &singleDoc); err == nil {
					if err := appendImportedObject(map[string]any(singleDoc)); err != nil {
						return nil, err
					}
				} else {
					scanner := bufio.NewScanner(bytes.NewReader(trimmedData))
					scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
					for scanner.Scan() {
						line := strings.TrimSpace(scanner.Text())
						if line == "" {
							continue
						}
						var lineDoc bson.M
						if err := bson.UnmarshalExtJSON([]byte(line), false, &lineDoc); err != nil {
							return nil, fmt.Errorf("error decoding Extended JSON record: %w", err)
						}
						if err := appendImportedObject(map[string]any(lineDoc)); err != nil {
							return nil, err
						}
					}
					if err := scanner.Err(); err != nil {
						return nil, fmt.Errorf("error reading Extended JSON file: %w", err)
					}
				}
			}
		}
		if err := flushBatch(); err != nil {
			return nil, err
		}
		e.emitProgress(opID, "import", "completed", totalImported, fmt.Sprintf("Imported %d rows", totalImported))
		return &ImportResult{
			RowsImported: totalImported,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	isJSON := strings.EqualFold(req.Format, "json") || strings.HasSuffix(strings.ToLower(req.FilePath), ".json")
	if isJSON {
		decoder := json.NewDecoder(f)
		decoder.UseNumber()
		tok, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid JSON file: %w", err)
		}

		if delim, ok := tok.(json.Delim); ok && delim == '[' {
			if isMongoImport {
				if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
					return nil, fmt.Errorf("failed to rewind JSON file: %w", seekErr)
				}
				rawBytes, readErr := io.ReadAll(f)
				if readErr != nil {
					return nil, fmt.Errorf("failed to read JSON file: %w", readErr)
				}
				var docs []bson.M
				if extErr := bson.UnmarshalExtJSON(bytes.TrimSpace(rawBytes), false, &docs); extErr != nil {
					return nil, fmt.Errorf("error decoding MongoDB JSON array: %w", extErr)
				}
				for _, doc := range docs {
					if err := appendImportedObject(map[string]any(doc)); err != nil {
						return nil, err
					}
				}
			} else {
				for decoder.More() {
					var item map[string]any
					if err := decoder.Decode(&item); err != nil {
						return nil, fmt.Errorf("error decoding JSON record: %w", err)
					}
					if err := appendImportedObject(item); err != nil {
						return nil, err
					}
				}
			}
		} else {
			if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
				return nil, fmt.Errorf("failed to rewind JSON file: %w", seekErr)
			}
			wDec := json.NewDecoder(f)
			wDec.UseNumber()
			var wrapper map[string]any
			if err := wDec.Decode(&wrapper); err != nil {
				return nil, fmt.Errorf("error decoding wrapped JSON file: %w", err)
			}
			for _, m := range extractWrappedJSONObjects(wrapper, -1) {
				if err := appendImportedObject(m); err != nil {
					return nil, err
				}
			}
		}

		if err := flushBatch(); err != nil {
			return nil, err
		}
		e.emitProgress(opID, "import", "completed", totalImported, fmt.Sprintf("Imported %d rows", totalImported))

		return &ImportResult{
			RowsImported: totalImported,
			ElapsedMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	delimRune := ','
	if req.Delimiter == ";" {
		delimRune = ';'
	} else if req.Delimiter == "\t" {
		delimRune = '\t'
	}

	reader := csv.NewReader(f)
	reader.Comma = delimRune
	reader.LazyQuotes = true
	reader.FieldsPerRecord = -1

	var headerMap map[string]int
	if req.HasHeader {
		header, err := reader.Read()
		if err != nil {
			return nil, fmt.Errorf("failed to read CSV header: %w", err)
		}
		headerMap = make(map[string]int, len(header))
		for i, h := range header {
			headerMap[strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))] = i
		}
	}

	rowIndex := 0
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read error on row %d: %w", rowIndex+1, err)
		}

		changes := make(map[string]any, len(req.Mappings))
		for _, m := range req.Mappings {
			if m.TableColumn == "" {
				continue
			}
			var val string
			if headerMap != nil {
				if colIdx, ok := headerMap[m.FileColumn]; ok && colIdx < len(record) {
					val = record[colIdx]
				}
			} else {
				// Mappings contain Column_1, Column_2 etc.
				var colIdx int
				if _, sErr := fmt.Sscanf(m.FileColumn, "Column_%d", &colIdx); sErr == nil && colIdx >= 1 && colIdx-1 < len(record) {
					val = record[colIdx-1]
				}
			}

			trimmedVal := strings.TrimSpace(val)
			if trimmedVal == "" {
				if isQdrantImport && (m.TableColumn == "id" || m.TableColumn == "vector" || strings.HasPrefix(m.TableColumn, "vector.")) {
					continue
				}
				if (isESImport || isMongoImport) && (m.TableColumn == "_id" || m.TableColumn == "_score") {
					continue
				}
				changes[m.TableColumn] = nil
			} else if isQdrantImport && m.TableColumn != "id" && m.TableColumn != "vector" && !strings.HasPrefix(m.TableColumn, "vector.") {
				changes[m.TableColumn] = parseCSVTypedScalar(trimmedVal)
			} else if (isESImport || isMongoImport) && m.TableColumn != "_id" {
				changes[m.TableColumn] = parseCSVTypedScalar(trimmedVal)
			} else {
				changes[m.TableColumn] = trimmedVal
			}
		}

		if len(changes) > 0 {
			batch = append(batch, driver.RowChange{
				Type:    "insert",
				Changes: changes,
			})
			if len(batch) >= batchSize {
				if err := flushBatch(); err != nil {
					return nil, err
				}
			}
		}
		rowIndex++
	}

	if err := flushBatch(); err != nil {
		return nil, err
	}

	e.emitProgress(opID, "import", "completed", totalImported, fmt.Sprintf("Imported %d rows", totalImported))

	return &ImportResult{
		RowsImported: totalImported,
		ElapsedMs:    time.Since(start).Milliseconds(),
	}, nil
}

func parseJSONIfPossible(val any) any {
	s, ok := val.(string)
	if !ok {
		return val
	}
	trimmed := strings.TrimSpace(s)
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		var parsed any
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		if dec.Decode(&parsed) == nil {
			return parsed
		}
	}
	return val
}

func hasTopLevelSQLKeyword(sql, kw string) bool {
	return strings.Contains(strings.ToUpper(sql), " "+kw+" ") || strings.HasSuffix(strings.ToUpper(strings.TrimSpace(sql)), " "+kw)
}

func parseCSVTypedScalar(s string) any {
	if s == "true" {
		return true
	}
	if s == "false" {
		return false
	}
	if len(s) > 1 && s[0] == '0' && s[1] != '.' {
		return s
	}
	if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
		return iv
	}
	if fv, err := strconv.ParseFloat(s, 64); err == nil {
		return fv
	}
	return s
}

func extractWrappedJSONObjects(wrapper map[string]any, limit int) []map[string]any {
	var out []map[string]any
	appendArr := func(arr []any) bool {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
				if limit > 0 && len(out) >= limit {
					return true
				}
			}
		}
		return false
	}
	for _, val := range wrapper {
		if arr, ok := val.([]any); ok {
			if appendArr(arr) || len(out) > 0 {
				return out
			}
		}
		if sub, ok := val.(map[string]any); ok {
			for _, subVal := range sub {
				if arr, ok := subVal.([]any); ok {
					if appendArr(arr) || len(out) > 0 {
						return out
					}
				}
			}
		}
	}
	return out
}

func extractESBulkActionID(item map[string]any) (string, bool) {
	if len(item) != 1 {
		return "", false
	}
	for _, actionKey := range []string{"index", "create", "update"} {
		if rawMeta, ok := item[actionKey]; ok {
			if metaMap, ok := rawMeta.(map[string]any); ok {
				if id, hasID := metaMap["_id"]; hasID && id != nil {
					return fmt.Sprintf("%v", id), true
				}
				return "", true
			}
		}
	}
	return "", false
}

func flattenQdrantPointRecord(item map[string]any) map[string]any {
	if srcRaw, hasSource := item["_source"]; hasSource {
		if srcMap, ok := srcRaw.(map[string]any); ok {
			isESDoc := true
			for k := range item {
				switch k {
				case "_index", "_id", "_score", "_source", "_type", "_version", "_seq_no", "_primary_term", "found", "fields", "sort":
				default:
					isESDoc = false
				}
			}
			if isESDoc {
				flat := make(map[string]any, len(srcMap)+1)
				for k, v := range srcMap {
					flat[k] = v
				}
				if id, exists := item["_id"]; exists && id != nil {
					flat["_id"] = id
				}
				return flat
			}
		}
	}
	payloadRaw, hasPayload := item["payload"]
	if !hasPayload {
		return item
	}
	isQdrantPt := true
	for k := range item {
		switch k {
		case "id", "payload", "vector", "score", "version", "shard_key", "order_value":
		default:
			isQdrantPt = false
		}
	}
	if !isQdrantPt {
		return item
	}
	var payloadMap map[string]any
	if payloadRaw != nil {
		var ok bool
		payloadMap, ok = payloadRaw.(map[string]any)
		if !ok {
			return item
		}
	}
	flat := make(map[string]any, len(payloadMap)+4)
	for k, v := range payloadMap {
		if k == "id" || k == "vector" || strings.HasPrefix(k, "vector.") {
			continue
		}
		flat[k] = v
	}
	if id, exists := item["id"]; exists {
		flat["id"] = id
	}
	if vec, exists := item["vector"]; exists && vec != nil {
		if vecMap, isMap := vec.(map[string]any); isMap {
			if _, isSparse := vecMap["indices"]; isSparse {
				flat["vector"] = vec
			} else {
				for k, v := range vecMap {
					if k == "" {
						flat["vector"] = v
					} else {
						flat["vector."+k] = v
					}
				}
			}
		} else {
			flat["vector"] = vec
		}
	}
	return flat
}

func buildJSONFilePreview(rawList []map[string]any) *FilePreview {
	colSet := make(map[string]bool)
	var columns []string
	for _, item := range rawList {
		for k := range item {
			if !colSet[k] {
				colSet[k] = true
				columns = append(columns, k)
			}
		}
	}
	var previewRows [][]string
	for idx, item := range rawList {
		if idx >= 10 {
			break
		}
		row := make([]string, len(columns))
		for cIdx, col := range columns {
			if v, ok := item[col]; ok && v != nil {
				switch vt := v.(type) {
				case string:
					row[cIdx] = vt
				case []any, map[string]any:
					if b, err := json.Marshal(vt); err == nil {
						row[cIdx] = string(b)
					} else {
						row[cIdx] = fmt.Sprintf("%v", v)
					}
				default:
					row[cIdx] = fmt.Sprintf("%v", v)
				}
			} else {
				row[cIdx] = ""
			}
		}
		previewRows = append(previewRows, row)
	}
	return &FilePreview{
		Columns: columns,
		Rows:    previewRows,
	}
}

func toMongoExtJSONValue(colName, colType string, val any) any {
	if val == nil {
		return nil
	}
	switch v := val.(type) {
	case primitive.ObjectID, primitive.DateTime, primitive.Decimal128, primitive.Binary, primitive.Timestamp, primitive.Regex, int64, int32:
		return v
	case time.Time:
		return primitive.NewDateTimeFromTime(v)
	case json.Number:
		switch colType {
		case "long", "int64":
			if n, err := v.Int64(); err == nil {
				return n
			}
		case "int", "int32":
			if n, err := v.Int64(); err == nil {
				return int32(n)
			}
		case "decimal", "decimal128":
			if dec, err := primitive.ParseDecimal128(v.String()); err == nil {
				return dec
			}
		}
		return normalizeJSONNumbersForBSON(v)
	case int:
		if colType == "long" || colType == "int64" {
			return int64(v)
		}
		if colType == "int" || colType == "int32" {
			return int32(v)
		}
		return v
	case float64:
		switch colType {
		case "long", "int64":
			return int64(v)
		case "int", "int32":
			return int32(v)
		case "decimal", "decimal128":
			if dec, err := primitive.ParseDecimal128(strconv.FormatFloat(v, 'f', -1, 64)); err == nil {
				return dec
			}
		}
		return v
	case string:
		trimmed := strings.TrimSpace(v)
		switch colType {
		case "objectid":
			if oid, err := primitive.ObjectIDFromHex(trimmed); err == nil {
				return oid
			}
		case "date", "datetime":
			if dt, ok := parseMongoDateString(trimmed); ok {
				return dt
			}
		case "decimal", "decimal128":
			if dec, err := primitive.ParseDecimal128(trimmed); err == nil {
				return dec
			}
		case "long", "int64":
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
				return n
			}
		case "int", "int32":
			if n, err := strconv.ParseInt(trimmed, 10, 32); err == nil {
				return int32(n)
			}
		case "bindata":
			if bin, ok := parseUUIDStringToBinary(trimmed); ok {
				return bin
			}
			if bin, ok := parseBinDataString(trimmed); ok {
				return bin
			}
		case "timestamp":
			if ts, ok := parseTimestampString(trimmed); ok {
				return ts
			}
		case "regex":
			if strings.HasPrefix(trimmed, "/") {
				if lastSlash := strings.LastIndex(trimmed, "/"); lastSlash > 0 {
					return primitive.Regex{
						Pattern: trimmed[1:lastSlash],
						Options: trimmed[lastSlash+1:],
					}
				}
			}
		case "mixed", "":
			if colName == "_id" && len(trimmed) == 24 {
				if oid, err := primitive.ObjectIDFromHex(trimmed); err == nil {
					return oid
				}
			}
			if bin, ok := parseUUIDStringToBinary(trimmed); ok {
				return bin
			}
			if bin, ok := parseBinDataString(trimmed); ok {
				return bin
			}
		}
		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			var subDoc bson.M
			if err := bson.UnmarshalExtJSON([]byte(trimmed), false, &subDoc); err == nil {
				return subDoc
			}
		} else if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			var subArr bson.A
			if err := bson.UnmarshalExtJSON([]byte(trimmed), false, &subArr); err == nil {
				return subArr
			}
		}
		return v
	}
	return normalizeJSONNumbersForBSON(val)
}

func normalizeJSONNumbersForBSON(val any) any {
	switch v := val.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		if f, err := v.Float64(); err == nil {
			return f
		}
		return v.String()
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = normalizeJSONNumbersForBSON(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalizeJSONNumbersForBSON(item)
		}
		return out
	default:
		return val
	}
}

func parseMongoDateString(s string) (primitive.DateTime, bool) {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return primitive.NewDateTimeFromTime(t.UTC()), true
		}
	}
	return 0, false
}

func parseUUIDStringToBinary(s string) (primitive.Binary, bool) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return primitive.Binary{}, false
	}
	clean := strings.ReplaceAll(s, "-", "")
	if len(clean) != 32 {
		return primitive.Binary{}, false
	}
	b, err := hex.DecodeString(clean)
	if err != nil || len(b) != 16 {
		return primitive.Binary{}, false
	}
	return primitive.Binary{Subtype: 4, Data: b}, true
}

func parseBinDataString(s string) (primitive.Binary, bool) {
	if !strings.HasPrefix(s, "BinData(") || !strings.HasSuffix(s, ")") {
		return primitive.Binary{}, false
	}
	inner := s[len("BinData(") : len(s)-1]
	parts := strings.SplitN(inner, ",", 2)
	if len(parts) != 2 {
		return primitive.Binary{}, false
	}
	subType, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 8)
	if err != nil {
		return primitive.Binary{}, false
	}
	b64 := strings.TrimSpace(parts[1])
	b64 = strings.Trim(b64, `"'`)
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return primitive.Binary{}, false
	}
	return primitive.Binary{Subtype: byte(subType), Data: data}, true
}

func parseTimestampString(s string) (primitive.Timestamp, bool) {
	if !strings.HasPrefix(s, "Timestamp(") || !strings.HasSuffix(s, ")") {
		return primitive.Timestamp{}, false
	}
	inner := s[len("Timestamp(") : len(s)-1]
	parts := strings.SplitN(inner, ",", 2)
	if len(parts) != 2 {
		return primitive.Timestamp{}, false
	}
	tVal, err1 := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 32)
	iVal, err2 := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 32)
	if err1 != nil || err2 != nil {
		return primitive.Timestamp{}, false
	}
	return primitive.Timestamp{T: uint32(tVal), I: uint32(iVal)}, true
}
