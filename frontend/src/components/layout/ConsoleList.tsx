import React, { useState, useMemo } from 'react';
import { useWorkbenchStore, ConsoleRecord } from '../../stores/useWorkbenchStore';
import { useConnectionStore } from '../../stores/useConnectionStore';
import { useWorkspaceSessionStore } from '../../stores/useWorkspaceSessionStore';
import { getActiveWorkspaceAllowedConnectionIds } from '../../types/domain';
import { SchemaService } from '../../../bindings/dhub/internal/services';
import { getDriverCapabilities, getDefaultDatabase, getDefaultSchema } from '../../utils/driverCapabilities';
import {
  Terminal,
  FileCode,
  Plus,
  Pencil,
  Trash2,
  Copy,
  PanelRightClose,
  Search,
  X,
  ChevronDown,
  ChevronRight,
  Database,
  RefreshCw,
  ChevronsUpDown,
} from 'lucide-react';
import { ConnectionConfig, resolveConnectionEnv } from '../../types/domain';
import { alertWarning, confirmDialog } from '../../stores/useAlertStore';
import { Popover } from '../common/Popover';

const isMac = typeof navigator !== 'undefined' && /Mac|iPod|iPhone|iPad/.test(navigator.userAgent || navigator.platform);

interface ConsoleListProps {
  onRename: (id: string, currentTitle: string) => void;
  hideHeader?: boolean;
}

