export const sqliteQuoteIdentifier = (s: string): string => `"${s.replace(/"/g, '""')}"`;

export const sqliteQuoteLiteral = (s: string): string => `'${s.replace(/'/g, "''")}'`;

export function sqliteDbPrefix(db?: string): string {
  return db && db !== 'main' ? `${sqliteQuoteIdentifier(db)}.` : '';
}

export function sqliteSequenceCheckSql(db?: string): string {
  return `SELECT 1 FROM ${sqliteDbPrefix(db)}sqlite_master WHERE type='table' AND name='sqlite_sequence';`;
}

export function sqliteTruncateSql(db: string, table: string, hasSequence: boolean): string {
  const prefix = sqliteDbPrefix(db);
  const parts = ['BEGIN;', `DELETE FROM ${prefix}${sqliteQuoteIdentifier(table)};`];
  if (hasSequence) {
    parts.push(`DELETE FROM ${prefix}sqlite_sequence WHERE name = ${sqliteQuoteLiteral(table)};`);
  }
  parts.push('COMMIT;');
  return parts.join(' ');
}
