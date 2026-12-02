import React, { useState, useRef, useEffect } from 'react';
import { ChevronDown, Check } from 'lucide-react';
import { useSettingsStore, CopyFormat } from '../../stores/useSettingsStore';

export interface CopyFormatOption {
  id: CopyFormat;
  label: string;
  description: string;
}

export const COPY_FORMAT_OPTIONS: CopyFormatOption[] = [
  {
    id: 'csv',
    label: 'CSV',
    description: 'Comma-separated values (RFC 4180). Ideal for pasting into Excel, Google Sheets, or text editors.',
  },
  {
    id: 'json',
    label: 'JSON',
    description: 'Array of JSON objects with column names as keys. Ideal for API payloads, scripts, or NoSQL tools.',
  },
  {
    id: 'markdown',
    label: 'Markdown Table',
    description: 'GitHub-flavored Markdown table (| col | ... |). Ideal for docs, PRs, and issue trackers.',
  },
  {
    id: 'sql_insert',
    label: 'SQL INSERT',
    description: 'Generates INSERT INTO ... VALUES (...) statements to insert selected rows into a SQL table.',
  },
  {
    id: 'sql_update',
    label: 'SQL UPDATE',
    description: 'Generates UPDATE ... SET ... WHERE ... statements based on primary keys or column values.',
  },
  {
    id: 'sql_upsert',
    label: 'SQL UPSERT',
    description: 'Generates INSERT statements with ON CONFLICT / ON DUPLICATE KEY UPDATE for insert-or-update.',
  },
  {
    id: 'sql_in',
    label: 'SQL IN (...)',
    description: 'Generates an IN (val1, val2, ...) list from the selected cells for WHERE filtering.',
  },
  {
    id: 'pg_copy',
    label: 'PG COPY FROM STDIN',
    description: 'Generates PostgreSQL COPY ... FROM stdin; tab-delimited bulk load script.',
  },
  {
    id: 'qdrant_upsert',
    label: 'Qdrant Upsert REST',
    description: 'Generates PUT /collections/<name>/points?wait=true REST payload for Qdrant.',
  },
  {
    id: 'es_bulk',
    label: 'Elasticsearch Bulk',
    description: 'Generates POST /<index>/_bulk?refresh=wait_for NDJSON payload for Elasticsearch / OpenSearch.',
  },
  {
    id: 'mongo_insert',
    label: 'MongoDB insertMany',
    description: 'Generates db.<collection>.insertMany([...]) MQL script for MongoDB Shell.',
  },
  {
    id: 'mongo_ejson',
    label: 'MongoDB EJSON',
    description: 'Array of documents formatted with Extended JSON ($oid, $date) for MongoDB.',
  },
];

export const COPY_FORMAT_LABELS: Record<CopyFormat, string> = COPY_FORMAT_OPTIONS.reduce(
  (acc, opt) => {
    acc[opt.id] = opt.label;
    return acc;
  },
  {} as Record<CopyFormat, string>
);

export function filterCopyFormatOptions(
  isQdrant = false,
  isElasticsearch = false,
  isMongo = false
): CopyFormatOption[] {
  return COPY_FORMAT_OPTIONS.filter((opt) =>
    isQdrant
      ? !opt.id.startsWith('sql_') && opt.id !== 'pg_copy' && opt.id !== 'es_bulk' && !opt.id.startsWith('mongo_')
      : isElasticsearch
      ? !opt.id.startsWith('sql_') && opt.id !== 'pg_copy' && opt.id !== 'qdrant_upsert' && !opt.id.startsWith('mongo_')
      : isMongo
      ? !opt.id.startsWith('sql_') && opt.id !== 'pg_copy' && opt.id !== 'qdrant_upsert' && opt.id !== 'es_bulk'
      : opt.id !== 'qdrant_upsert' && opt.id !== 'es_bulk' && !opt.id.startsWith('mongo_')
  );
}

export const CopyFormatSelector: React.FC<{
  className?: string;
  isQdrant?: boolean;
  isElasticsearch?: boolean;
  isMongo?: boolean;
}> = ({ className = '', isQdrant = false, isElasticsearch = false, isMongo = false }) => {
  const [isOpen, setIsOpen] = useState(false);
  const dropdownRef = useRef<HTMLDivElement>(null);
  const copyFormat = useSettingsStore((state) => state.copyFormat);
  const setCopyFormat = useSettingsStore((state) => state.setCopyFormat);

  useEffect(() => {
    const handleOutside = (e: MouseEvent) => {
      if (dropdownRef.current && !dropdownRef.current.contains(e.target as Node)) {
        setIsOpen(false);
      }
    };
    const handleEsc = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setIsOpen(false);
    };
    window.addEventListener('mousedown', handleOutside);
    window.addEventListener('keydown', handleEsc);
    return () => {
      window.removeEventListener('mousedown', handleOutside);
      window.removeEventListener('keydown', handleEsc);
    };
  }, []);

  return (
    <div className={`relative ${className}`} ref={dropdownRef}>
      <button
        type="button"
        onClick={() => setIsOpen(!isOpen)}
        className={`flex items-center gap-1 h-6 px-2 rounded-md text-[11px] font-sans font-medium transition-colors cursor-pointer select-none ${
          isOpen
            ? 'bg-[#2b2d38] text-white'
            : 'bg-transparent hover:bg-[#2b2d38] text-zinc-300 hover:text-white'
        }`}
        title="Format used when copying cells (Ctrl+C)"
      >
        <span>{COPY_FORMAT_LABELS[copyFormat] || 'CSV'}</span>
        <ChevronDown className="h-3 w-3 text-zinc-400" />
      </button>

      {isOpen && (
        <div className="absolute right-0 top-full mt-1 min-w-[140px] rounded-lg border border-[#2e313d] bg-[#181920]/95 backdrop-blur-md p-1 shadow-2xl z-50 text-[11px] text-zinc-300 animate-in fade-in zoom-in-95 duration-100">
          <div className="px-2 py-1 text-[9px] font-semibold uppercase tracking-wider text-zinc-500 border-b border-[#272932] mb-1">
            Copy Format
          </div>
          {filterCopyFormatOptions(isQdrant, isElasticsearch, isMongo).map((opt) => (
            <button
              key={opt.id}
              type="button"
              onClick={() => {
                setCopyFormat(opt.id);
                setIsOpen(false);
              }}
              className={`w-full flex items-center justify-between px-2 py-1.5 rounded-md text-left transition-colors cursor-pointer ${
                copyFormat === opt.id
                  ? 'bg-blue-600 text-white font-medium'
                  : 'hover:bg-zinc-800 text-zinc-300'
              }`}
            >
              <span>{opt.label}</span>
              {copyFormat === opt.id && <Check className="h-3 w-3 text-white ml-2" />}
            </button>
          ))}
        </div>
      )}
    </div>
  );
};