export const ConsoleList: React.FC<ConsoleListProps> = ({ onRename, hideHeader = false }) => {
  const {
    consoles,
    tabs,
    activeTabId,
    openTab,
    closeTab,
    setActiveTabId,
    createConsole,
    deleteConsole,
    duplicateTab,
    toggleRightPanel,
  } = useWorkbenchStore();

  const {
    connections,
    folders,
    connectionFolders,
    connectionOrder,
    activeConnectionId,
    treeDatabases,
    visibleDatabases,
    setTreeDatabases,
  } = useConnectionStore();

  const workspaces = useWorkspaceSessionStore((s) => s.workspaces);
  const activeWorkspaceId = useWorkspaceSessionStore((s) => s.activeWorkspaceId);

  const [filterText, setFilterText] = useState('');
  const [expandedConns, setExpandedConns] = useState<Record<string, boolean>>({});

  // Sort connections in the exact same visual order as DatabaseExplorer:
  // Folders first (by folder sortOrder/name), each with its folder connections,
  // followed by ungrouped connections (by sortOrder/connectionOrder/name).
  const orderedConnections = useMemo(() => {
    const allowedIds = getActiveWorkspaceAllowedConnectionIds(workspaces, activeWorkspaceId);
    const scopedConnections = allowedIds
      ? connections.filter((c) => allowedIds.has(c.id))
      : connections;

    const result: ConnectionConfig[] = [];
    const seen = new Set<string>();

    const sortSubList = (list: ConnectionConfig[]) => {
      const orderMap = new Map<string, number>();
      connectionOrder.forEach((id, idx) => orderMap.set(id, idx));
      return [...list].sort((a, b) => {
        const idxA = orderMap.has(a.id) ? orderMap.get(a.id)! : (a.sortOrder ?? 999999);
        const idxB = orderMap.has(b.id) ? orderMap.get(b.id)! : (b.sortOrder ?? 999999);
        if (idxA !== idxB) return idxA - idxB;
        return (a.name || '').localeCompare(b.name || '');
      });
    };

    // 1. Folders first
    const sortedFolders = [...folders].sort((a, b) => {
      const soA = a.sortOrder ?? 999999;
      const soB = b.sortOrder ?? 999999;
      if (soA !== soB) return soA - soB;
      return (a.name || '').localeCompare(b.name || '');
    });

    sortedFolders.forEach((folder) => {
      const folderConns = scopedConnections.filter((c) => connectionFolders[c.id] === folder.id);
      sortSubList(folderConns).forEach((c) => {
        if (!seen.has(c.id)) {
          seen.add(c.id);
          result.push(c);
        }
      });
    });

    // 2. Ungrouped connections
    const ungrouped = scopedConnections.filter((c) => !connectionFolders[c.id]);
    sortSubList(ungrouped).forEach((c) => {
      if (!seen.has(c.id)) {
        seen.add(c.id);
        result.push(c);
      }
    });

    // 3. Fallback for any remaining
    sortSubList(scopedConnections).forEach((c) => {
      if (!seen.has(c.id)) {
        seen.add(c.id);
        result.push(c);
      }
    });

    return result;
  }, [connections, folders, connectionFolders, connectionOrder, workspaces, activeWorkspaceId]);

  // Hover Tooltip state for long connection and console names
  const [hoveredItem, setHoveredItem] = useState<{
    kind: 'connection' | 'console';
    title: string;
    badge: string;
    subtitle?: string;
    colorTag?: string;
    x: number;
    y: number;
  } | null>(null);
  const hoverTimeoutRef = React.useRef<any>(null);

  const handleItemMouseEnter = (
    e: React.MouseEvent,
    item: {
      kind: 'connection' | 'console';
      title: string;
      badge: string;
      subtitle?: string;
      colorTag?: string;
    }
  ) => {
    if (hoverTimeoutRef.current) clearTimeout(hoverTimeoutRef.current);
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
    const tooltipWidth = 280;
    const x =
      rect.left - tooltipWidth - 8 > 8
        ? rect.left - tooltipWidth - 8
        : Math.max(8, window.innerWidth - tooltipWidth - 12);
    const y = Math.max(8, Math.min(rect.top - 2, window.innerHeight - 90));

    hoverTimeoutRef.current = setTimeout(() => {
      setHoveredItem({
        ...item,
        x,
        y,
      });
    }, 120);
  };

  const handleItemMouseLeave = () => {
    if (hoverTimeoutRef.current) clearTimeout(hoverTimeoutRef.current);
    setHoveredItem(null);
  };

  React.useEffect(() => {
    return () => {
      if (hoverTimeoutRef.current) clearTimeout(hoverTimeoutRef.current);
    };
  }, []);

  // Context Menu state
  const [contextMenu, setContextMenu] = useState<{
    isOpen: boolean;
    x: number;
    y: number;
    type: 'connection' | 'console';
    connection?: ConnectionConfig;
    console?: ConsoleRecord;
  }>({
    isOpen: false,
    x: 0,
    y: 0,
    type: 'console',
  });

  const toggleConnection = (connId: string) => {
    setExpandedConns((prev) => ({
      ...prev,
      [connId]: !prev[connId],
    }));
  };

  const isConnExpanded = (connId: string) => {
    // Default to false (collapsed) by default
    return !!expandedConns[connId];
  };

  const toggleAllConnections = () => {
    const allExpanded = orderedConnections.length > 0 && orderedConnections.every((c) => !!expandedConns[c.id]);
    if (allExpanded) {
      setExpandedConns({});
    } else {
      const next: Record<string, boolean> = {};
      orderedConnections.forEach((c) => {
        next[c.id] = true;
      });
      setExpandedConns(next);
    }
  };

  const handleOpenConsole = (record: ConsoleRecord) => {
    const existing = tabs.find((t) => t.id === record.id);
    if (existing) {
      setActiveTabId(record.id);
    } else {
      openTab({
        id: record.id,
        type: 'worksheet',
        title: record.title,
        connectionId: record.connectionId,
        database: record.database,
        schema: record.schema,
        content: record.content,
      });
    }
  };

  const handleCreateForConnection = async (conn: ConnectionConfig) => {
    // 1. Determine default database for this connection
    let dbs = treeDatabases[conn.id] || [];
    if (dbs.length === 0) {
      try {
        const fetched = await SchemaService.GetDatabases(conn.id);
        if (fetched && fetched.length > 0) {
          dbs = fetched;
          setTreeDatabases(conn.id, fetched);
        }
      } catch (e) {
        console.warn('Could not fetch databases for connection:', e);
      }
    }

    const visibleList = visibleDatabases[conn.id];
    const effectiveDbs =
      visibleList !== undefined
        ? dbs.filter((db) => visibleList.includes(db) || visibleList.some((v) => v.toLowerCase() === db.toLowerCase()))
        : dbs;

    const { activeConnectionId, activeDatabase, activeSchema } = useConnectionStore.getState();
    const isActiveConn = conn.id === activeConnectionId;
    const caps = getDriverCapabilities(conn.driver);
    const systemDbs = caps.systemDatabases;
    const nonSystemDb = effectiveDbs.find((d) => !systemDbs.includes(d.toLowerCase()));
    const fallbackDb = getDefaultDatabase(conn.driver) || 'default';
    const targetDb =
      (isActiveConn && activeDatabase && activeDatabase !== 'main' ? activeDatabase : '') ||
      (conn.databaseName && (!visibleList || visibleList.includes(conn.databaseName) || visibleList.some((v) => v.toLowerCase() === conn.databaseName.toLowerCase())) ? conn.databaseName : '') ||
      nonSystemDb ||
      (effectiveDbs.length > 0 ? effectiveDbs[0] : fallbackDb);
    const targetSchema = caps.hasSeparateSchemas
      ? (isActiveConn && activeSchema && activeSchema !== 'main' ? activeSchema : getDefaultSchema(conn.driver, targetDb))
      : targetDb;

    const count = consoles.filter((c) => c.connectionId === conn.id).length + 1;
    const title = `${conn.name.toLowerCase().replace(/[^a-z0-9]/g, '_')}_console_${count}.sql`;
    const isMac = typeof navigator !== 'undefined' && /Mac|iPod|iPhone|iPad/.test(navigator.userAgent || navigator.platform);
    let starter: string | undefined;
    if (caps.category === 'search') {
      starter = `-- Elasticsearch Query Console\n-- Run REST commands (GET /_cat/indices, POST /index/_search) or SQL (SELECT * FROM "index" LIMIT 50)\n-- ${isMac ? 'Cmd' : 'Ctrl'}+Enter to execute\n\nGET /_cat/indices?format=json\n`;
    } else if (caps.category === 'vector') {
      starter = `-- Qdrant Query Console\n-- Run pseudo-SQL (SELECT * FROM collection LIMIT 50, SHOW COLLECTIONS) or REST API commands\n-- ${isMac ? 'Cmd' : 'Ctrl'}+Enter to execute\n\nSHOW COLLECTIONS;\n`;
    } else if (caps.category === 'keyvalue') {
      starter = `-- Redis Query Console for ${targetDb}\n-- Type Redis commands directly (e.g. SCAN 0 MATCH user:* COUNT 100, GET key, HGETALL key)\n-- ${isMac ? 'Cmd' : 'Ctrl'}+Enter to execute\n\nSCAN 0 MATCH * COUNT 100\n`;
    } else if (caps.category === 'document') {
      starter = `// MongoDB Query Console for ${targetDb}\n// ${isMac ? 'Cmd' : 'Ctrl'}+Enter to execute\n\nshow collections;\n`;
    }

    createConsole(conn.id, targetDb, targetSchema, title, starter);
  };

  const handleRefreshDatabases = async (connId: string) => {
    try {
      const fetched = await SchemaService.GetDatabases(connId);
      if (fetched) {
        setTreeDatabases(connId, fetched);
      }
    } catch (e) {
      console.warn('Could not refresh databases:', e);
    }
  };

  const handleDelete = async (id: string, title: string, e?: React.MouseEvent) => {
    e?.stopPropagation();
    const ok = await confirmDialog({
      title: 'Delete Console',
      message: `Are you sure you want to delete console "${title}"?`,
      confirmLabel: 'Delete',
      isDanger: true,
    });
    if (!ok) return;
    deleteConsole(id);
  };

  const handleConsoleContextMenu = (e: React.MouseEvent, record: ConsoleRecord) => {
    e.preventDefault();
    e.stopPropagation();
    const menuWidth = 190;
    const menuHeight = 210;
    const x = Math.min(e.clientX, window.innerWidth - menuWidth - 8);
    const y = Math.min(e.clientY, window.innerHeight - menuHeight - 8);

    setContextMenu({
      isOpen: true,
      x: Math.max(8, x),
      y: Math.max(8, y),
      type: 'console',
      console: record,
    });
  };

  const handleConnectionContextMenu = (e: React.MouseEvent, conn: ConnectionConfig) => {
    e.preventDefault();
    e.stopPropagation();
    const menuWidth = 200;
    const menuHeight = 160;
    const x = Math.min(e.clientX, window.innerWidth - menuWidth - 8);
    const y = Math.min(e.clientY, window.innerHeight - menuHeight - 8);

    setContextMenu({
      isOpen: true,
      x: Math.max(8, x),
      y: Math.max(8, y),
      type: 'connection',
      connection: conn,
    });
  };

  const closeContextMenu = () => {
    setContextMenu((prev) => (prev.isOpen ? { ...prev, isOpen: false } : prev));
  };

  React.useEffect(() => {
    const handleClose = () => closeContextMenu();
    window.addEventListener('click', handleClose);
    window.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') closeContextMenu();
    });
    return () => {
      window.removeEventListener('click', handleClose);
    };
  }, []);

  const filterLower = filterText.toLowerCase().trim();

  return (
    <div className="flex h-full flex-col bg-[#191a20] text-xs select-none relative">
      {/* Panel Header */}
      {!hideHeader && (
        <div className="flex h-10 items-center justify-between border-b border-[#272932] px-3 bg-[#14151a]">
          <div className="flex items-center gap-2">
            <Terminal className="h-3.5 w-3.5 text-blue-400" />
            <span className="font-semibold uppercase tracking-wider text-[11px] text-zinc-400">
              Consoles
            </span>
            <span className="rounded bg-[#272932] px-1.5 py-0.2 text-[10px] text-zinc-400 font-mono">
              {consoles.length}
            </span>
          </div>

          <div className="flex items-center gap-1">
            <Popover content="New Query Console" side="bottom" align="end">
              <button
                onClick={() => {
                  const activeConn = connections.find((c) => c.id === activeConnectionId) || connections[0];
                  if (activeConn) {
                    handleCreateForConnection(activeConn);
                  } else {
                    alertWarning('Please select or add a connection in Database Explorer first.', 'No Active Connection');
                  }
                }}
                className="rounded p-1 text-zinc-400 hover:bg-[#22242c] hover:text-white transition-colors cursor-pointer"
              >
                <Plus className="h-3.5 w-3.5" />
              </button>
            </Popover>
            <Popover
              content="Close Consoles"
              shortcut={isMac ? '⌘R' : 'Ctrl+R'}
              side="bottom"
              align="end"
            >
              <button
                onClick={toggleRightPanel}
                className="rounded p-1 text-zinc-400 hover:bg-[#22242c] hover:text-white transition-colors cursor-pointer"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </Popover>
          </div>
        </div>
      )}

      {/* Speed Search */}
      <div className="p-2 border-b border-[#272932] flex items-center gap-1.5">
        <div className="relative flex-1">
          <input
            type="text"
            placeholder="Filter consoles..."
            value={filterText}
            onChange={(e) => setFilterText(e.target.value)}
            className="w-full rounded bg-[#121317] pl-6 pr-2 py-1 text-[11px] text-zinc-200 border border-[#272932] focus:border-blue-500 focus:outline-none"
          />
          <Search className="h-3 w-3 text-zinc-500 absolute left-2 top-2 pointer-events-none" />
        </div>
        <Popover content="Toggle Expand / Collapse All" side="bottom" align="end">
          <button
            type="button"
            onClick={toggleAllConnections}
            className="p-1 rounded bg-[#121317] hover:bg-[#22242c] text-zinc-400 hover:text-white border border-[#272932] transition-colors cursor-pointer shrink-0"
            title="Toggle Expand / Collapse All"
          >
            <ChevronsUpDown className="h-3.5 w-3.5" />
          </button>
        </Popover>
      </div>

      {/* Connections with their attached Consoles */}
      <div
        onScroll={handleItemMouseLeave}
        className="flex-1 overflow-auto p-2 space-y-2"
      >
        {orderedConnections.length === 0 ? (
          <div className="py-8 text-center text-zinc-500">
            <p className="text-[11px]">No connections configured</p>
          </div>
        ) : (
          orderedConnections.map((conn) => {
            const connConsoles = consoles.filter((c) => c.connectionId === conn.id);
            const sortedConnConsoles = [...connConsoles].sort((a, b) =>
              (a.title || '').localeCompare(b.title || '')
            );

            const matchingConsoles = filterLower
              ? sortedConnConsoles.filter(
                  (c) =>
                    c.title.toLowerCase().includes(filterLower) ||
                    (c.database && c.database.toLowerCase().includes(filterLower))
                )
              : sortedConnConsoles;

            const connMatches = filterLower && conn.name.toLowerCase().includes(filterLower);
            if (filterLower && !connMatches && matchingConsoles.length === 0) {
              return null;
            }

            const isExpanded = isConnExpanded(conn.id) || !!filterLower;
            const displayedConsoles = filterLower && !connMatches ? matchingConsoles : sortedConnConsoles;

            return (
              <div key={conn.id} className="rounded bg-[#14151a]/40 border border-[#272932]/70 overflow-hidden">
                {/* Connection Header Row */}
                <div
                  onClick={() => {
                    handleItemMouseLeave();
                    toggleConnection(conn.id);
                  }}
                  onContextMenu={(e) => {
                    handleItemMouseLeave();
                    handleConnectionContextMenu(e, conn);
                  }}
                  onMouseEnter={(e) => {
                    const connEnv = resolveConnectionEnv(conn);
                    handleItemMouseEnter(e, {
                      kind: 'connection',
                      title: conn.name,
                      badge: (conn.driver || 'DB').toUpperCase(),
                      subtitle: `${connConsoles.length} console(s) • Right-click to add console`,
                      colorTag:
                        connEnv === 'dev'
                          ? '#10b981'
                          : connEnv === 'prod'
                          ? '#ef4444'
                          : undefined,
                    });
                  }}
                  onMouseLeave={handleItemMouseLeave}
                  className="group flex items-center justify-between px-2 py-1.5 bg-[#191a20] hover:bg-[#22242c] cursor-pointer text-zinc-300 transition-colors"
                  title={`${conn.name} (${conn.driver.toUpperCase()})`}
                >
                  <div className="flex items-center gap-1.5 min-w-0 flex-1">
                    {isExpanded ? (
                      <ChevronDown className="h-3 w-3 text-zinc-500 shrink-0" />
                    ) : (
                      <ChevronRight className="h-3 w-3 text-zinc-500 shrink-0" />
                    )}
                    {resolveConnectionEnv(conn) !== 'local' && (
                      <span
                        className="h-2 w-2 rounded-full shrink-0"
                        style={{
                          backgroundColor:
                            resolveConnectionEnv(conn) === 'dev' ? '#10b981' : '#ef4444',
                        }}
                      />
                    )}
                    <span className="font-semibold text-[11px] truncate">{conn.name}</span>
                    <span className="text-[9px] text-zinc-500 font-mono uppercase bg-[#121317] px-1 rounded shrink-0">
                      {conn.driver}
                    </span>
                  </div>

                  <div
                    onMouseEnter={(e) => {
                      e.stopPropagation();
                      handleItemMouseLeave();
                    }}
                    className="flex items-center gap-1"
                  >
                    <span className="text-[10px] text-zinc-500 font-mono px-1">
                      {connConsoles.length}
                    </span>
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        handleCreateForConnection(conn);
                      }}
                      className="p-1 rounded text-zinc-400 hover:text-white hover:bg-[#2d303b] opacity-0 group-hover:opacity-100 transition-opacity"
                      title="New Console for this connection"
                    >
                      <Plus className="h-3 w-3 text-emerald-400" />
                    </button>
                  </div>
                </div>

                {/* Consoles under this Connection */}
                {isExpanded && (
                  <div className="p-1 space-y-1 bg-[#121317]/50">
                    {displayedConsoles.length === 0 ? (
                      <div className="px-3 py-2 text-[10px] text-zinc-500 italic flex items-center justify-between">
                        <span>No consoles yet</span>
                        <button
                          type="button"
                          onClick={() => handleCreateForConnection(conn)}
                          className="text-blue-400 hover:underline cursor-pointer not-italic text-[10px]"
                        >
                          + New Console
                        </button>
                      </div>
                    ) : (
                      displayedConsoles.map((record) => {
                        const isTabActive = activeTabId === record.id;
                        const isTabOpen = tabs.some((t) => t.id === record.id);

                        return (
                          <div
                            key={record.id}
                            onClick={() => {
                              handleItemMouseLeave();
                              handleOpenConsole(record);
                            }}
                            onContextMenu={(e) => {
                              handleItemMouseLeave();
                              handleConsoleContextMenu(e, record);
                            }}
                            onMouseEnter={(e) =>
                              handleItemMouseEnter(e, {
                                kind: 'console',
                                title: record.title,
                                badge: isTabOpen ? 'OPEN' : 'CONSOLE',
                                subtitle: (() => {
                                  const cCaps = getDriverCapabilities(conn.driver);
                                  if (cCaps.category === 'search' || cCaps.category === 'vector') return conn.name;
                                  if (cCaps.hasSeparateSchemas) {
                                    return `${conn.name} / ${record.database || getDefaultDatabase(conn.driver)}${record.schema ? '.' + record.schema : ''}`;
                                  }
                                  return `${conn.name} / ${record.database || getDefaultDatabase(conn.driver) || 'main'}`;
                                })(),
                              })
                            }
                            onMouseLeave={handleItemMouseLeave}
                            title={(() => {
                              const cCaps = getDriverCapabilities(conn.driver);
                              if (cCaps.category === 'search' || cCaps.category === 'vector') return record.title;
                              if (cCaps.hasSeparateSchemas) {
                                return `${record.title} (${record.database || getDefaultDatabase(conn.driver)}${record.schema ? '.' + record.schema : ''})`;
                              }
                              return `${record.title} (${record.database || getDefaultDatabase(conn.driver) || 'main'})`;
                            })()}
                            className={`group flex flex-col p-2 rounded cursor-pointer border transition-colors ${
                              isTabActive
                                ? 'bg-[#22242c] border-zinc-500/60 text-white'
                                : 'bg-[#191a20]/80 border-transparent hover:bg-[#22242c]/50 text-zinc-300'
                            }`}
                          >
                            <div className="flex items-center justify-between">
                              <div className="flex items-center gap-1.5 min-w-0 flex-1">
                                <FileCode
                                  className={`h-3.5 w-3.5 shrink-0 ${
                                    isTabActive ? 'text-zinc-200' : 'text-zinc-400'
                                  }`}
                                />
                                <span className="font-medium truncate text-xs">{record.title}</span>
                                {isTabOpen && (
                                  <span
                                    className="h-1.5 w-1.5 rounded-full bg-emerald-400 shrink-0"
                                    title="Tab is currently open"
                                  />
                                )}
                              </div>

                              {/* Hover actions */}
                              <div
                                onMouseEnter={(e) => {
                                  e.stopPropagation();
                                  handleItemMouseLeave();
                                }}
                                className="flex items-center gap-0.5 opacity-0 group-hover:opacity-100 transition-opacity"
                              >
                                <button
                                  type="button"
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    onRename(record.id, record.title);
                                  }}
                                  className="p-1 rounded text-zinc-400 hover:text-white hover:bg-[#2d303b]"
                                  title="Rename Console"
                                >
                                  <Pencil className="h-3 w-3" />
                                </button>
                                <button
                                  type="button"
                                  onClick={(e) => handleDelete(record.id, record.title, e)}
                                  className="p-1 rounded text-zinc-400 hover:text-rose-400 hover:bg-[#2d303b]"
                                  title="Delete Console"
                                >
                                  <Trash2 className="h-3 w-3" />
                                </button>
                              </div>
                            </div>

                            {/* Database info tag */}
                            {(() => {
                              const cCaps = getDriverCapabilities(conn.driver);
                              if (cCaps.category === 'search' || cCaps.category === 'vector') return null;
                              const dbLabel = cCaps.hasSeparateSchemas
                                ? `${record.database || getDefaultDatabase(conn.driver)}${record.schema ? '.' + record.schema : ''}`
                                : record.database || getDefaultDatabase(conn.driver) || 'main';
                              return (
                                <div className="flex items-center gap-1.5 mt-1 text-[10px] text-zinc-500">
                                  <Database className="h-2.5 w-2.5 text-blue-400 shrink-0" />
                                  <span className="font-mono text-zinc-400 truncate" title={dbLabel}>
                                    {dbLabel}
                                  </span>
                                </div>
                              );
                            })()}
                          </div>
                        );
                      })
                    )}
                  </div>
                )}
              </div>
            );
          })
        )}
      </div>

      {/* Floating Hover Tooltip Card for Full Name */}
      {hoveredItem && !contextMenu.isOpen && (
        <div
          className="fixed z-50 pointer-events-none rounded-lg border border-[#3b3e4f] bg-[#16171f]/95 backdrop-blur-md shadow-2xl px-3 py-2 text-xs font-sans min-w-[180px] max-w-[300px] animate-in fade-in zoom-in-95 duration-100"
          style={{ top: hoveredItem.y, left: hoveredItem.x }}
        >
          <div className="flex items-start justify-between gap-2">
            <div className="flex items-start gap-1.5 min-w-0">
              {hoveredItem.kind === 'connection' ? (
                <span
                  className="h-2.5 w-2.5 rounded-full shrink-0 mt-1"
                  style={{ backgroundColor: hoveredItem.colorTag || '#3b82f6' }}
                />
              ) : (
                <FileCode className="h-3.5 w-3.5 text-blue-400 shrink-0 mt-0.5" />
              )}
              <span className="font-mono font-semibold text-zinc-100 break-all leading-snug text-[12px]">
                {hoveredItem.title}
              </span>
            </div>
            <span
              className={`px-1.5 py-0.5 rounded text-[9px] font-mono font-semibold shrink-0 border ${
                hoveredItem.badge === 'OPEN'
                  ? 'bg-emerald-950/40 border-emerald-800/40 text-emerald-300'
                  : 'bg-zinc-800/60 border-zinc-700 text-zinc-300'
              }`}
            >
              {hoveredItem.badge}
            </span>
          </div>
          {hoveredItem.subtitle && (
            <div className="mt-1 pt-1 border-t border-[#272932] text-[10px] font-mono text-zinc-400 break-all">
              {hoveredItem.subtitle}
            </div>
          )}
        </div>
      )}

      {/* Floating Context Menu */}
      {contextMenu.isOpen && (
        <div
          className="fixed z-50 min-w-[190px] rounded-lg border border-[#2e313d] bg-[#181920]/95 backdrop-blur-md p-1 shadow-2xl text-[12px] text-zinc-300 select-none animate-in fade-in zoom-in-95 duration-100"
          style={{ top: contextMenu.y, left: contextMenu.x }}
          onClick={(e) => e.stopPropagation()}
        >
          {/* Connection Context Menu */}
          {contextMenu.type === 'connection' && contextMenu.connection && (
            <>
              <div className="px-2.5 py-1 text-[10px] font-semibold uppercase tracking-wider text-zinc-500 border-b border-[#272932] mb-1 truncate flex items-center gap-1.5">
                <span
                  className="h-2 w-2 rounded-full shrink-0"
                  style={{ backgroundColor: contextMenu.connection.colorTag || '#3b82f6' }}
                />
                <span className="truncate">{contextMenu.connection.name}</span>
              </div>

              <button
                type="button"
                onClick={() => {
                  const conn = contextMenu.connection!;
                  closeContextMenu();
                  handleCreateForConnection(conn);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <Plus className="h-3.5 w-3.5 text-emerald-400 group-hover:text-white" />
                <span>New Query Console</span>
              </button>

              <button
                type="button"
                onClick={() => {
                  const connId = contextMenu.connection!.id;
                  closeContextMenu();
                  handleRefreshDatabases(connId);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <RefreshCw className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                <span>
                  {(() => {
                    const cCaps = getDriverCapabilities(contextMenu.connection.driver);
                    if (cCaps.category === 'search') return 'Refresh Indices';
                    if (cCaps.category === 'vector') return 'Refresh Collections';
                    return 'Refresh Databases';
                  })()}
                </span>
              </button>
            </>
          )}

          {/* Console Context Menu */}
          {contextMenu.type === 'console' && contextMenu.console && (
            <>
              <div className="px-2.5 py-1 text-[10px] font-semibold uppercase tracking-wider text-zinc-500 border-b border-[#272932] mb-1 truncate flex items-center gap-1.5">
                <FileCode className="h-3 w-3 text-blue-400" />
                <span className="truncate">{contextMenu.console.title}</span>
              </div>

              <button
                type="button"
                onClick={() => {
                  const c = contextMenu.console!;
                  closeContextMenu();
                  handleOpenConsole(c);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <FileCode className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                <span>Open in Editor</span>
              </button>

              <button
                type="button"
                onClick={() => {
                  const c = contextMenu.console!;
                  closeContextMenu();
                  onRename(c.id, c.title);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <Pencil className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                <span>Rename Console...</span>
              </button>

              <button
                type="button"
                onClick={() => {
                  const c = contextMenu.console!;
                  closeContextMenu();
                  duplicateTab(c.id);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <Copy className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                <span>Duplicate Console</span>
              </button>

              <button
                type="button"
                onClick={() => {
                  const content = contextMenu.console!.content || '';
                  closeContextMenu();
                  navigator.clipboard.writeText(content).catch(() => {});
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-blue-600 hover:text-white text-zinc-300 transition-colors text-left cursor-pointer group"
              >
                <Copy className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                <span>Copy Query</span>
              </button>

              {tabs.some((t) => t.id === contextMenu.console!.id) && (
                <button
                  type="button"
                  onClick={() => {
                    const id = contextMenu.console!.id;
                    closeContextMenu();
                    closeTab(id);
                  }}
                  className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-zinc-700 hover:text-white text-zinc-400 transition-colors text-left cursor-pointer group"
                >
                  <X className="h-3.5 w-3.5 text-zinc-400 group-hover:text-white" />
                  <span>Close Tab</span>
                </button>
              )}

              <div className="my-1 border-t border-[#272932]" />
              <button
                type="button"
                onClick={() => {
                  const c = contextMenu.console!;
                  closeContextMenu();
                  handleDelete(c.id, c.title);
                }}
                className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md hover:bg-rose-600 hover:text-white text-rose-400 transition-colors text-left cursor-pointer group"
              >
                <Trash2 className="h-3.5 w-3.5 text-rose-400 group-hover:text-white" />
                <span>Delete Console</span>
              </button>
            </>
          )}
        </div>
      )}
    </div>
  );
};
