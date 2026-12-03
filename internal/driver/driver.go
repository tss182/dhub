package driver

import (
	"context"
	"database/sql"
)

type DriverType string

const (
	DriverPostgres      DriverType = "postgres"
	DriverMySQL         DriverType = "mysql"
	DriverSQLite        DriverType = "sqlite"
	DriverMariaDB       DriverType = "mariadb"
	DriverRedis         DriverType = "redis"
	DriverMSSQL         DriverType = "mssql"
	DriverMongoDB       DriverType = "mongodb"
	DriverClickHouse    DriverType = "clickhouse"
	DriverOracle        DriverType = "oracle"
	DriverQdrant        DriverType = "qdrant"
	DriverElasticsearch DriverType = "elasticsearch"
)

type ColumnMeta struct {
	Name           string   `json:"name"`
	DataType       string   `json:"dataType"` // e.g. "varchar(255)", "int8", "timestamptz"
	RawType        string   `json:"rawType"`  // basic type for cell editor
	IsNullable     bool     `json:"isNullable"`
	IsPrimaryKey   bool     `json:"isPrimaryKey"`
	IsAutoIncr     bool     `json:"isAutoIncrement"`
	DefaultValue   string   `json:"defaultValue"`
	Comment        string   `json:"comment"`
	DefaultKind    string   `json:"defaultKind,omitempty"` // e.g. "DEFAULT", "IDENTITY_ALWAYS", "IDENTITY_BY_DEFAULT", "GENERATED_STORED", "MATERIALIZED", "ALIAS", "EPHEMERAL"
	EnumValues     []string `json:"enumValues,omitempty"`  // PostgreSQL enum labels
	Codec          string   `json:"codec,omitempty"`       // e.g. "CODEC(ZSTD(1))"
	IsSortingKey   bool     `json:"isSortingKey,omitempty"`
	IsPartitionKey bool     `json:"isPartitionKey,omitempty"`
	TTL            string   `json:"ttl,omitempty"`

	// MySQL / MariaDB column details. All are optional so other drivers are unaffected.
	ColumnKind           string `json:"columnKind,omitempty"`           // "NORMAL" | "VIRTUAL" | "STORED"
	GenerationExpression string `json:"generationExpression,omitempty"` // expression of a generated column
	OnUpdate             string `json:"onUpdate,omitempty"`             // e.g. "CURRENT_TIMESTAMP(3)"
	CharacterSet         string `json:"characterSet,omitempty"`
	Collation            string `json:"collation,omitempty"`
	IsInvisible          bool   `json:"isInvisible,omitempty"`
	IsGenerated          bool   `json:"isGenerated,omitempty"`
}

type ForeignKeyMeta struct {
	ConstraintName string `json:"constraintName"`
	ColumnName     string `json:"columnName"`
	RefSchema      string `json:"refSchema"`
	RefTable       string `json:"refTable"`
	RefColumn      string `json:"refColumn"`
	OnUpdate       string `json:"onUpdate"`
	OnDelete       string `json:"onDelete"`

	// Columns and RefColumns list every column of a composite key in order. ColumnName and
	// RefColumn keep the first column so existing callers still work. Filled by MySQL / MariaDB.
	Columns    []string `json:"columns,omitempty"`
	RefColumns []string `json:"refColumns,omitempty"`
}

type IndexMeta struct {
	Name        string   `json:"name"`
	Columns     []string `json:"columns"`
	IsUnique    bool     `json:"isUnique"`
	IsPrimary   bool     `json:"isPrimary"`
	Type        string   `json:"type,omitempty"`
	Method      string   `json:"method,omitempty"`
	Definition  string   `json:"definition,omitempty"`
	Comment     string   `json:"comment,omitempty"`
	Expression  string   `json:"expression,omitempty"`
	Granularity int      `json:"granularity,omitempty"`

	// MySQL / MariaDB index details, parallel to Columns. All optional.
	SubParts   []int  `json:"subParts,omitempty"`   // prefix length per column, 0 = whole column
	Descending []bool `json:"descending,omitempty"` // true for a DESC key part
	IsVisible  *bool  `json:"isVisible,omitempty"`  // MySQL invisible index / MariaDB ignored index

	// MSSQL index details.
	IncludedColumns []string `json:"includedColumns,omitempty"`
	Filter          string   `json:"filter,omitempty"`
}

