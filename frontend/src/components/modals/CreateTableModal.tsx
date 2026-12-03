import React, { useState, useEffect, useMemo, useRef } from 'react';
import { getDefaultSchema } from '../../utils/driverCapabilities';
import {
  X,
  Table,
  Plus,
  Minus,
  Trash2,
  Key,
  ArrowUp,
  ArrowDown,
  Code,
  FileCode,
  Check,
  AlertCircle,
  Copy,
  Sparkles,
  Database,
  ChevronDown,
  ChevronRight,
  Pencil,
  Save,
  RefreshCw,
  GripVertical,
  HelpCircle,
  Folder,
  FolderOpen,
  MoreHorizontal,
  Hash,
  Server,
  Zap,
  Link2,
} from 'lucide-react';
import { ConnectionConfig, ColumnMeta, CheckConstraintMeta, ForeignKeyMeta, TriggerMeta, resolveConnectionEnv } from '../../types/domain';
import { quoteSqlIdentifier } from '../../utils/sqlIdentifier';
import { sqliteQuoteIdentifier } from '../../utils/sqliteSql';
import { detectPgVectorColumnKind, getOpclassFor, getMaxIndexDimsForKind } from '../../utils/pgvector';
import { IndexMeta } from '../../../bindings/dhub/internal/driver/models';
import { QueryService, SchemaService } from '../../../bindings/dhub/internal/services';
import { alertSuccess, alertError, alertWarning } from '../../stores/useAlertStore';
import { useWorkbenchStore } from '../../stores/useWorkbenchStore';
import { useConnectionStore } from '../../stores/useConnectionStore';
import { QdrantCreateCollectionModal } from './QdrantCreateCollectionModal';
import { QdrantCollectionModal } from './QdrantCollectionModal';
import { ElasticsearchCreateIndexModal } from './ElasticsearchCreateIndexModal';
import { ElasticsearchIndexModal } from './ElasticsearchIndexModal';
import { MongoCreateCollectionModal } from './MongoCreateCollectionModal';
import { MongoCollectionModal } from './MongoCollectionModal';

const qMy = (name: string) => quoteSqlIdentifier('mysql', name);
const qMs = (name: string) => quoteSqlIdentifier('mssql', name);
const qOr = (name: string) => quoteSqlIdentifier('oracle', name);

// Column lists of a foreign key. A composite key read from the server keeps all its columns until the
// user changes the first column or its reference, at which point it becomes a single-column key.
function fkColumnLists(fk: ForeignKeyDefinition): { cols: string[]; refs: string[] } {
  const first = fk.columnName.trim();
  const firstRef = fk.refColumn.trim();
  if (fk.columns && fk.columns.length > 1 && fk.columns[0] === first && fk.refColumns?.[0] === firstRef) {
    return { cols: fk.columns, refs: fk.refColumns };
  }
  return { cols: [first], refs: [firstRef] };
}


export interface ColumnDefinition {
  id: string;
  name: string;
  originalName?: string;
  dataType: string;
  lengthOrValues: string;
  arraySuffix?: string;
  isPrimaryKey: boolean;
  isAutoIncrement: boolean;
  isNotNull: boolean;
  defaultValue: string;
  comment: string;
  columnKind?: 'NORMAL' | 'VIRTUAL' | 'STORED';
  onUpdate?: string;
  isUnsigned?: boolean;
  isZerofill?: boolean;
}

export interface IndexColumnConfig {
  name: string;
  order: 'ASC' | 'DESC';
  length?: string;
}

export interface IndexDefinition {
  id: string;
  name: string;
  originalName?: string;
  type: 'INDEX' | 'UNIQUE' | 'FULLTEXT' | 'SPATIAL';
  method: string;
  columns: IndexColumnConfig[];
  comment?: string;
  opclass?: string;
  withM?: string;
  withEfConstruction?: string;
  withLists?: string;
  quantization?: 'none' | 'halfvec' | 'binary';
  whereClause?: string;
  concurrently?: boolean;
}

export interface CheckConstraintDefinition {
  id: string;
  name: string;
  originalName?: string;
  clause: string;
}

export interface ForeignKeyDefinition {
  id: string;
  name: string;
  originalName?: string;
  columnName: string;
  refSchema: string;
  refTable: string;
  refColumn: string;
  onUpdate: string;
  onDelete: string;
  // Composite key read from the server (MySQL / MariaDB). The editor edits one column, but the
  // generated DDL keeps every column until the user changes the column or reference column.
  columns?: string[];
  refColumns?: string[];
}

export interface TriggerDefinition {
  id: string;
  name: string;
  originalName?: string;
  timing: string;
  event: string;
  statement: string;
}

export interface CreateTableModalProps {
  isOpen: boolean;
  mode?: 'create' | 'edit';
  initialTableName?: string;
  connection: ConnectionConfig | null;
  database: string;
  schema?: string;
  onClose: () => void;
  onTableCreated?: (tableName: string) => void;
  onTableUpdated?: (tableName: string) => void;
}

interface TypeGroup {
  group: string;
  types: string[];
}

const MYSQL_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Numeric',
    types: ['INT', 'BIGINT', 'TINYINT', 'SMALLINT', 'MEDIUMINT', 'DECIMAL', 'FLOAT', 'DOUBLE'],
  },
  {
    group: 'String / Text',
    types: ['VARCHAR', 'CHAR', 'TEXT', 'MEDIUMTEXT', 'LONGTEXT', 'TINYTEXT', 'ENUM', 'SET'],
  },
  {
    group: 'Date / Time',
    types: ['DATETIME', 'TIMESTAMP', 'DATE', 'TIME', 'YEAR'],
  },
  {
    group: 'Boolean / Logical',
    types: ['BOOLEAN', 'BIT'],
  },
  {
    group: 'JSON / Binary',
    types: ['JSON', 'BLOB', 'LONGBLOB', 'BINARY', 'VARBINARY'],
  },
];

const MARIADB_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Numeric',
    types: ['INT', 'BIGINT', 'TINYINT', 'SMALLINT', 'MEDIUMINT', 'DECIMAL', 'FLOAT', 'DOUBLE'],
  },
  {
    group: 'String / Text',
    types: ['VARCHAR', 'CHAR', 'TEXT', 'MEDIUMTEXT', 'LONGTEXT', 'TINYTEXT', 'ENUM', 'SET'],
  },
  {
    group: 'Date / Time',
    types: ['DATETIME', 'TIMESTAMP', 'DATE', 'TIME', 'YEAR'],
  },
  {
    group: 'Boolean / Logical',
    types: ['BOOLEAN', 'BIT'],
  },
  {
    group: 'MariaDB Native (UUID / Network / Vector)',
    types: ['UUID', 'INET4', 'INET6', 'VECTOR'],
  },
  {
    group: 'JSON / Binary',
    types: ['JSON', 'BLOB', 'LONGBLOB', 'BINARY', 'VARBINARY'],
  },
];

const POSTGRES_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Numeric',
    types: ['INTEGER', 'BIGINT', 'SMALLINT', 'NUMERIC', 'DECIMAL', 'REAL', 'DOUBLE PRECISION', 'SERIAL', 'BIGSERIAL', 'SMALLSERIAL', 'MONEY', 'OID'],
  },
  {
    group: 'String / Text',
    types: ['VARCHAR', 'TEXT', 'CHAR', 'CITEXT'],
  },
  {
    group: 'Date / Time',
    types: ['TIMESTAMPTZ', 'TIMESTAMP', 'DATE', 'TIME', 'TIMETZ', 'INTERVAL'],
  },
  {
    group: 'Boolean',
    types: ['BOOLEAN'],
  },
  {
    group: 'JSON / UUID / Binary',
    types: ['JSONB', 'JSON', 'UUID', 'BYTEA'],
  },
  {
    group: 'Network / Geo / Range',
    types: ['INET', 'CIDR', 'MACADDR', 'POINT', 'LINE', 'BOX', 'POLYGON', 'INT4RANGE', 'INT8RANGE', 'NUMRANGE', 'TSRANGE', 'TSTZRANGE', 'DATERANGE', 'TSVECTOR'],
  },
  {
    group: 'Arrays',
    types: ['TEXT[]', 'INTEGER[]', 'BIGINT[]', 'UUID[]', 'JSONB[]'],
  },
  {
    group: 'Vector (pgvector)',
    types: ['vector(1536)', 'vector(768)', 'vector(384)', 'halfvec(1536)', 'sparsevec(1000)', 'bit(1536)'],
  },
];

function formatPgDefaultExpr(val: string): string {
  const trimmed = val.trim();
  if (!trimmed) return '';
  const upper = trimmed.toUpperCase();
  if (
    upper === 'CURRENT_TIMESTAMP' ||
    upper === 'CURRENT_DATE' ||
    upper === 'CURRENT_TIME' ||
    upper === 'LOCALTIMESTAMP' ||
    upper === 'LOCALTIME' ||
    upper === 'NULL' ||
    upper === 'TRUE' ||
    upper === 'FALSE' ||
    !isNaN(Number(trimmed)) ||
    (trimmed.startsWith("'") && trimmed.endsWith("'")) ||
    trimmed.includes('(') ||
    trimmed.includes('::') ||
    upper.startsWith('ARRAY[')
  ) {
    return trimmed;
  }
  return `'${trimmed.replace(/'/g, "''")}'`;
}

function formatMssqlDefaultExpr(val: string): string {
  const trimmed = val.trim();
  if (!trimmed) return '';
  const upper = trimmed.toUpperCase();
  const tsqlFuncs = new Set([
    'GETDATE()',
    'GETUTCDATE()',
    'SYSDATETIME()',
    'SYSUTCDATETIME()',
    'SYSDATETIMEOFFSET()',
    'NEWID()',
    'NEWSEQUENTIALID()',
    'CURRENT_TIMESTAMP',
  ]);
  if (
    tsqlFuncs.has(upper) ||
    upper === 'NULL' ||
    !isNaN(Number(trimmed)) ||
    trimmed.startsWith('(') ||
    /^[A-Za-z_][\w.]*\s*\(.*\)$/.test(trimmed) ||
    (trimmed.startsWith("'") && trimmed.endsWith("'")) ||
    (trimmed.startsWith("N'") && trimmed.endsWith("'"))
  ) {
    return trimmed;
  }
  return `N'${trimmed.replace(/'/g, "''")}'`;
}

function buildMssqlExtendedPropStmt(
  action: 'add' | 'update' | 'drop',
  schema: string,
  table: string,
  value: string,
  column?: string
): string {
  const esc = (s: string) => s.replace(/'/g, "''");
  const proc =
    action === 'add'
      ? 'sys.sp_addextendedproperty'
      : action === 'update'
      ? 'sys.sp_updateextendedproperty'
      : 'sys.sp_dropextendedproperty';
  const parts: string[] = [`@name=N'MS_Description'`];
  if (action !== 'drop') {
    parts.push(`@value=N'${esc(value)}'`);
  }
  parts.push(
    `@level0type=N'SCHEMA'`,
    `@level0name=N'${esc(schema || 'dbo')}'`,
    `@level1type=N'TABLE'`,
    `@level1name=N'${esc(table)}'`
  );
  if (column) {
    parts.push(`@level2type=N'COLUMN'`, `@level2name=N'${esc(column)}'`);
  }
  return `EXEC ${proc} ${parts.join(', ')};`;
}

const SQLITE_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Standard Types',
    types: ['INTEGER', 'TEXT', 'REAL', 'BLOB', 'NUMERIC'],
  },
  {
    group: 'Common Types',
    types: ['VARCHAR', 'DATETIME', 'BOOLEAN'],
  },
];

const MSSQL_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Numeric',
    types: ['INT', 'BIGINT', 'SMALLINT', 'TINYINT', 'DECIMAL', 'NUMERIC', 'FLOAT', 'REAL', 'MONEY'],
  },
  {
    group: 'String / Unicode',
    types: ['NVARCHAR', 'VARCHAR', 'NCHAR', 'CHAR', 'TEXT', 'NTEXT'],
  },
  {
    group: 'Date / Time',
    types: ['DATETIME2', 'DATETIME', 'DATETIMEOFFSET', 'DATE', 'TIME'],
  },
  {
    group: 'Boolean / UUID / Binary',
    types: ['BIT', 'UNIQUEIDENTIFIER', 'VARBINARY', 'BINARY'],
  },
];

const ORACLE_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Numeric',
    types: ['NUMBER', 'INTEGER', 'FLOAT', 'BINARY_FLOAT', 'BINARY_DOUBLE'],
  },
  {
    group: 'String / Text',
    types: ['VARCHAR2', 'NVARCHAR2', 'CHAR', 'NCHAR', 'CLOB', 'NCLOB'],
  },
  {
    group: 'Date / Time',
    types: ['DATE', 'TIMESTAMP', 'TIMESTAMP WITH TIME ZONE'],
  },
  {
    group: 'Binary / RAW',
    types: ['RAW', 'BLOB'],
  },
];

const CLICKHOUSE_TYPE_GROUPS: TypeGroup[] = [
  {
    group: 'Integer',
    types: ['Int8', 'Int16', 'Int32', 'Int64', 'UInt8', 'UInt16', 'UInt32', 'UInt64'],
  },
  {
    group: 'Float / Decimal',
    types: ['Float32', 'Float64', 'Decimal'],
  },
  {
    group: 'String / UUID / Enum',
    types: ['String', 'FixedString', 'UUID', 'LowCardinality(String)'],
  },
  {
    group: 'Date / Time',
    types: ['Date', 'Date32', 'DateTime', 'DateTime64'],
  },
  {
    group: 'Boolean / Complex',
    types: ['Bool', 'JSON', 'Array(String)'],
  },
];

interface CustomSelectOption {
  value: string;
  label: string;
}

interface CustomSelectProps {
  value: string;
  onChange: (value: string) => void;
  options: CustomSelectOption[];
  className?: string;
}

