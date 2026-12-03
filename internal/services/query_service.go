package services

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"dhub/internal/app"
	"dhub/internal/driver"
	"dhub/internal/driver/postgres"
	"dhub/internal/manager"
	"dhub/internal/store"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type TxSession struct {
	TabID        string
	ConnectionID string
	Database     string
	Driver       string
	Tx           *sql.Tx
	TabDriver    driver.TabSessionDriver
	StartedAt    time.Time
	Count        int
	IsAborted    bool
}

type runningOp struct {
	cancel       context.CancelFunc
	connectionID string
}

type TxStatus struct {
	IsOpen          bool   `json:"isOpen"`
	IsAborted       bool   `json:"isAborted"`
	ConnectionID    string `json:"connectionId"`
	Database        string `json:"database"`
	StartedAt       int64  `json:"startedAt"`
	StatementsCount int    `json:"statementsCount"`
}

type QueryService struct {
	store      *store.LocalStore
	sessions   *manager.SessionManager
	appGetter  func() *application.App
	mu         sync.Mutex
	runningOps map[string]runningOp
	activeTx   map[string]*TxSession
}

func NewQueryService(s *store.LocalStore, sm *manager.SessionManager, appGetter func() *application.App) *QueryService {
	return &QueryService{
		store:      s,
		sessions:   sm,
		appGetter:  appGetter,
		runningOps: make(map[string]runningOp),
		activeTx:   make(map[string]*TxSession),
	}
}