type ObjectSummary struct {
	Schema      string  `json:"schema"`
	Name        string  `json:"name"`
	Type        string  `json:"type"` // "table" | "view" | "materialized_view" | "dictionary" | "function" | "routine" | "trigger" | "sequence" | "extension"
	RowEstimate int64   `json:"rowEstimate"`
	SizePretty  string  `json:"sizePretty"`
	Comment     string  `json:"comment"`
	ParentTable string  `json:"parentTable,omitempty"`
	Engine      string  `json:"engine,omitempty"`
	TargetTable string  `json:"targetTable,omitempty"`
	TotalBytes  *uint64 `json:"totalBytes,omitempty"`
	IsInternal  bool    `json:"isInternal,omitempty"`
	// RoutineType is "PROCEDURE" or "FUNCTION" for routines, so callers need not parse Comment.
	RoutineType string `json:"routineType,omitempty"`
}

type CheckConstraintMeta struct {
	Name       string `json:"name"`
	Clause     string `json:"clause"`
	IsEnforced *bool  `json:"isEnforced,omitempty"`
}

type TriggerMeta struct {
	Name       string `json:"name"`
	Timing     string `json:"timing"`
	Event      string `json:"event"`
	Statement  string `json:"statement"`
	Definition string `json:"definition,omitempty"`
	Condition  string `json:"condition,omitempty"`
}

type ProjectionMeta struct {
	Name  string `json:"name"`
	Query string `json:"query"`
}

type PartitionMeta struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Expression  string `json:"expression"`
	Description string `json:"description"`
	RowEstimate int64  `json:"rowEstimate"`
}

type TableStructure struct {
	Schema            string                `json:"schema"`
	Name              string                `json:"name"`
	Columns           []ColumnMeta          `json:"columns"`
	PrimaryKeys       []string              `json:"primaryKeys"`
	ForeignKeys       []ForeignKeyMeta      `json:"foreignKeys"`
	Indexes           []IndexMeta           `json:"indexes"`
	CheckConstraints  []CheckConstraintMeta `json:"checkConstraints,omitempty"`
	Triggers          []TriggerMeta         `json:"triggers,omitempty"`
	Projections       []ProjectionMeta      `json:"projections,omitempty"`
	Partitions        []PartitionMeta       `json:"partitions,omitempty"`
	DDL               string                `json:"ddl"`
	Engine            string                `json:"engine,omitempty"`
	Collation         string                `json:"collation,omitempty"`
	Comment           string                `json:"comment,omitempty"`
	RowFormat         string                `json:"rowFormat,omitempty"`
	AutoIncrement     *int64                `json:"autoIncrement,omitempty"`
	DataFreeBytes     *int64                `json:"dataFreeBytes,omitempty"`
	IsUpdatable       *bool                 `json:"isUpdatable,omitempty"`
	SecurityType      string                `json:"securityType,omitempty"`
	ViewDefiner       string                `json:"viewDefiner,omitempty"`
	SortingKey        string                `json:"sortingKey,omitempty"`
	PrimaryKeyExpr    string                `json:"primaryKeyExpr,omitempty"`
	PartitionKey      string                `json:"partitionKey,omitempty"`
	SamplingKey       string                `json:"samplingKey,omitempty"`
	TableTTL          string                `json:"tableTtl,omitempty"`
	Settings          string                `json:"settings,omitempty"`
	SupportsMutations bool                  `json:"supportsMutations,omitempty"`
}

type QueryRequest struct {
	ExecutionID  string `json:"executionId"`
	ConnectionID string `json:"connectionId"`
	TabID        string `json:"tabId,omitempty"`
	Database     string `json:"database"`
	Schema       string `json:"schema"`
	SQL          string `json:"sql"`
	Limit        int    `json:"limit"`
	Offset       int    `json:"offset"`
	// SkipHistory keeps the statement out of the query history. UI-internal queries such as the
	// activity monitor refresh and account management set it.
	SkipHistory    bool `json:"skipHistory,omitempty"`
	TimeoutSeconds int  `json:"timeoutSeconds,omitempty"`
}

type StatementResult struct {
	SQL          string       `json:"sql"`
	Columns      []ColumnMeta `json:"columns"`
	Rows         [][]any      `json:"rows"`
	RowsAffected int64        `json:"rowsAffected"`
	LastInsertID int64        `json:"lastInsertId,omitempty"`
	ElapsedMs    int64        `json:"elapsedMs"`
	HasMore      bool         `json:"hasMore"`
	Error        string       `json:"error,omitempty"`
	Warnings     []string     `json:"warnings,omitempty"`
}

type QueryExecutionStats struct {
	ReadRows        uint64 `json:"readRows,omitempty"`
	ReadBytes       uint64 `json:"readBytes,omitempty"`
	WrittenRows     uint64 `json:"writtenRows,omitempty"`
	MemoryUsage     uint64 `json:"memoryUsage,omitempty"`
	TotalRowsToRead uint64 `json:"totalRowsToRead,omitempty"`
}