const CustomSelect: React.FC<CustomSelectProps> = ({ value, onChange, options, className = '' }) => {
  const [isOpen, setIsOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setIsOpen(false);
      }
    };
    if (isOpen) {
      document.addEventListener('mousedown', handleClickOutside);
    }
    return () => {
      document.removeEventListener('mousedown', handleClickOutside);
    };
  }, [isOpen]);

  const selectedOption = options.find((o) => o.value === value) || { value, label: value };

  return (
    <div className={`relative ${className}`} ref={containerRef}>
      <button
        type="button"
        onClick={() => setIsOpen(!isOpen)}
        className="w-full h-7 rounded bg-[#2b2d30] hover:bg-[#323438] border border-[#393b40] hover:border-[#4b4e54] px-2.5 text-xs font-mono text-[#dfe1e5] flex items-center justify-between gap-1.5 transition-colors cursor-pointer select-none"
      >
        <span className="truncate">{selectedOption.label}</span>
        <ChevronDown
          className={`h-3 w-3 text-[#999ca3] shrink-0 transition-transform duration-150 ${
            isOpen ? 'rotate-180 text-[#3574f0]' : ''
          }`}
        />
      </button>

      {isOpen && (
        <div className="absolute top-full left-0 mt-1 min-w-full rounded border border-[#393b40] bg-[#2b2d30] shadow-2xl p-1 z-50 animate-in fade-in duration-100">
          {options.map((opt) => {
            const isSelected = opt.value === value;
            return (
              <div
                key={opt.value}
                onClick={() => {
                  onChange(opt.value);
                  setIsOpen(false);
                }}
                className={`flex items-center justify-between px-2.5 py-1.5 rounded text-xs font-mono transition-colors cursor-pointer ${
                  isSelected
                    ? 'bg-[#3574f0] text-white font-semibold'
                    : 'text-[#dfe1e5] hover:bg-[#35373c] hover:text-white'
                }`}
              >
                <span>{opt.label}</span>
                {isSelected && <Check className="h-3 w-3 text-white shrink-0" />}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
};

interface CustomTypeSelectProps {
  value: string;
  onChange: (newType: string) => void;
  typeGroups: TypeGroup[];
}

const CustomTypeSelect: React.FC<CustomTypeSelectProps> = ({ value, onChange, typeGroups }) => {
  const [isOpen, setIsOpen] = useState(false);
  const [filterText, setFilterText] = useState('');
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setIsOpen(false);
      }
    };
    if (isOpen) {
      document.addEventListener('mousedown', handleClickOutside);
    }
    return () => {
      document.removeEventListener('mousedown', handleClickOutside);
    };
  }, [isOpen]);

  const filteredGroups = useMemo(() => {
    if (!filterText.trim()) return typeGroups;
    const query = filterText.trim().toUpperCase();
    return typeGroups
      .map((g) => ({
        group: g.group,
        types: g.types.filter((t) => t.toUpperCase().includes(query)),
      }))
      .filter((g) => g.types.length > 0);
  }, [typeGroups, filterText]);

  return (
    <div className="relative w-full" ref={containerRef}>
      <button
        type="button"
        onClick={() => {
          setIsOpen(!isOpen);
          setFilterText('');
        }}
        className="w-full h-7 rounded bg-[#2b2d30] hover:bg-[#323438] border border-[#393b40] hover:border-[#4b4e54] px-2.5 text-xs font-mono text-[#cf8e6d] flex items-center justify-between gap-1 transition-colors cursor-pointer select-none font-semibold"
        title="Select Data Type"
      >
        <span className="truncate">{value ? value.toLowerCase() : 'select type'}</span>
        <ChevronDown
          className={`h-3 w-3 text-[#999ca3] shrink-0 transition-transform duration-150 ${
            isOpen ? 'rotate-180 text-[#3574f0]' : ''
          }`}
        />
      </button>

      {isOpen && (
        <div className="absolute left-0 top-full mt-1 w-64 max-h-72 overflow-y-auto rounded border border-[#393b40] bg-[#2b2d30] shadow-2xl p-1 z-50 animate-in fade-in duration-100">
          <div className="p-1 pb-1.5 border-b border-[#393b40] sticky top-0 bg-[#2b2d30] z-10">
            <input
              type="text"
              autoFocus
              value={filterText}
              onChange={(e) => setFilterText(e.target.value)}
              placeholder="Search type..."
              className="w-full h-6 px-2 text-[11px] font-mono rounded bg-[#1e1f22] border border-[#393b40] text-[#dfe1e5] placeholder-[#6f737a] focus:border-[#3574f0] focus:outline-none"
              onClick={(e) => e.stopPropagation()}
            />
          </div>

          <div className="py-1">
            {filteredGroups.length === 0 ? (
              <div className="px-3 py-2 text-xs text-[#6f737a] italic text-center">
                No matching type
              </div>
            ) : (
              filteredGroups.map((grp) => (
                <div key={grp.group} className="mb-1.5 last:mb-0">
                  <div className="px-2 py-0.5 text-[10px] font-bold uppercase tracking-wider text-[#999ca3] bg-[#1e1f22] rounded mb-0.5 select-none">
                    {grp.group}
                  </div>
                  <div className="space-y-0.5">
                    {grp.types.map((t) => {
                      const isSelected = t.toUpperCase() === value.toUpperCase();
                      return (
                        <div
                          key={t}
                          onClick={() => {
                            onChange(t);
                            setIsOpen(false);
                          }}
                          className={`flex items-center justify-between px-2 py-1 rounded text-xs font-mono cursor-pointer transition-colors ${
                            isSelected
                              ? 'bg-[#3574f0] text-white font-bold'
                              : 'text-[#cf8e6d] hover:bg-[#35373c] hover:text-white'
                          }`}
                        >
                          <span>{t.toLowerCase()}</span>
                          {isSelected && <Check className="h-3 w-3 text-white shrink-0" />}
                        </div>
                      );
                    })}
                  </div>
                </div>
              ))
            )}
          </div>
        </div>
      )}
    </div>
  );
};

export function parsePgColumnType(typeStr: string): { baseType: string; lengthOrValues: string; arraySuffix: string } {
  if (!typeStr) return { baseType: 'VARCHAR', lengthOrValues: '255', arraySuffix: '' };
  let s = typeStr.trim();
  let arraySuffix = '';
  const arrMatch = s.match(/((?:\[\])+)$/);
  if (arrMatch) {
    arraySuffix = arrMatch[1];
    s = s.slice(0, -arraySuffix.length).trim();
  }
  const parenMatch = s.match(/^(.+?)\s*\(([^)]*)\)\s*(.*)$/);
  if (parenMatch) {
    const base = (parenMatch[1].trim() + (parenMatch[3].trim() ? ' ' + parenMatch[3].trim() : '')).toUpperCase();
    return { baseType: base, lengthOrValues: parenMatch[2].trim(), arraySuffix };
  }
  return { baseType: s.toUpperCase(), lengthOrValues: '', arraySuffix };
}

export function buildPgFullType(base: string, len: string, arr = ''): string {
  const b = base.trim().toUpperCase();
  const l = len.trim();
  const m = b.match(/^(TIMESTAMP|TIME)\s+(WITH|WITHOUT)\s+TIME\s+ZONE$/);
  if (m && l) return `${m[1]}(${l}) ${m[2]} TIME ZONE${arr}`;
  if (/^INTERVAL\b/.test(b) && l) return `${b}(${l})${arr}`;
  return l ? `${b}(${l})${arr}` : `${b}${arr}`;
}

export function normalizePgType(typeStr: string): string {
  let s = (typeStr || '').trim().toLowerCase().replace(/\s+/g, ' ');
  let arr = '';
  const arrMatch = s.match(/((?:\[\])+)$/);
  if (arrMatch) {
    arr = arrMatch[1];
    s = s.slice(0, -arr.length).trim();
  }
  const aliases: Record<string, string> = {
    timestamptz: 'timestamp with time zone',
    timestamp: 'timestamp without time zone',
    timetz: 'time with time zone',
    time: 'time without time zone',
    varchar: 'character varying',
    int: 'integer',
    int4: 'integer',
    int8: 'bigint',
    int2: 'smallint',
    float8: 'double precision',
    float4: 'real',
    bool: 'boolean',
  };
  s = aliases[s] || s;
  s = s
    .replace(/^timestamptz\s*\(/, 'timestamp(')
    .replace(/^varchar\s*\(/, 'character varying(')
    .replace(/^timestamp\s*\(([^)]+)\)\s*without time zone$/, 'timestamp($1)')
    .replace(/^time\s*\(([^)]+)\)\s*without time zone$/, 'time($1)');
  return `${s}${arr}`;
}

export function parseMySqlColumnType(typeStr: string): {
  baseType: string;
  lengthOrValues: string;
  isUnsigned: boolean;
  isZerofill: boolean;
} {
  if (!typeStr) return { baseType: 'VARCHAR', lengthOrValues: '255', isUnsigned: false, isZerofill: false };
  const clean = typeStr.trim();
  const parenIdx = clean.indexOf('(');
  if (parenIdx !== -1) {
    const closeParenIdx = clean.lastIndexOf(')');
    const base = clean.substring(0, parenIdx).trim().toUpperCase();
    const lenOrVals = closeParenIdx > parenIdx ? clean.substring(parenIdx + 1, closeParenIdx).trim() : '';
    const trailing = closeParenIdx > parenIdx ? clean.substring(closeParenIdx + 1).trim() : '';
    const isUnsigned = /\bUNSIGNED\b/i.test(trailing) || /\bUNSIGNED\b/i.test(base);
    const isZerofill = /\bZEROFILL\b/i.test(trailing) || /\bZEROFILL\b/i.test(base);
    const cleanBase = base.replace(/\b(UNSIGNED|ZEROFILL)\b/gi, '').replace(/\s+/g, ' ').trim();
    return { baseType: cleanBase, lengthOrValues: lenOrVals, isUnsigned, isZerofill };
  }
  const isUnsigned = /\bUNSIGNED\b/i.test(clean);
  const isZerofill = /\bZEROFILL\b/i.test(clean);
  const stripped = clean.replace(/\b(UNSIGNED|ZEROFILL)\b/gi, '').replace(/\s+/g, ' ').trim();
  const parts = stripped.split(/\s+/);
  return { baseType: (parts[0] || 'VARCHAR').toUpperCase(), lengthOrValues: '', isUnsigned, isZerofill };
}

function buildMySqlFullType(col: {
  dataType: string;
  lengthOrValues: string;
  isUnsigned?: boolean;
  isZerofill?: boolean;
}): string {
  const parsed = parseMySqlColumnType(col.dataType);
  const len = col.lengthOrValues.trim() || parsed.lengthOrValues;
  const unsigned = Boolean(col.isUnsigned) || parsed.isUnsigned;
  const zerofill = Boolean(col.isZerofill) || parsed.isZerofill;
  let t = parsed.baseType;
  if (len) t += `(${len})`;
  if (unsigned) t += ' UNSIGNED';
  if (zerofill) t += ' ZEROFILL';
  return t;
}

function parseColumnType(typeStr: string): { baseType: string; lengthOrValues: string } {
  if (!typeStr) return { baseType: 'VARCHAR', lengthOrValues: '255' };
  const clean = typeStr.trim();
  const parenIdx = clean.indexOf('(');
  if (parenIdx !== -1) {
    const closeParenIdx = clean.lastIndexOf(')');
    const base = clean.substring(0, parenIdx).trim().toUpperCase();
    const lenOrVals = closeParenIdx > parenIdx ? clean.substring(parenIdx + 1, closeParenIdx).trim() : '';
    return { baseType: base, lengthOrValues: lenOrVals };
  }
  const parts = clean.split(/\s+/);
  return { baseType: parts[0].toUpperCase(), lengthOrValues: '' };
}

function generateTriggerDDL({
  driver,
  database,
  targetSchema,
  tableName,
  trigger,
}: {
  driver: string;
  database?: string;
  targetSchema?: string;
  tableName: string;
  trigger: TriggerDefinition;
}): string {
  const trgName = trigger.name.trim() || `trg_${tableName}_${trigger.event.toLowerCase().replace(/\s+/g, '_')}`;
  const timing = (trigger.timing || 'BEFORE').toUpperCase();
  const event = (trigger.event || 'INSERT').toUpperCase();
  const body = trigger.statement.trim();

  if (driver === 'mysql' || driver === 'mariadb') {
    const dbPrefix = database && database !== 'main' ? `${qMy(database)}.` : '';
    const actionBody = body || 'BEGIN\n  -- trigger body\nEND';
    return `CREATE TRIGGER ${dbPrefix}${qMy(trgName)} ${timing} ${event} ON ${dbPrefix}${qMy(tableName)}\nFOR EACH ROW\n${actionBody};`;
  } else if (driver === 'postgres') {
    const schemaPrefix = targetSchema ? `"${targetSchema}".` : '';
    const actionBody = body
      ? /^EXECUTE\s+/i.test(body)
        ? body
        : `EXECUTE FUNCTION ${body}`
      : 'EXECUTE FUNCTION trigger_function()';
    return `CREATE TRIGGER "${trgName}" ${timing} ${event} ON ${schemaPrefix}"${tableName}"\nFOR EACH ROW\n${actionBody};`;
  } else if (driver === 'mssql') {
    const schemaPrefix = targetSchema ? `${qMs(targetSchema)}.` : '';
    const actionBody = body || 'BEGIN\n  SET NOCOUNT ON;\nEND';
    return `CREATE TRIGGER ${schemaPrefix}${qMs(trgName)} ON ${schemaPrefix}${qMs(tableName)}\n${timing} ${event}\nAS\n${actionBody};`;
  } else {
    // SQLite
    const qi = sqliteQuoteIdentifier;
    const actionBody = body
      ? /^BEGIN\b/i.test(body)
        ? body
        : `BEGIN\n  ${body};\nEND`
      : 'BEGIN\n  -- trigger body\nEND';
    return `CREATE TRIGGER ${qi(trgName)} ${timing} ${event} ON ${qi(tableName)}\nFOR EACH ROW\n${actionBody};`;
  }
}

export interface AlterSqlResult {
  sql: string;
  requiresRebuild: boolean;
  rebuildReasons: string[];
  validationErrors: string[];
}

export function generateAlterSql({
  driver,
  database,
  targetSchema,
  initialTableName,
  newTableName,
  originalColumns,
  columns,
  originalIndexes,
  indexes,
  originalCheckConstraints = [],
  checkConstraints = [],
  originalForeignKeys = [],
  foreignKeys = [],
  originalTriggers = [],
  triggers = [],
  originalPrimaryKeys,
  originalTableComment,
  tableComment,
}: {
  driver: string;
  database: string;
  targetSchema: string;
  initialTableName: string;
  newTableName: string;
  originalColumns: ColumnMeta[];
  columns: ColumnDefinition[];
  originalIndexes: IndexMeta[];
  indexes: IndexDefinition[];
  originalCheckConstraints?: CheckConstraintMeta[];
  checkConstraints?: CheckConstraintDefinition[];
  originalForeignKeys?: ForeignKeyMeta[];
  foreignKeys?: ForeignKeyDefinition[];
  originalTriggers?: TriggerMeta[];
  triggers?: TriggerDefinition[];
  originalPrimaryKeys: string[];
  originalTableComment: string;
  tableComment: string;
}): AlterSqlResult {
  const statements: string[] = [];
  const mssqlTriggerStatements: string[] = [];
  const rebuildReasons: string[] = [];
  const validationErrors: string[] = [];
  const cleanTable = newTableName.trim() || initialTableName;
  const isMySQL = driver === 'mysql' || driver === 'mariadb';
  const isPostgres = driver === 'postgres';
  const isMssql = driver === 'mssql';

  const dbPrefix = isMySQL && database && database !== 'main' ? `${qMy(database)}.` : '';
  const schemaPrefix = isPostgres && targetSchema ? `"${targetSchema}".` : '';
  const tableTarget = isMySQL
    ? `${dbPrefix}${qMy(initialTableName)}`
    : isPostgres
    ? `${schemaPrefix}"${initialTableName}"`
    : `"${initialTableName}"`;

  const validNewCols = columns.filter((c) => c.name.trim().length > 0);

  if (isMySQL) {
    // A. Dropped columns
    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${tableTarget} DROP COLUMN ${qMy(orig.name)};`);
      }
    });

    // Track simulated column order in MySQL table
    let currentOrder = originalColumns
      .map((o) => o.name)
      .filter((origName) =>
        validNewCols.some(
          (c) => c.originalName === origName || c.name.trim().toLowerCase() === origName.toLowerCase()
        )
      );

    // B. Added & Changed columns
    validNewCols.forEach((col, idx) => {
      const colName = col.name.trim();
      const kind = col.columnKind || 'NORMAL';
      const isGenerated = kind === 'VIRTUAL' || kind === 'STORED';
      let colDef = `${qMy(colName)} ${buildMySqlFullType(col)}`;
      if (isGenerated && col.defaultValue.trim()) {
        colDef += ` GENERATED ALWAYS AS (${col.defaultValue.trim()}) ${kind}`;
      }
      if (col.isNotNull || col.isPrimaryKey) {
        colDef += ' NOT NULL';
      } else {
        colDef += ' NULL';
      }
      if (col.isAutoIncrement && !isGenerated) {
        colDef += ' AUTO_INCREMENT';
      }
      if (!isGenerated && col.defaultValue.trim()) {
        const val = col.defaultValue.trim();
        if (val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val))) {
          colDef += ` DEFAULT ${val}`;
        } else if (val.startsWith("'") && val.endsWith("'")) {
          colDef += ` DEFAULT ${val}`;
        } else {
          colDef += ` DEFAULT '${val}'`;
        }
      }
      if (!isGenerated && col.onUpdate && col.onUpdate.trim()) {
        colDef += ` ON UPDATE ${col.onUpdate.trim()}`;
      }
      if (col.comment.trim()) {
        colDef += ` COMMENT '${col.comment.trim().replace(/'/g, "\\'")}'`;
      }

      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );

      const positionClause = idx === 0 ? ' FIRST' : ` AFTER ${qMy(validNewCols[idx - 1].name.trim())}`;

      if (!origMatch) {
        statements.push(`ALTER TABLE ${tableTarget} ADD COLUMN ${colDef}${positionClause};`);
        currentOrder.splice(idx, 0, colName);
      } else {
        const origParsed = parseMySqlColumnType(origMatch.dataType);
        const colParsed = parseMySqlColumnType(col.dataType);
        const colLen = col.lengthOrValues.trim() || colParsed.lengthOrValues;
        const colUnsigned = Boolean(col.isUnsigned) || colParsed.isUnsigned;
        const colZerofill = Boolean(col.isZerofill) || colParsed.isZerofill;
        const nameChanged = origMatch.name !== colName;
        const typeChanged =
          origParsed.baseType !== colParsed.baseType ||
          origParsed.lengthOrValues !== colLen ||
          origParsed.isUnsigned !== colUnsigned ||
          origParsed.isZerofill !== colZerofill;
        const nullChanged = origMatch.isNullable === col.isNotNull;
        const autoIncrChanged = Boolean(origMatch.isAutoIncrement) !== Boolean(col.isAutoIncrement);
        // A generated column keeps its expression in defaultValue; compare it through the kind/expression check.
        const defaultChanged = !isGenerated && (origMatch.defaultValue || '') !== col.defaultValue.trim();
        const commentChanged = (origMatch.comment || '') !== col.comment.trim();
        const origKind = origMatch.columnKind === 'VIRTUAL' || origMatch.columnKind === 'STORED' ? origMatch.columnKind : 'NORMAL';
        const origExpr = origKind === 'NORMAL' ? '' : origMatch.generationExpression || '';
        const extraChanged =
          origKind !== kind ||
          (isGenerated && origExpr !== col.defaultValue.trim()) ||
          (origMatch.onUpdate || '').trim() !== (col.onUpdate || '').trim();

        const currentPos = currentOrder.findIndex(
          (name) => name === origMatch.name || name.toLowerCase() === origMatch.name.toLowerCase()
        );
        const positionChanged = currentPos !== idx;

        if (nameChanged || typeChanged || nullChanged || autoIncrChanged || defaultChanged || commentChanged || positionChanged || extraChanged) {
          const posToAppend = positionChanged ? positionClause : '';
          statements.push(`ALTER TABLE ${tableTarget} CHANGE COLUMN ${qMy(origMatch.name)} ${colDef}${posToAppend};`);
          if (currentPos !== -1) {
            currentOrder.splice(currentPos, 1);
          }
          currentOrder.splice(idx, 0, colName);
        } else {
          if (currentPos !== -1 && currentOrder[currentPos] !== colName) {
            currentOrder[currentPos] = colName;
          }
        }
      }
    });

    // C. Primary Keys
    const newPKs = validNewCols.filter((c) => c.isPrimaryKey).map((c) => c.name.trim());
    const origPKs = [...originalPrimaryKeys];
    const pksChanged =
      newPKs.length !== origPKs.length ||
      !newPKs.every((name) => origPKs.includes(name)) ||
      !origPKs.every((name) => newPKs.includes(name));

    if (pksChanged) {
      if (origPKs.length > 0) {
        statements.push(`ALTER TABLE ${tableTarget} DROP PRIMARY KEY;`);
      }
      if (newPKs.length > 0) {
        statements.push(`ALTER TABLE ${tableTarget} ADD PRIMARY KEY (${newPKs.map((k) => `${qMy(k)}`).join(', ')});`);
      }
    }

    // D. Indexes
    const origNonPKIdxs = originalIndexes.filter((idx) => !idx.isPrimary && idx.name !== 'PRIMARY');
    origNonPKIdxs.forEach((origIdx) => {
      const stillExists = indexes.some(
        (idx) => idx.originalName === origIdx.name || idx.name.trim() === origIdx.name
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${tableTarget} DROP INDEX ${qMy(origIdx.name)};`);
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validNewCols.some((nc) => nc.name.trim() === c.name.trim()));
      if (validCols.length === 0) return;

      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;

      const colParts = validCols
        .map((c) => {
          let part = `${qMy(c.name.trim())}`;
          if (c.length && c.length.trim()) part += `(${c.length.trim()})`;
          if (c.order === 'DESC') part += ' DESC';
          return part;
        })
        .join(', ');

      let idxKeyword = 'KEY';
      if (idx.type === 'UNIQUE') idxKeyword = 'UNIQUE KEY';
      else if (idx.type === 'FULLTEXT') idxKeyword = 'FULLTEXT KEY';
      else if (idx.type === 'SPATIAL') idxKeyword = 'SPATIAL KEY';

      let idxDef = `ADD ${idxKeyword} ${qMy(idxName)} (${colParts})`;
      if (idx.method && (idx.method === 'BTREE' || idx.method === 'HASH')) {
        idxDef += ` USING ${idx.method}`;
      }
      if (idx.comment && idx.comment.trim()) {
        idxDef += ` COMMENT '${idx.comment.trim().replace(/'/g, "\\'")}'`;
      }

      const origIdxMatch = origNonPKIdxs.find(
        (o) => o.name === idx.originalName || o.name === idx.name.trim()
      );

      if (!origIdxMatch) {
        statements.push(`ALTER TABLE ${tableTarget} ${idxDef};`);
      } else {
        const colsMatch =
          Boolean(origIdxMatch.columns) &&
          origIdxMatch.columns!.length === validCols.length &&
          origIdxMatch.columns!.every((c, i) => {
            const origLen = origIdxMatch.subParts?.[i] && origIdxMatch.subParts[i] > 0 ? String(origIdxMatch.subParts[i]) : '';
            const origOrder = origIdxMatch.descending?.[i] ? 'DESC' : 'ASC';
            return (
              c === validCols[i].name.trim() &&
              origLen === (validCols[i].length || '').trim() &&
              origOrder === validCols[i].order
            );
          });
        const nameMatch = origIdxMatch.name === idxName;
        const origType: IndexDefinition['type'] = origIdxMatch.isUnique
          ? 'UNIQUE'
          : origIdxMatch.type?.toUpperCase() === 'FULLTEXT'
          ? 'FULLTEXT'
          : origIdxMatch.type?.toUpperCase() === 'SPATIAL'
          ? 'SPATIAL'
          : 'INDEX';
        const typeMatch = origType === idx.type;

        if (!colsMatch || !nameMatch || !typeMatch) {
          statements.push(`ALTER TABLE ${tableTarget} DROP INDEX ${qMy(origIdxMatch.name)};`);
          statements.push(`ALTER TABLE ${tableTarget} ${idxDef};`);
        }
      }
    });

    // E. Check Constraints (MariaDB 10.2.1+ & MySQL 8.0.16+)
    const dropChkKeyword = driver === 'mariadb' ? 'DROP CONSTRAINT' : 'DROP CHECK';
    originalCheckConstraints.forEach((origChk) => {
      const stillExists = checkConstraints.some((c) => c.originalName === origChk.name || c.name.trim() === origChk.name);
      if (!stillExists && origChk.name) {
        statements.push(`ALTER TABLE ${tableTarget} ${dropChkKeyword} ${qMy(origChk.name)};`);
      }
    });

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const origMatch = originalCheckConstraints.find((o) => o.name === chk.originalName || o.name === chk.name.trim());
      const namePart = chk.name.trim() ? `CONSTRAINT ${qMy(chk.name.trim())} ` : '';
      if (!origMatch) {
        statements.push(`ALTER TABLE ${tableTarget} ADD ${namePart}CHECK (${chk.clause.trim()});`);
      } else if (origMatch.clause.trim() !== chk.clause.trim() || origMatch.name !== chk.name.trim()) {
        if (origMatch.name) {
          statements.push(`ALTER TABLE ${tableTarget} ${dropChkKeyword} ${qMy(origMatch.name)};`);
        }
        statements.push(`ALTER TABLE ${tableTarget} ADD ${namePart}CHECK (${chk.clause.trim()});`);
      }
    });

    // F. Foreign Keys
    originalForeignKeys.forEach((origFk) => {
      const stillExists = foreignKeys.some(
        (fk) => fk.originalName === origFk.constraintName || fk.name.trim() === origFk.constraintName
      );
      if (!stillExists && origFk.constraintName) {
        statements.push(`ALTER TABLE ${tableTarget} DROP FOREIGN KEY ${qMy(origFk.constraintName)};`);
      }
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl =
        fk.refSchema.trim() && fk.refSchema.trim() !== database
          ? `${qMy(fk.refSchema.trim())}.${qMy(fk.refTable.trim())}`
          : `${qMy(fk.refTable.trim())}`;
      const fkClause = `ADD CONSTRAINT ${qMy(fkName)} FOREIGN KEY (${fkColumnLists(fk).cols.map(qMy).join(', ')}) REFERENCES ${refTbl} (${fkColumnLists(fk).refs.map(qMy).join(', ')})${
        fk.onDelete ? ` ON DELETE ${fk.onDelete}` : ''
      }${fk.onUpdate ? ` ON UPDATE ${fk.onUpdate}` : ''}`;

      const origMatch = originalForeignKeys.find(
        (o) => o.constraintName === fk.originalName || o.constraintName === fk.name.trim()
      );
      if (!origMatch) {
        statements.push(`ALTER TABLE ${tableTarget} ${fkClause};`);
      } else {
        const changed =
          origMatch.constraintName !== fkName ||
          (origMatch.columns?.length ? origMatch.columns.join(',') : origMatch.columnName) !== fkColumnLists(fk).cols.join(',') ||
          origMatch.refTable !== fk.refTable.trim() ||
          (origMatch.refColumns?.length ? origMatch.refColumns.join(',') : origMatch.refColumn) !== fkColumnLists(fk).refs.join(',') ||
          (origMatch.onUpdate || 'NO ACTION').toUpperCase() !== (fk.onUpdate || 'NO ACTION').toUpperCase() ||
          (origMatch.onDelete || 'NO ACTION').toUpperCase() !== (fk.onDelete || 'NO ACTION').toUpperCase();
        if (changed) {
          statements.push(`ALTER TABLE ${tableTarget} DROP FOREIGN KEY ${qMy(origMatch.constraintName)};`);
          statements.push(`ALTER TABLE ${tableTarget} ${fkClause};`);
        }
      }
    });

    // G. Triggers
    originalTriggers.forEach((origTrg) => {
      const stillExists = triggers.some(
        (t) => t.originalName === origTrg.name || t.name.trim() === origTrg.name
      );
      if (!stillExists && origTrg.name) {
        statements.push(`DROP TRIGGER IF EXISTS ${dbPrefix}${qMy(origTrg.name)};`);
      }
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      const trgName = trg.name.trim() || `trg_${cleanTable}_${trg.event.toLowerCase()}`;
      const origMatch = originalTriggers.find(
        (o) => o.name === trg.originalName || o.name === trg.name.trim()
      );
      if (!origMatch) {
        statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
      } else {
        const changed =
          origMatch.name !== trgName ||
          origMatch.timing.toUpperCase() !== trg.timing.toUpperCase() ||
          origMatch.event.toUpperCase() !== trg.event.toUpperCase() ||
          origMatch.statement.trim() !== trg.statement.trim();
        if (changed) {
          statements.push(`DROP TRIGGER IF EXISTS ${dbPrefix}${qMy(origMatch.name)};`);
          statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
        }
      }
    });

    if (tableComment.trim() !== (originalTableComment || '').trim()) {
      statements.push(`ALTER TABLE ${tableTarget} COMMENT = '${tableComment.trim().replace(/'/g, "\\'")}';`);
    }

    if (cleanTable !== initialTableName) {
      statements.push(`ALTER TABLE ${tableTarget} RENAME TO ${qMy(cleanTable)};`);
    }
  } else if (isPostgres) {
    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${tableTarget} DROP COLUMN "${orig.name}";`);
      }
    });

    validNewCols.forEach((col) => {
      const colName = col.name.trim();
      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );
      const kind = col.columnKind || 'NORMAL';
      const isGenerated = kind === 'STORED';
      const upperType = col.dataType.toUpperCase();
      const isSerial = upperType === 'SERIAL' || upperType === 'BIGSERIAL' || upperType === 'SMALLSERIAL';
      const newFullType = buildPgFullType(col.dataType, col.lengthOrValues, col.arraySuffix || '');
      let colDef = `"${colName}" ${newFullType}`;

      if (!origMatch) {
        if (isGenerated && col.defaultValue.trim()) {
          colDef += ` GENERATED ALWAYS AS (${col.defaultValue.trim()}) STORED`;
        }
        if (col.isNotNull || col.isPrimaryKey) colDef += ' NOT NULL';
        if (col.isAutoIncrement && !isGenerated && !isSerial) {
          colDef += ' GENERATED BY DEFAULT AS IDENTITY';
        }
        if (!isGenerated && !col.isAutoIncrement && col.defaultValue.trim()) {
          colDef += ` DEFAULT ${formatPgDefaultExpr(col.defaultValue)}`;
        }
        statements.push(`ALTER TABLE ${tableTarget} ADD COLUMN ${colDef};`);
      } else {
        const targetColName = origMatch.name !== colName ? colName : origMatch.name;
        if (origMatch.name !== colName) {
          statements.push(`ALTER TABLE ${tableTarget} RENAME COLUMN "${origMatch.name}" TO "${colName}";`);
        }
        if (normalizePgType(origMatch.dataType) !== normalizePgType(newFullType)) {
          statements.push(`ALTER TABLE ${tableTarget} ALTER COLUMN "${targetColName}" TYPE ${newFullType} USING "${targetColName}"::${newFullType};`);
        }
        if (origMatch.isNullable === col.isNotNull) {
          statements.push(
            `ALTER TABLE ${tableTarget} ALTER COLUMN "${targetColName}" ${col.isNotNull ? 'SET NOT NULL' : 'DROP NOT NULL'};`
          );
        }
        const origDef = (origMatch.defaultValue || '').trim();
        const isSerialDefault = Boolean(origMatch.isAutoIncrement && col.isAutoIncrement && /^nextval\s*\(/i.test(origDef));
        const newDef = !isGenerated && !col.isAutoIncrement ? col.defaultValue.trim() : '';
        if (!isSerialDefault && origMatch.defaultKind !== 'IDENTITY_ALWAYS' && origMatch.defaultKind !== 'IDENTITY_BY_DEFAULT' && origMatch.defaultKind !== 'GENERATED_STORED') {
          if (origDef !== newDef) {
            if (!newDef) {
              statements.push(`ALTER TABLE ${tableTarget} ALTER COLUMN "${targetColName}" DROP DEFAULT;`);
            } else {
              statements.push(`ALTER TABLE ${tableTarget} ALTER COLUMN "${targetColName}" SET DEFAULT ${formatPgDefaultExpr(newDef)};`);
            }
          }
        }
      }
    });

    // PostgreSQL Primary Key diff
    const newPkCols = validNewCols.filter((c) => c.isPrimaryKey).map((c) => c.name.trim());
    const pkChanged =
      originalPrimaryKeys.length !== newPkCols.length ||
      originalPrimaryKeys.some((pk, i) => pk !== newPkCols[i]);
    if (pkChanged) {
      if (originalPrimaryKeys.length > 0) {
        const pkIdx = originalIndexes.find((ix) => ix.isPrimary);
        const pkConstraintName = pkIdx?.name || `${initialTableName}_pkey`;
        statements.push(`ALTER TABLE ${tableTarget} DROP CONSTRAINT IF EXISTS "${pkConstraintName}";`);
      }
      if (newPkCols.length > 0) {
        statements.push(`ALTER TABLE ${tableTarget} ADD PRIMARY KEY (${newPkCols.map((c) => `"${c}"`).join(', ')});`);
      }
    }

    // PostgreSQL Indexes diff
    originalIndexes.forEach((origIdx) => {
      if (origIdx.isPrimary) return;
      const stillExists = indexes.some(
        (ix) => ix.originalName === origIdx.name || ix.name.trim() === origIdx.name
      );
      if (!stillExists && origIdx.name) {
        statements.push(`DROP INDEX IF EXISTS ${schemaPrefix}"${origIdx.name}";`);
      }
    });

    const pgValidMethods = ['BTREE', 'HASH', 'GIN', 'GIST', 'BRIN', 'SPGIST', 'HNSW', 'IVFFLAT'];
    const buildPgIndexColsExpr = (idx: IndexDefinition, validCols: IndexColumnConfig[]) => {
      const methodUpper = (idx.method || '').toUpperCase();
      const isVecMethod = methodUpper === 'HNSW' || methodUpper === 'IVFFLAT';
      return validCols
        .map((c, colIdx) => {
          const colMeta = validNewCols.find((nc) => nc.name.trim() === c.name.trim());
          const vecInfo = colMeta ? detectPgVectorColumnKind(colMeta.dataType, colMeta.lengthOrValues ? `${colMeta.dataType}(${colMeta.lengthOrValues})` : colMeta.dataType) : null;
          let expr = `"${c.name.trim()}"`;
          if (isVecMethod && colIdx === 0 && idx.quantization && idx.quantization !== 'none') {
            const dims = vecInfo?.dims || (colMeta?.lengthOrValues ? parseInt(colMeta.lengthOrValues, 10) : 0);
            if (idx.quantization === 'halfvec' && dims > 0) {
              expr = `(${expr}::halfvec(${dims}))`;
            } else if (idx.quantization === 'binary' && dims > 0) {
              expr = `(binary_quantize(${expr})::bit(${dims}))`;
            }
          }
          if (isVecMethod && colIdx === 0 && idx.opclass?.trim()) {
            expr += ` ${idx.opclass.trim()}`;
          } else if (!isVecMethod && c.order === 'DESC') {
            expr += ' DESC';
          }
          return expr;
        })
        .join(', ');
    };
    const buildPgIndexWithClause = (idx: IndexDefinition) => {
      const methodUpper = (idx.method || '').toUpperCase();
      const parts: string[] = [];
      if (methodUpper === 'HNSW') {
        if (idx.withM?.trim()) parts.push(`m = ${idx.withM.trim()}`);
        if (idx.withEfConstruction?.trim()) parts.push(`ef_construction = ${idx.withEfConstruction.trim()}`);
      } else if (methodUpper === 'IVFFLAT') {
        if (idx.withLists?.trim()) parts.push(`lists = ${idx.withLists.trim()}`);
      }
      return parts.length > 0 ? ` WITH (${parts.join(', ')})` : '';
    };

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validNewCols.some((nc) => nc.name.trim() === c.name.trim()));
      if (validCols.length === 0) return;
      const idxName = idx.name.trim() || `idx_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const origMatch = originalIndexes.find(
        (o) => !o.isPrimary && (o.name === idx.originalName || o.name === idxName)
      );
      const uniqueKw = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
      const methodUpper = (idx.method || '').toUpperCase();
      const methodKw = methodUpper && pgValidMethods.includes(methodUpper) ? ` USING ${methodUpper}` : '';
      const cols = buildPgIndexColsExpr(idx, validCols);
      const withClause = buildPgIndexWithClause(idx);
      const whereClause = idx.whereClause?.trim() ? ` WHERE ${idx.whereClause.trim()}` : '';
      const concKw = idx.concurrently ? 'CONCURRENTLY ' : '';
      if (!origMatch) {
        statements.push(`CREATE ${uniqueKw}INDEX ${concKw}IF NOT EXISTS "${idxName}" ON ${tableTarget}${methodKw} (${cols})${withClause}${whereClause};`);
      } else {
        const origColsSig = (origMatch.columns || []).join(',');
        const newColsSig = validCols.map((c) => c.name.trim()).join(',');
        const methodChanged = methodUpper && origMatch.method && origMatch.method.toUpperCase() !== methodUpper;
        const hasPgVecOpts = Boolean(idx.opclass?.trim() || idx.withM?.trim() || idx.withEfConstruction?.trim() || idx.withLists?.trim() || (idx.quantization && idx.quantization !== 'none') || idx.whereClause?.trim());
        if (origMatch.name !== idxName || origColsSig !== newColsSig || origMatch.isUnique !== (idx.type === 'UNIQUE') || methodChanged || hasPgVecOpts) {
          statements.push(`DROP INDEX ${concKw}IF EXISTS ${schemaPrefix}"${origMatch.name}";`);
          statements.push(`CREATE ${uniqueKw}INDEX ${concKw}"${idxName}" ON ${tableTarget}${methodKw} (${cols})${withClause}${whereClause};`);
        }
      }
    });

    // PostgreSQL Check Constraints
    originalCheckConstraints.forEach((origChk) => {
      const stillExists = checkConstraints.some((c) => c.originalName === origChk.name || c.name === origChk.name);
      if (!stillExists) {
        statements.push(`ALTER TABLE ${tableTarget} DROP CONSTRAINT IF EXISTS "${origChk.name}";`);
      }
    });

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const origMatch = originalCheckConstraints.find((o) => o.name === chk.originalName || o.name === chk.name);
      if (!origMatch) {
        const namePart = chk.name.trim() ? `CONSTRAINT "${chk.name.trim()}" ` : '';
        statements.push(`ALTER TABLE ${tableTarget} ADD ${namePart}CHECK (${chk.clause.trim()});`);
      }
    });

    // PostgreSQL Foreign Keys
    originalForeignKeys.forEach((origFk) => {
      const stillExists = foreignKeys.some(
        (fk) => fk.originalName === origFk.constraintName || fk.name.trim() === origFk.constraintName
      );
      if (!stillExists && origFk.constraintName) {
        statements.push(`ALTER TABLE ${tableTarget} DROP CONSTRAINT IF EXISTS "${origFk.constraintName}";`);
      }
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl = fk.refSchema.trim()
        ? `"${fk.refSchema.trim()}"."${fk.refTable.trim()}"`
        : `"${fk.refTable.trim()}"`;
      const fkClause = `ADD CONSTRAINT "${fkName}" FOREIGN KEY ("${fk.columnName.trim()}") REFERENCES ${refTbl} ("${fk.refColumn.trim()}")${
        fk.onDelete ? ` ON DELETE ${fk.onDelete}` : ''
      }${fk.onUpdate ? ` ON UPDATE ${fk.onUpdate}` : ''}`;

      const origMatch = originalForeignKeys.find(
        (o) => o.constraintName === fk.originalName || o.constraintName === fk.name.trim()
      );
      if (!origMatch) {
        statements.push(`ALTER TABLE ${tableTarget} ${fkClause};`);
      } else {
        const changed =
          origMatch.constraintName !== fkName ||
          origMatch.columnName !== fk.columnName.trim() ||
          origMatch.refTable !== fk.refTable.trim() ||
          origMatch.refColumn !== fk.refColumn.trim() ||
          (origMatch.onUpdate || 'NO ACTION').toUpperCase() !== (fk.onUpdate || 'NO ACTION').toUpperCase() ||
          (origMatch.onDelete || 'NO ACTION').toUpperCase() !== (fk.onDelete || 'NO ACTION').toUpperCase();
        if (changed) {
          statements.push(`ALTER TABLE ${tableTarget} DROP CONSTRAINT IF EXISTS "${origMatch.constraintName}";`);
          statements.push(`ALTER TABLE ${tableTarget} ${fkClause};`);
        }
      }
    });

    // PostgreSQL Triggers
    originalTriggers.forEach((origTrg) => {
      const stillExists = triggers.some(
        (t) => t.originalName === origTrg.name || t.name.trim() === origTrg.name
      );
      if (!stillExists && origTrg.name) {
        statements.push(`DROP TRIGGER IF EXISTS "${origTrg.name}" ON ${tableTarget};`);
      }
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      const trgName = trg.name.trim() || `trg_${cleanTable}_${trg.event.toLowerCase()}`;
      const origMatch = originalTriggers.find(
        (o) => o.name === trg.originalName || o.name === trg.name.trim()
      );
      if (!origMatch) {
        statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
      } else {
        const changed =
          origMatch.name !== trgName ||
          origMatch.timing.toUpperCase() !== trg.timing.toUpperCase() ||
          origMatch.event.toUpperCase() !== trg.event.toUpperCase() ||
          origMatch.statement.trim() !== trg.statement.trim();
        if (changed) {
          statements.push(`DROP TRIGGER IF EXISTS "${origMatch.name}" ON ${tableTarget};`);
          statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
        }
      }
    });

    // PostgreSQL Comments
    if (tableComment.trim() !== originalTableComment.trim()) {
      statements.push(`COMMENT ON TABLE ${tableTarget} IS '${tableComment.trim().replace(/'/g, "''")}';`);
    }

    validNewCols.forEach((col) => {
      const orig = originalColumns.find((o) => o.name === col.originalName || o.name === col.name);
      if (col.comment.trim() && (!orig || orig.comment !== col.comment)) {
        statements.push(`COMMENT ON COLUMN ${tableTarget}."${col.name.trim()}" IS '${col.comment.trim().replace(/'/g, "''")}';`);
      }
    });

    if (cleanTable !== initialTableName) {
      statements.push(`ALTER TABLE ${tableTarget} RENAME TO "${cleanTable}";`);
    }
  } else if (driver === 'mssql') {
    const msSchema = (targetSchema || 'dbo').trim();
    const schemaPrefix = targetSchema ? `${qMs(targetSchema)}.` : '';
    const mssqlTarget = `${schemaPrefix}${qMs(initialTableName)}`;
    let dfVarCounter = 0;
    const pushDropMssqlDefault = (colName: string) => {
      dfVarCounter += 1;
      const dfVar = `@df_${dfVarCounter}`;
      const escTarget = mssqlTarget.replace(/'/g, "''");
      const escCol = colName.replace(/'/g, "''");
      statements.push(
        `DECLARE ${dfVar} sysname = (SELECT name FROM sys.default_constraints WHERE parent_object_id = OBJECT_ID(N'${escTarget}') AND parent_column_id = COLUMNPROPERTY(OBJECT_ID(N'${escTarget}'), N'${escCol}', 'ColumnId'));`
      );
      statements.push(
        `IF ${dfVar} IS NOT NULL EXEC(N'ALTER TABLE ${escTarget} DROP CONSTRAINT ' + QUOTENAME(${dfVar}));`
      );
    };

    // 1. Dropped columns (drop any default constraint first)
    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        pushDropMssqlDefault(orig.name);
        statements.push(`ALTER TABLE ${mssqlTarget} DROP COLUMN ${qMs(orig.name)};`);
      }
    });

    // 2. Added / modified columns
    validNewCols.forEach((col) => {
      const colName = col.name.trim();
      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );
      let colType = col.dataType.toUpperCase();
      if (col.lengthOrValues.trim()) colType += `(${col.lengthOrValues.trim()})`;
      const nullClause = col.isNotNull || col.isPrimaryKey ? 'NOT NULL' : 'NULL';

      if (!origMatch) {
        let defClause = `${qMs(colName)} ${colType} ${nullClause}`;
        if (col.isAutoIncrement) defClause += ' IDENTITY(1,1)';
        if (col.defaultValue.trim()) {
          defClause += ` DEFAULT ${formatMssqlDefaultExpr(col.defaultValue)}`;
        }
        statements.push(`ALTER TABLE ${mssqlTarget} ADD ${defClause};`);
        if (col.comment.trim()) {
          statements.push(
            buildMssqlExtendedPropStmt('add', msSchema, initialTableName, col.comment.trim(), colName)
          );
        }
      } else {
        if (origMatch.name !== colName) {
          const objPath = targetSchema
            ? `${qMs(targetSchema)}.${qMs(initialTableName)}.${qMs(origMatch.name)}`
            : `${qMs(initialTableName)}.${qMs(origMatch.name)}`;
          statements.push(
            `EXEC sp_rename '${objPath.replace(/'/g, "''")}', '${colName.replace(/'/g, "''")}', 'COLUMN';`
          );
        }
        const origParsed = parseColumnType(origMatch.dataType);
        const typeChanged =
          origParsed.baseType !== col.dataType.toUpperCase() ||
          origParsed.lengthOrValues !== col.lengthOrValues.trim();
        const nullChanged = origMatch.isNullable === col.isNotNull;
        if (typeChanged || nullChanged) {
          statements.push(`ALTER TABLE ${mssqlTarget} ALTER COLUMN ${qMs(colName)} ${colType} ${nullClause};`);
        }

        const origDef = (origMatch.defaultValue ?? '').trim();
        const newDef = col.defaultValue.trim();
        if (origDef !== newDef) {
          pushDropMssqlDefault(colName);
          if (newDef) {
            const dfName = `DF_${cleanTable}_${colName}`;
            statements.push(
              `ALTER TABLE ${mssqlTarget} ADD CONSTRAINT ${qMs(dfName)} DEFAULT ${formatMssqlDefaultExpr(newDef)} FOR ${qMs(colName)};`
            );
          }
        }

        const origColComment = (origMatch.comment || '').trim();
        const newColComment = col.comment.trim();
        if (origColComment !== newColComment) {
          if (!origColComment && newColComment) {
            statements.push(
              buildMssqlExtendedPropStmt('add', msSchema, initialTableName, newColComment, colName)
            );
          } else if (origColComment && newColComment) {
            statements.push(
              buildMssqlExtendedPropStmt('update', msSchema, initialTableName, newColComment, colName)
            );
          } else if (origColComment && !newColComment) {
            statements.push(
              buildMssqlExtendedPropStmt('drop', msSchema, initialTableName, '', colName)
            );
          }
        }
      }
    });

    // 3. Primary Key diff
    const newPkCols = validNewCols.filter((c) => c.isPrimaryKey).map((c) => c.name.trim());
    const pkChanged =
      originalPrimaryKeys.length !== newPkCols.length ||
      originalPrimaryKeys.some((pk, i) => pk !== newPkCols[i]);
    if (pkChanged) {
      if (originalPrimaryKeys.length > 0) {
        const pkIdx = originalIndexes.find((ix) => ix.isPrimary);
        if (pkIdx?.name) {
          statements.push(`ALTER TABLE ${mssqlTarget} DROP CONSTRAINT ${qMs(pkIdx.name)};`);
        } else {
          dfVarCounter += 1;
          const pkVar = `@pk_${dfVarCounter}`;
          const escTarget = mssqlTarget.replace(/'/g, "''");
          statements.push(
            `DECLARE ${pkVar} sysname = (SELECT name FROM sys.key_constraints WHERE parent_object_id = OBJECT_ID(N'${escTarget}') AND type = 'PK');`
          );
          statements.push(
            `IF ${pkVar} IS NOT NULL EXEC(N'ALTER TABLE ${escTarget} DROP CONSTRAINT ' + QUOTENAME(${pkVar}));`
          );
        }
      }
      if (newPkCols.length > 0) {
        statements.push(
          `ALTER TABLE ${mssqlTarget} ADD CONSTRAINT ${qMs(`PK_${cleanTable}`)} PRIMARY KEY (${newPkCols.map(qMs).join(', ')});`
        );
      }
    }

    // 4. Indexes diff
    originalIndexes.forEach((origIdx) => {
      if (origIdx.isPrimary) return;
      const stillExists = indexes.some(
        (i) => i.originalName === origIdx.name || i.name.trim() === origIdx.name
      );
      if (!stillExists && origIdx.name) {
        statements.push(`DROP INDEX ${qMs(origIdx.name)} ON ${mssqlTarget};`);
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter(
        (c) => c.name.trim() && validNewCols.some((nc) => nc.name.trim() === c.name.trim())
      );
      if (validCols.length === 0) return;
      const idxName = idx.name.trim() || `idx_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const origIdxMatch = originalIndexes.find(
        (o) => !o.isPrimary && (o.name === idx.originalName || o.name === idxName)
      );
      const uniqueKw = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
      const cols = validCols.map((c) => `${qMs(c.name.trim())} ${c.order}`).join(', ');
      if (!origIdxMatch) {
        statements.push(`CREATE ${uniqueKw}INDEX ${qMs(idxName)} ON ${mssqlTarget} (${cols});`);
      } else {
        const origColsSig = (origIdxMatch.columns || []).join(',');
        const newColsSig = validCols.map((c) => c.name.trim()).join(',');
        if (
          origIdxMatch.name !== idxName ||
          origColsSig !== newColsSig ||
          origIdxMatch.isUnique !== (idx.type === 'UNIQUE')
        ) {
          statements.push(`DROP INDEX ${qMs(origIdxMatch.name)} ON ${mssqlTarget};`);
          statements.push(`CREATE ${uniqueKw}INDEX ${qMs(idxName)} ON ${mssqlTarget} (${cols});`);
        }
      }
    });

    // 5. Check Constraints diff
    originalCheckConstraints.forEach((origChk) => {
      const stillExists = checkConstraints.some(
        (c) => c.originalName === origChk.name || c.name.trim() === origChk.name
      );
      if (!stillExists && origChk.name) {
        statements.push(`ALTER TABLE ${mssqlTarget} DROP CONSTRAINT ${qMs(origChk.name)};`);
      }
    });

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const origMatch = originalCheckConstraints.find(
        (o) => o.name === chk.originalName || o.name === chk.name.trim()
      );
      const namePart = chk.name.trim() ? `CONSTRAINT ${qMs(chk.name.trim())} ` : '';
      if (!origMatch) {
        statements.push(`ALTER TABLE ${mssqlTarget} ADD ${namePart}CHECK (${chk.clause.trim()});`);
      } else if (origMatch.clause.trim() !== chk.clause.trim() || origMatch.name !== chk.name.trim()) {
        if (origMatch.name) {
          statements.push(`ALTER TABLE ${mssqlTarget} DROP CONSTRAINT ${qMs(origMatch.name)};`);
        }
        statements.push(`ALTER TABLE ${mssqlTarget} ADD ${namePart}CHECK (${chk.clause.trim()});`);
      }
    });

    // 6. Foreign Keys diff
    originalForeignKeys.forEach((origFk) => {
      const stillExists = foreignKeys.some(
        (fk) => fk.originalName === origFk.constraintName || fk.name.trim() === origFk.constraintName
      );
      if (!stillExists && origFk.constraintName) {
        statements.push(`ALTER TABLE ${mssqlTarget} DROP CONSTRAINT ${qMs(origFk.constraintName)};`);
      }
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl = fk.refSchema.trim()
        ? `${qMs(fk.refSchema.trim())}.${qMs(fk.refTable.trim())}`
        : `${qMs(fk.refTable.trim())}`;
      const { cols, refs } = fkColumnLists(fk);
      const fkClause = `ADD CONSTRAINT ${qMs(fkName)} FOREIGN KEY (${cols.map(qMs).join(', ')}) REFERENCES ${refTbl} (${refs.map(qMs).join(', ')})${
        fk.onDelete ? ` ON DELETE ${fk.onDelete}` : ''
      }${fk.onUpdate ? ` ON UPDATE ${fk.onUpdate}` : ''}`;

      const origMatch = originalForeignKeys.find(
        (o) => o.constraintName === fk.originalName || o.constraintName === fk.name.trim()
      );
      if (!origMatch) {
        statements.push(`ALTER TABLE ${mssqlTarget} ${fkClause};`);
      } else {
        const changed =
          origMatch.constraintName !== fkName ||
          (origMatch.columns?.length ? origMatch.columns.join(',') : origMatch.columnName) !== cols.join(',') ||
          origMatch.refTable !== fk.refTable.trim() ||
          (origMatch.refColumns?.length ? origMatch.refColumns.join(',') : origMatch.refColumn) !== refs.join(',') ||
          (origMatch.onUpdate || 'NO ACTION').toUpperCase() !== (fk.onUpdate || 'NO ACTION').toUpperCase() ||
          (origMatch.onDelete || 'NO ACTION').toUpperCase() !== (fk.onDelete || 'NO ACTION').toUpperCase();
        if (changed) {
          statements.push(`ALTER TABLE ${mssqlTarget} DROP CONSTRAINT ${qMs(origMatch.constraintName)};`);
          statements.push(`ALTER TABLE ${mssqlTarget} ${fkClause};`);
        }
      }
    });

    // 7. Table comment diff
    const origTblComment = (originalTableComment || '').trim();
    const newTblComment = tableComment.trim();
    if (origTblComment !== newTblComment) {
      if (!origTblComment && newTblComment) {
        statements.push(buildMssqlExtendedPropStmt('add', msSchema, initialTableName, newTblComment));
      } else if (origTblComment && newTblComment) {
        statements.push(buildMssqlExtendedPropStmt('update', msSchema, initialTableName, newTblComment));
      } else if (origTblComment && !newTblComment) {
        statements.push(buildMssqlExtendedPropStmt('drop', msSchema, initialTableName, ''));
      }
    }

    // 8. Table rename
    if (cleanTable !== initialTableName) {
      const oldPath = targetSchema ? `${qMs(targetSchema)}.${qMs(initialTableName)}` : qMs(initialTableName);
      statements.push(`EXEC sp_rename '${oldPath.replace(/'/g, "''")}', '${cleanTable.replace(/'/g, "''")}';`);
    }

    // 9. Triggers diff (DROP TRIGGER can run inside tx; CREATE TRIGGER must be first in its own batch separated by GO)
    originalTriggers.forEach((origTrg) => {
      const stillExists = triggers.some(
        (t) => t.originalName === origTrg.name || t.name.trim() === origTrg.name
      );
      if (!stillExists && origTrg.name) {
        statements.push(`DROP TRIGGER IF EXISTS ${schemaPrefix}${qMs(origTrg.name)};`);
      }
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      const trgName = trg.name.trim() || `trg_${cleanTable}_${trg.event.toLowerCase().replace(/\s+/g, '_')}`;
      const origMatch = originalTriggers.find(
        (o) => o.name === trg.originalName || o.name === trg.name.trim()
      );
      if (!origMatch) {
        mssqlTriggerStatements.push(
          generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg })
        );
      } else {
        const changed =
          origMatch.name !== trgName ||
          origMatch.timing.toUpperCase() !== trg.timing.toUpperCase() ||
          origMatch.event.toUpperCase() !== trg.event.toUpperCase() ||
          origMatch.statement.trim() !== trg.statement.trim();
        if (changed) {
          statements.push(`DROP TRIGGER IF EXISTS ${schemaPrefix}${qMs(origMatch.name)};`);
          mssqlTriggerStatements.push(
            generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg })
          );
        }
      }
    });
  } else if (driver === 'oracle') {
    const schemaPrefix = targetSchema ? `${qOr(targetSchema)}.` : '';
    const oracleTarget = `${schemaPrefix}${qOr(initialTableName)}`;

    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${oracleTarget} DROP COLUMN ${qOr(orig.name)};`);
      }
    });

    validNewCols.forEach((col) => {
      const colName = col.name.trim();
      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );
      let colType = col.dataType.toUpperCase();
      if (col.lengthOrValues.trim()) colType += `(${col.lengthOrValues.trim()})`;
      const nullClause = col.isNotNull || col.isPrimaryKey ? ' NOT NULL' : ' NULL';

      if (!origMatch) {
        let defClause = `${qOr(colName)} ${colType}`;
        if (col.defaultValue.trim()) defClause += ` DEFAULT ${col.defaultValue.trim()}`;
        if (col.isNotNull || col.isPrimaryKey) defClause += ' NOT NULL';
        statements.push(`ALTER TABLE ${oracleTarget} ADD (${defClause});`);
      } else {
        if (origMatch.name !== colName) {
          statements.push(`ALTER TABLE ${oracleTarget} RENAME COLUMN ${qOr(origMatch.name)} TO ${qOr(colName)};`);
        }
        const origParsed = parseColumnType(origMatch.dataType);
        const typeChanged =
          origParsed.baseType !== col.dataType.toUpperCase() ||
          origParsed.lengthOrValues !== col.lengthOrValues.trim();
        const nullChanged = origMatch.isNullable === col.isNotNull;
        if (typeChanged || nullChanged) {
          statements.push(`ALTER TABLE ${oracleTarget} MODIFY (${qOr(colName)} ${colType}${nullChanged ? nullClause : ''});`);
        }
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validNewCols.some((nc) => nc.name.trim() === c.name.trim()));
      if (validCols.length === 0) return;
      const origIdxMatch = originalIndexes.find((o) => o.name === idx.originalName || o.name === idx.name.trim());
      if (!origIdxMatch) {
        const idxName = idx.name.trim() || `idx_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
        const uniqueKw = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
        const cols = validCols.map((c) => `${qOr(c.name.trim())} ${c.order}`).join(', ');
        statements.push(`CREATE ${uniqueKw}INDEX ${qOr(idxName)} ON ${oracleTarget} (${cols});`);
      }
    });

    if (cleanTable !== initialTableName) {
      statements.push(`ALTER TABLE ${oracleTarget} RENAME TO ${qOr(cleanTable)};`);
    }
  } else if (driver === 'clickhouse') {
    const chPrefix = database && database !== 'main' ? `${qMy(database)}.` : '';
    const chTarget = `${chPrefix}${qMy(initialTableName)}`;

    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${chTarget} DROP COLUMN ${qMy(orig.name)};`);
      }
    });

    validNewCols.forEach((col) => {
      const colName = col.name.trim();
      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );
      let colType = col.dataType;
      if (col.lengthOrValues.trim()) colType += `(${col.lengthOrValues.trim()})`;

      if (!origMatch) {
        let def = `${qMy(colName)} ${colType}`;
        if (col.defaultValue.trim()) def += ` DEFAULT ${col.defaultValue.trim()}`;
        statements.push(`ALTER TABLE ${chTarget} ADD COLUMN ${def};`);
      } else {
        if (origMatch.name !== colName) {
          statements.push(`ALTER TABLE ${chTarget} RENAME COLUMN ${qMy(origMatch.name)} TO ${qMy(colName)};`);
        }
        const origParsed = parseColumnType(origMatch.dataType);
        if (
          origParsed.baseType !== col.dataType.toUpperCase() ||
          origParsed.lengthOrValues !== col.lengthOrValues.trim()
        ) {
          statements.push(`ALTER TABLE ${chTarget} MODIFY COLUMN ${qMy(colName)} ${colType};`);
        }
      }
    });

    if (cleanTable !== initialTableName) {
      statements.push(`RENAME TABLE ${chTarget} TO ${chPrefix}${qMy(cleanTable)};`);
    }
  } else {
    const qi = sqliteQuoteIdentifier;
    const activeTable = cleanTable;
    const formatSqliteDefault = (raw: string): string => {
      const val = raw.trim();
      if (val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val))) {
        return val;
      }
      if (val.startsWith("'") && val.endsWith("'")) {
        return val;
      }
      return `'${val.replace(/'/g, "''")}'`;
    };

    // 1. Table rename first so subsequent DDL targets the new table name
    if (cleanTable !== initialTableName) {
      statements.push(`ALTER TABLE ${qi(initialTableName)} RENAME TO ${qi(cleanTable)};`);
    }

    // 2. Dropped columns (SQLite >= 3.35)
    originalColumns.forEach((orig) => {
      const stillExists = validNewCols.some(
        (c) => c.originalName === orig.name || c.name.trim().toLowerCase() === orig.name.toLowerCase()
      );
      if (!stillExists) {
        statements.push(`ALTER TABLE ${qi(activeTable)} DROP COLUMN ${qi(orig.name)};`);
      }
    });

    // 3. Added & modified columns
    validNewCols.forEach((col) => {
      const colName = col.name.trim();
      const origMatch = originalColumns.find(
        (o) => o.name === col.originalName || o.name.toLowerCase() === colName.toLowerCase()
      );
      if (!origMatch) {
        if (col.isPrimaryKey) {
          validationErrors.push(
            `Column "${colName}": SQLite does not support adding a PRIMARY KEY column with ALTER TABLE (requires table rebuild).`
          );
          return;
        }
        const rawDefault = col.defaultValue.trim();
        if (col.isNotNull && (!rawDefault || rawDefault.toUpperCase() === 'NULL')) {
          validationErrors.push(
            `Column "${colName}": SQLite requires a default value for a NOT NULL column added with ALTER TABLE`
          );
          return;
        }
        let colDef = `${qi(colName)} ${col.dataType.toUpperCase()}`;
        if (col.lengthOrValues.trim()) {
          colDef += `(${col.lengthOrValues.trim()})`;
        }
        if (col.isNotNull) {
          colDef += ' NOT NULL';
        }
        if (rawDefault) {
          colDef += ` DEFAULT ${formatSqliteDefault(rawDefault)}`;
        }
        statements.push(`ALTER TABLE ${qi(activeTable)} ADD COLUMN ${colDef};`);
      } else {
        if (origMatch.name !== colName) {
          statements.push(`ALTER TABLE ${qi(activeTable)} RENAME COLUMN ${qi(origMatch.name)} TO ${qi(colName)};`);
        }
        const origParsed = parseColumnType(origMatch.dataType);
        const typeChanged =
          origParsed.baseType !== col.dataType.toUpperCase() ||
          origParsed.lengthOrValues !== col.lengthOrValues.trim();
        const nullChanged = !origMatch.isNullable !== col.isNotNull;
        const defaultChanged = (origMatch.defaultValue || '').trim() !== col.defaultValue.trim();
        const origIsPk = Boolean(origMatch.isPrimaryKey || originalPrimaryKeys.includes(origMatch.name));
        const pkAttrChanged =
          origIsPk !== col.isPrimaryKey || Boolean(origMatch.isAutoIncrement) !== Boolean(col.isAutoIncrement);

        if (typeChanged) rebuildReasons.push(`column "${colName}" type`);
        if (nullChanged) rebuildReasons.push(`column "${colName}" NOT NULL`);
        if (defaultChanged) rebuildReasons.push(`column "${colName}" default`);
        if (pkAttrChanged) rebuildReasons.push(`column "${colName}" primary key`);
      }
    });

    const newPkCols = validNewCols.filter((c) => c.isPrimaryKey).map((c) => c.name.trim());
    const tablePkChanged =
      originalPrimaryKeys.length !== newPkCols.length ||
      originalPrimaryKeys.some((pk, i) => pk !== newPkCols[i]);
    if (tablePkChanged && !rebuildReasons.some((r) => r.includes('primary key'))) {
      rebuildReasons.push('PRIMARY KEY');
    }

    // 4. SQLite Indexes: drop removed or modified, then create without IF NOT EXISTS
    originalIndexes.forEach((origIdx) => {
      if (origIdx.isPrimary) return;
      const stillExists = indexes.some(
        (ix) => ix.originalName === origIdx.name || ix.name.trim() === origIdx.name
      );
      if (!stillExists && origIdx.name) {
        statements.push(`DROP INDEX IF EXISTS ${qi(origIdx.name)};`);
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter(
        (c) => c.name.trim() && validNewCols.some((nc) => nc.name.trim() === c.name.trim())
      );
      if (validCols.length === 0) return;
      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${activeTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const uniqueKw = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
      const cols = validCols
        .map((c) => (c.order === 'DESC' ? `${qi(c.name.trim())} DESC` : qi(c.name.trim())))
        .join(', ');
      const origMatch = originalIndexes.find(
        (o) => !o.isPrimary && (o.name === idx.originalName || o.name === idxName)
      );
      if (!origMatch) {
        statements.push(`CREATE ${uniqueKw}INDEX ${qi(idxName)} ON ${qi(activeTable)} (${cols});`);
      } else {
        const origColsSig = (origMatch.columns || [])
          .map((c, i) => `${c}:${origMatch.descending?.[i] ? 'DESC' : 'ASC'}`)
          .join(',');
        const newColsSig = validCols
          .map((c) => `${c.name.trim()}:${c.order === 'DESC' ? 'DESC' : 'ASC'}`)
          .join(',');
        if (
          origMatch.name !== idxName ||
          origColsSig !== newColsSig ||
          Boolean(origMatch.isUnique) !== (idx.type === 'UNIQUE')
        ) {
          statements.push(`DROP INDEX IF EXISTS ${qi(origMatch.name)};`);
          statements.push(`CREATE ${uniqueKw}INDEX ${qi(idxName)} ON ${qi(activeTable)} (${cols});`);
        }
      }
    });

    // 5. SQLite Triggers
    originalTriggers.forEach((origTrg) => {
      const stillExists = triggers.some(
        (t) => t.originalName === origTrg.name || t.name.trim() === origTrg.name
      );
      if (!stillExists && origTrg.name) {
        statements.push(`DROP TRIGGER IF EXISTS ${qi(origTrg.name)};`);
      }
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      const trgName = trg.name.trim() || `trg_${activeTable}_${trg.event.toLowerCase()}`;
      const origMatch = originalTriggers.find(
        (o) => o.name === trg.originalName || o.name === trg.name.trim()
      );
      if (!origMatch) {
        statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: activeTable, trigger: trg }));
      } else {
        const changed =
          origMatch.name !== trgName ||
          origMatch.timing.toUpperCase() !== trg.timing.toUpperCase() ||
          origMatch.event.toUpperCase() !== trg.event.toUpperCase() ||
          origMatch.statement.trim() !== trg.statement.trim();
        if (changed) {
          statements.push(`DROP TRIGGER IF EXISTS ${qi(origMatch.name)};`);
          statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: activeTable, trigger: trg }));
        }
      }
    });

    // 6. CHECK constraints & Foreign Keys (require table rebuild in SQLite)
    const checksChanged =
      checkConstraints.length !== originalCheckConstraints.length ||
      checkConstraints.some((chk) => {
        const orig = originalCheckConstraints.find(
          (o) => o.name === chk.originalName || o.name === chk.name.trim()
        );
        return !orig || orig.clause.trim() !== chk.clause.trim() || orig.name !== chk.name.trim();
      });
    if (checksChanged) {
      rebuildReasons.push('CHECK constraints');
    }

    const fksChanged =
      foreignKeys.length !== originalForeignKeys.length ||
      foreignKeys.some((fk) => {
        const orig = originalForeignKeys.find(
          (o) => o.constraintName === fk.originalName || o.constraintName === fk.name.trim()
        );
        if (!orig) return true;
        const origCols = orig.columns?.length ? orig.columns.join(',') : orig.columnName;
        const origRefs = orig.refColumns?.length ? orig.refColumns.join(',') : orig.refColumn;
        return (
          orig.constraintName !== (fk.name.trim() || orig.constraintName) ||
          origCols !== fkColumnLists(fk).cols.join(',') ||
          orig.refTable !== fk.refTable.trim() ||
          origRefs !== fkColumnLists(fk).refs.join(',') ||
          (orig.onUpdate || 'NO ACTION').toUpperCase() !== (fk.onUpdate || 'NO ACTION').toUpperCase() ||
          (orig.onDelete || 'NO ACTION').toUpperCase() !== (fk.onDelete || 'NO ACTION').toUpperCase()
        );
      });
    if (fksChanged) {
      rebuildReasons.push('FOREIGN KEY constraints');
    }
  }

  const requiresRebuild = rebuildReasons.length > 0;
  const warningLines: string[] = [];
  validationErrors.forEach((err) => {
    warningLines.push(`-- ERROR: ${err}`);
  });
  if (requiresRebuild) {
    warningLines.push(
      `-- WARNING: SQLite does not support altering ${rebuildReasons.join(', ')} via ALTER TABLE (requires table rebuild).`
    );
  }

  let sql = '';
  if (statements.length === 0 && mssqlTriggerStatements.length === 0 && warningLines.length === 0) {
    sql = `-- No changes detected for table "${initialTableName}"`;
  } else if (isMssql) {
    const parts: string[] = [];
    if (statements.length > 0) {
      parts.push(`SET XACT_ABORT ON;\nBEGIN TRANSACTION;\n${statements.join('\n')}\nCOMMIT TRANSACTION;`);
    }
    if (mssqlTriggerStatements.length > 0) {
      parts.push(...mssqlTriggerStatements);
    }
    sql = [...warningLines, parts.join('\nGO\n')].join('\n');
  } else if (isPostgres && statements.length > 1 && !statements.some((s) => /\bCONCURRENTLY\b/i.test(s))) {
    sql = `BEGIN;\n${statements.join('\n')}\nCOMMIT;`;
  } else {
    sql = [...warningLines, ...statements].join('\n');
  }

  return { sql, requiresRebuild, rebuildReasons, validationErrors };
}

