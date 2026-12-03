import React, { useState, useMemo } from 'react';
import { Copy, Check, Activity, GitBranch, FileText, ChevronRight, ChevronDown, AlertTriangle } from 'lucide-react';

export interface ExplainPlanPanelProps {
  planText?: string;
  planRows?: any[][];
  elapsedMs?: number;
}

interface PlanNode {
  id: string;
  title: string;
  detail?: string;
  cost?: string;
  numericCost?: number;
  exclusiveCost?: number;
  exclusiveTimeMs?: number;
  rows?: string;
  actualRows?: string;
  actualTime?: string;
  buffers?: string;
  loops?: number;
  sortInfo?: string;
  isWarning?: boolean;
  isHotspot?: boolean;
  isRowEstimateSkew?: boolean;
  children: PlanNode[];
}

function parseJsonPlan(raw: string): PlanNode | null {
  try {
    const parsed = JSON.parse(raw);
    const pgRoot = Array.isArray(parsed) ? parsed[0]?.Plan : parsed?.Plan;
    const mysqlRoot = parsed?.query_block;

    let counter = 0;

    if (pgRoot && pgRoot['Node Type']) {
      const convertPg = (node: any): PlanNode => {
        const nodeType = node['Node Type'] || 'Operation';
        const rel = node['Relation Name'] ? ` on ${node['Relation Name']}` : '';
        const alias = node['Alias'] && node['Alias'] !== node['Relation Name'] ? ` (${node['Alias']})` : '';
        const totalCost = typeof node['Total Cost'] === 'number' ? node['Total Cost'] : undefined;
        const cost =
          totalCost !== undefined
            ? `${node['Startup Cost'] ?? 0}..${totalCost}`
            : undefined;
        const planRows = typeof node['Plan Rows'] === 'number' ? node['Plan Rows'] : undefined;
        const actualRowsNum = typeof node['Actual Rows'] === 'number' ? node['Actual Rows'] : undefined;
        const rows = planRows !== undefined ? String(planRows) : undefined;
        const actualRows = actualRowsNum !== undefined ? String(actualRowsNum) : undefined;
        const actualTimeNum = typeof node['Actual Total Time'] === 'number' ? node['Actual Total Time'] : undefined;
        const actualTime =
          actualTimeNum !== undefined ? `${actualTimeNum} ms` : undefined;
        const hit = node['Shared Hit Blocks'];
        const read = node['Shared Read Blocks'];
        const buffers =
          hit !== undefined || read !== undefined
            ? `hit=${hit ?? 0}, read=${read ?? 0}`
            : undefined;
        const loops = typeof node['Actual Loops'] === 'number' && node['Actual Loops'] > 1 ? node['Actual Loops'] : undefined;
        const sortInfo = node['Sort Method']
          ? `${node['Sort Method']}${node['Sort Space Used'] ? ` (${node['Sort Space Used']}kB ${node['Sort Space Type'] || ''})` : ''}`
          : undefined;
        const isWarning = nodeType.includes('Seq Scan') || nodeType.includes('Table Scan');
        const isRowEstimateSkew =
          planRows !== undefined &&
          actualRowsNum !== undefined &&
          Math.max(planRows, actualRowsNum) > 10 &&
          (actualRowsNum > planRows * 5 || planRows > actualRowsNum * 5);
        const children: PlanNode[] = Array.isArray(node['Plans']) ? node['Plans'].map(convertPg) : [];
        const childCostSum = children.reduce((sum, ch) => sum + (ch.numericCost || 0), 0);
        const childTimeSum = children.reduce((sum, ch) => sum + (ch.actualTime ? parseFloat(ch.actualTime) || 0 : 0), 0);
        const exclusiveCost = totalCost !== undefined ? Math.max(0, totalCost - childCostSum) : undefined;
        const exclusiveTimeMs = actualTimeNum !== undefined ? Math.max(0, actualTimeNum - childTimeSum) : undefined;

        return {
          id: `pg-${counter++}`,
          title: `${nodeType}${rel}${alias}`,
          detail: node['Filter'] || node['Index Cond'] || node['Hash Cond'] || node['Sort Key']?.join(', ') || undefined,
          cost,
          numericCost: totalCost,
          exclusiveCost,
          exclusiveTimeMs,
          rows,
          actualRows,
          actualTime,
          buffers,
          loops,
          sortInfo,
          isWarning,
          isRowEstimateSkew,
          children,
        };
      };

      const root = convertPg(pgRoot);
      markHotspot(root);
      return root;
    }

    if (mysqlRoot) {
      const parseNum = (val: unknown): number | undefined => {
        if (typeof val === 'number' && Number.isFinite(val)) return val;
        if (typeof val === 'string' && val.trim() !== '') {
          const n = Number(val);
          if (Number.isFinite(n)) return n;
        }
        return undefined;
      };

      const convertMysql = (obj: any, fallbackTitle = 'Query Block'): PlanNode => {
        const children: PlanNode[] = [];
        let title = fallbackTitle;
        let detail: string | undefined;
        let cost: string | undefined;
        let numericCost: number | undefined;
        let rows: string | undefined;
        let actualRows: string | undefined;
        let actualTime: string | undefined;
        let actualTimeNum: number | undefined;
        let loops: number | undefined;
        let isWarning = false;
        let isRowEstimateSkew = false;

        if (obj.table) {
          const t = obj.table;
          const access = t.access_type ? ` [${t.access_type}]` : '';
          title = `Table: ${t.table_name || 'unknown'}${access}`;
          const detailParts: string[] = [];
          if (t.key) detailParts.push(`key: ${t.key}`);
          if (t.attached_condition) detailParts.push(t.attached_condition);
          detail = detailParts.join(' | ') || undefined;

          if (t.cost_info?.read_cost !== undefined || t.cost_info?.eval_cost !== undefined) {
            numericCost = Number(t.cost_info.read_cost || 0) + Number(t.cost_info.eval_cost || 0);
            cost = numericCost.toFixed(2);
          } else {
            const mariaCost = parseNum(t.cost);
            if (mariaCost !== undefined) {
              numericCost = mariaCost;
              cost = mariaCost.toFixed(2);
            }
          }

          const rawPlanRows = t.rows_examined_per_scan ?? t.rows;
          const planRowsNum = parseNum(rawPlanRows);
          if (rawPlanRows !== undefined) {
            rows = String(rawPlanRows);
          }

          const actualRowsNum = parseNum(t.r_rows);
          if (t.r_rows !== undefined && t.r_rows !== null) {
            actualRows = String(t.r_rows);
          }

          const rawTime = parseNum(t.r_total_time_ms ?? t.r_table_time_ms);
          if (rawTime !== undefined) {
            actualTimeNum = rawTime;
            actualTime = `${rawTime} ms`;
          }

          const rawLoops = parseNum(t.r_loops);
          if (rawLoops !== undefined) {
            loops = rawLoops;
          }

          if (
            planRowsNum !== undefined &&
            actualRowsNum !== undefined &&
            Math.max(planRowsNum, actualRowsNum) > 10 &&
            (actualRowsNum > planRowsNum * 5 || planRowsNum > actualRowsNum * 5)
          ) {
            isRowEstimateSkew = true;
          }

          isWarning = t.access_type === 'ALL';

          if (t.materialized_from_subquery) {
            const sub = t.materialized_from_subquery.query_block || t.materialized_from_subquery;
            const subId = t.materialized_from_subquery.query_block?.select_id;
            children.push(
              convertMysql(sub, subId !== undefined ? `Materialized Subquery #${subId}` : 'Materialized Subquery')
            );
          }
          if (Array.isArray(t.attached_subqueries)) {
            t.attached_subqueries.forEach((sq: any) => {
              const sub = sq.query_block || sq;
              const subId = sq.query_block?.select_id;
              children.push(
                convertMysql(sub, subId !== undefined ? `Attached Subquery #${subId}` : 'Attached Subquery')
              );
            });
          }
          if (Array.isArray(t.optimized_away_subqueries)) {
            t.optimized_away_subqueries.forEach((sq: any) => {
              const sub = sq.query_block || sq;
              const subId = sq.query_block?.select_id;
              children.push(
                convertMysql(sub, subId !== undefined ? `Optimized Away Subquery #${subId}` : 'Optimized Away Subquery')
              );
            });
          }
        } else {
          if (obj.cost_info?.query_cost !== undefined) {
            numericCost = Number(obj.cost_info.query_cost);
            cost = numericCost.toFixed(2);
          } else {
            const mariaCost = parseNum(obj.cost);
            if (mariaCost !== undefined) {
              numericCost = mariaCost;
              cost = mariaCost.toFixed(2);
            }
          }

          if (obj.rows !== undefined) {
            rows = String(obj.rows);
          }
          if (obj.r_rows !== undefined && obj.r_rows !== null) {
            actualRows = String(obj.r_rows);
          }
          const rawTime = parseNum(obj.r_total_time_ms);
          if (rawTime !== undefined) {
            actualTimeNum = rawTime;
            actualTime = `${rawTime} ms`;
          }
          const rawLoops = parseNum(obj.r_loops);
          if (rawLoops !== undefined) {
            loops = rawLoops;
          }
        }

        if (Array.isArray(obj.nested_loop)) {
          obj.nested_loop.forEach((nl: any) => children.push(convertMysql(nl, 'Nested Loop')));
        }
        if (obj.ordering_operation) {
          children.push(convertMysql(obj.ordering_operation, 'Sort / Ordering'));
        }
        if (obj.grouping_operation) {
          children.push(convertMysql(obj.grouping_operation, 'Group By'));
        }
        if (obj.duplicates_removal) {
          children.push(convertMysql(obj.duplicates_removal, 'Distinct'));
        }
        if (obj.windowing) {
          children.push(convertMysql(obj.windowing, 'Window'));
        }
        if (obj.buffer_result) {
          children.push(convertMysql(obj.buffer_result, 'Buffer Result'));
        }
        if (obj.temporary_table) {
          children.push(convertMysql(obj.temporary_table, 'Temporary Table'));
        }
        if (obj.read_sorted_file) {
          children.push(convertMysql(obj.read_sorted_file, 'Read Sorted File'));
        }
        if (obj.filesort) {
          children.push(convertMysql(obj.filesort, 'Filesort'));
        }
        if (obj['block-nl-join']) {
          children.push(convertMysql(obj['block-nl-join'], 'Block Nested Loop Join'));
        }
        if (obj.materialized_from_subquery && !obj.table) {
          const sub = obj.materialized_from_subquery.query_block || obj.materialized_from_subquery;
          const subId = obj.materialized_from_subquery.query_block?.select_id;
          children.push(
            convertMysql(sub, subId !== undefined ? `Materialized Subquery #${subId}` : 'Materialized Subquery')
          );
        }
        if (Array.isArray(obj.attached_subqueries) && !obj.table) {
          obj.attached_subqueries.forEach((sq: any) => {
            const sub = sq.query_block || sq;
            const subId = sq.query_block?.select_id;
            children.push(
              convertMysql(sub, subId !== undefined ? `Attached Subquery #${subId}` : 'Attached Subquery')
            );
          });
        }
        if (Array.isArray(obj.optimized_away_subqueries) && !obj.table) {
          obj.optimized_away_subqueries.forEach((sq: any) => {
            const sub = sq.query_block || sq;
            const subId = sq.query_block?.select_id;
            children.push(
              convertMysql(sub, subId !== undefined ? `Optimized Away Subquery #${subId}` : 'Optimized Away Subquery')
            );
          });
        }
        if (Array.isArray(obj.subqueries)) {
          obj.subqueries.forEach((sq: any) => {
            const sub = sq.query_block || sq;
            const subId = sq.query_block?.select_id;
            children.push(convertMysql(sub, subId !== undefined ? `Subquery #${subId}` : 'Subquery'));
          });
        }
        if (obj.union_result) {
          const ur = obj.union_result;
          const unionChildren: PlanNode[] = [];
          if (Array.isArray(ur.query_specifications)) {
            ur.query_specifications.forEach((qs: any) => {
              const sub = qs.query_block || qs;
              const subId = qs.query_block?.select_id;
              unionChildren.push(convertMysql(sub, subId !== undefined ? `Query Block #${subId}` : 'Union Branch'));
            });
          }
          if (Array.isArray(ur.nested_loop)) {
            ur.nested_loop.forEach((nl: any) => unionChildren.push(convertMysql(nl, 'Nested Loop')));
          }
          if (ur.table) {
            unionChildren.push(convertMysql({ table: ur.table }, 'Union Table'));
          }
          children.push({
            id: `my-${counter++}`,
            title: ur.table_name ? `Union Result (${ur.table_name})` : 'Union Result',
            detail: ur.access_type ? `access: ${ur.access_type}` : undefined,
            children: unionChildren,
          });
        }
        if (obj.query_block && obj !== mysqlRoot) {
          const qbId = obj.query_block.select_id;
          children.push(convertMysql(obj.query_block, qbId !== undefined ? `Query Block #${qbId}` : 'Query Block'));
        }

        const childCostSum = children.reduce((sum, ch) => sum + (ch.numericCost || 0), 0);
        const childTimeSum = children.reduce(
          (sum, ch) => sum + (ch.actualTime ? parseFloat(ch.actualTime) || 0 : 0),
          0
        );
        const exclusiveCost = numericCost !== undefined ? Math.max(0, numericCost - childCostSum) : undefined;
        const exclusiveTimeMs = actualTimeNum !== undefined ? Math.max(0, actualTimeNum - childTimeSum) : undefined;

        return {
          id: `my-${counter++}`,
          title,
          detail,
          cost,
          numericCost,
          exclusiveCost,
          exclusiveTimeMs,
          rows,
          actualRows,
          actualTime,
          loops,
          isWarning,
          isRowEstimateSkew,
          children,
        };
      };

      const root = convertMysql(mysqlRoot, `Query Block #${mysqlRoot.select_id ?? 1}`);
      markHotspot(root);
      return root;
    }

    // MongoDB .explain() JSON format
    if (parsed?.queryPlanner || parsed?.executionStats || Array.isArray(parsed?.stages)) {
      const convertMongoStage = (stage: any): PlanNode => {
        const name = stage.stage || (stage.$cursor ? 'CURSOR' : 'STAGE');
        const idxName = stage.indexName ? ` [index: ${stage.indexName}]` : '';
        const isWarn = name === 'COLLSCAN' || (name === 'SORT' && stage.memLimit !== undefined);
        const detailParts: string[] = [];
        if (stage.direction) detailParts.push(`dir=${stage.direction}`);
        if (stage.indexBounds) detailParts.push(`bounds=${JSON.stringify(stage.indexBounds)}`);
        if (stage.filter) detailParts.push(`filter=${JSON.stringify(stage.filter)}`);
        if (stage.sortPattern) detailParts.push(`sort=${JSON.stringify(stage.sortPattern)}`);

        const children: PlanNode[] = [];
        if (stage.inputStage) children.push(convertMongoStage(stage.inputStage));
        if (Array.isArray(stage.inputStages)) {
          stage.inputStages.forEach((s: any) => children.push(convertMongoStage(s)));
        }
        if (stage.$cursor?.executionStats?.executionStages) {
          children.push(convertMongoStage(stage.$cursor.executionStats.executionStages));
        } else if (stage.$cursor?.queryPlanner?.winningPlan) {
          children.push(convertMongoStage(stage.$cursor.queryPlanner.winningPlan));
        }

        return {
          id: `mongo-${counter++}`,
          title: `${name}${idxName}`,
          detail: detailParts.join(' | ') || undefined,
          actualRows: stage.nReturned !== undefined ? String(stage.nReturned) : undefined,
          actualTime:
            stage.executionTimeMillisEstimate !== undefined
              ? `${stage.executionTimeMillisEstimate} ms`
              : undefined,
          numericCost: typeof stage.executionTimeMillisEstimate === 'number' ? stage.executionTimeMillisEstimate : undefined,
          isWarning: isWarn,
          children,
        };
      };

      const execStats = parsed.executionStats;
      const winningPlan = parsed.queryPlanner?.winningPlan;
      const rootStage = execStats?.executionStages || winningPlan;

      const rootChildren: PlanNode[] = [];
      if (rootStage) {
        rootChildren.push(convertMongoStage(rootStage));
      } else if (Array.isArray(parsed.stages)) {
        parsed.stages.forEach((st: any) => rootChildren.push(convertMongoStage(st)));
      }

      const rejected = parsed.queryPlanner?.rejectedPlans;
      if (Array.isArray(rejected) && rejected.length > 0) {
        rootChildren.push({
          id: `mongo-${counter++}`,
          title: `Rejected Plans (${rejected.length})`,
          children: rejected.map((rp: any) => convertMongoStage(rp)),
        });
      }

      const kpiParts: string[] = [];
      if (execStats) {
        if (execStats.nReturned !== undefined) kpiParts.push(`nReturned=${execStats.nReturned}`);
        if (execStats.totalDocsExamined !== undefined) kpiParts.push(`docsExamined=${execStats.totalDocsExamined}`);
        if (execStats.totalKeysExamined !== undefined) kpiParts.push(`keysExamined=${execStats.totalKeysExamined}`);
        if (execStats.executionTimeMillis !== undefined) kpiParts.push(`time=${execStats.executionTimeMillis}ms`);
        if (execStats.totalDocsExamined === 0 && (execStats.totalKeysExamined ?? 0) > 0) {
          kpiParts.push('COVERED');
        }
      }

      const ns = parsed.queryPlanner?.namespace ? ` (${parsed.queryPlanner.namespace})` : '';
      const root: PlanNode = {
        id: `mongo-${counter++}`,
        title: `MongoDB Explain${ns}`,
        detail: kpiParts.join(' • ') || undefined,
        actualRows: execStats?.nReturned !== undefined ? String(execStats.nReturned) : undefined,
        actualTime: execStats?.executionTimeMillis !== undefined ? `${execStats.executionTimeMillis} ms` : undefined,
        children: rootChildren,
      };
      markHotspot(root);
      return root;
    }

    return null;
  } catch {
    return null;
  }
}