type QueryResult struct {
	ExecutionID  string               `json:"executionId"`
	Columns      []ColumnMeta         `json:"columns"`
	Rows         [][]any              `json:"rows"`
	RowsAffected int64                `json:"rowsAffected"`
	ElapsedMs    int64                `json:"elapsedMs"`
	HasMore      bool                 `json:"hasMore"`
	IsEditable   bool                 `json:"isEditable"`
	SourceSchema string               `json:"sourceSchema"`
	SourceTable  string               `json:"sourceTable"`
	PrimaryKeys  []string             `json:"primaryKeys"`
	Error        string               `json:"error,omitempty"`
	Results        []StatementResult    `json:"results,omitempty"`
	Stats          *QueryExecutionStats `json:"stats,omitempty"`
	ActiveDatabase string               `json:"activeDatabase,omitempty"`
	SessionReset   bool                 `json:"sessionReset,omitempty"`
	TxClosed       bool                 `json:"txClosed,omitempty"`
}

type RowChange struct {
	Type       string         `json:"type"` // "insert" | "update" | "delete"
	PrimaryKey map[string]any `json:"primaryKey"`
	Changes    map[string]any `json:"changes"`
}

// ServerInfo describes the connected database server's flavor, version, and runtime capabilities.
type ServerInfo struct {
	Flavor                    string `json:"flavor"`
	Version                   string `json:"version"`
	Major                     int    `json:"major"`
	Minor                     int    `json:"minor"`
	Patch                     int    `json:"patch"`
	VersionComment            string `json:"versionComment,omitempty"`
	SQLMode                   string `json:"sqlMode,omitempty"`
	TimeZone                  string `json:"timeZone,omitempty"`
	SystemTimeZone            string `json:"systemTimeZone,omitempty"`
	CharacterSetServer        string `json:"characterSetServer,omitempty"`
	CollationServer           string `json:"collationServer,omitempty"`
	LowerCaseTableNames       int    `json:"lowerCaseTableNames,omitempty"`
	ExplicitDefaultsTimestamp bool   `json:"explicitDefaultsForTimestamp,omitempty"`
	PerformanceSchema         bool   `json:"performanceSchema,omitempty"`
	SupportsExplainTree       bool   `json:"supportsExplainTree,omitempty"`
	SupportsExplainAnalyze    bool   `json:"supportsExplainAnalyze,omitempty"`
	SupportsCheckConstraints  bool   `json:"supportsCheckConstraints,omitempty"`
	SupportsFunctionalIndexes bool   `json:"supportsFunctionalIndexes,omitempty"`
	SupportsInvisibleColumns  bool   `json:"supportsInvisibleColumns,omitempty"`
	SupportsRoles             bool   `json:"supportsRoles,omitempty"`
	SupportsSequences         bool   `json:"supportsSequences,omitempty"`
	SupportsReturning         bool   `json:"supportsReturning,omitempty"`
	SupportsIgnoredIndexes    bool   `json:"supportsIgnoredIndexes,omitempty"`
}

// ServerInfoProvider is optionally implemented by drivers that detect server version and flavor.
type ServerInfoProvider interface {
	ServerInfo(ctx context.Context) (*ServerInfo, error)
}

// ParseVersionTriplet extracts the first major.minor.patch numeric triplet from a version string.
func ParseVersionTriplet(raw string) (major, minor, patch int) {
	var nums [3]int
	idx := 0
	cur := 0
	inNum := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= '0' && c <= '9' {
			cur = cur*10 + int(c-'0')
			inNum = true
		} else if inNum {
			nums[idx] = cur
			idx++
			cur = 0
			inNum = false
			if idx == 3 {
				break
			}
		}
	}
	if inNum && idx < 3 {
		nums[idx] = cur
	}
	return nums[0], nums[1], nums[2]
}

// RowStreamer is optionally implemented by drivers that stream query rows without OFFSET paging.
type RowStreamer interface {
	StreamQuery(ctx context.Context, req QueryRequest, onRow func(cols []ColumnMeta, row []any) error) error
}

// TxDriver is optionally implemented by relational SQL drivers that support explicit transactions.
type TxDriver interface {
	BeginTx(ctx context.Context, database string) (*sql.Tx, error)
}

type DatabaseDriver interface {
	Ping(ctx context.Context) error
	Close() error

	// Introspection
	ListDatabases(ctx context.Context) ([]string, error)
	ListSchemas(ctx context.Context, database string) ([]string, error)
	ListObjects(ctx context.Context, database, schema string) ([]ObjectSummary, error)
	GetTableStructure(ctx context.Context, database, schema, table string) (*TableStructure, error)

	// Execution & Staged Changes
	Execute(ctx context.Context, req QueryRequest) (*QueryResult, error)
	ApplyChanges(ctx context.Context, database, schema, table string, changes []RowChange) (int64, error)
	GenerateDMLPreview(database, schema, table string, changes []RowChange) ([]string, error)
}