func (q *QueryService) ExecuteQuery(req driver.QueryRequest) (*driver.QueryResult, error) {
	cfg, cfgErr := q.store.GetConnection(context.Background(), req.ConnectionID)
	if cfgErr != nil {
		errMsg := fmt.Sprintf("execution blocked: failed to verify connection permissions: %v", cfgErr)
		q.emitStatus(req.ExecutionID, "error", errMsg)
		return nil, fmt.Errorf("%s", errMsg)
	}
	if cfg != nil && cfg.IsReadOnly {
		drvLower := strings.ToLower(strings.TrimSpace(cfg.Driver))
		if unsafeStmt, isSafe := driver.ValidateReadOnlyScript(req.SQL, drvLower); !isSafe {
			errMsg := fmt.Sprintf("execution blocked: connection %q is configured as read-only (statement: %s)", cfg.Name, driver.TruncateSQL(unsafeStmt, 60))
			q.emitStatus(req.ExecutionID, "error", errMsg)
			if !req.SkipHistory {
				_ = q.store.RecordQueryHistory(store.QueryHistoryEntry{
					ConnectionID: req.ConnectionID,
					DatabaseName: req.Database,
					SchemaName:   req.Schema,
					SQLText:      req.SQL,
					DurationMs:   0,
					RowsAffected: 0,
					Status:       "error",
					ErrorMessage: errMsg,
				})
			}
			return nil, fmt.Errorf("%s", errMsg)
		}
	}

	if cfg != nil {
		drvLower := strings.ToLower(strings.TrimSpace(cfg.Driver))
		if drvLower == "qdrant" {
			cleanUpper := strings.ToUpper(strings.TrimSpace(driver.StripLeadingComments(req.SQL)))
			if strings.HasPrefix(cleanUpper, "EXPLAIN ") || cleanUpper == "EXPLAIN" {
				errMsg := "EXPLAIN is not supported by Qdrant; use Vector Search or REST Query stats instead"
				q.emitStatus(req.ExecutionID, "error", errMsg)
				return nil, fmt.Errorf("%s", errMsg)
			}
		}
	}

	drvDialect := ""
	if cfg != nil {
		drvDialect = strings.ToLower(strings.TrimSpace(cfg.Driver))
	}

	var activeTxSession *TxSession
	q.mu.Lock()
	if req.TabID != "" {
		if sess := q.activeTx[req.TabID]; sess != nil && sess.ConnectionID == req.ConnectionID {
			activeTxSession = sess
		}
	}
	if activeTxSession == nil && drvDialect == "sqlite" {
		for otherTab, sess := range q.activeTx {
			if sess != nil && sess.ConnectionID == req.ConnectionID && otherTab != req.TabID {
				q.mu.Unlock()
				errMsg := "SQLite uses a single connection: commit or rollback the active transaction in the other tab before executing queries"
				q.emitStatus(req.ExecutionID, "error", errMsg)
				return nil, fmt.Errorf("%s", errMsg)
			}
		}
	}
	q.mu.Unlock()

	var drv driver.DatabaseDriver
	if activeTxSession == nil {
		var err error
		drv, err = q.sessions.GetOrConnect(context.Background(), req.ConnectionID)
		if err != nil {
			return nil, err
		}
	}

	var ctx context.Context
	var cancel context.CancelFunc
	if req.TimeoutSeconds < 0 {
		ctx, cancel = context.WithCancel(context.Background())
	} else if req.TimeoutSeconds > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(req.TimeoutSeconds)*time.Second)
	} else {
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Minute)
	}
	q.mu.Lock()
	q.runningOps[req.ExecutionID] = runningOp{cancel: cancel, connectionID: req.ConnectionID}
	q.mu.Unlock()

	defer func() {
		q.mu.Lock()
		delete(q.runningOps, req.ExecutionID)
		q.mu.Unlock()
		cancel()
	}()

	q.emitStatus(req.ExecutionID, "running", "Executing statement...")
	start := time.Now()

	var res *driver.QueryResult
	var execErr error

	isMySQLFamily := drvDialect == "mysql" || drvDialect == "mariadb"

	if activeTxSession != nil {
		if isMySQLFamily {
			for _, stmt := range driver.SplitStatementsForDialect(req.SQL, drvDialect) {
				switch driver.ClassifyMySQLStatement(stmt) {
				case driver.StmtCommit, driver.StmtRollback, driver.StmtBegin:
					errMsg := "manual transaction is active: use the Commit / Rollback controls instead of SQL COMMIT, ROLLBACK, or BEGIN"
					q.emitStatus(req.ExecutionID, "error", errMsg)
					return nil, fmt.Errorf("%s", errMsg)
				}
			}
		} else if drvDialect == "oracle" {
			for _, stmt := range driver.SplitStatementsForDialect(req.SQL, drvDialect) {
				if isOracleManualTxControl(stmt) {
					errMsg := "manual transaction is active: use the Commit / Rollback controls instead of SQL COMMIT, ROLLBACK, or SET TRANSACTION"
					q.emitStatus(req.ExecutionID, "error", errMsg)
					return nil, fmt.Errorf("%s", errMsg)
				}
			}
		}

		var untrack func()
		if activeTxSession.TabDriver != nil && req.TabID != "" {
			if canceller, ok := activeTxSession.TabDriver.(driver.QueryCanceller); ok {
				untrack = canceller.TrackExecution(req.ExecutionID, req.TabID)
			}
		}
		if activeTxSession.Tx != nil {
			if drvDialect == "postgres" && req.Schema != "" && req.Schema != "main" {
				safeSchema := `"` + strings.ReplaceAll(req.Schema, `"`, `""`) + `"`
				if _, sErr := activeTxSession.Tx.ExecContext(ctx, fmt.Sprintf(`SET LOCAL search_path TO %s, public`, safeSchema)); sErr != nil {
					if untrack != nil {
						untrack()
					}
					return nil, fmt.Errorf("failed to set search_path to %q: %w", req.Schema, sErr)
				}
			}
			res, execErr = driver.ExecuteStatementsWithDialect(ctx, activeTxSession.Tx, req, drvDialect)
		} else {
			var dErr error
			drv, dErr = q.sessions.GetOrConnect(ctx, req.ConnectionID)
			if dErr != nil {
				if untrack != nil {
					untrack()
				}
				return nil, dErr
			}
			res, execErr = drv.Execute(ctx, req)
		}
		if untrack != nil {
			untrack()
		}

		if execErr != nil && isMySQLFamily && driver.IsConnectionLost(execErr) {
			q.mu.Lock()
			if cur, ok := q.activeTx[req.TabID]; ok && cur == activeTxSession {
				delete(q.activeTx, req.TabID)
			}
			q.mu.Unlock()
			if activeTxSession.TabDriver != nil {
				activeTxSession.TabDriver.TxEnded(req.TabID)
			}
			execErr = fmt.Errorf("connection lost: server rolled back the active transaction: %w", execErr)
		} else if drvDialect == "postgres" {
			handledByPGStatus := false
			if activeTxSession.TabDriver != nil && req.TabID != "" {
				if sp, ok := activeTxSession.TabDriver.(tabTxStatusProvider); ok {
					if st, sErr := sp.TabTxStatus(req.TabID); sErr == nil {
						handledByPGStatus = true
						switch st {
						case 'I':
							q.mu.Lock()
							if cur, ok := q.activeTx[req.TabID]; ok && cur == activeTxSession {
								delete(q.activeTx, req.TabID)
							}
							q.mu.Unlock()
							if res != nil {
								res.TxClosed = true
							}
							if activeTxSession.Tx != nil {
								_ = activeTxSession.Tx.Rollback()
							}
							activeTxSession.TabDriver.TxEnded(req.TabID)
						case 'E':
							q.mu.Lock()
							activeTxSession.IsAborted = true
							q.mu.Unlock()
						case 'T':
							q.mu.Lock()
							activeTxSession.IsAborted = false
							if execErr == nil && (res == nil || res.Error == "") {
								activeTxSession.Count++
							}
							q.mu.Unlock()
						}
					}
				}
			}
			if !handledByPGStatus {
				txClosed, aborted := evaluatePostgresTxStatements(res, req.SQL, execErr, activeTxSession.IsAborted)
				q.mu.Lock()
				if txClosed {
					if cur, ok := q.activeTx[req.TabID]; ok && cur == activeTxSession {
						delete(q.activeTx, req.TabID)
					}
					if res != nil {
						res.TxClosed = true
					}
				} else if aborted {
					activeTxSession.IsAborted = true
				} else {
					activeTxSession.IsAborted = false
					if execErr == nil && (res == nil || res.Error == "") {
						activeTxSession.Count++
					}
				}
				q.mu.Unlock()
				if txClosed {
					if activeTxSession.Tx != nil {
						_ = activeTxSession.Tx.Rollback()
					}
					if activeTxSession.TabDriver != nil {
						activeTxSession.TabDriver.TxEnded(req.TabID)
					}
				}
			}
		} else {
			implicitCommitted := false
			if isMySQLFamily && res != nil {
				for _, r := range res.Results {
					if r.Error == "" && driver.ClassifyMySQLStatement(r.SQL) == driver.StmtImplicitCommit {
						implicitCommitted = true
					}
				}
			} else if drvDialect == "oracle" && res != nil {
				for _, r := range res.Results {
					if r.Error == "" && isOracleDDLImplicitCommit(r.SQL) {
						implicitCommitted = true
					}
				}
			} else if drvDialect == "sqlite" && res != nil {
				for _, r := range res.Results {
					if r.Error == "" {
						kind := classifyPostgresTxStatement(r.SQL)
						if kind == pgTxCommit || kind == pgTxRollback {
							implicitCommitted = true
						}
					}
				}
			}
			q.mu.Lock()
			if implicitCommitted {
				if cur, ok := q.activeTx[req.TabID]; ok && cur == activeTxSession {
					delete(q.activeTx, req.TabID)
				}
				if res != nil {
					res.TxClosed = true
				}
			} else if execErr == nil && (res == nil || res.Error == "") {
				activeTxSession.Count++
			}
			q.mu.Unlock()
			if implicitCommitted {
				if activeTxSession.Tx != nil {
					_ = activeTxSession.Tx.Rollback()
				}
				if activeTxSession.TabDriver != nil {
					activeTxSession.TabDriver.TxEnded(req.TabID)
				}
			}
		}
	} else {
		if drvDialect == "postgres" {
			cleanUpper := strings.ToUpper(strings.TrimSpace(driver.StripLeadingComments(req.SQL)))
			if strings.HasPrefix(cleanUpper, "DROP DATABASE") {
				if poolCloser, ok := drv.(interface{ CloseDatabasePool(string) }); ok {
					// Evict any cached pool for the target database so PG does not reject DROP DATABASE
					fields := strings.Fields(strings.TrimRight(cleanUpper, ";"))
					if len(fields) >= 3 {
						target := strings.Trim(fields[len(fields)-1], `"';`)
						if strings.EqualFold(target, "FORCE)") || strings.EqualFold(target, "WITH") {
							for idx := 2; idx < len(fields); idx++ {
								if fields[idx] != "IF" && fields[idx] != "EXISTS" {
									target = strings.Trim(fields[idx], `"';`)
									break
								}
							}
						}
						poolCloser.CloseDatabasePool(target)
					}
				}
			}
		}
		res, execErr = drv.Execute(ctx, req)
		if drvDialect == "postgres" && req.TabID != "" {
			q.syncPostgresManualTxOpenedBySQL(req, drv, res, execErr)
		}
	}

	elapsed := time.Since(start).Milliseconds()

	status := "success"
	errMsg := ""
	var rowsAffected int64
	if execErr != nil {
		status = "error"
		errMsg = execErr.Error()
		q.emitStatus(req.ExecutionID, "error", errMsg)
	} else if res != nil {
		res.ElapsedMs = elapsed
		rowsAffected = res.RowsAffected
		if res.Error != "" {
			status = "error"
			errMsg = res.Error
			q.emitStatus(req.ExecutionID, "error", errMsg)
		} else {
			q.emitStatus(req.ExecutionID, "completed", fmt.Sprintf("Fetched %d rows in %dms", len(res.Rows), elapsed))
		}
	}

	if !req.SkipHistory {
		_ = q.store.RecordQueryHistory(store.QueryHistoryEntry{
			ConnectionID: req.ConnectionID,
			DatabaseName: req.Database,
			SchemaName:   req.Schema,
			SQLText:      req.SQL,
			DurationMs:   elapsed,
			RowsAffected: rowsAffected,
			Status:       status,
			ErrorMessage: errMsg,
		})
	}

	return res, execErr
}