function markHotspot(root: PlanNode) {
  let maxScore = -1;
  let maxNode: PlanNode | null = null;
  const walk = (n: PlanNode) => {
    const score =
      typeof n.exclusiveTimeMs === 'number' && n.exclusiveTimeMs > 0
        ? n.exclusiveTimeMs
        : typeof n.exclusiveCost === 'number'
        ? n.exclusiveCost
        : typeof n.numericCost === 'number'
        ? n.numericCost
        : -1;
    if (score > maxScore) {
      maxScore = score;
      maxNode = n;
    }
    n.children.forEach(walk);
  };
  walk(root);
  if (maxNode && maxScore > 0 && root.children.length > 0) {
    (maxNode as PlanNode).isHotspot = true;
  }
}

function parseTextPlan(content: string): PlanNode[] {
  const lines = content.split('\n').filter((l) => l.trim() !== '');
  const roots: PlanNode[] = [];
  const stack: { indent: number; node: PlanNode; inclusiveTimeMs?: number }[] = [];
  const inclusiveTimes = new Map<PlanNode, number>();

  lines.forEach((line, idx) => {
    const leadingSpaces = line.search(/\S|$/);
    const clean = line.trim().replace(/^->\s*/, '');
    if (clean === 'QUERY PLAN' || /^-+$/.test(clean) || (clean.startsWith('(') && clean.endsWith('row)'))) {
      return;
    }

    const estMatch = clean.match(/\(cost=([^\s)]+)(?:\s+rows=([^\s)]+))?/);
    const fallbackRowsMatch = !estMatch ? clean.match(/rows=([^\s)]+)/) : null;
    const actualMatch = clean.match(/\(actual\s+time=([^\s)]+)\s+rows=([^\s)]+)(?:\s+loops=([^\s)]+))?\)/);
    const isNeverExecuted = /\(never executed\)/i.test(clean);
    const isWarning = /Seq Scan|SCAN TABLE|TABLE SCAN|Table scan on|ALL\s+\|/i.test(clean);

    const costStr = estMatch?.[1];
    let numericCost: number | undefined;
    if (costStr) {
      const endCostStr = costStr.includes('..') ? costStr.split('..').pop() : costStr;
      const parsedCost = endCostStr ? parseFloat(endCostStr) : NaN;
      if (Number.isFinite(parsedCost)) numericCost = parsedCost;
    }

    const estRowsStr = estMatch?.[2] ?? fallbackRowsMatch?.[1];
    let actualRowsStr: string | undefined;
    let actualTimeStr: string | undefined;
    let loopsNum: number | undefined;
    let inclusiveTimeMs: number | undefined;

    if (isNeverExecuted) {
      actualRowsStr = '0';
      loopsNum = 0;
    } else if (actualMatch) {
      const timeRange = actualMatch[1];
      actualRowsStr = actualMatch[2];
      const parsedLoops = actualMatch[3] !== undefined ? parseFloat(actualMatch[3]) : undefined;
      if (parsedLoops !== undefined && Number.isFinite(parsedLoops)) {
        loopsNum = parsedLoops;
      }
      const endTimeStr = timeRange.includes('..') ? timeRange.split('..').pop() : timeRange;
      const endTimeMs = endTimeStr ? parseFloat(endTimeStr) : NaN;
      if (Number.isFinite(endTimeMs)) {
        inclusiveTimeMs = endTimeMs * (loopsNum ?? 1);
      }
      actualTimeStr = `${timeRange} ms`;
    } else {
      const simpleTimeMatch = clean.match(/actual time=([^\s)]+)/);
      if (simpleTimeMatch?.[1]) {
        actualTimeStr = `${simpleTimeMatch[1]} ms`;
        const endTimeStr = simpleTimeMatch[1].includes('..')
          ? simpleTimeMatch[1].split('..').pop()
          : simpleTimeMatch[1];
        const endTimeMs = endTimeStr ? parseFloat(endTimeStr) : NaN;
        if (Number.isFinite(endTimeMs)) {
          inclusiveTimeMs = endTimeMs;
        }
      }
    }

    const estRowsNum = estRowsStr !== undefined ? parseFloat(estRowsStr) : NaN;
    const actRowsNum = actualRowsStr !== undefined ? parseFloat(actualRowsStr) : NaN;
    const isRowEstimateSkew =
      Number.isFinite(estRowsNum) &&
      Number.isFinite(actRowsNum) &&
      Math.max(estRowsNum, actRowsNum) > 10 &&
      (actRowsNum > estRowsNum * 5 || estRowsNum > actRowsNum * 5);

    const metaIndices = [
      clean.indexOf('(cost='),
      clean.indexOf('(actual '),
      clean.indexOf('(never executed)'),
    ].filter((i) => i >= 0);
    const splitIdx = metaIndices.length > 0 ? Math.min(...metaIndices) : -1;

    const node: PlanNode = {
      id: `txt-${idx}`,
      title: splitIdx >= 0 ? clean.slice(0, splitIdx).trim() : clean,
      detail: splitIdx >= 0 ? clean.slice(splitIdx).trim() : undefined,
      cost: costStr,
      numericCost,
      rows: estRowsStr,
      actualRows: actualRowsStr,
      actualTime: actualTimeStr,
      loops: loopsNum,
      isWarning,
      isRowEstimateSkew,
      children: [],
    };

    if (inclusiveTimeMs !== undefined) {
      inclusiveTimes.set(node, inclusiveTimeMs);
    }

    while (stack.length > 0 && stack[stack.length - 1].indent >= leadingSpaces) {
      stack.pop();
    }
    if (stack.length === 0) {
      roots.push(node);
    } else {
      stack[stack.length - 1].node.children.push(node);
    }
    stack.push({ indent: leadingSpaces, node, inclusiveTimeMs });
  });

  const computeExclusive = (n: PlanNode) => {
    n.children.forEach(computeExclusive);
    const childCostSum = n.children.reduce((sum, ch) => sum + (ch.numericCost || 0), 0);
    if (n.numericCost !== undefined) {
      n.exclusiveCost = Math.max(0, n.numericCost - childCostSum);
    }
    const selfInclusive = inclusiveTimes.get(n);
    if (selfInclusive !== undefined) {
      const childTimeSum = n.children.reduce((sum, ch) => sum + (inclusiveTimes.get(ch) ?? 0), 0);
      n.exclusiveTimeMs = Math.max(0, selfInclusive - childTimeSum);
    }
  };

  roots.forEach((r) => {
    computeExclusive(r);
    markHotspot(r);
  });

  return roots;
}

