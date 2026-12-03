export function quoteRedisArg(val: string): string {
  let out = '"';
  for (let i = 0; i < val.length; i++) {
    const code = val.charCodeAt(i);
    const ch = val[i];
    if (ch === '\\') out += '\\\\';
    else if (ch === '"') out += '\\"';
    else if (ch === '\n') out += '\\n';
    else if (ch === '\r') out += '\\r';
    else if (ch === '\t') out += '\\t';
    else if (code < 0x20 || code === 0x7f) {
      out += '\\x' + code.toString(16).padStart(2, '0');
    } else {
      out += ch;
    }
  }
  return out + '"';
}

export interface ParsedTtlModalState {
  mode: 'persist' | 'custom';
  amount: string;
  unit: 's' | 'm' | 'h' | 'd';
}

export function parseDisplayTtlToModal(rawVal: unknown): ParsedTtlModalState {
  const cur = String(rawVal ?? '').trim();
  const lower = cur.toLowerCase();

  if (lower === 'no ttl' || cur === '-1' || lower === 'persist' || cur === '') {
    return { mode: 'persist', amount: '3600', unit: 's' };
  }

  const goDurationMatch = lower.match(/^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/);
  if (goDurationMatch && (goDurationMatch[1] || goDurationMatch[2] || goDurationMatch[3])) {
    const hours = parseInt(goDurationMatch[1] || '0', 10);
    const minutes = parseInt(goDurationMatch[2] || '0', 10);
    const seconds = parseFloat(goDurationMatch[3] || '0');
    const totalSeconds = Math.max(1, Math.round(hours * 3600 + minutes * 60 + seconds));

    if (totalSeconds % 86400 === 0) {
      return { mode: 'custom', amount: String(totalSeconds / 86400), unit: 'd' };
    }
    if (totalSeconds % 3600 === 0) {
      return { mode: 'custom', amount: String(totalSeconds / 3600), unit: 'h' };
    }
    if (totalSeconds % 60 === 0) {
      return { mode: 'custom', amount: String(totalSeconds / 60), unit: 'm' };
    }
    return { mode: 'custom', amount: String(totalSeconds), unit: 's' };
  }

  if (lower.endsWith('days') || lower.endsWith('day') || lower.endsWith('d')) {
    return { mode: 'custom', amount: lower.replace(/(days|day|d)/g, '').trim() || '1', unit: 'd' };
  }
  if (lower.endsWith('hours') || lower.endsWith('hour')) {
    return { mode: 'custom', amount: lower.replace(/(hours|hour)/g, '').trim() || '1', unit: 'h' };
  }
  if (lower.endsWith('minutes') || lower.endsWith('minute')) {
    return { mode: 'custom', amount: lower.replace(/(minutes|minute)/g, '').trim() || '1', unit: 'm' };
  }
  if (lower.endsWith('seconds') || lower.endsWith('second')) {
    return { mode: 'custom', amount: lower.replace(/(seconds|second)/g, '').trim() || '60', unit: 's' };
  }
  if (!isNaN(Number(cur))) {
    return { mode: 'custom', amount: cur, unit: 's' };
  }

  return { mode: 'custom', amount: '3600', unit: 's' };
}