func (q *QueryService) CancelQuery(executionID string) bool {
	q.mu.Lock()
	op, exists := q.runningOps[executionID]
	q.mu.Unlock()
	if exists {
		handledOnServer := false
		if op.connectionID != "" {
			if drv := q.sessions.GetExisting(op.connectionID); drv != nil {
				if canceller, ok := drv.(driver.QueryCanceller); ok {
					if handled, err := canceller.CancelExecution(executionID); err == nil && handled {
						handledOnServer = true
					}
				}
			}
		}
		if !handledOnServer {
			op.cancel()
		}
		q.emitStatus(executionID, "cancelled", "Query cancelled by user")
		return true
	}
	return false
}

func (q *QueryService) BeginTransaction(tabID, connectionID, database string) (*TxStatus, error) {
	if tabID == "" {
		return nil, fmt.Errorf("tab ID is required")
	}

	q.mu.Lock()
	if existing, ok := q.activeTx[tabID]; ok && existing != nil {
		q.mu.Unlock()
		return &TxStatus{
			IsOpen:          true,
			IsAborted:       existing.IsAborted,
			ConnectionID:    existing.ConnectionID,
			Database:        existing.Database,
			StartedAt:       existing.StartedAt.UnixMilli(),
			StatementsCount: existing.Count,
		}, nil
	}
	q.mu.Unlock()

	cfg, _ := q.store.GetConnection(context.Background(), connectionID)
	drvName := ""
	if cfg != nil {
		drvName = strings.ToLower(strings.TrimSpace(cfg.Driver))
	}

	drv, err := q.sessions.GetOrConnect(context.Background(), connectionID)
	if err != nil {
		return nil, err
	}

	var tx *sql.Tx
	tabDrv, isTabDrv := drv.(driver.TabSessionDriver)
	if isTabDrv {
		tx, err = tabDrv.BeginTxForTab(context.Background(), tabID, database)
	} else if txDrv, ok := drv.(driver.TxDriver); ok {
		tx, err = txDrv.BeginTx(context.Background(), database)
	} else {
		return nil, fmt.Errorf("manual transactions are not supported by this driver")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	if tx == nil {
		return nil, fmt.Errorf("manual transactions are not supported by this driver")
	}

	session := &TxSession{
		TabID:        tabID,
		ConnectionID: connectionID,
		Database:     database,
		Driver:       drvName,
		Tx:           tx,
		TabDriver:    tabDrv,
		StartedAt:    time.Now(),
		Count:        0,
	}

	q.mu.Lock()
	q.activeTx[tabID] = session
	q.mu.Unlock()

	return &TxStatus{
		IsOpen:          true,
		IsAborted:       false,
		ConnectionID:    connectionID,
		Database:        database,
		StartedAt:       session.StartedAt.UnixMilli(),
		StatementsCount: 0,
	}, nil
}

func (q *QueryService) CommitTransaction(tabID string) error {
	q.mu.Lock()
	session, ok := q.activeTx[tabID]
	if !ok || session == nil {
		q.mu.Unlock()
		return fmt.Errorf("no active transaction found for tab %s", tabID)
	}
	if session.IsAborted {
		q.mu.Unlock()
		return fmt.Errorf("cannot commit an aborted PostgreSQL transaction (SQLSTATE 25P02); please Rollback the transaction")
	}
	delete(q.activeTx, tabID)
	q.mu.Unlock()

	var err error
	if session.Tx != nil {
		err = session.Tx.Commit()
	} else {
		err = q.execSessionSQL(session, "COMMIT")
	}
	if session.TabDriver != nil {
		session.TabDriver.TxEnded(tabID)
	}
	if err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	return nil
}

func (q *QueryService) RollbackTransaction(tabID string) error {
	q.mu.Lock()
	session, ok := q.activeTx[tabID]
	if !ok || session == nil {
		q.mu.Unlock()
		return nil // No-op if none active
	}
	delete(q.activeTx, tabID)
	q.mu.Unlock()

	var err error
	if session.Tx != nil {
		err = session.Tx.Rollback()
	} else {
		err = q.execSessionSQL(session, "ROLLBACK")
	}
	if session.TabDriver != nil {
		session.TabDriver.TxEnded(tabID)
	}
	if err != nil {
		return fmt.Errorf("rollback failed: %w", err)
	}
	return nil
}

func (q *QueryService) Savepoint(tabID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "dhub_sp"
	}
	q.mu.Lock()
	session, ok := q.activeTx[tabID]
	if !ok || session == nil {
		q.mu.Unlock()
		return fmt.Errorf("no active transaction found for tab %s", tabID)
	}
	if session.IsAborted {
		q.mu.Unlock()
		return fmt.Errorf("cannot create savepoint in an aborted PostgreSQL transaction; rollback first")
	}
	q.mu.Unlock()

	var savepointSQL string
	switch strings.ToLower(strings.TrimSpace(session.Driver)) {
	case "mysql", "mariadb":
		savepointSQL = fmt.Sprintf("SAVEPOINT `%s`", strings.ReplaceAll(name, "`", "``"))
	case "mssql", "sqlserver":
		savepointSQL = fmt.Sprintf("SAVE TRANSACTION [%s]", strings.ReplaceAll(name, "]", "]]"))
	case "oracle":
		if !isValidOracleSavepoint(name) {
			return fmt.Errorf("invalid Oracle savepoint name %q: must start with a letter and contain only letters, digits, _, $, #", name)
		}
		savepointSQL = fmt.Sprintf("SAVEPOINT %s", name)
	default:
		savepointSQL = fmt.Sprintf(`SAVEPOINT "%s"`, strings.ReplaceAll(name, `"`, `""`))
	}
	if session.Tx != nil {
		if _, err := session.Tx.Exec(savepointSQL); err != nil {
			return fmt.Errorf("savepoint failed: %w", err)
		}
	} else {
		if err := q.execSessionSQL(session, savepointSQL); err != nil {
			return fmt.Errorf("savepoint failed: %w", err)
		}
	}
	return nil
}