const PlanTreeNode: React.FC<{ node: PlanNode; depth?: number }> = ({ node, depth = 0 }) => {
  const [expanded, setExpanded] = useState(true);
  const hasChildren = node.children.length > 0;

  return (
    <div className="select-text">
      <div
        className={`flex items-start gap-2 rounded-lg border px-3 py-2 mb-1.5 transition-colors ${
          node.isWarning
            ? 'bg-amber-500/5 border-amber-500/30 hover:border-amber-500/50'
            : 'bg-[#181920] border-[#272932] hover:border-zinc-600'
        }`}
        style={{ marginLeft: `${depth * 20}px` }}
      >
        {hasChildren ? (
          <button
            type="button"
            onClick={() => setExpanded((v) => !v)}
            className="mt-0.5 text-zinc-400 hover:text-white cursor-pointer shrink-0"
          >
            {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
          </button>
        ) : (
          <span className="w-3.5 shrink-0" />
        )}

        <div className="flex-1 min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            {node.isWarning && (
              <span title="Full table/sequential scan detected">
                <AlertTriangle className="h-3.5 w-3.5 text-amber-400 shrink-0" />
              </span>
            )}
            <span className="font-mono font-semibold text-zinc-100 text-[12px] break-all">
              {node.title}
            </span>
            {node.cost && (
              <span className="px-1.5 py-0.5 rounded bg-blue-500/15 text-blue-300 border border-blue-500/25 font-mono text-[10px]">
                cost: {node.cost}
              </span>
            )}
            {(node.rows !== undefined || node.actualRows !== undefined) && (
              <span className="px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-300 border border-emerald-500/25 font-mono text-[10px]">
                {node.rows !== undefined ? `rows: ${node.rows}` : ''}
                {node.actualRows !== undefined ? `${node.rows !== undefined ? ' ' : ''}(actual: ${node.actualRows})` : ''}
              </span>
            )}
            {node.actualTime && (
              <span className="px-1.5 py-0.5 rounded bg-purple-500/15 text-purple-300 border border-purple-500/25 font-mono text-[10px]">
                time: {node.actualTime}
              </span>
            )}
            {node.loops !== undefined && (
              <span className="px-1.5 py-0.5 rounded bg-cyan-500/15 text-cyan-300 border border-cyan-500/25 font-mono text-[10px]">
                loops: {node.loops}
              </span>
            )}
            {node.buffers && (
              <span className="px-1.5 py-0.5 rounded bg-zinc-700/40 text-zinc-300 border border-zinc-600/40 font-mono text-[10px]">
                buffers: {node.buffers}
              </span>
            )}
            {node.sortInfo && (
              <span className="px-1.5 py-0.5 rounded bg-indigo-500/15 text-indigo-300 border border-indigo-500/25 font-mono text-[10px]">
                sort: {node.sortInfo}
              </span>
            )}
            {node.isHotspot && (
              <span className="px-1.5 py-0.5 rounded bg-rose-500/20 text-rose-300 border border-rose-500/40 font-mono text-[10px] font-bold">
                HOTSPOT
              </span>
            )}
            {node.isRowEstimateSkew && (
              <span
                className="px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-300 border border-amber-500/40 font-mono text-[10px]"
                title="Estimated rows differ significantly from actual rows (>5x). Consider running ANALYZE."
              >
                ESTIMATE SKEW
              </span>
            )}
          </div>
          {node.detail && (
            <div className="mt-1 font-mono text-[11px] text-zinc-400 break-all">
              {node.detail}
            </div>
          )}
        </div>
      </div>

      {expanded &&
        hasChildren &&
        node.children.map((child) => <PlanTreeNode key={child.id} node={child} depth={depth + 1} />)}
    </div>
  );
};