export function generateCreateTableSql({
  driver,
  database,
  targetSchema,
  tableName,
  columns,
  indexes,
  checkConstraints = [],
  foreignKeys = [],
  triggers = [],
  isUnlogged = false,
  engine = 'InnoDB',
  charset = 'utf8mb4',
  collation = 'utf8mb4_unicode_ci',
  tableComment = '',
}: {
  driver: string;
  database?: string;
  targetSchema?: string;
  tableName: string;
  columns: ColumnDefinition[];
  indexes: IndexDefinition[];
  checkConstraints?: CheckConstraintDefinition[];
  foreignKeys?: ForeignKeyDefinition[];
  triggers?: TriggerDefinition[];
  isUnlogged?: boolean;
  engine?: string;
  charset?: string;
  collation?: string;
  tableComment?: string;
}): string {
  const cleanTable = tableName.trim();
  if (!cleanTable) {
    return '-- Enter table name to generate DDL statement';
  }

  const lines: string[] = [];
  const pkCols = columns.filter((c) => c.isPrimaryKey && c.name.trim());
  const validColNames = columns.map((c) => c.name.trim()).filter(Boolean);

  if (driver === 'mysql' || driver === 'mariadb') {
    const dbPrefix = database && database !== 'main' ? `${qMy(database)}.` : '';
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;

      const kind = col.columnKind || 'NORMAL';
      const isGenerated = kind === 'VIRTUAL' || kind === 'STORED';
      let colDef = `  ${qMy(cName)} ${buildMySqlFullType(col)}`;
      if (isGenerated && col.defaultValue.trim()) {
        colDef += ` GENERATED ALWAYS AS (${col.defaultValue.trim()}) ${kind}`;
      }
      if (col.isNotNull || col.isPrimaryKey) {
        colDef += ' NOT NULL';
      } else {
        colDef += ' NULL';
      }
      if (col.isAutoIncrement && !isGenerated) {
        colDef += ' AUTO_INCREMENT';
      }
      if (!isGenerated && col.defaultValue.trim()) {
        const val = col.defaultValue.trim();
        if (val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val))) {
          colDef += ` DEFAULT ${val}`;
        } else if (val.startsWith("'") && val.endsWith("'")) {
          colDef += ` DEFAULT ${val}`;
        } else {
          colDef += ` DEFAULT '${val}'`;
        }
      }
      if (!isGenerated && col.onUpdate && col.onUpdate.trim()) {
        colDef += ` ON UPDATE ${col.onUpdate.trim()}`;
      }
      if (col.comment.trim()) {
        colDef += ` COMMENT '${col.comment.trim().replace(/'/g, "\\'")}'`;
      }
      lines.push(colDef);
    });

    if (pkCols.length > 0) {
      lines.push(`  PRIMARY KEY (${pkCols.map((c) => `${qMy(c.name.trim())}`).join(', ')})`);
    }

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validColNames.includes(c.name.trim()));
      if (validCols.length === 0) return;

      const colParts = validCols
        .map((c) => {
          let part = `${qMy(c.name.trim())}`;
          if (c.length && c.length.trim()) part += `(${c.length.trim()})`;
          if (c.order === 'DESC') part += ' DESC';
          return part;
        })
        .join(', ');

      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;

      let idxKeyword = 'KEY';
      if (idx.type === 'UNIQUE') idxKeyword = 'UNIQUE KEY';
      else if (idx.type === 'FULLTEXT') idxKeyword = 'FULLTEXT KEY';
      else if (idx.type === 'SPATIAL') idxKeyword = 'SPATIAL KEY';

      let idxDef = `  ${idxKeyword} ${qMy(idxName)} (${colParts})`;
      if (idx.method && (idx.method === 'BTREE' || idx.method === 'HASH')) {
        idxDef += ` USING ${idx.method}`;
      }
      if (idx.comment && idx.comment.trim()) {
        idxDef += ` COMMENT '${idx.comment.trim().replace(/'/g, "\\'")}'`;
      }
      lines.push(idxDef);
    });

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const namePart = chk.name.trim() ? `CONSTRAINT ${qMy(chk.name.trim())} ` : '';
      lines.push(`  ${namePart}CHECK (${chk.clause.trim()})`);
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl =
        fk.refSchema.trim() && fk.refSchema.trim() !== database
          ? `${qMy(fk.refSchema.trim())}.${qMy(fk.refTable.trim())}`
          : `${qMy(fk.refTable.trim())}`;
      let fkDef = `  CONSTRAINT ${qMy(fkName)} FOREIGN KEY (${fkColumnLists(fk).cols.map(qMy).join(', ')}) REFERENCES ${refTbl} (${fkColumnLists(fk).refs.map(qMy).join(', ')})`;
      if (fk.onDelete) fkDef += ` ON DELETE ${fk.onDelete}`;
      if (fk.onUpdate) fkDef += ` ON UPDATE ${fk.onUpdate}`;
      lines.push(fkDef);
    });

    let ddl = `CREATE TABLE ${dbPrefix}${qMy(cleanTable)} (\n${lines.join(',\n')}\n) ENGINE=${engine} DEFAULT CHARSET=${charset} COLLATE=${collation}`;
    if (tableComment.trim()) {
      ddl += ` COMMENT='${tableComment.trim().replace(/'/g, "\\'")}'`;
    }
    const statements: string[] = [ddl + ';'];
    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
    });
    return statements.join('\n\n');
  } else if (driver === 'postgres') {
    const schemaPrefix = targetSchema ? `"${targetSchema}".` : '';
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;

      const kind = col.columnKind || 'NORMAL';
      const isGenerated = kind === 'STORED';
      const upperType = col.dataType.toUpperCase();
      const isSerial = upperType === 'SERIAL' || upperType === 'BIGSERIAL' || upperType === 'SMALLSERIAL';

      let colDef = `  "${cName}" ${upperType}`;
      if (col.lengthOrValues.trim()) {
        colDef += `(${col.lengthOrValues.trim()})`;
      }
      if (isGenerated && col.defaultValue.trim()) {
        colDef += ` GENERATED ALWAYS AS (${col.defaultValue.trim()}) STORED`;
      }
      if (col.isNotNull || col.isPrimaryKey) {
        colDef += ' NOT NULL';
      }
      if (col.isAutoIncrement && !isGenerated && !isSerial) {
        colDef += ' GENERATED BY DEFAULT AS IDENTITY';
      }
      if (!isGenerated && !col.isAutoIncrement && col.defaultValue.trim()) {
        colDef += ` DEFAULT ${formatPgDefaultExpr(col.defaultValue)}`;
      }
      lines.push(colDef);
    });

    if (pkCols.length > 0) {
      lines.push(`  PRIMARY KEY (${pkCols.map((c) => `"${c.name.trim()}"`).join(', ')})`);
    }

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const namePart = chk.name.trim() ? `CONSTRAINT "${chk.name.trim()}" ` : '';
      lines.push(`  ${namePart}CHECK (${chk.clause.trim()})`);
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl = fk.refSchema.trim()
        ? `"${fk.refSchema.trim()}"."${fk.refTable.trim()}"`
        : `"${fk.refTable.trim()}"`;
      let fkDef = `  CONSTRAINT "${fkName}" FOREIGN KEY ("${fk.columnName.trim()}") REFERENCES ${refTbl} ("${fk.refColumn.trim()}")`;
      if (fk.onDelete) fkDef += ` ON DELETE ${fk.onDelete}`;
      if (fk.onUpdate) fkDef += ` ON UPDATE ${fk.onUpdate}`;
      lines.push(fkDef);
    });

    const statements: string[] = [];
    const unloggedKeyword = isUnlogged ? 'UNLOGGED ' : '';
    statements.push(`CREATE ${unloggedKeyword}TABLE ${schemaPrefix}"${cleanTable}" (\n${lines.join(',\n')}\n);`);

    if (tableComment.trim()) {
      statements.push(
        `COMMENT ON TABLE ${schemaPrefix}"${cleanTable}" IS '${tableComment.trim().replace(/'/g, "''")}';`
      );
    }

    columns.forEach((col) => {
      if (col.name.trim() && col.comment.trim()) {
        statements.push(
          `COMMENT ON COLUMN ${schemaPrefix}"${cleanTable}"."${col.name.trim()}" IS '${col.comment
            .trim()
            .replace(/'/g, "''")}';`
        );
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validColNames.includes(c.name.trim()));
      if (validCols.length === 0) return;

      const methodUpper = (idx.method || '').toUpperCase();
      const isVecMethod = methodUpper === 'HNSW' || methodUpper === 'IVFFLAT';
      const colParts = validCols
        .map((c, colIdx) => {
          const colMeta = columns.find((nc) => nc.name.trim() === c.name.trim());
          const vecInfo = colMeta ? detectPgVectorColumnKind(colMeta.dataType, colMeta.lengthOrValues ? `${colMeta.dataType}(${colMeta.lengthOrValues})` : colMeta.dataType) : null;
          let part = `"${c.name.trim()}"`;
          if (isVecMethod && colIdx === 0 && idx.quantization && idx.quantization !== 'none') {
            const dims = vecInfo?.dims || (colMeta?.lengthOrValues ? parseInt(colMeta.lengthOrValues, 10) : 0);
            if (idx.quantization === 'halfvec' && dims > 0) {
              part = `(${part}::halfvec(${dims}))`;
            } else if (idx.quantization === 'binary' && dims > 0) {
              part = `(binary_quantize(${part})::bit(${dims}))`;
            }
          }
          if (isVecMethod && colIdx === 0 && idx.opclass?.trim()) {
            part += ` ${idx.opclass.trim()}`;
          } else if (!isVecMethod && c.order === 'DESC') {
            part += ' DESC';
          }
          return part;
        })
        .join(', ');

      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const isUnique = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
      const methodClause = methodUpper && ['BTREE', 'HASH', 'GIN', 'GIST', 'BRIN', 'SPGIST', 'HNSW', 'IVFFLAT'].includes(methodUpper) ? ` USING ${methodUpper}` : '';

      const withParts: string[] = [];
      if (methodUpper === 'HNSW') {
        if (idx.withM?.trim()) withParts.push(`m = ${idx.withM.trim()}`);
        if (idx.withEfConstruction?.trim()) withParts.push(`ef_construction = ${idx.withEfConstruction.trim()}`);
      } else if (methodUpper === 'IVFFLAT') {
        if (idx.withLists?.trim()) withParts.push(`lists = ${idx.withLists.trim()}`);
      }
      const withClause = withParts.length > 0 ? ` WITH (${withParts.join(', ')})` : '';
      const whereClause = idx.whereClause?.trim() ? ` WHERE ${idx.whereClause.trim()}` : '';

      statements.push(`CREATE ${isUnique}INDEX "${idxName}" ON ${schemaPrefix}"${cleanTable}"${methodClause} (${colParts})${withClause}${whereClause};`);
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
    });

    return statements.join('\n\n');
  } else if (driver === 'mssql') {
    const msSchema = (targetSchema || 'dbo').trim();
    const schemaPrefix = targetSchema ? `${qMs(targetSchema)}.` : '';
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;

      let colDef = `  ${qMs(cName)} ${col.dataType.toUpperCase()}`;
      if (col.lengthOrValues.trim()) {
        colDef += `(${col.lengthOrValues.trim()})`;
      }
      if (col.isAutoIncrement) {
        colDef += ' IDENTITY(1,1)';
      }
      if (col.isNotNull || col.isPrimaryKey) {
        colDef += ' NOT NULL';
      } else {
        colDef += ' NULL';
      }
      if (col.defaultValue.trim()) {
        colDef += ` DEFAULT ${formatMssqlDefaultExpr(col.defaultValue)}`;
      }
      lines.push(colDef);
    });

    if (pkCols.length > 0) {
      lines.push(`  PRIMARY KEY (${pkCols.map((c) => qMs(c.name.trim())).join(', ')})`);
    }

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const namePart = chk.name.trim() ? `CONSTRAINT ${qMs(chk.name.trim())} ` : '';
      lines.push(`  ${namePart}CHECK (${chk.clause.trim()})`);
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl = fk.refSchema.trim()
        ? `${qMs(fk.refSchema.trim())}.${qMs(fk.refTable.trim())}`
        : `${qMs(fk.refTable.trim())}`;
      const { cols, refs } = fkColumnLists(fk);
      let fkDef = `  CONSTRAINT ${qMs(fkName)} FOREIGN KEY (${cols.map(qMs).join(', ')}) REFERENCES ${refTbl} (${refs.map(qMs).join(', ')})`;
      if (fk.onDelete) fkDef += ` ON DELETE ${fk.onDelete}`;
      if (fk.onUpdate) fkDef += ` ON UPDATE ${fk.onUpdate}`;
      lines.push(fkDef);
    });

    const statements: string[] = [];
    statements.push(`CREATE TABLE ${schemaPrefix}${qMs(cleanTable)} (\n${lines.join(',\n')}\n);`);

    if (tableComment.trim()) {
      statements.push(buildMssqlExtendedPropStmt('add', msSchema, cleanTable, tableComment.trim()));
    }

    columns.forEach((col) => {
      if (col.name.trim() && col.comment.trim()) {
        statements.push(buildMssqlExtendedPropStmt('add', msSchema, cleanTable, col.comment.trim(), col.name.trim()));
      }
    });

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validColNames.includes(c.name.trim()));
      if (validCols.length === 0) return;

      const colParts = validCols
        .map((c) => {
          let part = qMs(c.name.trim());
          if (c.order === 'DESC') part += ' DESC';
          return part;
        })
        .join(', ');

      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const isUnique = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';

      statements.push(`CREATE ${isUnique}INDEX ${qMs(idxName)} ON ${schemaPrefix}${qMs(cleanTable)} (${colParts});`);
    });

    const triggerStatements: string[] = [];
    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      triggerStatements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
    });

    if (triggerStatements.length > 0) {
      return [statements.join('\n\n'), ...triggerStatements].join('\nGO\n\n');
    }

    return statements.join('\n\n');
  } else if (driver === 'oracle') {
    const schemaPrefix = targetSchema ? `${qOr(targetSchema)}.` : '';
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;

      let colDef = `  ${qOr(cName)} ${col.dataType.toUpperCase()}`;
      if (col.lengthOrValues.trim()) {
        colDef += `(${col.lengthOrValues.trim()})`;
      }
      if (col.isAutoIncrement) {
        colDef += ' GENERATED ALWAYS AS IDENTITY';
      }
      if (col.defaultValue.trim() && !col.isAutoIncrement) {
        const val = col.defaultValue.trim();
        if (val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val))) {
          colDef += ` DEFAULT ${val}`;
        } else if (val.startsWith("'") && val.endsWith("'")) {
          colDef += ` DEFAULT ${val}`;
        } else {
          colDef += ` DEFAULT '${val.replace(/'/g, "''")}'`;
        }
      }
      if (col.isNotNull || col.isPrimaryKey) {
        colDef += ' NOT NULL';
      }
      lines.push(colDef);
    });

    if (pkCols.length > 0) {
      lines.push(`  CONSTRAINT ${qOr(`PK_${cleanTable}`)} PRIMARY KEY (${pkCols.map((c) => qOr(c.name.trim())).join(', ')})`);
    }

    checkConstraints.forEach((chk) => {
      if (!chk.clause.trim()) return;
      const namePart = chk.name.trim() ? `CONSTRAINT ${qOr(chk.name.trim())} ` : '';
      lines.push(`  ${namePart}CHECK (${chk.clause.trim()})`);
    });

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `FK_${cleanTable}_${fk.columnName.trim()}`;
      const refTbl = fk.refSchema.trim()
        ? `${qOr(fk.refSchema.trim())}.${qOr(fk.refTable.trim())}`
        : qOr(fk.refTable.trim());
      let fkDef = `  CONSTRAINT ${qOr(fkName)} FOREIGN KEY (${qOr(fk.columnName.trim())}) REFERENCES ${refTbl} (${qOr(fk.refColumn.trim())})`;
      if (fk.onDelete) fkDef += ` ON DELETE ${fk.onDelete}`;
      lines.push(fkDef);
    });

    const statements: string[] = [];
    statements.push(`CREATE TABLE ${schemaPrefix}${qOr(cleanTable)} (\n${lines.join(',\n')}\n);`);

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validColNames.includes(c.name.trim()));
      if (validCols.length === 0) return;
      const colParts = validCols
        .map((c) => `${qOr(c.name.trim())}${c.order === 'DESC' ? ' DESC' : ''}`)
        .join(', ');
      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const isUnique = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';
      statements.push(`CREATE ${isUnique}INDEX "${idxName}" ON ${schemaPrefix}"${cleanTable}" (${colParts});`);
    });

    return statements.join('\n\n');
  } else if (driver === 'mongodb') {
    return `db.createCollection("${cleanTable}");`;
  } else if (driver === 'clickhouse') {
    const dbPrefix = database && database !== 'main' ? `${qMy(database)}.` : '';
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;
      // ClickHouse types are strictly case-sensitive (e.g. UInt64, String, DateTime64)
      let colType = col.dataType.trim();
      if (col.lengthOrValues.trim()) {
        colType += `(${col.lengthOrValues.trim()})`;
      }
      const nonNullableComposite = /^(Array|Map|Tuple|Nested|JSON|Object|Dynamic|Variant|AggregateFunction|SimpleAggregateFunction)\b/i.test(colType);
      if (!col.isNotNull && !col.isPrimaryKey && !nonNullableComposite && !/^Nullable\(/i.test(colType) && !/^LowCardinality\(Nullable\(/i.test(colType)) {
        if (/^LowCardinality\(/i.test(colType)) {
          colType = `LowCardinality(Nullable(${colType.slice('LowCardinality('.length, -1)}))`;
        } else {
          colType = `Nullable(${colType})`;
        }
      }
      let colDef = `  ${qMy(cName)} ${colType}`;
      if (col.defaultValue.trim()) {
        const val = col.defaultValue.trim();
        colDef += ` DEFAULT ${val}`;
      }
      if (col.comment.trim()) {
        colDef += ` COMMENT '${col.comment.trim().replace(/'/g, "\\'")}'`;
      }
      lines.push(colDef);
    });
    const orderCols =
      pkCols.length > 1
        ? `(${pkCols.map((c) => `${qMy(c.name.trim())}`).join(', ')})`
        : pkCols.length === 1
        ? `${qMy(pkCols[0].name.trim())}`
        : 'tuple()';
    return `CREATE TABLE ${dbPrefix}${qMy(cleanTable)} (\n${lines.join(',\n')}\n) ENGINE = MergeTree() ORDER BY ${orderCols};`;
  } else {
    // SQLite
    columns.forEach((col) => {
      const cName = col.name.trim();
      if (!cName) return;

      let colDef = `  "${cName}" ${col.dataType.toUpperCase()}`;
      if (col.lengthOrValues.trim()) {
        colDef += `(${col.lengthOrValues.trim()})`;
      }
      if (col.isPrimaryKey && pkCols.length === 1) {
        colDef += ' PRIMARY KEY';
        if (col.isAutoIncrement) {
          colDef += ' AUTOINCREMENT';
        }
      } else if (col.isNotNull) {
        colDef += ' NOT NULL';
      }

      if (col.defaultValue.trim()) {
        const val = col.defaultValue.trim();
        if (val.toUpperCase() === 'CURRENT_TIMESTAMP' || val.toUpperCase() === 'NULL' || !isNaN(Number(val))) {
          colDef += ` DEFAULT ${val}`;
        } else if (val.startsWith("'") && val.endsWith("'")) {
          colDef += ` DEFAULT ${val}`;
        } else {
          colDef += ` DEFAULT '${val}'`;
        }
      }
      lines.push(colDef);
    });

    if (pkCols.length > 1) {
      lines.push(`  PRIMARY KEY (${pkCols.map((c) => `"${c.name.trim()}"`).join(', ')})`);
    }

    foreignKeys.forEach((fk) => {
      if (!fk.columnName.trim() || !fk.refTable.trim() || !fk.refColumn.trim()) return;
      const fkName = fk.name.trim() || `fk_${cleanTable}_${fk.columnName.trim()}`;
      let fkDef = `  CONSTRAINT "${fkName}" FOREIGN KEY ("${fk.columnName.trim()}") REFERENCES "${fk.refTable.trim()}" ("${fk.refColumn.trim()}")`;
      if (fk.onDelete) fkDef += ` ON DELETE ${fk.onDelete}`;
      if (fk.onUpdate) fkDef += ` ON UPDATE ${fk.onUpdate}`;
      lines.push(fkDef);
    });

    const statements: string[] = [];
    statements.push(`CREATE TABLE "${cleanTable}" (\n${lines.join(',\n')}\n);`);

    indexes.forEach((idx) => {
      const validCols = idx.columns.filter((c) => c.name.trim() && validColNames.includes(c.name.trim()));
      if (validCols.length === 0) return;

      const colParts = validCols
        .map((c) => {
          let part = `"${c.name.trim()}"`;
          if (c.order === 'DESC') part += ' DESC';
          return part;
        })
        .join(', ');

      const autoPrefix = idx.type === 'UNIQUE' ? 'uk' : 'idx';
      const idxName = idx.name.trim() || `${autoPrefix}_${cleanTable}_${validCols.map((c) => c.name.trim()).join('_')}`;
      const isUnique = idx.type === 'UNIQUE' ? 'UNIQUE ' : '';

      statements.push(`CREATE ${isUnique}INDEX "${idxName}" ON "${cleanTable}" (${colParts});`);
    });

    triggers.forEach((trg) => {
      if (!trg.name.trim() && !trg.statement.trim()) return;
      statements.push(generateTriggerDDL({ driver, database, targetSchema, tableName: cleanTable, trigger: trg }));
    });

    return statements.join('\n\n');
  }
}

type SelectedNodeType =
  | { type: 'table' }
  | { type: 'columns_folder' }
  | { type: 'column'; id: string }
  | { type: 'keys_folder' }
  | { type: 'key'; id: string }
  | { type: 'indexes_folder' }
  | { type: 'index'; id: string }
  | { type: 'foreign_keys_folder' }
  | { type: 'foreign_key'; id: string }
  | { type: 'checks_folder' }
  | { type: 'check'; id: string }
  | { type: 'triggers_folder' }
  | { type: 'trigger'; id: string }
  | { type: 'virtual_columns_folder' }
  | { type: 'virtual_foreign_keys_folder' };

export const CreateTableModal: React.FC<CreateTableModalProps> = ({
  isOpen,
  mode = 'create',
  initialTableName = '',
  connection,
  database,
  schema,
  onClose,
  onTableCreated,
  onTableUpdated,
}) => {
  const isEditMode = mode === 'edit';
  const [tableName, setTableName] = useState('');
  const [tableComment, setTableComment] = useState('');
  const [engine, setEngine] = useState('InnoDB');
  const [charset, setCharset] = useState('utf8mb4');
  const [collation, setCollation] = useState('utf8mb4_unicode_ci');
  const [isUnlogged, setIsUnlogged] = useState(false);
  const [columns, setColumns] = useState<ColumnDefinition[]>([]);
  const [indexes, setIndexes] = useState<IndexDefinition[]>([]);
  const [checkConstraints, setCheckConstraints] = useState<CheckConstraintDefinition[]>([]);
  const [foreignKeys, setForeignKeys] = useState<ForeignKeyDefinition[]>([]);
  const [triggers, setTriggers] = useState<TriggerDefinition[]>([]);
  const [refTableColumnsMap, setRefTableColumnsMap] = useState<Record<string, string[]>>({});
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [copiedSql, setCopiedSql] = useState(false);
  const [draggedColIndex, setDraggedColIndex] = useState<number | null>(null);
  const [dragOverColIndex, setDragOverColIndex] = useState<number | null>(null);

  // Tree selection & expansion
  const [selectedNode, setSelectedNode] = useState<SelectedNodeType>({ type: 'table' });
  const [showPreviewPane, setShowPreviewPane] = useState(true);
  const [expandedFolders, setExpandedFolders] = useState<{ [key: string]: boolean }>({
    columns: true,
    keys: true,
    indexes: true,
    foreign_keys: false,
    checks: false,
    triggers: false,
    virtual_columns: false,
    virtual_foreign_keys: false,
  });

  // States for Edit Mode tracking
  const [originalColumns, setOriginalColumns] = useState<ColumnMeta[]>([]);
  const [originalIndexes, setOriginalIndexes] = useState<IndexMeta[]>([]);
  const [originalCheckConstraints, setOriginalCheckConstraints] = useState<CheckConstraintMeta[]>([]);
  const [originalForeignKeys, setOriginalForeignKeys] = useState<ForeignKeyMeta[]>([]);
  const [originalTriggers, setOriginalTriggers] = useState<TriggerMeta[]>([]);
  const [originalPrimaryKeys, setOriginalPrimaryKeys] = useState<string[]>([]);
  const [originalTableComment, setOriginalTableComment] = useState('');
  const [isLoadingStructure, setIsLoadingStructure] = useState(false);

  const driver = connection?.driver || 'mysql';
  const targetSchema = schema || getDefaultSchema(driver, database);

  const typeGroups = useMemo(() => {
    if (driver === 'postgres') return POSTGRES_TYPE_GROUPS;
    if (driver === 'sqlite') return SQLITE_TYPE_GROUPS;
    if (driver === 'mariadb') return MARIADB_TYPE_GROUPS;
    if (driver === 'mssql') return MSSQL_TYPE_GROUPS;
    if (driver === 'oracle') return ORACLE_TYPE_GROUPS;
    if (driver === 'clickhouse') return CLICKHOUSE_TYPE_GROUPS;
    return MYSQL_TYPE_GROUPS;
  }, [driver]);

  const indexTypeOptions = useMemo(() => {
    if (driver === 'mysql' || driver === 'mariadb') {
      return [
        { value: 'INDEX', label: 'INDEX (Normal)' },
        { value: 'UNIQUE', label: 'UNIQUE' },
        { value: 'FULLTEXT', label: 'FULLTEXT' },
        { value: 'SPATIAL', label: 'SPATIAL' },
      ];
    }
    return [
      { value: 'INDEX', label: 'INDEX (Normal)' },
      { value: 'UNIQUE', label: 'UNIQUE' },
    ];
  }, [driver]);

  const indexMethodOptions = useMemo(() => {
    if (driver === 'postgres') {
      return [
        { value: 'BTREE', label: 'BTREE' },
        { value: 'HASH', label: 'HASH' },
        { value: 'GIN', label: 'GIN' },
        { value: 'GIST', label: 'GIST' },
        { value: 'BRIN', label: 'BRIN' },
        { value: 'SPGIST', label: 'SPGIST' },
        { value: 'HNSW', label: 'HNSW (pgvector)' },
        { value: 'IVFFLAT', label: 'IVFFLAT (pgvector)' },
      ];
    }
    return [
      { value: 'BTREE', label: 'BTREE' },
      { value: 'HASH', label: 'HASH' },
    ];
  }, [driver]);

  const toggleFolder = (key: string) => {
    setExpandedFolders((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  useEffect(() => {
    if (!isOpen) return;
    if (connection?.driver?.toLowerCase() === 'redis') {
      onClose();
      return;
    }

    setCopiedSql(false);
    setDraggedColIndex(null);
    setDragOverColIndex(null);

    if (isEditMode && initialTableName && connection) {
      setIsLoadingStructure(true);
      setTableName(initialTableName);
      SchemaService.GetTableStructure(
        connection.id,
        database || connection.databaseName || 'main',
        targetSchema,
        initialTableName
      )
        .then((structure) => {
          if (!structure) return;
          if (structure.engine) setEngine(structure.engine);
          if (structure.collation) setCollation(structure.collation);
          const cmt = structure.comment || '';
          setTableComment(cmt);
          setOriginalTableComment(cmt);

          const cols = structure.columns || [];
          setOriginalColumns(cols);
          const pks = structure.primaryKeys || [];
          setOriginalPrimaryKeys(pks);

          const mappedCols: ColumnDefinition[] = cols.map((col, idx) => {
            const isMySqlFamily = driver === 'mysql' || driver === 'mariadb';
            const pgParsed = driver === 'postgres' ? parsePgColumnType(col.dataType) : null;
            const myParsed = isMySqlFamily ? parseMySqlColumnType(col.dataType) : null;
            const parsed = pgParsed ?? myParsed ?? parseColumnType(col.dataType);
            const kind = isMySqlFamily && (col.columnKind === 'VIRTUAL' || col.columnKind === 'STORED') ? col.columnKind : undefined;
            return {
              id: 'col-' + idx + '-' + col.name,
              name: col.name,
              originalName: col.name,
              dataType: parsed.baseType,
              lengthOrValues: parsed.lengthOrValues,
              arraySuffix: pgParsed ? pgParsed.arraySuffix : '',
              isPrimaryKey: Boolean(col.isPrimaryKey || pks.includes(col.name)),
              isAutoIncrement: Boolean(col.isAutoIncrement),
              isNotNull: !col.isNullable,
              // The designer keeps a generated column's expression in defaultValue.
              defaultValue: kind ? col.generationExpression || '' : col.defaultValue || '',
              comment: col.comment || '',
              ...(isMySqlFamily
                ? {
                    columnKind: kind ?? ('NORMAL' as const),
                    onUpdate: col.onUpdate || '',
                    isUnsigned: myParsed?.isUnsigned ?? false,
                    isZerofill: myParsed?.isZerofill ?? false,
                  }
                : {}),
            };
          });

          const finalCols =
            mappedCols.length > 0
              ? mappedCols
              : [
                  {
                    id: 'col-1',
                    name: 'id',
                    dataType: driver === 'sqlite' ? 'INTEGER' : driver === 'postgres' ? 'BIGINT' : 'INT',
                    lengthOrValues: '',
                    isPrimaryKey: true,
                    isAutoIncrement: true,
                    isNotNull: true,
                    defaultValue: '',
                    comment: '',
                  },
                ];

          setColumns(finalCols);
          setSelectedNode({ type: 'column', id: finalCols[0].id });

          const idxs = (structure.indexes || []).filter(
            (idx) => !idx.isPrimary && idx.name !== 'PRIMARY'
          );
          setOriginalIndexes(idxs);
          const mappedIdxs: IndexDefinition[] = idxs.map((idx, i) => {
            let idxType: 'INDEX' | 'UNIQUE' | 'FULLTEXT' | 'SPATIAL' = 'INDEX';
            if (idx.isUnique) idxType = 'UNIQUE';
            else if (idx.type?.toUpperCase() === 'FULLTEXT') idxType = 'FULLTEXT';
            else if (idx.type?.toUpperCase() === 'SPATIAL') idxType = 'SPATIAL';

            return {
              id: 'idx-' + i + '-' + idx.name,
              name: idx.name,
              originalName: idx.name,
              type: idxType,
              method: idx.method ? idx.method.toUpperCase() : 'BTREE',
              columns: (idx.columns || []).map((colName, colIdx) => ({
                name: colName,
                order: idx.descending?.[colIdx] ? 'DESC' : 'ASC',
                length: idx.subParts?.[colIdx] && idx.subParts[colIdx] > 0 ? String(idx.subParts[colIdx]) : '',
              })),
              comment: idx.comment || '',
            };
          });
          setIndexes(mappedIdxs);

          const chks = structure.checkConstraints || [];
          setOriginalCheckConstraints(chks);
          setCheckConstraints(
            chks.map((chk, i) => ({
              id: 'chk-' + i + '-' + chk.name,
              name: chk.name,
              originalName: chk.name,
              clause: chk.clause,
            }))
          );

          const fks = structure.foreignKeys || [];
          setOriginalForeignKeys(fks);
          setForeignKeys(
            fks.map((fk, i) => ({
              id: 'fk-' + i + '-' + fk.constraintName,
              name: fk.constraintName,
              originalName: fk.constraintName,
              columnName: fk.columnName,
              refSchema: fk.refSchema || '',
              refTable: fk.refTable,
              refColumn: fk.refColumn,
              columns: fk.columns && fk.columns.length > 1 ? fk.columns : undefined,
              refColumns: fk.refColumns && fk.refColumns.length > 1 ? fk.refColumns : undefined,
              onUpdate: (fk.onUpdate || 'NO ACTION').toUpperCase(),
              onDelete: (fk.onDelete || 'NO ACTION').toUpperCase(),
            }))
          );

          const trgs = (structure as any).triggers || [];
          setOriginalTriggers(trgs);
          setTriggers(
            trgs.map((t: TriggerMeta, i: number) => ({
              id: 'trg-' + i + '-' + t.name,
              name: t.name,
              originalName: t.name,
              timing: (t.timing || 'BEFORE').toUpperCase(),
              event: (t.event || 'INSERT').toUpperCase(),
              statement: t.statement || '',
            }))
          );
        })
        .catch((err) => {
          console.error('Failed to load table structure:', err);
          alertError(
            err?.message || 'Failed to fetch table structure',
            'Error Loading Structure'
          );
        })
        .finally(() => {
          setIsLoadingStructure(false);
        });
    } else {
      setTableName('');
      setTableComment('');
      setEngine('InnoDB');
      setCharset('utf8mb4');
      setCollation('utf8mb4_unicode_ci');
      setIsUnlogged(false);
      setIndexes([]);
      setCheckConstraints([]);
      setForeignKeys([]);
      setTriggers([]);
      setOriginalColumns([]);
      setOriginalIndexes([]);
      setOriginalCheckConstraints([]);
      setOriginalForeignKeys([]);
      setOriginalTriggers([]);
      setOriginalPrimaryKeys([]);
      setOriginalTableComment('');
      setIsLoadingStructure(false);

      const defaultCols: ColumnDefinition[] = [
        {
          id: 'col-1',
          name: 'id',
          dataType:
            driver === 'clickhouse'
              ? 'UInt64'
              : driver === 'sqlite'
              ? 'INTEGER'
              : driver === 'postgres'
              ? 'BIGINT'
              : 'INT',
          lengthOrValues: '',
          isPrimaryKey: true,
          isAutoIncrement: driver !== 'clickhouse',
          isNotNull: true,
          defaultValue: '',
          comment: '',
        },
      ];
      setColumns(defaultCols);
      setSelectedNode({ type: 'column', id: defaultCols[0].id });
    }
  }, [isOpen, isEditMode, initialTableName, connection, database, targetSchema, driver]);

  // Handle ESC key
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && isOpen) {
        onClose();
      }
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [isOpen, onClose]);

  const handleAddColumn = () => {
    const newCol: ColumnDefinition = {
      id: 'col-' + Date.now() + '-' + Math.random().toString(36).substring(2, 6),
      name: `col_${columns.length + 1}`,
      dataType: driver === 'clickhouse' ? 'String' : driver === 'sqlite' ? 'TEXT' : 'VARCHAR',
      lengthOrValues: driver === 'clickhouse' || driver === 'sqlite' ? '' : '255',
      isPrimaryKey: false,
      isAutoIncrement: false,
      isNotNull: false,
      defaultValue: '',
      comment: '',
    };
    setColumns((prev) => [...prev, newCol]);
    setSelectedNode({ type: 'column', id: newCol.id });
    setExpandedFolders((prev) => ({ ...prev, columns: true }));
  };

  const handleRemoveColumn = (id: string) => {
    if (columns.length <= 1) {
      alertWarning('A table must have at least one column.', 'Cannot Remove Column');
      return;
    }
    const colToRemove = columns.find((c) => c.id === id);
    const remaining = columns.filter((c) => c.id !== id);
    setColumns(remaining);

    if (selectedNode.type === 'column' && selectedNode.id === id) {
      setSelectedNode({ type: 'column', id: remaining[0].id });
    }

    if (colToRemove?.name) {
      setIndexes((prev) =>
        prev.map((idx) => ({
          ...idx,
          columns: idx.columns.filter((c) => c.name !== colToRemove.name),
        }))
      );
    }
  };

  const handleMoveColumn = (index: number, direction: 'up' | 'down') => {
    const targetIndex = direction === 'up' ? index - 1 : index + 1;
    if (targetIndex < 0 || targetIndex >= columns.length) return;
    setColumns((prev) => {
      const copy = [...prev];
      const temp = copy[index];
      copy[index] = copy[targetIndex];
      copy[targetIndex] = temp;
      return copy;
    });
  };

  const handleUpdateColumn = (id: string, updates: Partial<ColumnDefinition>) => {
    const oldCol = columns.find((c) => c.id === id);
    const oldName = oldCol?.name;

    setColumns((prev) =>
      prev.map((col) => {
        if (col.id !== id) return col;
        const next = { ...col, ...updates };

        if (updates.isPrimaryKey === true) {
          next.isNotNull = true;
        }

        if (updates.isAutoIncrement === true) {
          next.isPrimaryKey = true;
          next.isNotNull = true;
          if (driver === 'sqlite' && next.dataType !== 'INTEGER') {
            next.dataType = 'INTEGER';
          }
        }

        return next;
      })
    );

    if (updates.name && oldName && updates.name !== oldName) {
      setIndexes((prev) =>
        prev.map((idx) => ({
          ...idx,
          columns: idx.columns.map((c) => (c.name === oldName ? { ...c, name: updates.name! } : c)),
        }))
      );
    }
  };

  const handleAddIndex = () => {
    const namedCols = columns.filter((c) => c.name.trim());
    const firstCol = namedCols[0]?.name.trim() || '';
    const cleanTbl = tableName.trim() || 'table';
    const newIdx: IndexDefinition = {
      id: 'idx-' + Date.now() + '-' + Math.random().toString(36).substring(2, 6),
      name: firstCol ? `idx_${cleanTbl}_${firstCol}` : `idx_${cleanTbl}_${indexes.length + 1}`,
      type: 'INDEX',
      method: driver === 'sqlite' ? '' : 'BTREE',
      columns: firstCol ? [{ name: firstCol, order: 'ASC' }] : [],
      comment: '',
    };
    setIndexes((prev) => [...prev, newIdx]);
    setSelectedNode({ type: 'index', id: newIdx.id });
    setExpandedFolders((prev) => ({ ...prev, indexes: true }));
  };

  const handleUpdateIndex = (id: string, updates: Partial<IndexDefinition>) => {
    setIndexes((prev) => prev.map((idx) => (idx.id === id ? { ...idx, ...updates } : idx)));
  };

  const handleRemoveIndex = (id: string) => {
    const remaining = indexes.filter((idx) => idx.id !== id);
    setIndexes(remaining);
    if (selectedNode.type === 'index' && selectedNode.id === id) {
      setSelectedNode(remaining.length > 0 ? { type: 'index', id: remaining[0].id } : { type: 'indexes_folder' });
    }
  };

  const handleAddColumnToIndex = (indexId: string, colName: string) => {
    if (!colName) return;
    setIndexes((prev) =>
      prev.map((idx) => {
        if (idx.id !== indexId) return idx;
        if (idx.columns.some((c) => c.name === colName)) return idx;
        const newCols = [...idx.columns, { name: colName, order: 'ASC' as const }];
        return {
          ...idx,
          columns: newCols,
        };
      })
    );
  };

  const handleRemoveColumnFromIndex = (indexId: string, colIndex: number) => {
    setIndexes((prev) =>
      prev.map((idx) => {
        if (idx.id !== indexId) return idx;
        const newCols = idx.columns.filter((_, i) => i !== colIndex);
        return { ...idx, columns: newCols };
      })
    );
  };

  // Generate DDL SQL string
  const handleAddCheckConstraint = () => {
    const cleanTbl = tableName.trim() || 'tbl';
    const newId = 'chk-' + Date.now() + '-' + Math.random().toString(36).substring(2, 6);
    const newChk: CheckConstraintDefinition = {
      id: newId,
      name: `chk_${cleanTbl}_${checkConstraints.length + 1}`,
      clause: '',
    };
    setCheckConstraints((prev) => [...prev, newChk]);
    setSelectedNode({ type: 'check', id: newId });
    setExpandedFolders((prev) => ({ ...prev, checks: true }));
  };

  const handleUpdateCheckConstraint = (id: string, updates: Partial<CheckConstraintDefinition>) => {
    setCheckConstraints((prev) => prev.map((chk) => (chk.id === id ? { ...chk, ...updates } : chk)));
  };

  const handleRemoveCheckConstraint = (id: string) => {
    const remaining = checkConstraints.filter((chk) => chk.id !== id);
    setCheckConstraints(remaining);
    if (selectedNode.type === 'check' && selectedNode.id === id) {
      setSelectedNode(remaining.length > 0 ? { type: 'check', id: remaining[0].id } : { type: 'checks_folder' });
    }
  };

  const fetchRefTableColumns = async (refTbl: string, refSch?: string) => {
    const tbl = refTbl.trim();
    if (!tbl || !connection) return;
    if (refTableColumnsMap[tbl]) return;
    try {
      const struct = await SchemaService.GetTableStructure(
        connection.id,
        database || connection.databaseName || 'main',
        refSch?.trim() || targetSchema,
        tbl
      );
      if (struct?.columns) {
        setRefTableColumnsMap((prev) => ({
          ...prev,
          [tbl]: struct.columns!.map((c) => c.name),
        }));
      }
    } catch {
      // ignore lookup errors for non-existent / unsaved tables
    }
  };

  const handleAddForeignKey = () => {
    const cleanTbl = tableName.trim() || 'tbl';
    const firstCol = columns.find((c) => c.name.trim())?.name.trim() || '';
    const newId = 'fk-' + Date.now() + '-' + Math.random().toString(36).substring(2, 6);
    const newFk: ForeignKeyDefinition = {
      id: newId,
      name: firstCol ? `fk_${cleanTbl}_${firstCol}` : `fk_${cleanTbl}_${foreignKeys.length + 1}`,
      columnName: firstCol,
      refSchema: targetSchema || '',
      refTable: '',
      refColumn: '',
      onUpdate: 'NO ACTION',
      onDelete: 'NO ACTION',
    };
    setForeignKeys((prev) => [...prev, newFk]);
    setSelectedNode({ type: 'foreign_key', id: newId });
    setExpandedFolders((prev) => ({ ...prev, foreign_keys: true }));
  };

  const handleUpdateForeignKey = (id: string, updates: Partial<ForeignKeyDefinition>) => {
    setForeignKeys((prev) => prev.map((fk) => (fk.id === id ? { ...fk, ...updates } : fk)));
    if (updates.refTable !== undefined) {
      fetchRefTableColumns(updates.refTable, updates.refSchema);
    }
  };

  const handleRemoveForeignKey = (id: string) => {
    const remaining = foreignKeys.filter((fk) => fk.id !== id);
    setForeignKeys(remaining);
    if (selectedNode.type === 'foreign_key' && selectedNode.id === id) {
      setSelectedNode(remaining.length > 0 ? { type: 'foreign_key', id: remaining[0].id } : { type: 'foreign_keys_folder' });
    }
  };

  const handleAddTrigger = () => {
    const cleanTbl = tableName.trim() || 'tbl';
    const newId = 'trg-' + Date.now() + '-' + Math.random().toString(36).substring(2, 6);
    const defaultStmt =
      driver === 'postgres'
        ? 'EXECUTE FUNCTION my_trigger_fn()'
        : 'BEGIN\n  -- trigger SQL statements\nEND';
    const newTrg: TriggerDefinition = {
      id: newId,
      name: `trg_${cleanTbl}_before_insert_${triggers.length + 1}`,
      timing: driver === 'mssql' ? 'AFTER' : 'BEFORE',
      event: 'INSERT',
      statement: defaultStmt,
    };
    setTriggers((prev) => [...prev, newTrg]);
    setSelectedNode({ type: 'trigger', id: newId });
    setExpandedFolders((prev) => ({ ...prev, triggers: true }));
  };

  const handleUpdateTrigger = (id: string, updates: Partial<TriggerDefinition>) => {
    setTriggers((prev) => prev.map((t) => (t.id === id ? { ...t, ...updates } : t)));
  };

  const handleRemoveTrigger = (id: string) => {
    const remaining = triggers.filter((t) => t.id !== id);
    setTriggers(remaining);
    if (selectedNode.type === 'trigger' && selectedNode.id === id) {
      setSelectedNode(remaining.length > 0 ? { type: 'trigger', id: remaining[0].id } : { type: 'triggers_folder' });
    }
  };

  const alterResult = useMemo<AlterSqlResult | null>(() => {
    if (!isEditMode) return null;
    return generateAlterSql({
      driver,
      database,
      targetSchema,
      initialTableName,
      newTableName: tableName,
      originalColumns,
      columns,
      originalIndexes,
      indexes,
      originalCheckConstraints,
      checkConstraints,
      originalForeignKeys,
      foreignKeys,
      originalTriggers,
      triggers,
      originalPrimaryKeys,
      originalTableComment,
      tableComment,
    });
  }, [
    isEditMode,
    tableName,
    columns,
    indexes,
    checkConstraints,
    foreignKeys,
    triggers,
    database,
    targetSchema,
    tableComment,
    driver,
    initialTableName,
    originalColumns,
    originalIndexes,
    originalCheckConstraints,
    originalForeignKeys,
    originalTriggers,
    originalPrimaryKeys,
    originalTableComment,
  ]);

  const generatedSql = useMemo(() => {
    if (alterResult) {
      return alterResult.sql;
    }

    return generateCreateTableSql({
      driver,
      database,
      targetSchema,
      tableName,
      columns,
      indexes,
      checkConstraints,
      foreignKeys,
      triggers,
      isUnlogged,
      engine,
      charset,
      collation,
      tableComment,
    });
  }, [
    alterResult,
    tableName,
    columns,
    indexes,
    checkConstraints,
    foreignKeys,
    triggers,
    isUnlogged,
    database,
    targetSchema,
    engine,
    charset,
    collation,
    tableComment,
    driver,
  ]);

  const handleCopySql = () => {
    if (!generatedSql) return;
    navigator.clipboard.writeText(generatedSql);
    setCopiedSql(true);
    setTimeout(() => setCopiedSql(false), 1500);
  };

  const handleCreateTable = async () => {
    if (!connection) return;

    const cleanTable = tableName.trim();
    if (!cleanTable) {
      alertWarning('Please enter a valid table name.', 'Missing Table Name');
      return;
    }

    if (!/^[a-zA-Z0-9_$-]+$/.test(cleanTable)) {
      alertWarning(
        'Table name can only contain letters, numbers, underscores, dashes, and dollar signs.',
        'Invalid Table Name'
      );
      return;
    }

    const validCols = columns.filter((c) => c.name.trim().length > 0);
    if (validCols.length === 0) {
      alertWarning('Please define at least one column with a valid name.', 'Missing Column Names');
      return;
    }

    const nameSet = new Set<string>();
    for (const c of validCols) {
      const lower = c.name.trim().toLowerCase();
      if (nameSet.has(lower)) {
        alertWarning(`Duplicate column name detected: "${c.name.trim()}".`, 'Duplicate Column Name');
        return;
      }
      nameSet.add(lower);
    }

    setIsSubmitting(true);
    try {
      const execId = 'create-table-' + Date.now();
      await QueryService.ExecuteQuery({
        executionId: execId,
        connectionId: connection.id,
        database: database || connection.databaseName || 'main',
        schema: targetSchema,
        sql: generatedSql,
        limit: 10,
        offset: 0,
      } as any);

      const schemaKey = `${connection.id}:${database}:${targetSchema}`;
      try {
        const objects = await SchemaService.GetObjects(connection.id, database, targetSchema);
        if (objects) {
          useConnectionStore.getState().setTreeObjects(schemaKey, objects as any);
        }
      } catch {}

      useWorkbenchStore.getState().openTab({
        id: `table-${connection.id}-${database}-${cleanTable}`,
        title: cleanTable,
        type: 'table_data',
        connectionId: connection.id,
        database: database,
        schema: targetSchema,
        table: cleanTable,
        driver: connection.driver,
      });

      alertSuccess(
        `Table "${cleanTable}" has been created successfully in database "${database}".`,
        'Table Created'
      );

      onTableCreated?.(cleanTable);
      onClose();
    } catch (err: any) {
      alertError(
        err?.message || String(err),
        'Failed to Create Table',
        generatedSql
      );
    } finally {
      setIsSubmitting(false);
    }
  };

  const handleEditTable = async () => {
    if (!connection) return;
    const cleanTable = tableName.trim();
    if (!cleanTable) {
      alertWarning('Please enter a valid table name.', 'Missing Table Name');
      return;
    }

    if (alterResult && alterResult.validationErrors.length > 0) {
      alertWarning(alterResult.validationErrors[0], 'Invalid SQLite ALTER TABLE');
      return;
    }

    if (alterResult?.requiresRebuild) {
      alertWarning(
        `SQLite does not support altering ${alterResult.rebuildReasons.join(', ')} via ALTER TABLE (requires table rebuild).`,
        'Table Rebuild Required'
      );
      return;
    }

    if (!generatedSql || generatedSql.startsWith('-- No changes')) {
      alertWarning('No structure changes detected to apply.', 'No Changes');
      return;
    }

    const validCols = columns.filter((c) => c.name.trim().length > 0);
    if (validCols.length === 0) {
      alertWarning('Please define at least one column with a valid name.', 'Missing Column Names');
      return;
    }

    const nameSet = new Set<string>();
    for (const c of validCols) {
      const lower = c.name.trim().toLowerCase();
      if (nameSet.has(lower)) {
        alertWarning(`Duplicate column name detected: "${c.name.trim()}".`, 'Duplicate Column Name');
        return;
      }
      nameSet.add(lower);
    }

    setIsSubmitting(true);
    try {
      const execId = 'alter-table-' + Date.now();
      await QueryService.ExecuteQuery({
        executionId: execId,
        connectionId: connection.id,
        database: database || connection.databaseName || 'main',
        schema: targetSchema,
        sql: generatedSql,
        limit: 10,
        offset: 0,
      } as any);

      const schemaKey = `${connection.id}:${database}:${targetSchema}`;
      try {
        const objects = await SchemaService.GetObjects(connection.id, database, targetSchema);
        if (objects) {
          useConnectionStore.getState().setTreeObjects(schemaKey, objects as any);
        }
      } catch {}

      const workbenchTabs = useWorkbenchStore.getState().tabs;
      const matchingTab = workbenchTabs.find(
        (t) => t.type === 'table_data' && (t.table === initialTableName || t.table === cleanTable)
      );
      if (matchingTab) {
        if (cleanTable !== initialTableName) {
          useWorkbenchStore.getState().renameTab(matchingTab.id, cleanTable);
        }
        useWorkbenchStore.getState().refreshTab(matchingTab.id);
      }

      alertSuccess(
        `Structure for table "${cleanTable}" has been updated successfully.`,
        'Table Structure Updated'
      );

      onTableUpdated?.(cleanTable);
      onClose();
    } catch (err: any) {
      alertError(
        err?.message || String(err),
        'Failed to Update Table Structure',
        generatedSql
      );
    } finally {
      setIsSubmitting(false);
    }
  };

  const handleSave = async (e?: React.FormEvent) => {
    if (e) e.preventDefault();
    if (isEditMode) {
      await handleEditTable();
    } else {
      await handleCreateTable();
    }
  };

  const availableTables = useMemo(() => {
    if (!connection) return [] as string[];
    const schemaKey = `${connection.id}:${database}:${targetSchema}`;
    const objs = useConnectionStore.getState().treeObjects[schemaKey] || [];
    return objs.filter((o) => o.type === 'table').map((o) => o.name);
  }, [connection, database, targetSchema, isOpen]);

  if (!isOpen) return null;

  if (driver === 'qdrant' && !isEditMode) {
    return (
      <QdrantCreateCollectionModal
        isOpen={isOpen}
        onClose={onClose}
        connection={connection}
        database={database}
        onCollectionCreated={onTableCreated}
      />
    );
  }

  if (driver === 'qdrant' && isEditMode) {
    return (
      <QdrantCollectionModal
        isOpen={isOpen}
        onClose={onClose}
        connection={connection}
        database={database}
        collectionName={initialTableName || ''}
        onUpdated={() => onTableUpdated?.(initialTableName || '')}
      />
    );
  }

  if (driver === 'elasticsearch' && !isEditMode) {
    return (
      <ElasticsearchCreateIndexModal
        isOpen={isOpen}
        onClose={onClose}
        connection={connection}
        database={database}
        onIndexCreated={onTableCreated}
      />
    );
  }

  if (driver === 'elasticsearch' && isEditMode) {
    return (
      <ElasticsearchIndexModal
        isOpen={isOpen}
        onClose={onClose}
        connection={connection}
        database={database}
        indexName={initialTableName || ''}
        onUpdated={() => onTableUpdated?.(initialTableName || '')}
      />
    );
  }

  if (driver === 'mongodb' && connection && !isEditMode) {
    return (
      <MongoCreateCollectionModal
        isOpen={isOpen}
        onClose={onClose}
        connectionId={connection.id}
        database={database || 'admin'}
        onSuccess={(createdName) => onTableCreated?.(createdName)}
      />
    );
  }

  if (driver === 'mongodb' && connection && isEditMode) {
    return (
      <MongoCollectionModal
        isOpen={isOpen}
        onClose={onClose}
        connectionId={connection.id}
        database={database || 'admin'}
        collectionName={initialTableName || ''}
        onSuccess={() => onTableUpdated?.(initialTableName || '')}
      />
    );
  }

  const pkCols = columns.filter((c) => c.isPrimaryKey && c.name.trim());
  const activeCol =
    selectedNode.type === 'column'
      ? columns.find((c) => c.id === selectedNode.id) || columns[0]
      : columns[0];
  const activeIdx =
    selectedNode.type === 'index'
      ? indexes.find((i) => i.id === selectedNode.id) || indexes[0]
      : indexes[0];
  const activeChk =
    selectedNode.type === 'check'
      ? checkConstraints.find((c) => c.id === selectedNode.id) || checkConstraints[0]
      : checkConstraints[0];
  const activeFk =
    selectedNode.type === 'foreign_key'
      ? foreignKeys.find((f) => f.id === selectedNode.id) || foreignKeys[0]
      : foreignKeys[0];
  const activeTrg =
    selectedNode.type === 'trigger'
      ? triggers.find((t) => t.id === selectedNode.id) || triggers[0]
      : triggers[0];

  return (
    <div className="fixed inset-0 z-50 bg-[#1e1f22] text-[#bcbec4] flex flex-col font-sans select-none overflow-hidden animate-in fade-in duration-100">
      {/* 1. Window Title Bar */}
      <div className="flex h-10 items-center justify-between border-b border-[#393b40] px-3.5 bg-[#1e1f22] shrink-0">
        <div className="flex items-center gap-2">
          <div className="flex items-center justify-center w-5 h-5 rounded bg-[#2e436e] text-blue-400">
            <Table className="w-3.5 h-3.5 text-blue-300" />
          </div>
          <span className="text-xs font-semibold text-[#dfe1e5]">
            {isEditMode ? 'Modify' : 'New Table'}
          </span>
          {isEditMode && initialTableName && (
            <span className="text-xs text-[#999ca3] font-mono">
              — {initialTableName}
            </span>
          )}
        </div>

        <button
          type="button"
          onClick={onClose}
          className="w-7 h-7 flex items-center justify-center rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] transition-colors cursor-pointer"
          title="Close (Esc)"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {isLoadingStructure ? (
        <div className="flex-1 flex flex-col items-center justify-center gap-3 text-[#999ca3]">
          <RefreshCw className="h-6 w-6 animate-spin text-blue-400" />
          <span className="text-xs">Loading structure for table &ldquo;{initialTableName}&rdquo;...</span>
        </div>
      ) : (
        <>
          {/* 2. Main Middle Area: Split Left Tree & Right Form Editor */}
          <div className="flex-1 flex min-h-0 overflow-hidden">
            {/* Left Tree Panel */}
            <div className="w-[360px] shrink-0 border-r border-[#393b40] flex flex-col h-full bg-[#1e1f22]">
              {/* Tree Action Toolbar */}
              <div className="flex items-center justify-between px-2.5 py-1.5 border-b border-[#393b40] bg-[#1e1f22] shrink-0">
                <div className="flex items-center gap-0.5">
                  {/* Add Button */}
                  <button
                    type="button"
                    onClick={() => {
                      if (selectedNode.type === 'index' || selectedNode.type === 'indexes_folder') {
                        handleAddIndex();
                      } else if (selectedNode.type === 'check' || selectedNode.type === 'checks_folder') {
                        handleAddCheckConstraint();
                      } else {
                        handleAddColumn();
                      }
                    }}
                    className="p-1 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] transition-colors cursor-pointer"
                    title="Add (Alt+Insert)"
                  >
                    <Plus className="w-3.5 h-3.5" />
                  </button>

                  {/* Remove Button */}
                  <button
                    type="button"
                    onClick={() => {
                      if (selectedNode.type === 'column') {
                        handleRemoveColumn(selectedNode.id);
                      } else if (selectedNode.type === 'index') {
                        handleRemoveIndex(selectedNode.id);
                      } else if (selectedNode.type === 'check') {
                        handleRemoveCheckConstraint(selectedNode.id);
                      }
                    }}
                    disabled={selectedNode.type !== 'column' && selectedNode.type !== 'index' && selectedNode.type !== 'check'}
                    className="p-1 rounded text-[#999ca3] hover:text-rose-400 hover:bg-[#35373c] disabled:opacity-30 disabled:pointer-events-none transition-colors cursor-pointer"
                    title="Remove (Delete)"
                  >
                    <Minus className="w-3.5 h-3.5" />
                  </button>

                  {/* Edit Button */}
                  <button
                    type="button"
                    className="p-1 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] transition-colors cursor-pointer"
                    title="Edit"
                  >
                    <Pencil className="w-3 h-3" />
                  </button>

                  {/* Move Up Button (hidden on postgres) */}
                  {driver !== 'postgres' && (
                    <button
                      type="button"
                      disabled={
                        selectedNode.type !== 'column' ||
                        columns.findIndex((c) => c.id === selectedNode.id) <= 0
                      }
                      onClick={() => {
                        if (selectedNode.type === 'column') {
                          const idx = columns.findIndex((c) => c.id === selectedNode.id);
                          if (idx > 0) handleMoveColumn(idx, 'up');
                        }
                      }}
                      className="p-1 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] disabled:opacity-30 disabled:pointer-events-none transition-colors cursor-pointer"
                      title="Move Up (Alt+Up)"
                    >
                      <ArrowUp className="w-3.5 h-3.5" />
                    </button>
                  )}

                  {/* Move Down Button (hidden on postgres) */}
                  {driver !== 'postgres' && (
                    <button
                      type="button"
                      disabled={
                        selectedNode.type !== 'column' ||
                        columns.findIndex((c) => c.id === selectedNode.id) === -1 ||
                        columns.findIndex((c) => c.id === selectedNode.id) >= columns.length - 1
                      }
                      onClick={() => {
                        if (selectedNode.type === 'column') {
                          const idx = columns.findIndex((c) => c.id === selectedNode.id);
                          if (idx !== -1 && idx < columns.length - 1) handleMoveColumn(idx, 'down');
                        }
                      }}
                      className="p-1 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] disabled:opacity-30 disabled:pointer-events-none transition-colors cursor-pointer"
                      title="Move Down (Alt+Down)"
                    >
                      <ArrowDown className="w-3.5 h-3.5" />
                    </button>
                  )}
                </div>
              </div>

              {/* Tree Content */}
              <div className="flex-1 overflow-y-auto py-1 font-mono text-xs select-none">
                {/* 1. Table Root Node */}
                <div
                  onClick={() => setSelectedNode({ type: 'table' })}
                  className={`flex items-center gap-1.5 px-3 py-1 cursor-pointer transition-colors ${
                    selectedNode.type === 'table'
                      ? 'bg-[#2e436e] text-white font-medium'
                      : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                  }`}
                >
                  <ChevronDown className="w-3.5 h-3.5 text-[#999ca3] shrink-0" />
                  <Table className="w-3.5 h-3.5 text-blue-400 shrink-0" />
                  <span className="font-semibold text-[11px] truncate">
                    {tableName.trim() || initialTableName || 'table'}
                  </span>
                  <span className="text-[10px] text-[#999ca3] truncate font-normal">
                    {database || 'db'} [{connection?.host || 'localhost'}]
                  </span>
                </div>

                <div className="pl-4">
                  {/* 2. Columns Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('columns');
                        setSelectedNode({ type: 'columns_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'columns_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.columns ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.columns ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">columns</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {columns.length}
                      </span>
                    </div>

                    {/* Columns Items */}
                    {expandedFolders.columns && (
                      <div className="pl-6 space-y-0.5 py-0.5">
                        {columns.map((col, idx) => {
                          const isSelected = selectedNode.type === 'column' && selectedNode.id === col.id;
                          const isBeingDragged = draggedColIndex === idx;
                          const isDragOver = dragOverColIndex === idx && draggedColIndex !== idx;

                          return (
                            <div
                              key={col.id}
                              onClick={() => setSelectedNode({ type: 'column', id: col.id })}
                              draggable={driver !== 'postgres'}
                              onDragStart={(e) => {
                                e.stopPropagation();
                                e.dataTransfer.effectAllowed = 'move';
                                e.dataTransfer.setData('text/plain', String(idx));
                                setDraggedColIndex(idx);
                              }}
                              onDragEnd={() => {
                                setDraggedColIndex(null);
                                setDragOverColIndex(null);
                              }}
                              onDragOver={(e) => {
                                if (draggedColIndex === null || (driver === 'postgres' && isEditMode)) return;
                                e.preventDefault();
                                e.dataTransfer.dropEffect = 'move';
                                if (dragOverColIndex !== idx) setDragOverColIndex(idx);
                              }}
                              onDragLeave={() => {
                                if (dragOverColIndex === idx) setDragOverColIndex(null);
                              }}
                              onDrop={(e) => {
                                if (draggedColIndex === null || (driver === 'postgres' && isEditMode)) return;
                                e.preventDefault();
                                if (draggedColIndex !== idx) {
                                  setColumns((prev) => {
                                    const copy = [...prev];
                                    const [moved] = copy.splice(draggedColIndex, 1);
                                    copy.splice(idx, 0, moved);
                                    return copy;
                                  });
                                }
                                setDraggedColIndex(null);
                                setDragOverColIndex(null);
                              }}
                              className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors group ${
                                isSelected
                                  ? 'bg-[#2e436e] text-white font-medium'
                                  : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                              } ${isBeingDragged ? 'opacity-35 bg-blue-950/40' : ''} ${
                                isDragOver ? 'bg-blue-600/20 border-t-2 border-t-blue-500' : ''
                              }`}
                            >
                              {driver !== 'postgres' ? (
                                <GripVertical className="w-3 h-3 text-[#6f737a] group-hover:text-[#999ca3] shrink-0 cursor-grab" />
                              ) : null}

                              <div className="w-3.5 h-3.5 flex items-center justify-center shrink-0">
                                {col.isPrimaryKey ? (
                                  <Key className="w-3 h-3 text-amber-400" />
                                ) : (
                                  <span className="text-[10px] text-[#999ca3] font-bold">🔤</span>
                                )}
                              </div>

                              <span className="text-[11px] font-mono truncate">
                                {col.name || 'unnamed'}
                              </span>

                              <span className="text-[10px] text-[#cf8e6d] truncate font-mono">
                                {col.dataType.toLowerCase()}
                                {col.lengthOrValues ? `(${col.lengthOrValues})` : ''}
                              </span>

                              {col.isAutoIncrement && (
                                <span className="text-[9px] text-[#999ca3] truncate font-normal">
                                  (auto increment)
                                </span>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* 3. Keys Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('keys');
                        setSelectedNode({ type: 'keys_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'keys_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.keys ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.keys ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">keys</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {pkCols.length > 0 ? 1 : 0}
                      </span>
                    </div>

                    {expandedFolders.keys && pkCols.length > 0 && (
                      <div className="pl-6 py-0.5">
                        <div
                          onClick={() => setSelectedNode({ type: 'key', id: 'primary' })}
                          className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors ${
                            selectedNode.type === 'key'
                              ? 'bg-[#2e436e] text-white font-medium'
                              : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                          }`}
                        >
                          <Key className="w-3 h-3 text-amber-400 shrink-0" />
                          <span className="text-[11px] font-mono">
                            PRIMARY ({pkCols.map((c) => c.name).join(', ')})
                          </span>
                        </div>
                      </div>
                    )}
                  </div>

                  {/* 4. Foreign Keys Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('foreign_keys');
                        setSelectedNode({ type: 'foreign_keys_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'foreign_keys_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.foreign_keys ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.foreign_keys ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">foreign keys</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {foreignKeys.length}
                      </span>
                    </div>

                    {expandedFolders.foreign_keys && (
                      <div className="pl-6 space-y-0.5 py-0.5">
                        {foreignKeys.map((fk) => {
                          const isSelected = selectedNode.type === 'foreign_key' && selectedNode.id === fk.id;
                          return (
                            <div
                              key={fk.id}
                              onClick={() => {
                                setSelectedNode({ type: 'foreign_key', id: fk.id });
                                if (fk.refTable) fetchRefTableColumns(fk.refTable, fk.refSchema);
                              }}
                              className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors ${
                                isSelected
                                  ? 'bg-[#2e436e] text-white font-medium'
                                  : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                              }`}
                            >
                              <Link2 className="w-3 h-3 text-sky-400 shrink-0" />
                              <span className="text-[11px] font-mono truncate">
                                {fk.name} ({fk.columnName || '?'}{fk.refTable ? ` -> ${fk.refTable}` : ''})
                              </span>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* 5. Indexes Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('indexes');
                        setSelectedNode({ type: 'indexes_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'indexes_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.indexes ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.indexes ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">indexes</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {indexes.length}
                      </span>
                    </div>

                    {expandedFolders.indexes && (
                      <div className="pl-6 space-y-0.5 py-0.5">
                        {indexes.map((idx) => {
                          const isSelected = selectedNode.type === 'index' && selectedNode.id === idx.id;
                          return (
                            <div
                              key={idx.id}
                              onClick={() => setSelectedNode({ type: 'index', id: idx.id })}
                              className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors ${
                                isSelected
                                  ? 'bg-[#2e436e] text-white font-medium'
                                  : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                              }`}
                            >
                              <Zap className="w-3 h-3 text-emerald-400 shrink-0" />
                              <span className="text-[11px] font-mono truncate">
                                {idx.name} ({idx.columns.map((c) => c.name).join(', ')})
                              </span>
                              {idx.type === 'UNIQUE' && (
                                <span className="text-[9px] text-[#999ca3] font-normal uppercase">
                                  UNIQUE
                                </span>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* 6. Checks Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('checks');
                        setSelectedNode({ type: 'checks_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'checks_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.checks ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.checks ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">checks</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {checkConstraints.length}
                      </span>
                    </div>

                    {expandedFolders.checks && (
                      <div className="pl-6 space-y-0.5 py-0.5">
                        {checkConstraints.map((chk) => {
                          const isSelected = selectedNode.type === 'check' && selectedNode.id === chk.id;
                          return (
                            <div
                              key={chk.id}
                              onClick={() => setSelectedNode({ type: 'check', id: chk.id })}
                              className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors ${
                                isSelected
                                  ? 'bg-[#2e436e] text-white font-medium'
                                  : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                              }`}
                            >
                              <Check className="w-3 h-3 text-cyan-400 shrink-0" />
                              <span className="text-[11px] font-mono truncate">
                                {chk.name}
                              </span>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* 7. Triggers Folder */}
                  <div>
                    <div
                      onClick={() => {
                        toggleFolder('triggers');
                        setSelectedNode({ type: 'triggers_folder' });
                      }}
                      className={`flex items-center justify-between px-3 py-1 cursor-pointer transition-colors ${
                        selectedNode.type === 'triggers_folder'
                          ? 'bg-[#2e436e] text-white font-medium'
                          : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                      }`}
                    >
                      <div className="flex items-center gap-1.5">
                        <ChevronDown
                          className={`w-3.5 h-3.5 text-[#999ca3] shrink-0 transition-transform ${
                            expandedFolders.triggers ? '' : '-rotate-90'
                          }`}
                        />
                        {expandedFolders.triggers ? (
                          <FolderOpen className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        ) : (
                          <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                        )}
                        <span className="text-[11px]">triggers</span>
                      </div>
                      <span className="text-[10px] text-[#999ca3] pr-2 font-mono">
                        {triggers.length}
                      </span>
                    </div>

                    {expandedFolders.triggers && (
                      <div className="pl-6 space-y-0.5 py-0.5">
                        {triggers.map((trg) => {
                          const isSelected = selectedNode.type === 'trigger' && selectedNode.id === trg.id;
                          return (
                            <div
                              key={trg.id}
                              onClick={() => setSelectedNode({ type: 'trigger', id: trg.id })}
                              className={`flex items-center gap-1.5 px-2 py-1 rounded-sm cursor-pointer transition-colors ${
                                isSelected
                                  ? 'bg-[#2e436e] text-white font-medium'
                                  : 'text-[#dfe1e5] hover:bg-[#2b2d30]'
                              }`}
                            >
                              <Zap className="w-3 h-3 text-purple-400 shrink-0" />
                              <span className="text-[11px] font-mono truncate">
                                {trg.name}
                              </span>
                              <span className="text-[9px] text-[#999ca3] font-normal uppercase shrink-0">
                                {trg.timing} {trg.event}
                              </span>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  <div className="flex items-center gap-1.5 px-3 py-1 cursor-pointer hover:bg-[#2b2d30] text-[#999ca3]">
                    <ChevronRight className="w-3.5 h-3.5 shrink-0" />
                    <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                    <span className="text-[11px]">virtual columns</span>
                  </div>

                  <div className="flex items-center gap-1.5 px-3 py-1 cursor-pointer hover:bg-[#2b2d30] text-[#999ca3]">
                    <ChevronRight className="w-3.5 h-3.5 shrink-0" />
                    <Folder className="w-3.5 h-3.5 text-[#e5a065] shrink-0" />
                    <span className="text-[11px]">virtual foreign keys</span>
                  </div>
                </div>
              </div>
            </div>

            {/* Right Detail Properties Editor Panel */}
            <div className="flex-1 flex flex-col h-full bg-[#1e1f22] overflow-y-auto">
              {/* Case 1: Column Properties */}
              {selectedNode.type === 'column' && activeCol && (
                <div className="p-6 max-w-3xl space-y-4">
                  {/* Top Item Header */}
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <div className="w-4 h-4 rounded border border-[#6f737a] flex items-center justify-center">
                        <Check className="w-3 h-3 text-[#3574f0]" />
                      </div>
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        {activeCol.name || 'unnamed_column'}
                      </span>
                    </div>
                    <button
                      type="button"
                      className="p-1 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] transition-colors"
                    >
                      <MoreHorizontal className="w-4 h-4" />
                    </button>
                  </div>

                  {/* Form Grid */}
                  <div className="space-y-3 text-xs">
                    {/* Name */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Name</label>
                      <input
                        type="text"
                        value={activeCol.name}
                        onChange={(e) => handleUpdateColumn(activeCol.id, { name: e.target.value })}
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    {/* Comment */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Comment</label>
                      <input
                        type="text"
                        value={activeCol.comment}
                        onChange={(e) => handleUpdateColumn(activeCol.id, { comment: e.target.value })}
                        placeholder=""
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5]"
                      />
                    </div>

                    {/* Data Type */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Data Type</label>
                      <div className="flex items-center gap-2">
                        <div className="flex-1">
                          <CustomTypeSelect
                            value={activeCol.dataType}
                            typeGroups={typeGroups}
                            onChange={(newType) => {
                              let autoLen = activeCol.lengthOrValues;
                              if (newType === 'VARCHAR' && !activeCol.lengthOrValues) autoLen = '255';
                              if (newType === 'CHAR' && !activeCol.lengthOrValues) autoLen = '50';
                              if (newType === 'DECIMAL' && !activeCol.lengthOrValues) autoLen = '10,2';
                              if (
                                ['INT', 'BIGINT', 'SMALLINT', 'TINYINT', 'DATETIME', 'TIMESTAMP', 'TEXT', 'JSON', 'BOOLEAN', 'UUID', 'INET4', 'INET6'].includes(newType) &&
                                (activeCol.lengthOrValues === '255' || activeCol.lengthOrValues === '50')
                              ) {
                                autoLen = '';
                              }
                              handleUpdateColumn(activeCol.id, { dataType: newType, lengthOrValues: autoLen });
                            }}
                          />
                        </div>
                        {/* Length / Precision */}
                        <input
                          type="text"
                          placeholder="Length"
                          value={activeCol.lengthOrValues}
                          onChange={(e) => handleUpdateColumn(activeCol.id, { lengthOrValues: e.target.value })}
                          className="w-28 h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono text-[11px]"
                        />
                      </div>
                    </div>

                    {/* Checkboxes: Not Null, Auto Increment, Primary Key */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4 py-1">
                      <div />
                      <div className="flex items-center gap-8">
                        <label className="flex items-center gap-2 cursor-pointer select-none">
                          <input
                            type="checkbox"
                            checked={activeCol.isNotNull}
                            disabled={activeCol.isPrimaryKey}
                            onChange={(e) => handleUpdateColumn(activeCol.id, { isNotNull: e.target.checked })}
                            className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                          />
                          <span className="text-[#dfe1e5]">Not Null</span>
                        </label>

                        {(driver === 'mysql' || driver === 'mariadb' || driver === 'sqlite' || driver === 'mssql' || driver === 'oracle') && (
                          <label className="flex items-center gap-2 cursor-pointer select-none">
                            <input
                              type="checkbox"
                              checked={activeCol.isAutoIncrement}
                              onChange={(e) => handleUpdateColumn(activeCol.id, { isAutoIncrement: e.target.checked })}
                              className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                            />
                            <span className="text-[#dfe1e5]">{driver === 'mssql' || driver === 'oracle' ? 'Identity' : 'Auto Increment'}</span>
                          </label>
                        )}

                        <label className="flex items-center gap-2 cursor-pointer select-none">
                          <input
                            type="checkbox"
                            checked={activeCol.isPrimaryKey}
                            onChange={(e) =>
                              handleUpdateColumn(activeCol.id, {
                                isPrimaryKey: e.target.checked,
                                isAutoIncrement: e.target.checked ? activeCol.isAutoIncrement : false,
                              })
                            }
                            className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                          />
                          <span className="text-[#dfe1e5] flex items-center gap-1">
                            <Key className="w-3 h-3 text-amber-400" />
                            <span>Primary Key</span>
                          </span>
                        </label>
                      </div>
                    </div>

                    {/* Column Kind */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Column Kind</label>
                      <select
                        value={activeCol.columnKind || 'NORMAL'}
                        onChange={(e) =>
                          handleUpdateColumn(activeCol.id, {
                            columnKind: e.target.value as 'NORMAL' | 'VIRTUAL' | 'STORED',
                          })
                        }
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono text-xs"
                      >
                        <option value="NORMAL">NORMAL</option>
                        {driver !== 'postgres' && <option value="VIRTUAL">VIRTUAL</option>}
                        <option value="STORED">STORED</option>
                      </select>
                    </div>

                    {/* Default / Generation Expression */}
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">
                        {activeCol.columnKind === 'VIRTUAL' || activeCol.columnKind === 'STORED'
                          ? 'Generation Expression'
                          : 'Default Expression'}
                      </label>
                      <input
                        type="text"
                        placeholder={
                          activeCol.columnKind === 'VIRTUAL' || activeCol.columnKind === 'STORED'
                            ? 'e.g. price * quantity'
                            : ''
                        }
                        value={activeCol.defaultValue}
                        onChange={(e) => handleUpdateColumn(activeCol.id, { defaultValue: e.target.value })}
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    {/* Unsigned & Zerofill (MySQL / MariaDB only) */}
                    {(driver === 'mysql' || driver === 'mariadb') && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4 py-1">
                        <div />
                        <div className="flex items-center gap-8">
                          <label className="flex items-center gap-2 cursor-pointer select-none">
                            <input
                              type="checkbox"
                              checked={Boolean(activeCol.isUnsigned)}
                              onChange={(e) =>
                                handleUpdateColumn(activeCol.id, {
                                  isUnsigned: e.target.checked,
                                  isZerofill: e.target.checked ? activeCol.isZerofill : false,
                                })
                              }
                              className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                            />
                            <span className="text-[#dfe1e5]">Unsigned</span>
                          </label>
                          <label className="flex items-center gap-2 cursor-pointer select-none">
                            <input
                              type="checkbox"
                              checked={Boolean(activeCol.isZerofill)}
                              onChange={(e) =>
                                handleUpdateColumn(activeCol.id, {
                                  isZerofill: e.target.checked,
                                  isUnsigned: e.target.checked ? true : activeCol.isUnsigned,
                                })
                              }
                              className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                            />
                            <span className="text-[#dfe1e5]">Zerofill</span>
                          </label>
                        </div>
                      </div>
                    )}

                    {/* Hidden (MySQL / MariaDB only) */}
                    {(driver === 'mysql' || driver === 'mariadb') && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <div />
                        <label className="flex items-center gap-2 cursor-pointer select-none">
                          <input
                            type="checkbox"
                            className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                          />
                          <span className="text-[#dfe1e5]">Hidden</span>
                        </label>
                      </div>
                    )}

                    {/* On Update (MySQL / MariaDB) */}
                    {(driver === 'mysql' || driver === 'mariadb') && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <label className="text-[#999ca3] font-medium">On Update</label>
                        <input
                          type="text"
                          placeholder="e.g. CURRENT_TIMESTAMP"
                          value={activeCol.onUpdate || ''}
                          onChange={(e) => handleUpdateColumn(activeCol.id, { onUpdate: e.target.value })}
                          className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                        />
                      </div>
                    )}

                    {/* Collation (MySQL / MariaDB only) */}
                    {(driver === 'mysql' || driver === 'mariadb') && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <label className="text-[#999ca3] font-medium">Collation</label>
                        <select
                          value={collation}
                        onChange={(e) => setCollation(e.target.value)}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono text-xs"
                      >
                        <option value="utf8mb4_unicode_ci">utf8mb4_unicode_ci</option>
                        <option value="utf8mb4_general_ci">utf8mb4_general_ci</option>
                        {driver === 'mariadb' ? (
                          <>
                            <option value="utf8mb4_uca1400_ai_ci">utf8mb4_uca1400_ai_ci</option>
                            <option value="utf8mb4_bin">utf8mb4_bin</option>
                          </>
                        ) : (
                          <option value="utf8mb4_0900_ai_ci">utf8mb4_0900_ai_ci</option>
                        )}
                        <option value="utf8_general_ci">utf8_general_ci</option>
                      </select>
                    </div>
                    )}
                  </div>
                </div>
              )}

              {/* Case 2: Table Properties */}
              {selectedNode.type === 'table' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center gap-2 pb-3 border-b border-[#393b40]/60">
                    <Table className="w-4 h-4 text-blue-400" />
                    <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                      {tableName || initialTableName || 'table'}
                    </span>
                  </div>

                  <div className="space-y-3 text-xs">
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Table Name *</label>
                      <input
                        type="text"
                        required
                        value={tableName}
                        onChange={(e) => setTableName(e.target.value)}
                        placeholder="e.g. users, products, orders"
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Database / Schema</label>
                      <div className="text-[#dfe1e5] font-mono text-xs px-2.5 py-1 bg-[#2b2d30]/60 rounded border border-[#393b40]">
                        {database || 'main'} {targetSchema ? `(${targetSchema})` : ''}
                      </div>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Comment</label>
                      <input
                        type="text"
                        value={tableComment}
                        onChange={(e) => setTableComment(e.target.value)}
                        placeholder="Optional table comment..."
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5]"
                      />
                    </div>

                    {(driver === 'mysql' || driver === 'mariadb') && (
                      <>
                        <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                          <label className="text-[#999ca3] font-medium">Engine</label>
                          <CustomSelect
                            value={engine}
                            onChange={setEngine}
                            options={
                              driver === 'mariadb'
                                ? [
                                    { value: 'InnoDB', label: 'InnoDB' },
                                    { value: 'Aria', label: 'Aria' },
                                    { value: 'MyISAM', label: 'MyISAM' },
                                    { value: 'MEMORY', label: 'MEMORY' },
                                    { value: 'ColumnStore', label: 'ColumnStore' },
                                    { value: 'MyRocks', label: 'MyRocks' },
                                    { value: 'CSV', label: 'CSV' },
                                  ]
                                : [
                                    { value: 'InnoDB', label: 'InnoDB' },
                                    { value: 'MyISAM', label: 'MyISAM' },
                                    { value: 'MEMORY', label: 'MEMORY' },
                                    { value: 'ARCHIVE', label: 'ARCHIVE' },
                                    { value: 'CSV', label: 'CSV' },
                                  ]
                            }
                          />
                        </div>

                        <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                          <label className="text-[#999ca3] font-medium">Charset</label>
                          <CustomSelect
                            value={charset}
                            onChange={(val) => {
                              setCharset(val);
                              if (val === 'utf8mb4') setCollation('utf8mb4_unicode_ci');
                              if (val === 'utf8') setCollation('utf8_general_ci');
                            }}
                            options={[
                              { value: 'utf8mb4', label: 'utf8mb4' },
                              { value: 'utf8', label: 'utf8' },
                              { value: 'latin1', label: 'latin1' },
                            ]}
                          />
                        </div>

                        <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                          <label className="text-[#999ca3] font-medium">Collation</label>
                          <CustomSelect
                            value={collation}
                            onChange={setCollation}
                            options={
                              driver === 'mariadb'
                                ? [
                                    { value: 'utf8mb4_unicode_ci', label: 'utf8mb4_unicode_ci' },
                                    { value: 'utf8mb4_general_ci', label: 'utf8mb4_general_ci' },
                                    { value: 'utf8mb4_uca1400_ai_ci', label: 'utf8mb4_uca1400_ai_ci' },
                                    { value: 'utf8mb4_bin', label: 'utf8mb4_bin' },
                                    { value: 'utf8_general_ci', label: 'utf8_general_ci' },
                                    { value: 'utf8_unicode_ci', label: 'utf8_unicode_ci' },
                                  ]
                                : [
                                    { value: 'utf8mb4_unicode_ci', label: 'utf8mb4_unicode_ci' },
                                    { value: 'utf8mb4_general_ci', label: 'utf8mb4_general_ci' },
                                    { value: 'utf8mb4_0900_ai_ci', label: 'utf8mb4_0900_ai_ci' },
                                    { value: 'utf8_general_ci', label: 'utf8_general_ci' },
                                    { value: 'utf8_unicode_ci', label: 'utf8_unicode_ci' },
                                  ]
                            }
                          />
                        </div>
                      </>
                    )}

                    {driver === 'postgres' && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <div />
                        <label className="flex items-center gap-2 cursor-pointer select-none">
                          <input
                            type="checkbox"
                            checked={isUnlogged}
                            onChange={(e) => setIsUnlogged(e.target.checked)}
                            className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                          />
                          <div>
                            <span className="text-[#dfe1e5] font-medium">Unlogged Table</span>
                            <p className="text-[10px] text-[#999ca3]">
                              Data is not written to WAL (faster writes, but reset on crash).
                            </p>
                          </div>
                        </label>
                      </div>
                    )}
                  </div>
                </div>
              )}

              {/* Case 3: Index Properties */}
              {selectedNode.type === 'index' && activeIdx && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center gap-2 pb-3 border-b border-[#393b40]/60">
                    <Zap className="w-4 h-4 text-emerald-400" />
                    <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                      {activeIdx.name}
                    </span>
                  </div>

                  <div className="space-y-3 text-xs">
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Index Name</label>
                      <input
                        type="text"
                        value={activeIdx.name}
                        onChange={(e) => handleUpdateIndex(activeIdx.id, { name: e.target.value })}
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Index Type</label>
                      <CustomSelect
                        value={activeIdx.type}
                        onChange={(val) => handleUpdateIndex(activeIdx.id, { type: val as any })}
                        options={indexTypeOptions}
                      />
                    </div>

                    {driver !== 'sqlite' && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <label className="text-[#999ca3] font-medium">Method</label>
                        <CustomSelect
                          value={activeIdx.method}
                          onChange={(val) => {
                            const upper = val.toUpperCase();
                            const patch: Partial<IndexDefinition> = { method: val };
                            if (driver === 'postgres' && (upper === 'HNSW' || upper === 'IVFFLAT')) {
                              const firstColName = activeIdx.columns[0]?.name;
                              const firstCol = columns.find((c) => c.name.trim() === firstColName);
                              const vInfo = firstCol ? detectPgVectorColumnKind(firstCol.dataType, firstCol.lengthOrValues ? `${firstCol.dataType}(${firstCol.lengthOrValues})` : firstCol.dataType) : null;
                              if (!activeIdx.opclass && vInfo?.kind) {
                                patch.opclass = getOpclassFor(vInfo.kind, 'cosine') || undefined;
                              }
                              if (upper === 'HNSW') {
                                if (!activeIdx.withM) patch.withM = '16';
                                if (!activeIdx.withEfConstruction) patch.withEfConstruction = '64';
                              } else if (upper === 'IVFFLAT') {
                                if (!activeIdx.withLists) patch.withLists = '100';
                              }
                            }
                            handleUpdateIndex(activeIdx.id, patch);
                          }}
                          options={indexMethodOptions}
                        />
                      </div>
                    )}

                    {driver === 'postgres' && (activeIdx.method.toUpperCase() === 'HNSW' || activeIdx.method.toUpperCase() === 'IVFFLAT') && (() => {
                      const firstColName = activeIdx.columns[0]?.name;
                      const firstCol = columns.find((c) => c.name.trim() === firstColName);
                      const vInfo = firstCol
                        ? detectPgVectorColumnKind(firstCol.dataType, firstCol.lengthOrValues ? `${firstCol.dataType}(${firstCol.lengthOrValues})` : firstCol.dataType)
                        : null;
                      const effectiveKind =
                        activeIdx.quantization === 'halfvec'
                          ? 'halfvec'
                          : activeIdx.quantization === 'binary'
                          ? 'bit'
                          : vInfo?.kind || 'vector';
                      const dims = vInfo?.dims || (firstCol?.lengthOrValues ? parseInt(firstCol.lengthOrValues, 10) : 0);
                      const maxDims = getMaxIndexDimsForKind(effectiveKind);
                      const opclassOptions =
                        effectiveKind === 'halfvec'
                          ? ['halfvec_cosine_ops', 'halfvec_l2_ops', 'halfvec_ip_ops', 'halfvec_l1_ops']
                          : effectiveKind === 'sparsevec'
                          ? ['sparsevec_l2_ops', 'sparsevec_ip_ops', 'sparsevec_cosine_ops']
                          : effectiveKind === 'bit'
                          ? ['bit_hamming_ops', 'bit_jaccard_ops']
                          : ['vector_cosine_ops', 'vector_l2_ops', 'vector_ip_ops', 'vector_l1_ops'];

                      return (
                        <div className="rounded-lg border border-emerald-500/25 bg-emerald-500/5 p-3 space-y-2.5">
                          <div className="text-[11px] font-semibold uppercase tracking-wider text-emerald-300">
                            pgvector {activeIdx.method.toUpperCase()} Index Options
                          </div>

                          <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                            <label className="text-[#999ca3] font-medium text-xs">Operator Class</label>
                            <select
                              value={activeIdx.opclass || opclassOptions[0]}
                              onChange={(e) => handleUpdateIndex(activeIdx.id, { opclass: e.target.value })}
                              className="h-8 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                            >
                              {opclassOptions.map((oc) => (
                                <option key={oc} value={oc}>{oc}</option>
                              ))}
                            </select>
                          </div>

                          <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                            <label className="text-[#999ca3] font-medium text-xs">Quantization</label>
                            <select
                              value={activeIdx.quantization || 'none'}
                              onChange={(e) => {
                                const q = e.target.value as 'none' | 'halfvec' | 'binary';
                                const nextKind = q === 'halfvec' ? 'halfvec' : q === 'binary' ? 'bit' : (vInfo?.kind || 'vector');
                                handleUpdateIndex(activeIdx.id, {
                                  quantization: q,
                                  opclass: getOpclassFor(nextKind, q === 'binary' ? 'hamming' : 'cosine') || undefined,
                                });
                              }}
                              className="h-8 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] text-xs text-[#dfe1e5]"
                            >
                              <option value="none">None (native column type)</option>
                              <option value="halfvec">Scalar Halfvec (col::halfvec(dims))</option>
                              <option value="binary">Binary Quantize (binary_quantize(col)::bit(dims))</option>
                            </select>
                          </div>

                          {activeIdx.method.toUpperCase() === 'HNSW' ? (
                            <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                              <label className="text-[#999ca3] font-medium text-xs">HNSW WITH Params</label>
                              <div className="flex items-center gap-2">
                                <input
                                  type="number"
                                  min={2}
                                  max={100}
                                  value={activeIdx.withM ?? '16'}
                                  onChange={(e) => handleUpdateIndex(activeIdx.id, { withM: e.target.value })}
                                  placeholder="m (16)"
                                  className="w-24 h-8 px-2 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                                />
                                <span className="text-[11px] text-[#80858f]">m</span>
                                <input
                                  type="number"
                                  min={4}
                                  max={1000}
                                  value={activeIdx.withEfConstruction ?? '64'}
                                  onChange={(e) => handleUpdateIndex(activeIdx.id, { withEfConstruction: e.target.value })}
                                  placeholder="ef_construction (64)"
                                  className="w-28 h-8 px-2 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                                />
                                <span className="text-[11px] text-[#80858f]">ef_construction</span>
                              </div>
                            </div>
                          ) : (
                            <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                              <label className="text-[#999ca3] font-medium text-xs">IVFFlat WITH Params</label>
                              <div className="flex items-center gap-2">
                                <input
                                  type="number"
                                  min={1}
                                  value={activeIdx.withLists ?? '100'}
                                  onChange={(e) => handleUpdateIndex(activeIdx.id, { withLists: e.target.value })}
                                  placeholder="lists (100)"
                                  className="w-28 h-8 px-2 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                                />
                                <span className="text-[11px] text-[#80858f]">lists (rule of thumb: rows/1000 or sqrt(rows))</span>
                              </div>
                            </div>
                          )}

                          <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                            <label className="text-[#999ca3] font-medium text-xs">Partial WHERE</label>
                            <input
                              type="text"
                              value={activeIdx.whereClause || ''}
                              onChange={(e) => handleUpdateIndex(activeIdx.id, { whereClause: e.target.value })}
                              placeholder="e.g. status = 'active' AND deleted_at IS NULL"
                              className="h-8 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                            />
                          </div>

                          {mode === 'edit' && (
                            <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                              <label className="text-[#999ca3] font-medium text-xs">Build Mode</label>
                              <label className="inline-flex items-center gap-2 text-xs text-[#dfe1e5] cursor-pointer">
                                <input
                                  type="checkbox"
                                  checked={Boolean(activeIdx.concurrently)}
                                  onChange={(e) => handleUpdateIndex(activeIdx.id, { concurrently: e.target.checked })}
                                  className="rounded border-[#393b40] bg-[#2b2d30] accent-emerald-500"
                                />
                                <span>CREATE INDEX CONCURRENTLY (non-blocking)</span>
                              </label>
                            </div>
                          )}

                          {dims > 0 && dims > maxDims && (
                            <div className="rounded bg-amber-500/15 border border-amber-500/40 px-2.5 py-1.5 text-[11px] text-amber-200">
                              Column has {dims} dimensions, exceeding the {maxDims}-dim limit for {effectiveKind}. Switch Quantization to <strong>halfvec</strong> (up to 4,000 dims) or <strong>binary</strong> (up to 64,000 bits).
                            </div>
                          )}
                        </div>
                      );
                    })()}

                    <div className="grid grid-cols-[140px_1fr] items-start gap-4">
                      <label className="text-[#999ca3] font-medium pt-1">Indexed Columns</label>
                      <div className="space-y-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {activeIdx.columns.map((c, i) => (
                            <span
                              key={c.name}
                              className="inline-flex items-center gap-1.5 px-2 py-1 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono"
                            >
                              <span>{c.name}</span>
                              <button
                                type="button"
                                onClick={() =>
                                  handleUpdateIndex(activeIdx.id, {
                                    columns: activeIdx.columns.map((col, idx) =>
                                      idx === i
                                        ? { ...col, order: col.order === 'ASC' ? 'DESC' : 'ASC' }
                                        : col
                                    ),
                                  })
                                }
                                className="text-[10px] text-blue-400 font-bold hover:underline"
                              >
                                {c.order}
                              </button>
                              <button
                                type="button"
                                onClick={() => handleRemoveColumnFromIndex(activeIdx.id, i)}
                                className="text-[#999ca3] hover:text-rose-400"
                              >
                                <X className="w-3 h-3" />
                              </button>
                            </span>
                          ))}
                        </div>

                        {/* Add Column Dropdown */}
                        <div className="flex items-center gap-2 pt-1">
                          <select
                            onChange={(e) => {
                              if (e.target.value) {
                                handleAddColumnToIndex(activeIdx.id, e.target.value);
                                e.target.value = '';
                              }
                            }}
                            className="h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] text-xs font-mono text-[#dfe1e5]"
                            defaultValue=""
                          >
                            <option value="" disabled>
                              + Add column to index...
                            </option>
                            {columns
                              .filter((c) => c.name.trim() && !activeIdx.columns.some((ic) => ic.name === c.name.trim()))
                              .map((c) => (
                                <option key={c.id} value={c.name.trim()}>
                                  {c.name.trim()}
                                </option>
                              ))}
                          </select>
                        </div>
                      </div>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Comment</label>
                      <input
                        type="text"
                        value={activeIdx.comment || ''}
                        onChange={(e) => handleUpdateIndex(activeIdx.id, { comment: e.target.value })}
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5]"
                      />
                    </div>
                  </div>
                </div>
              )}

              {/* Case 4: Keys Folder or Primary Key */}
              {(selectedNode.type === 'key' || selectedNode.type === 'keys_folder') && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center gap-2 pb-3 border-b border-[#393b40]/60">
                    <Key className="w-4 h-4 text-amber-400" />
                    <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                      PRIMARY KEY
                    </span>
                  </div>

                  <div className="space-y-3 text-xs">
                    <p className="text-[#999ca3]">
                      Select the columns that make up the primary key constraint:
                    </p>

                    <div className="space-y-1.5 border border-[#393b40] rounded p-2 bg-[#2b2d30]/40">
                      {columns.map((c) => (
                        <label
                          key={c.id}
                          className="flex items-center gap-2 px-2 py-1 hover:bg-[#2b2d30] rounded cursor-pointer"
                        >
                          <input
                            type="checkbox"
                            checked={c.isPrimaryKey}
                            onChange={(e) =>
                              handleUpdateColumn(c.id, {
                                isPrimaryKey: e.target.checked,
                                isAutoIncrement: e.target.checked ? c.isAutoIncrement : false,
                              })
                            }
                            className="w-4 h-4 rounded border-[#393b40] bg-[#2b2d30] text-[#3574f0] focus:ring-0 cursor-pointer accent-[#3574f0]"
                          />
                          <span className="font-mono text-[#dfe1e5]">{c.name || 'unnamed'}</span>
                          <span className="text-[#999ca3] font-mono text-[10px]">
                            ({c.dataType.toLowerCase()})
                          </span>
                        </label>
                      ))}
                    </div>
                  </div>
                </div>
              )}

              {/* Case 5: Columns Folder */}
              {selectedNode.type === 'columns_folder' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <FolderOpen className="w-4 h-4 text-[#e5a065]" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        Columns ({columns.length})
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={handleAddColumn}
                      className="flex items-center gap-1.5 px-3 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] text-white text-xs font-medium cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>Add Column</span>
                    </button>
                  </div>

                  <div className="space-y-1">
                    {columns.map((c) => (
                      <div
                        key={c.id}
                        onClick={() => setSelectedNode({ type: 'column', id: c.id })}
                        className="flex items-center justify-between p-2 rounded hover:bg-[#2b2d30] border border-[#393b40]/50 cursor-pointer transition-colors"
                      >
                        <div className="flex items-center gap-2 font-mono text-xs">
                          {c.isPrimaryKey && <Key className="w-3 h-3 text-amber-400" />}
                          <span className="font-semibold text-[#dfe1e5]">{c.name || 'unnamed'}</span>
                          <span className="text-[#cf8e6d]">
                            {c.dataType.toLowerCase()}
                            {c.lengthOrValues ? `(${c.lengthOrValues})` : ''}
                          </span>
                        </div>
                        <span className="text-[11px] text-[#999ca3]">
                          {c.isNotNull ? 'NOT NULL' : 'NULL'}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Case 6: Indexes Folder */}
              {selectedNode.type === 'indexes_folder' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <FolderOpen className="w-4 h-4 text-[#e5a065]" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        Indexes ({indexes.length})
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={handleAddIndex}
                      className="flex items-center gap-1.5 px-3 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] text-white text-xs font-medium cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>Add Index</span>
                    </button>
                  </div>

                  <div className="space-y-1">
                    {indexes.map((idx) => (
                      <div
                        key={idx.id}
                        onClick={() => setSelectedNode({ type: 'index', id: idx.id })}
                        className="flex items-center justify-between p-2 rounded hover:bg-[#2b2d30] border border-[#393b40]/50 cursor-pointer transition-colors"
                      >
                        <div className="flex items-center gap-2 font-mono text-xs">
                          <Zap className="w-3 h-3 text-emerald-400" />
                          <span className="font-semibold text-[#dfe1e5]">{idx.name}</span>
                          <span className="text-[#999ca3]">
                            ({idx.columns.map((c) => c.name).join(', ')})
                          </span>
                        </div>
                        <span className="text-[11px] text-blue-400 font-mono">{idx.type}</span>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Case 7: Checks Folder */}
              {selectedNode.type === 'checks_folder' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <FolderOpen className="w-4 h-4 text-[#e5a065]" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        Check Constraints ({checkConstraints.length})
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={handleAddCheckConstraint}
                      className="flex items-center gap-1.5 px-3 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] text-white text-xs font-medium cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>Add Check Constraint</span>
                    </button>
                  </div>

                  <div className="space-y-1">
                    {checkConstraints.length === 0 ? (
                      <div className="p-4 text-center text-xs text-[#999ca3] border border-dashed border-[#393b40] rounded">
                        No check constraints defined. Click &ldquo;Add Check Constraint&rdquo; to create one.
                      </div>
                    ) : (
                      checkConstraints.map((chk) => (
                        <div
                          key={chk.id}
                          onClick={() => setSelectedNode({ type: 'check', id: chk.id })}
                          className="flex items-center justify-between p-2 rounded hover:bg-[#2b2d30] border border-[#393b40]/50 cursor-pointer transition-colors"
                        >
                          <div className="flex items-center gap-2 font-mono text-xs">
                            <Check className="w-3 h-3 text-cyan-400" />
                            <span className="font-semibold text-[#dfe1e5]">{chk.name}</span>
                            <span className="text-[#999ca3] truncate max-w-md">
                              CHECK ({chk.clause || '...'})
                            </span>
                          </div>
                        </div>
                      ))
                    )}
                  </div>
                </div>
              )}

              {/* Case 8: Check Constraint Properties */}
              {selectedNode.type === 'check' && activeChk && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <Check className="w-4 h-4 text-cyan-400" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        {activeChk.name || 'unnamed_check'}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => handleRemoveCheckConstraint(activeChk.id)}
                      className="p-1 rounded text-[#999ca3] hover:text-rose-400 hover:bg-[#35373c] transition-colors cursor-pointer"
                      title="Delete Check Constraint"
                    >
                      <Minus className="w-4 h-4" />
                    </button>
                  </div>

                  <div className="space-y-3 text-xs">
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Constraint Name</label>
                      <input
                        type="text"
                        value={activeChk.name}
                        onChange={(e) => handleUpdateCheckConstraint(activeChk.id, { name: e.target.value })}
                        placeholder="e.g. chk_price_positive"
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-start gap-4">
                      <label className="text-[#999ca3] font-medium pt-1">Condition (Clause) *</label>
                      <div className="space-y-1">
                        <textarea
                          rows={3}
                          value={activeChk.clause}
                          onChange={(e) => handleUpdateCheckConstraint(activeChk.id, { clause: e.target.value })}
                          placeholder="e.g. price > 0 AND quantity >= 0"
                          className="w-full p-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono text-xs leading-relaxed"
                        />
                        <p className="text-[10px] text-[#999ca3]">
                          Enter the boolean expression evaluated on INSERT and UPDATE.
                        </p>
                      </div>
                    </div>
                  </div>
                </div>
              )}

              {/* Case 9: Foreign Keys Folder */}
              {selectedNode.type === 'foreign_keys_folder' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <FolderOpen className="w-4 h-4 text-[#e5a065]" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        Foreign Keys ({foreignKeys.length})
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={handleAddForeignKey}
                      className="flex items-center gap-1.5 px-3 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] text-white text-xs font-medium cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>Add Foreign Key</span>
                    </button>
                  </div>

                  <div className="space-y-1">
                    {foreignKeys.length === 0 ? (
                      <div className="p-4 text-center text-xs text-[#999ca3] border border-dashed border-[#393b40] rounded">
                        No foreign keys defined. Click &ldquo;Add Foreign Key&rdquo; to create one.
                      </div>
                    ) : (
                      foreignKeys.map((fk) => (
                        <div
                          key={fk.id}
                          onClick={() => {
                            setSelectedNode({ type: 'foreign_key', id: fk.id });
                            if (fk.refTable) fetchRefTableColumns(fk.refTable, fk.refSchema);
                          }}
                          className="flex items-center justify-between p-2 rounded hover:bg-[#2b2d30] border border-[#393b40]/50 cursor-pointer transition-colors"
                        >
                          <div className="flex items-center gap-2 font-mono text-xs">
                            <Link2 className="w-3 h-3 text-sky-400" />
                            <span className="font-semibold text-[#dfe1e5]">{fk.name}</span>
                            <span className="text-[#999ca3]">
                              ({fk.columnName || '?'} → {fk.refTable || '?'}.{fk.refColumn || '?'})
                            </span>
                          </div>
                          <span className="text-[10px] text-[#999ca3] font-mono">
                            ON DELETE {fk.onDelete}
                          </span>
                        </div>
                      ))
                    )}
                  </div>
                </div>
              )}

              {/* Case 10: Foreign Key Properties */}
              {selectedNode.type === 'foreign_key' && activeFk && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <Link2 className="w-4 h-4 text-sky-400" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        {activeFk.name || 'unnamed_foreign_key'}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => handleRemoveForeignKey(activeFk.id)}
                      className="p-1 rounded text-[#999ca3] hover:text-rose-400 hover:bg-[#35373c] transition-colors cursor-pointer"
                      title="Delete Foreign Key"
                    >
                      <Minus className="w-4 h-4" />
                    </button>
                  </div>

                  <div className="space-y-3 text-xs">
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Constraint Name</label>
                      <input
                        type="text"
                        value={activeFk.name}
                        onChange={(e) => handleUpdateForeignKey(activeFk.id, { name: e.target.value })}
                        placeholder="e.g. fk_orders_user_id"
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Column *</label>
                      <select
                        value={activeFk.columnName}
                        onChange={(e) => handleUpdateForeignKey(activeFk.id, { columnName: e.target.value })}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      >
                        <option value="">-- Select column --</option>
                        {columns
                          .filter((c) => c.name.trim())
                          .map((c) => (
                            <option key={c.id} value={c.name.trim()}>
                              {c.name.trim()} ({c.dataType.toLowerCase()})
                            </option>
                          ))}
                      </select>
                    </div>

                    {(driver === 'postgres' || driver === 'mssql' || driver === 'mysql' || driver === 'mariadb') && (
                      <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                        <label className="text-[#999ca3] font-medium">Reference Schema</label>
                        <input
                          type="text"
                          value={activeFk.refSchema}
                          onChange={(e) => handleUpdateForeignKey(activeFk.id, { refSchema: e.target.value })}
                          placeholder={targetSchema || database || 'public'}
                          className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                        />
                      </div>
                    )}

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Reference Table *</label>
                      <div className="w-full">
                        <input
                          type="text"
                          list={`fk-ref-tables-${activeFk.id}`}
                          value={activeFk.refTable}
                          onChange={(e) => handleUpdateForeignKey(activeFk.id, { refTable: e.target.value })}
                          placeholder="e.g. users"
                          className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                        />
                        <datalist id={`fk-ref-tables-${activeFk.id}`}>
                          {availableTables.map((t) => (
                            <option key={t} value={t} />
                          ))}
                        </datalist>
                      </div>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Reference Column *</label>
                      <div className="w-full">
                        <input
                          type="text"
                          list={`fk-ref-cols-${activeFk.id}`}
                          value={activeFk.refColumn}
                          onChange={(e) => handleUpdateForeignKey(activeFk.id, { refColumn: e.target.value })}
                          placeholder="e.g. id"
                          className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                        />
                        <datalist id={`fk-ref-cols-${activeFk.id}`}>
                          {(refTableColumnsMap[activeFk.refTable.trim()] || []).map((col) => (
                            <option key={col} value={col} />
                          ))}
                        </datalist>
                      </div>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">On Delete</label>
                      <select
                        value={activeFk.onDelete}
                        onChange={(e) => handleUpdateForeignKey(activeFk.id, { onDelete: e.target.value })}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      >
                        <option value="NO ACTION">NO ACTION</option>
                        <option value="RESTRICT">RESTRICT</option>
                        <option value="CASCADE">CASCADE</option>
                        <option value="SET NULL">SET NULL</option>
                        <option value="SET DEFAULT">SET DEFAULT</option>
                      </select>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">On Update</label>
                      <select
                        value={activeFk.onUpdate}
                        onChange={(e) => handleUpdateForeignKey(activeFk.id, { onUpdate: e.target.value })}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      >
                        <option value="NO ACTION">NO ACTION</option>
                        <option value="RESTRICT">RESTRICT</option>
                        <option value="CASCADE">CASCADE</option>
                        <option value="SET NULL">SET NULL</option>
                        <option value="SET DEFAULT">SET DEFAULT</option>
                      </select>
                    </div>
                  </div>
                </div>
              )}

              {/* Case 11: Triggers Folder */}
              {selectedNode.type === 'triggers_folder' && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <FolderOpen className="w-4 h-4 text-[#e5a065]" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        Triggers ({triggers.length})
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={handleAddTrigger}
                      className="flex items-center gap-1.5 px-3 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] text-white text-xs font-medium cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>Add Trigger</span>
                    </button>
                  </div>

                  <div className="space-y-1">
                    {triggers.length === 0 ? (
                      <div className="p-4 text-center text-xs text-[#999ca3] border border-dashed border-[#393b40] rounded">
                        No triggers defined. Click &ldquo;Add Trigger&rdquo; to create one.
                      </div>
                    ) : (
                      triggers.map((trg) => (
                        <div
                          key={trg.id}
                          onClick={() => setSelectedNode({ type: 'trigger', id: trg.id })}
                          className="flex items-center justify-between p-2 rounded hover:bg-[#2b2d30] border border-[#393b40]/50 cursor-pointer transition-colors"
                        >
                          <div className="flex items-center gap-2 font-mono text-xs">
                            <Zap className="w-3 h-3 text-purple-400" />
                            <span className="font-semibold text-[#dfe1e5]">{trg.name}</span>
                          </div>
                          <span className="text-[11px] text-purple-400 font-mono">
                            {trg.timing} {trg.event}
                          </span>
                        </div>
                      ))
                    )}
                  </div>
                </div>
              )}

              {/* Case 12: Trigger Properties */}
              {selectedNode.type === 'trigger' && activeTrg && (
                <div className="p-6 max-w-3xl space-y-4">
                  <div className="flex items-center justify-between pb-3 border-b border-[#393b40]/60">
                    <div className="flex items-center gap-2">
                      <Zap className="w-4 h-4 text-purple-400" />
                      <span className="font-mono text-sm text-[#dfe1e5] font-semibold">
                        {activeTrg.name || 'unnamed_trigger'}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => handleRemoveTrigger(activeTrg.id)}
                      className="p-1 rounded text-[#999ca3] hover:text-rose-400 hover:bg-[#35373c] transition-colors cursor-pointer"
                      title="Delete Trigger"
                    >
                      <Minus className="w-4 h-4" />
                    </button>
                  </div>

                  <div className="space-y-3 text-xs">
                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Trigger Name</label>
                      <input
                        type="text"
                        value={activeTrg.name}
                        onChange={(e) => handleUpdateTrigger(activeTrg.id, { name: e.target.value })}
                        placeholder="e.g. trg_orders_before_insert"
                        className="w-full h-7 px-2.5 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      />
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Timing</label>
                      <select
                        value={activeTrg.timing}
                        onChange={(e) => handleUpdateTrigger(activeTrg.id, { timing: e.target.value })}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      >
                        <option value="BEFORE">BEFORE</option>
                        <option value="AFTER">AFTER</option>
                        {(driver === 'postgres' || driver === 'sqlite' || driver === 'mssql') && (
                          <option value="INSTEAD OF">INSTEAD OF</option>
                        )}
                      </select>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-center gap-4">
                      <label className="text-[#999ca3] font-medium">Event</label>
                      <select
                        value={activeTrg.event}
                        onChange={(e) => handleUpdateTrigger(activeTrg.id, { event: e.target.value })}
                        className="w-full h-7 px-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono"
                      >
                        <option value="INSERT">INSERT</option>
                        <option value="UPDATE">UPDATE</option>
                        <option value="DELETE">DELETE</option>
                        {driver === 'postgres' && (
                          <>
                            <option value="INSERT OR UPDATE">INSERT OR UPDATE</option>
                            <option value="INSERT OR UPDATE OR DELETE">INSERT OR UPDATE OR DELETE</option>
                          </>
                        )}
                      </select>
                    </div>

                    <div className="grid grid-cols-[140px_1fr] items-start gap-4">
                      <label className="text-[#999ca3] font-medium pt-1">
                        {driver === 'postgres' ? 'Action (EXECUTE FUNCTION)' : 'Trigger Body *'}
                      </label>
                      <div className="space-y-1">
                        <textarea
                          rows={6}
                          value={activeTrg.statement}
                          onChange={(e) => handleUpdateTrigger(activeTrg.id, { statement: e.target.value })}
                          placeholder={
                            driver === 'postgres'
                              ? 'EXECUTE FUNCTION set_updated_at()'
                              : 'BEGIN\n  SET NEW.updated_at = NOW();\nEND'
                          }
                          className="w-full p-2 rounded bg-[#2b2d30] border border-[#393b40] focus:border-[#3574f0] focus:outline-none text-[#dfe1e5] font-mono text-xs leading-relaxed"
                        />
                        <p className="text-[10px] text-[#999ca3]">
                          {driver === 'postgres'
                            ? 'PostgreSQL triggers invoke a trigger function via EXECUTE FUNCTION func_name().'
                            : 'Enter the SQL block executed for each affected row (e.g., BEGIN ... END).'}
                        </p>
                      </div>
                    </div>
                  </div>
                </div>
              )}
            </div>
          </div>

          {/* 3. Live DDL Preview Panel (Collapsible) */}
          <div className="border-t border-[#393b40] flex flex-col shrink-0 bg-[#1e1f22]">
            <div
              className="flex h-7 items-center justify-between px-3 bg-[#1e1f22] border-b border-[#393b40]/70 cursor-pointer select-none hover:bg-[#2b2d30]/60 transition-colors"
              onClick={() => setShowPreviewPane((prev) => !prev)}
            >
              <div className="flex items-center gap-1.5 text-xs font-semibold text-[#dfe1e5]">
                <ChevronDown
                  className={`w-3.5 h-3.5 text-[#999ca3] transition-transform duration-150 ${
                    showPreviewPane ? '' : '-rotate-90'
                  }`}
                />
                <span>Preview</span>
              </div>

              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    handleCopySql();
                  }}
                  className="p-0.5 rounded text-[#999ca3] hover:text-[#dfe1e5] hover:bg-[#35373c] transition-colors"
                  title="Copy SQL"
                >
                  {copiedSql ? (
                    <Check className="w-3.5 h-3.5 text-emerald-400" />
                  ) : (
                    <Copy className="w-3.5 h-3.5" />
                  )}
                </button>
                {alterResult && (alterResult.validationErrors.length > 0 || alterResult.requiresRebuild) ? (
                  <span
                    title={
                      alterResult.validationErrors[0] ||
                      `SQLite table rebuild required for: ${alterResult.rebuildReasons.join(', ')}`
                    }
                    className="flex items-center"
                  >
                    <AlertCircle
                      className={`w-3.5 h-3.5 ${
                        alterResult.validationErrors.length > 0 ? 'text-red-400' : 'text-amber-400'
                      }`}
                    />
                  </span>
                ) : (
                  <span title="Valid DDL statement" className="flex items-center">
                    <Check className="w-3.5 h-3.5 text-emerald-500" />
                  </span>
                )}
              </div>
            </div>

            {alterResult && (alterResult.validationErrors.length > 0 || alterResult.requiresRebuild) && (
              <div
                className={`px-3 py-1.5 text-[11px] border-b border-[#393b40]/60 flex items-start gap-2 ${
                  alterResult.validationErrors.length > 0
                    ? 'bg-red-950/40 text-red-300'
                    : 'bg-amber-950/40 text-amber-300'
                }`}
              >
                <AlertCircle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
                <div className="space-y-0.5">
                  {alterResult.validationErrors.map((err, i) => (
                    <div key={`err-${i}`}>{err}</div>
                  ))}
                  {alterResult.requiresRebuild && (
                    <div>
                      SQLite does not support altering {alterResult.rebuildReasons.join(', ')} via ALTER TABLE (requires table rebuild; Save is disabled).
                    </div>
                  )}
                </div>
              </div>
            )}

            {showPreviewPane && (
              <div className="h-44 bg-[#141517] overflow-auto p-3 font-mono text-[11px] leading-relaxed text-[#a9b7c6] border-b border-[#393b40]/50">
                <pre className="whitespace-pre-wrap selection:bg-[#2e436e]">{generatedSql}</pre>
              </div>
            )}
          </div>

          {/* 4. Footer Bar */}
          <div className="flex h-11 items-center justify-between px-4 bg-[#1e1f22] border-t border-[#393b40] shrink-0">
            <button
              type="button"
              className="w-5 h-5 rounded-full border border-[#4e5157] text-[#999ca3] hover:text-[#dfe1e5] hover:border-[#6f737a] flex items-center justify-center text-xs font-bold transition-colors cursor-pointer"
              title="Help"
            >
              ?
            </button>

            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => handleSave()}
                disabled={
                  isSubmitting ||
                  Boolean(alterResult && (alterResult.requiresRebuild || alterResult.validationErrors.length > 0))
                }
                className="px-5 py-1 rounded bg-[#3574f0] hover:bg-[#3068d9] active:bg-[#2b5ec2] text-white text-xs font-medium transition-colors cursor-pointer disabled:opacity-50 disabled:pointer-events-none"
              >
                {isSubmitting ? 'Applying...' : 'OK'}
              </button>
              <button
                type="button"
                onClick={onClose}
                disabled={isSubmitting}
                className="px-4 py-1 rounded bg-[#2b2d30] hover:bg-[#35373c] active:bg-[#3b3e44] text-[#dfe1e5] border border-[#393b40] text-xs font-medium transition-colors cursor-pointer disabled:opacity-50"
              >
                Cancel
              </button>
            </div>
          </div>
        </>
      )}
    </div>
  );
};

export const TableStructureModal = CreateTableModal;