func (q *QueryService) RollbackToSavepoint(tabID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "dhub_sp"
	}
	q.mu.Lock()
	session, ok := q.activeTx[tabID]
	if !ok || session == nil {
		q.mu.Unlock()
		return fmt.Errorf("no active transaction found for tab %s", tabID)
	}
	q.mu.Unlock()

	var rollbackSQL string
	switch strings.ToLower(strings.TrimSpace(session.Driver)) {
	case "mysql", "mariadb":
		rollbackSQL = fmt.Sprintf("ROLLBACK TO SAVEPOINT `%s`", strings.ReplaceAll(name, "`", "``"))
	case "mssql", "sqlserver":
		rollbackSQL = fmt.Sprintf("ROLLBACK TRANSACTION [%s]", strings.ReplaceAll(name, "]", "]]"))
	case "oracle":
		if !isValidOracleSavepoint(name) {
			return fmt.Errorf("invalid Oracle savepoint name %q: must start with a letter and contain only letters, digits, _, $, #", name)
		}
		rollbackSQL = fmt.Sprintf("ROLLBACK TO SAVEPOINT %s", name)
	default:
		rollbackSQL = fmt.Sprintf(`ROLLBACK TO SAVEPOINT "%s"`, strings.ReplaceAll(name, `"`, `""`))
	}
	if session.Tx != nil {
		if _, err := session.Tx.Exec(rollbackSQL); err != nil {
			return fmt.Errorf("rollback to savepoint failed: %w", err)
		}
	} else {
		if err := q.execSessionSQL(session, rollbackSQL); err != nil {
			return fmt.Errorf("rollback to savepoint failed: %w", err)
		}
	}
	q.mu.Lock()
	if cur, exists := q.activeTx[tabID]; exists && cur == session {
		cur.IsAborted = false
	}
	q.mu.Unlock()
	return nil
}