export const ExplainPlanPanel: React.FC<ExplainPlanPanelProps> = ({
  planText,
  planRows,
  elapsedMs,
}) => {
  const [copied, setCopied] = useState(false);
  const [viewMode, setViewMode] = useState<'visual' | 'raw'>('visual');

  let content = planText || '';
  if (!content && planRows && planRows.length > 0) {
    content = planRows
      .map((r) => r.map((c) => (c === null || c === undefined ? '' : String(c))).join(' | '))
      .join('\n');
  }

  const parsedNodes = useMemo(() => {
    if (!content.trim()) return [];
    const jsonRoot = parseJsonPlan(content);
    if (jsonRoot) return [jsonRoot];
    return parseTextPlan(content);
  }, [content]);

  const handleCopy = async () => {
    if (!content) return;
    try {
      await navigator.clipboard.writeText(content);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch (e) {
      console.warn('Copy error:', e);
    }
  };

  if (!content.trim()) {
    return (
      <div className="flex h-full flex-col items-center justify-center p-6 text-center text-zinc-500 text-xs">
        <Activity className="h-8 w-8 mb-2 opacity-40 text-blue-400" />
        <p className="font-medium text-zinc-400">No Query Plan Available</p>
        <p className="text-[11px] text-zinc-500 mt-1 max-w-xs">
          Click <strong>Explain</strong> or <strong>Explain Analyze</strong> in the SQL Console toolbar to inspect query execution plan and optimization costs.
        </p>
      </div>
    );
  }

  return (
    <div className="flex h-full flex-col bg-[#14151a] text-xs">
      {/* Toolbar */}
      <div className="flex h-8 items-center justify-between border-b border-[#272932] px-3 bg-[#191a20]">
        <div className="flex items-center gap-2 text-zinc-400">
          <Activity className="h-3.5 w-3.5 text-blue-400" />
          <span className="font-semibold text-zinc-300">Execution Plan</span>
          {typeof elapsedMs === 'number' && elapsedMs > 0 && (
            <span className="text-[11px] text-zinc-500 font-mono">({elapsedMs}ms)</span>
          )}
        </div>

        <div className="flex items-center gap-2">
          <div className="flex items-center rounded bg-[#14151a] border border-[#272932] p-0.5">
            <button
              type="button"
              onClick={() => setViewMode('visual')}
              className={`flex items-center gap-1 rounded px-2 py-0.5 text-[11px] transition-colors cursor-pointer ${
                viewMode === 'visual' ? 'bg-blue-600/25 text-blue-300' : 'text-zinc-400 hover:text-zinc-200'
              }`}
            >
              <GitBranch className="h-3 w-3" />
              <span>Visual Tree</span>
            </button>
            <button
              type="button"
              onClick={() => setViewMode('raw')}
              className={`flex items-center gap-1 rounded px-2 py-0.5 text-[11px] transition-colors cursor-pointer ${
                viewMode === 'raw' ? 'bg-blue-600/25 text-blue-300' : 'text-zinc-400 hover:text-zinc-200'
              }`}
            >
              <FileText className="h-3 w-3" />
              <span>Raw Text</span>
            </button>
          </div>

          <button
            onClick={handleCopy}
            className="flex items-center gap-1.5 rounded px-2 py-1 text-zinc-400 hover:bg-[#272932] hover:text-zinc-200 transition-colors cursor-pointer"
            title="Copy Execution Plan"
          >
            {copied ? (
              <>
                <Check className="h-3 w-3 text-emerald-400" />
                <span className="text-[11px] text-emerald-400">Copied</span>
              </>
            ) : (
              <>
                <Copy className="h-3 w-3" />
                <span className="text-[11px]">Copy Plan</span>
              </>
            )}
          </button>
        </div>
      </div>

      {/* Content */}
      <div className="flex-1 overflow-auto p-4">
        {viewMode === 'visual' && parsedNodes.length > 0 ? (
          <div className="space-y-1">
            {parsedNodes.map((n) => (
              <PlanTreeNode key={n.id} node={n} />
            ))}
          </div>
        ) : (
          <pre className="whitespace-pre-wrap font-mono text-[12px] leading-relaxed text-zinc-300 select-text">
            {content.split('\n').map((line, idx) => {
              const isHeader = line.includes('QUERY PLAN') || line.startsWith('Execution Plan');
              const isCost = line.includes('cost=') || line.includes('rows=') || line.includes('loops=');
              const isScan = line.includes('Scan') || line.includes('Index') || line.includes('SEARCH');
              const isJoin = line.includes('Join') || line.includes('Nested Loop') || line.includes('Hash');

              let lineClass = 'text-zinc-300';
              if (isHeader) lineClass = 'font-bold text-blue-400 border-b border-[#272932] pb-0.5 inline-block';
              else if (isCost) lineClass = 'text-amber-300/90';
              else if (isScan) lineClass = 'text-emerald-400';
              else if (isJoin) lineClass = 'text-indigo-400';

              return (
                <div key={idx} className={`hover:bg-white/[0.03] py-0.5 ${lineClass}`}>
                  {line}
                </div>
              );
            })}
          </pre>
        )}
      </div>
    </div>
  );
};