func isOracleManualTxControl(stmt string) bool {
	upper := strings.ToUpper(strings.TrimSpace(driver.StripLeadingComments(stmt)))
	if upper == "COMMIT" || strings.HasPrefix(upper, "COMMIT ") || strings.HasPrefix(upper, "COMMIT\t") {
		return true
	}
	if (upper == "ROLLBACK" || strings.HasPrefix(upper, "ROLLBACK ") || strings.HasPrefix(upper, "ROLLBACK\t")) &&
		!strings.Contains(upper, " TO ") {
		return true
	}
	if strings.HasPrefix(upper, "SET TRANSACTION") {
		return true
	}
	return false
}

func isOracleDDLImplicitCommit(stmt string) bool {
	upper := strings.ToUpper(strings.TrimSpace(driver.StripLeadingComments(stmt)))
	for _, kw := range []string{"CREATE ", "DROP ", "TRUNCATE ", "RENAME ", "GRANT ", "REVOKE ", "COMMENT ", "FLASHBACK ", "PURGE "} {
		if strings.HasPrefix(upper, kw) {
			return true
		}
	}
	if strings.HasPrefix(upper, "ALTER ") && !strings.HasPrefix(upper, "ALTER SESSION") && !strings.HasPrefix(upper, "ALTER SYSTEM") {
		return true
	}
	return false
}

func isValidOracleSavepoint(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isExtra := c == '_' || c == '$' || c == '#'
		if i == 0 {
			if !isLetter {
				return false
			}
		} else if !isLetter && !isDigit && !isExtra {
			return false
		}
	}
	return true
}

// CleanupConnectionTransactions rolls back and removes all open manual transactions for a connection.
func (q *QueryService) CleanupConnectionTransactions(connectionID string) {
	if connectionID == "" {
		return
	}
	q.mu.Lock()
	var toRollback []*TxSession
	for tabID, session := range q.activeTx {
		if session != nil && session.ConnectionID == connectionID {
			toRollback = append(toRollback, session)
			delete(q.activeTx, tabID)
		}
	}
	q.mu.Unlock()

	for _, session := range toRollback {
		if session.Tx != nil {
			_ = session.Tx.Rollback()
		} else {
			_ = q.execSessionSQL(session, "ROLLBACK")
		}
		if session.TabDriver != nil {
			session.TabDriver.TxEnded(session.TabID)
		}
	}
}

// CloseTabSession rolls back any open transaction and releases the tab's pinned server session.
func (q *QueryService) CloseTabSession(connectionID, tabID string) {
	if tabID == "" {
		return
	}
	_ = q.RollbackTransaction(tabID)
	if connectionID == "" {
		return
	}
	if drv := q.sessions.GetExisting(connectionID); drv != nil {
		if tsDrv, ok := drv.(driver.TabSessionDriver); ok {
			tsDrv.CloseSession(tabID)
		}
	}
}

func (q *QueryService) GetTransactionStatus(tabID string) *TxStatus {
	q.mu.Lock()
	defer q.mu.Unlock()

	if session, ok := q.activeTx[tabID]; ok && session != nil {
		return &TxStatus{
			IsOpen:          true,
			IsAborted:       session.IsAborted,
			ConnectionID:    session.ConnectionID,
			Database:        session.Database,
			StartedAt:       session.StartedAt.UnixMilli(),
			StatementsCount: session.Count,
		}
	}
	return &TxStatus{
		IsOpen: false,
	}
}

func (q *QueryService) PreviewChanges(connectionID, database, schema, table string, changes []driver.RowChange) ([]string, error) {
	drv, err := q.sessions.GetOrConnect(context.Background(), connectionID)
	if err != nil {
		return nil, err
	}
	return drv.GenerateDMLPreview(database, schema, table, changes)
}

func (q *QueryService) SubmitChanges(connectionID, database, schema, table string, changes []driver.RowChange) (int64, error) {
	cfg, cfgErr := q.store.GetConnection(context.Background(), connectionID)
	if cfgErr != nil {
		return 0, fmt.Errorf("submission blocked: failed to verify connection permissions: %w", cfgErr)
	}
	if cfg != nil && cfg.IsReadOnly {
		return 0, fmt.Errorf("submission blocked: connection %q is configured as read-only", cfg.Name)
	}

	drv, err := q.sessions.GetOrConnect(context.Background(), connectionID)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return drv.ApplyChanges(ctx, database, schema, table, changes)
}

type PgVectorSearchRequest struct {
	ExecutionID   string            `json:"executionId"`
	ConnectionID  string            `json:"connectionId"`
	Database      string            `json:"database"`
	Schema        string            `json:"schema"`
	SQL           string            `json:"sql"`
	Limit         int               `json:"limit"`
	SessionParams map[string]string `json:"sessionParams,omitempty"`
}

func (q *QueryService) ExecutePgVectorSearch(req PgVectorSearchRequest) (*driver.QueryResult, error) {
	cfg, cfgErr := q.store.GetConnection(context.Background(), req.ConnectionID)
	if cfgErr != nil {
		return nil, fmt.Errorf("execution blocked: failed to verify connection permissions: %w", cfgErr)
	}
	if cfg != nil && cfg.IsReadOnly {
		stmts := driver.SplitStatementsForDialect(req.SQL, "postgres")
		for _, stmt := range stmts {
			if !driver.IsReadOnlySafeQueryForDialect(stmt, "postgres") {
				return nil, fmt.Errorf("execution blocked: connection %q is configured as read-only", cfg.Name)
			}
		}
	}

	drv, err := q.sessions.GetOrConnect(context.Background(), req.ConnectionID)
	if err != nil {
		return nil, err
	}
	pgDrv, ok := drv.(*postgres.PostgresDriver)
	if !ok {
		return nil, fmt.Errorf("connection is not a PostgreSQL driver")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	qReq := driver.QueryRequest{
		ExecutionID:  req.ExecutionID,
		ConnectionID: req.ConnectionID,
		Database:     req.Database,
		Schema:       req.Schema,
		SQL:          req.SQL,
		Limit:        req.Limit,
	}
	return pgDrv.ExecutePgVectorSearch(ctx, qReq, req.SessionParams)
}

func (q *QueryService) emitStatus(execID, state, message string) {
	if a := q.appGetter(); a != nil {
		a.Event.Emit("query:status", app.QueryStatusEvent{
			ExecutionID: execID,
			State:       state,
			Message:     message,
			Timestamp:   time.Now().UnixMilli(),
		})
	}
}

type tabTxStatusProvider interface {
	TabTxStatus(tabID string) (byte, error)
}

type pgTxStmtKind int

const (
	pgTxOther pgTxStmtKind = iota
	pgTxBegin
	pgTxCommit
	pgTxRollback
	pgTxRollbackToSavepoint
)

func classifyPostgresTxStatement(stmt string) pgTxStmtKind {
	clean := strings.TrimSpace(driver.StripLeadingComments(stmt))
	clean = strings.TrimRight(clean, "; \t\r\n")
	words := strings.Fields(strings.ToUpper(clean))
	if len(words) == 0 {
		return pgTxOther
	}
	w0 := words[0]
	w1, w2 := "", ""
	if len(words) > 1 {
		w1 = words[1]
	}
	if len(words) > 2 {
		w2 = words[2]
	}
	hasChain := len(words) >= 3 && words[len(words)-2] == "AND" && words[len(words)-1] == "CHAIN"

	switch w0 {
	case "BEGIN":
		return pgTxBegin
	case "START":
		if w1 == "TRANSACTION" {
			return pgTxBegin
		}
	case "COMMIT":
		if hasChain {
			return pgTxBegin
		}
		return pgTxCommit
	case "END":
		if len(words) == 1 || w1 == "WORK" || w1 == "TRANSACTION" || w1 == "AND" {
			if hasChain {
				return pgTxBegin
			}
			return pgTxCommit
		}
	case "ABORT":
		if hasChain {
			return pgTxBegin
		}
		return pgTxRollback
	case "ROLLBACK":
		if w1 == "TO" || ((w1 == "WORK" || w1 == "TRANSACTION") && w2 == "TO") {
			return pgTxRollbackToSavepoint
		}
		if hasChain {
			return pgTxBegin
		}
		return pgTxRollback
	}
	return pgTxOther
}

func evaluatePostgresTxStatements(res *driver.QueryResult, rawSQL string, execErr error, wasAborted bool) (txClosed, aborted bool) {
	aborted = wasAborted
	if res != nil && len(res.Results) > 0 {
		for _, r := range res.Results {
			kind := classifyPostgresTxStatement(r.SQL)
			if r.Error != "" {
				if kind == pgTxCommit || kind == pgTxRollback {
					txClosed = true
					aborted = false
				} else {
					aborted = true
				}
				continue
			}
			switch kind {
			case pgTxCommit, pgTxRollback:
				txClosed = true
				aborted = false
			case pgTxBegin:
				txClosed = false
			case pgTxRollbackToSavepoint:
				aborted = false
			}
		}
	} else {
		for _, stmt := range driver.SplitStatementsForDialect(rawSQL, "postgres") {
			kind := classifyPostgresTxStatement(stmt)
			switch kind {
			case pgTxCommit, pgTxRollback:
				txClosed = true
				aborted = false
			case pgTxBegin:
				txClosed = false
			case pgTxRollbackToSavepoint:
				aborted = false
			}
		}
		if execErr != nil || (res != nil && res.Error != "") {
			if !txClosed {
				aborted = true
			}
		}
	}
	if execErr != nil && !txClosed {
		aborted = true
	}
	return txClosed, aborted
}

func hasUnclosedPostgresBegin(res *driver.QueryResult, rawSQL string, execErr error) bool {
	inTx := false
	if res != nil && len(res.Results) > 0 {
		for _, r := range res.Results {
			if r.Error != "" {
				continue
			}
			switch classifyPostgresTxStatement(r.SQL) {
			case pgTxBegin:
				inTx = true
			case pgTxCommit, pgTxRollback:
				inTx = false
			}
		}
		return inTx
	}
	if execErr != nil || (res != nil && res.Error != "") {
		return false
	}
	for _, stmt := range driver.SplitStatementsForDialect(rawSQL, "postgres") {
		switch classifyPostgresTxStatement(stmt) {
		case pgTxBegin:
			inTx = true
		case pgTxCommit, pgTxRollback:
			inTx = false
		}
	}
	return inTx
}

func (q *QueryService) syncPostgresManualTxOpenedBySQL(req driver.QueryRequest, drv driver.DatabaseDriver, res *driver.QueryResult, execErr error) {
	tabDrv, _ := drv.(driver.TabSessionDriver)
	if sp, ok := drv.(tabTxStatusProvider); ok {
		if st, sErr := sp.TabTxStatus(req.TabID); sErr == nil {
			if st == 'T' || st == 'E' {
				q.mu.Lock()
				if _, exists := q.activeTx[req.TabID]; !exists {
					q.activeTx[req.TabID] = &TxSession{
						TabID:        req.TabID,
						ConnectionID: req.ConnectionID,
						Database:     req.Database,
						Driver:       "postgres",
						TabDriver:    tabDrv,
						StartedAt:    time.Now(),
						Count:        1,
						IsAborted:    st == 'E',
					}
				}
				q.mu.Unlock()
			}
			return
		}
	}
	if hasUnclosedPostgresBegin(res, req.SQL, execErr) {
		q.mu.Lock()
		if _, exists := q.activeTx[req.TabID]; !exists {
			q.activeTx[req.TabID] = &TxSession{
				TabID:        req.TabID,
				ConnectionID: req.ConnectionID,
				Database:     req.Database,
				Driver:       "postgres",
				TabDriver:    tabDrv,
				StartedAt:    time.Now(),
				Count:        1,
			}
		}
		q.mu.Unlock()
	}
}

func (q *QueryService) execSessionSQL(session *TxSession, sqlText string) error {
	drv, err := q.sessions.GetOrConnect(context.Background(), session.ConnectionID)
	if err != nil {
		return err
	}
	res, err := drv.Execute(context.Background(), driver.QueryRequest{
		ConnectionID: session.ConnectionID,
		TabID:        session.TabID,
		Database:     session.Database,
		SQL:          sqlText,
		SkipHistory:  true,
	})
	if err != nil {
		return err
	}
	if res != nil && res.Error != "" {
		return fmt.Errorf("%s", res.Error)
	}
	return nil
}
