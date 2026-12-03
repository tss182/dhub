import React, { useEffect, useState, useMemo } from 'react';
import { getDefaultDatabase, getDefaultSchema } from '../../utils/driverCapabilities';
import {
  Users,
  User,
  UserPlus,
  Shield,
  Key,
  Trash2,
  RefreshCw,
  Search,
  Lock,
  Unlock,
  Check,
  Eye,
  EyeOff,
  Sparkles,
  AlertCircle,
  FileCode,
  X,
} from 'lucide-react';
import { ConnectionConfig, WorkbenchTab, resolveConnectionEnv } from '../../types/domain';
import { MongoUserManagerPanel } from './MongoUserManagerPanel';
import { QueryService } from '../../../bindings/dhub/internal/services';
import { useConnectionStore } from '../../stores/useConnectionStore';
import { quoteMySqlAccount, quoteMySqlString, quoteSqlIdentifier } from '../../utils/sqlIdentifier';
import { quoteRedisArg } from '../../utils/redisQuote';
import { alertSuccess, alertError, alertWarning, confirmDialog } from '../../stores/useAlertStore';

interface UserManagerProps {
  tab: WorkbenchTab;
  connection: ConnectionConfig | null;
}

interface DatabaseUser {
  username: string;
  host?: string;
  isLocked?: boolean;
  plugin?: string;
  storage?: string;
  defaultRolesAll?: boolean;
  isSuperuser?: boolean;
  isSystem?: boolean;
  canLogin?: boolean;
  canCreateDb?: boolean;
  canCreateRole?: boolean;
  connLimit?: number;
}

const MYSQL_OBJECT_PRIVILEGES = [
  'SELECT',
  'INSERT',
  'UPDATE',
  'DELETE',
  'CREATE',
  'DROP',
  'ALTER',
  'INDEX',
  'REFERENCES',
  'CREATE VIEW',
  'SHOW VIEW',
  'CREATE ROUTINE',
  'ALTER ROUTINE',
  'EXECUTE',
  'EVENT',
  'TRIGGER',
];

const MYSQL_ADMIN_PRIVILEGES = [
  'ALL PRIVILEGES',
  'RELOAD',
  'SHUTDOWN',
  'PROCESS',
  'FILE',
  'SHOW DATABASES',
  'SUPER',
  'CREATE TEMPORARY TABLES',
  'LOCK TABLES',
  'REPLICATION SLAVE',
  'REPLICATION CLIENT',
  'CREATE USER',
];

const POSTGRES_OBJECT_PRIVILEGES = [
  'SELECT',
  'INSERT',
  'UPDATE',
  'DELETE',
  'TRUNCATE',
  'REFERENCES',
  'TRIGGER',
];

const CLICKHOUSE_PRIVILEGES = [
  'SELECT',
  'INSERT',
  'ALTER',
  'CREATE',
  'DROP',
  'TRUNCATE',
  'OPTIMIZE',
  'SHOW',
  'KILL QUERY',
  'ACCESS MANAGEMENT',
  'SYSTEM',
  'dictGet',
  'ALL',
];

const ORACLE_PRIVILEGES = [
  'CREATE SESSION',
  'CREATE TABLE',
  'CREATE VIEW',
  'CREATE SEQUENCE',
  'CREATE PROCEDURE',
  'CREATE TRIGGER',
  'CONNECT',
  'RESOURCE',
  'DBA',
];

const ORACLE_SYSTEM_USERS = new Set([
  'SYS',
  'SYSTEM',
  'OUTLN',
  'AUDSYS',
  'DBSNMP',
  'XDB',
  'WMSYS',
  'CTXSYS',
  'MDSYS',
  'ANONYMOUS',
  'SYSRAC',
  'SYSBACKUP',
  'SYSDG',
  'SYSKM',
  'SYS$UMF',
  'GSMADMIN_INTERNAL',
  'ORDDATA',
  'ORDSYS',
  'SI_INFORMTN_SCHEMA',
  'OLAPSYS',
  'LBACSYS',
  'DVSYS',
  'DVF',
  'APPQOSSYS',
  'OJVMSYS',
  'GGSYS',
  'REMOTE_SCHEDULER_AGENT',
  'XS$NULL',
  'DBSFWUSER',
]);

function isOracleSystemUser(u: Pick<DatabaseUser, 'username' | 'isSystem'>): boolean {
  return Boolean(u.isSystem || ORACLE_SYSTEM_USERS.has(u.username.toUpperCase()));
}

export function parseRedisAclListRows(rows: any[][]): DatabaseUser[] {
  return (rows || [])
    .filter(Boolean)
    .map((r: any) => {
      const raw = Array.isArray(r) ? (r.length >= 2 ? r[1] : r[0]) : r;
      const line = String(raw ?? '').trim();
      const match = line.match(/^user\s+(\S+)(?:\s+(.*))?$/);
      const uname = match ? match[1] : (line.split(/\s+/)[1] || line);
      const rest = match ? (match[2] || '') : line;
      const restTokens = rest.split(/\s+/).filter(Boolean);
      const isOff = restTokens.includes('off');
      const isAll = restTokens.includes('+@all') || restTokens.includes('allcommands');
      return {
        username: uname,
        isLocked: isOff,
        canLogin: !isOff,
        isSuperuser: isAll,
        plugin: restTokens.slice(0, 4).join(' '),
      };
    })
    .filter((u) => u.username.length > 0);
}

async function buildPostgresScramVerifier(password: string): Promise<string> {
  const enc = new TextEncoder();
  const salt = new Uint8Array(16);
  crypto.getRandomValues(salt);
  const iterations = 4096;

  const baseKey = await crypto.subtle.importKey(
    'raw',
    enc.encode(password),
    { name: 'PBKDF2' },
    false,
    ['deriveBits']
  );
  const saltedBits = await crypto.subtle.deriveBits(
    { name: 'PBKDF2', salt, iterations, hash: 'SHA-256' },
    baseKey,
    256
  );

  const hmacKey = await crypto.subtle.importKey(
    'raw',
    saltedBits,
    { name: 'HMAC', hash: 'SHA-256' },
    false,
    ['sign']
  );
  const clientKey = await crypto.subtle.sign('HMAC', hmacKey, enc.encode('Client Key'));
  const storedKey = await crypto.subtle.digest('SHA-256', clientKey);
  const serverKey = await crypto.subtle.sign('HMAC', hmacKey, enc.encode('Server Key'));

  const toBase64 = (buf: ArrayBuffer | Uint8Array): string => {
    const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
    let bin = '';
    for (let i = 0; i < bytes.length; i++) {
      bin += String.fromCharCode(bytes[i]);
    }
    return btoa(bin);
  };

  return `SCRAM-SHA-256$${iterations}:${toBase64(salt)}$${toBase64(storedKey)}:${toBase64(serverKey)}`;
}

async function buildPostgresPasswordValue(
  connectionId: string,
  database: string,
  schema: string,
  password: string
): Promise<string> {
  try {
    const res = await QueryService.ExecuteQuery({
      executionId: `pg-pw-enc-${Date.now()}`,
      skipHistory: true,
      connectionId,
      database,
      schema,
      sql: 'SHOW password_encryption;',
      limit: 1,
      offset: 0,
    } as any);
    const encMethod = String(res?.rows?.[0]?.[0] ?? '').trim().toLowerCase();
    if (encMethod === 'md5') {
      return password;
    }
  } catch {
    // Default to SCRAM-SHA-256 client-side verifier if SHOW password_encryption fails
  }

  try {
    if (typeof crypto !== 'undefined' && Boolean(crypto.subtle)) {
      return await buildPostgresScramVerifier(password);
    }
  } catch {
    // Fallback if Web Crypto is unavailable
  }
  return password;
}

async function buildClickHouseSha256AuthClause(password: string): Promise<string> {
  const saltBytes = new Uint8Array(32);
  crypto.getRandomValues(saltBytes);
  const saltHex = Array.from(saltBytes, (b) => b.toString(16).padStart(2, '0')).join('');

  const data = new TextEncoder().encode(`${password}${saltHex}`);
  const hashBuffer = await crypto.subtle.digest('SHA-256', data);
  const hashBytes = new Uint8Array(hashBuffer);
  const hashHex = Array.from(hashBytes, (b) => b.toString(16).padStart(2, '0')).join('');

  return ` IDENTIFIED WITH sha256_hash BY '${hashHex}' SALT '${saltHex}'`;
}

function generateSecurePassword(length = 16): string {
  const chars = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%^&*()_+-=';
  let pass = '';
  for (let i = 0; i < length; i++) {
    pass += chars.charAt(Math.floor(Math.random() * chars.length));
  }
  return pass;
}

const isMySQLLike = (driver?: string) => driver === 'mysql' || driver === 'mariadb';

export const UserManager: React.FC<UserManagerProps> = ({ tab, connection }) => {
  const { treeDatabases } = useConnectionStore();
  const availableDatabases = useMemo(() => {
    if (!connection) return [];
    return treeDatabases[connection.id] || (connection.databaseName ? [connection.databaseName] : []);
  }, [connection, treeDatabases]);

  const [users, setUsers] = useState<DatabaseUser[]>([]);
  const [isLoading, setIsLoading] = useState(false);
  const [searchQuery, setSearchQuery] = useState('');
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  // Create User Modal State
  const [createModal, setCreateModal] = useState<{
    isOpen: boolean;
    username: string;
    host: string;
    password: string;
    showPassword: boolean;
    preset: 'readonly' | 'readwrite' | 'admin' | 'custom';
    selectedPrivileges: string[];
    dbScope: string;
    // Postgres specific
    pgSuperuser: boolean;
    pgCreateDb: boolean;
    pgCreateRole: boolean;
    pgCanLogin: boolean;
    // MySQL / MariaDB specific
    mysqlAuthPlugin: string;
    mysqlRequireSsl: boolean;
    mysqlPasswordExpire: boolean;
    mysqlAccountLock: boolean;
    // Oracle specific
    oracleTablespace: string;
    oracleQuota: string;
    isExecuting: boolean;
  }>({
    isOpen: false,
    username: '',
    host: '%',
    password: '',
    showPassword: false,
    preset: 'readwrite',
    selectedPrivileges: ['SELECT', 'INSERT', 'UPDATE', 'DELETE'],
    dbScope: '*.*',
    pgSuperuser: false,
    pgCreateDb: false,
    pgCreateRole: false,
    pgCanLogin: true,
    mysqlAuthPlugin: '',
    mysqlRequireSsl: false,
    mysqlPasswordExpire: false,
    mysqlAccountLock: false,
    oracleTablespace: 'USERS',
    oracleQuota: 'UNLIMITED',
    isExecuting: false,
  });

  // Edit Permissions Modal State
  const [permissionModal, setPermissionModal] = useState<{
    isOpen: boolean;
    user: DatabaseUser | null;
    rawGrants: string[];
    isLoadingGrants: boolean;
    dbScope: string;
    chTableScope: string;
    selectedPrivileges: string[];
    withGrantOption: boolean;
    // Postgres specific
    pgSuperuser: boolean;
    pgCreateDb: boolean;
    pgCreateRole: boolean;
    pgCanLogin: boolean;
    isExecuting: boolean;
  }>({
    isOpen: false,
    user: null,
    rawGrants: [],
    isLoadingGrants: false,
    dbScope: '*.*',
    chTableScope: '',
    selectedPrivileges: [],
    withGrantOption: false,
    pgSuperuser: false,
    pgCreateDb: false,
    pgCreateRole: false,
    pgCanLogin: true,
    isExecuting: false,
  });

  // Change Password Modal State
  const [passwordModal, setPasswordModal] = useState<{
    isOpen: boolean;
    user: DatabaseUser | null;
    password: string;
    showPassword: boolean;
    isExecuting: boolean;
  }>({
    isOpen: false,
    user: null,
    password: '',
    showPassword: false,
    isExecuting: false,
  });

  const loadUsers = async () => {
    if (!connection) return;
    if (connection.driver === 'sqlite' || connection.driver === 'mongodb') {
      setUsers([]);
      setIsLoading(false);
      return;
    }

    setIsLoading(true);
    setErrorMessage(null);

    const execId = `list-users-${Date.now()}`;
    const targetDb = connection.databaseName || getDefaultDatabase(connection.driver);
    const targetSchema = getDefaultSchema(connection.driver, targetDb || 'main');

    try {
      if (isMySQLLike(connection.driver)) {
        let res: any = null;
        if (connection.driver === 'mariadb') {
          try {
            res = await QueryService.ExecuteQuery({
              executionId: execId,
              skipHistory: true,
              connectionId: connection.id,
              database: targetDb,
              schema: targetSchema,
              sql: `SELECT User, Host, IF(JSON_VALUE(Priv, '$.account_locked') IN ('1', 'true'), 'Y', 'N') AS account_locked, COALESCE(JSON_VALUE(Priv, '$.plugin'), '') AS plugin FROM mysql.global_priv ORDER BY User, Host;`,
              limit: 500,
              offset: 0,
            } as any);
          } catch {
            try {
              res = await QueryService.ExecuteQuery({
                executionId: `${execId}-user`,
                skipHistory: true,
                connectionId: connection.id,
                database: targetDb,
                schema: targetSchema,
                sql: `SELECT User, Host, 'N' AS account_locked, plugin FROM mysql.user ORDER BY User, Host;`,
                limit: 500,
                offset: 0,
              } as any);
            } catch {
              res = await QueryService.ExecuteQuery({
                executionId: `${execId}-fallback`,
                skipHistory: true,
                connectionId: connection.id,
                database: targetDb,
                schema: targetSchema,
                sql: `SELECT User, Host FROM mysql.user ORDER BY User, Host;`,
                limit: 500,
                offset: 0,
              } as any);
            }
          }
        } else {
          try {
            res = await QueryService.ExecuteQuery({
              executionId: execId,
              skipHistory: true,
              connectionId: connection.id,
              database: targetDb,
              schema: targetSchema,
              sql: `SELECT user, host, account_locked, plugin FROM mysql.user ORDER BY user, host;`,
              limit: 500,
              offset: 0,
            } as any);
          } catch {
            // Fallback if older MySQL without account_locked or plugin
            try {
              res = await QueryService.ExecuteQuery({
                executionId: `${execId}-fallback`,
                skipHistory: true,
                connectionId: connection.id,
                database: targetDb,
                schema: targetSchema,
                sql: `SELECT user, host FROM mysql.user ORDER BY user, host;`,
                limit: 500,
                offset: 0,
              } as any);
            } catch {
              res = await QueryService.ExecuteQuery({
                executionId: `${execId}-self`,
                skipHistory: true,
                connectionId: connection.id,
                database: targetDb,
                schema: targetSchema,
                sql: `SELECT SUBSTRING_INDEX(CURRENT_USER(), '@', 1), SUBSTRING_INDEX(CURRENT_USER(), '@', -1);`,
                limit: 1,
                offset: 0,
              } as any);
              setErrorMessage('Limited view: SELECT privilege on mysql.* is required to list all users.');
            }
          }
        }

        if (res && res.rows) {
          const parsed: DatabaseUser[] = (res.rows as any[]).filter(Boolean).map((r: any) => ({
            username: String(r[0] ?? ''),
            host: String(r[1] ?? '%'),
            isLocked: r[2] === 'Y',
            plugin: r[3] ? String(r[3]) : undefined,
          }));
          setUsers(parsed);
        }
      } else if (connection.driver === 'postgres') {
        const res = await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: `SELECT rolname, rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin, rolconnlimit FROM pg_roles ORDER BY rolname;`,
          limit: 500,
          offset: 0,
        } as any);

        if (res && res.rows) {
          const parsed: DatabaseUser[] = (res.rows as any[]).filter(Boolean).map((r: any) => ({
            username: String(r[0] ?? ''),
            isSuperuser: !!r[1],
            canCreateRole: !!r[3],
            canCreateDb: !!r[4],
            canLogin: !!r[5],
            connLimit: typeof r[6] === 'number' ? r[6] : undefined,
          }));
          setUsers(parsed);
        }
      } else if (connection.driver === 'mssql') {
        const res = await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: `SELECT name, type_desc, is_disabled FROM sys.server_principals WHERE type IN ('S','U','G') AND name NOT LIKE '##%' ORDER BY name;`,
          limit: 500,
          offset: 0,
        } as any);

        if (res && res.rows) {
          const parsed: DatabaseUser[] = (res.rows as any[]).filter(Boolean).map((r: any) => ({
            username: String(r[0] ?? ''),
            plugin: r[1] ? String(r[1]) : 'SQL_LOGIN',
            isLocked: Boolean(r[2]),
            canLogin: !Boolean(r[2]),
          }));
          setUsers(parsed);
        }
      } else if (connection.driver === 'clickhouse') {
        const res = await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: `SELECT name, toString(auth_type), storage, default_roles_all FROM system.users ORDER BY name;`,
          limit: 500,
          offset: 0,
        } as any);

        if (res && res.rows) {
          const parsed: DatabaseUser[] = (res.rows as any[]).filter(Boolean).map((r: any) => ({
            username: String(r[0] ?? ''),
            plugin: r[1] ? String(r[1]) : undefined,
            storage: r[2] ? String(r[2]) : undefined,
            defaultRolesAll: Boolean(r[3]),
            canLogin: true,
          }));
          setUsers(parsed);
        }
      } else if (connection.driver === 'oracle') {
        let res: any = null;
        let hasMaintainedCol = true;
        try {
          res = await QueryService.ExecuteQuery({
            executionId: execId,
            skipHistory: true,
            connectionId: connection.id,
            database: targetDb,
            schema: targetSchema,
            sql: `SELECT USERNAME, ACCOUNT_STATUS, ORACLE_MAINTAINED FROM DBA_USERS ORDER BY USERNAME`,
            limit: 500,
            offset: 0,
          } as any);
        } catch {
          hasMaintainedCol = false;
          try {
            res = await QueryService.ExecuteQuery({
              executionId: `${execId}-dba`,
              skipHistory: true,
              connectionId: connection.id,
              database: targetDb,
              schema: targetSchema,
              sql: `SELECT USERNAME, ACCOUNT_STATUS FROM DBA_USERS ORDER BY USERNAME`,
              limit: 500,
              offset: 0,
            } as any);
          } catch {
            res = await QueryService.ExecuteQuery({
              executionId: `${execId}-all`,
              skipHistory: true,
              connectionId: connection.id,
              database: targetDb,
              schema: targetSchema,
              sql: `SELECT USERNAME, 'OPEN' FROM ALL_USERS ORDER BY USERNAME`,
              limit: 500,
              offset: 0,
            } as any);
          }
        }

        if (res && res.rows) {
          const parsed: DatabaseUser[] = (res.rows as any[]).filter(Boolean).map((r: any) => {
            const uname = String(r[0] ?? '');
            const status = String(r[1] ?? 'OPEN');
            const oracleMaintained = hasMaintainedCol ? String(r[2] ?? '').toUpperCase() === 'Y' : false;
            const locked = status.toUpperCase().includes('LOCKED');
            return {
              username: uname,
              plugin: status,
              isLocked: locked,
              canLogin: !locked,
              isSystem: isOracleSystemUser({ username: uname, isSystem: oracleMaintained }),
            };
          });
          setUsers(parsed);
        }
      } else if (connection.driver === 'redis') {
        const res = await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: `ACL LIST`,
          limit: 500,
          offset: 0,
        } as any);

        if (res && res.rows) {
          setUsers(parseRedisAclListRows(res.rows as any[][]));
        }
      }
    } catch (err: any) {
      console.error('Failed to list database users:', err);
      setErrorMessage(err?.message || String(err));
    } finally {
      setIsLoading(false);
    }
  };

  useEffect(() => {
    loadUsers();
  }, [connection?.id]);

  // Open Create User Modal
  const handleOpenCreateModal = () => {
    const generated = generateSecurePassword(14);
    setCreateModal({
      isOpen: true,
      username: '',
      host: '%',
      password: generated,
      showPassword: false,
      preset: 'readwrite',
      selectedPrivileges: ['SELECT', 'INSERT', 'UPDATE', 'DELETE'],
      dbScope: '*.*',
      pgSuperuser: false,
      pgCreateDb: false,
      pgCreateRole: false,
      pgCanLogin: true,
      mysqlAuthPlugin: '',
      mysqlRequireSsl: false,
      mysqlPasswordExpire: false,
      mysqlAccountLock: false,
      oracleTablespace: 'USERS',
      oracleQuota: 'UNLIMITED',
      isExecuting: false,
    });
  };

  // Preset Selection for Create Modal
  const handleSelectCreatePreset = (preset: 'readonly' | 'readwrite' | 'admin' | 'custom') => {
    let privs: string[] = [];
    if (preset === 'readonly') privs = ['SELECT'];
    else if (preset === 'readwrite') privs = ['SELECT', 'INSERT', 'UPDATE', 'DELETE'];
    else if (preset === 'admin') privs = ['ALL PRIVILEGES'];
    setCreateModal((prev) => ({
      ...prev,
      preset,
      selectedPrivileges: privs,
      ...(connection?.driver === 'postgres'
        ? {
            pgSuperuser: preset === 'admin',
            pgCreateDb: preset === 'admin',
            pgCreateRole: preset === 'admin',
            pgCanLogin: true,
          }
        : {}),
      ...(connection?.driver === 'oracle'
        ? {
            oracleQuota: preset === 'readonly' ? 'NONE' : 'UNLIMITED',
          }
        : {}),
    }));
  };

  // Submit Create User
  const handleConfirmCreateUser = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!connection) return;

    const uname = createModal.username.trim();
    if (!uname) {
      alertWarning('Please enter a username.');
      return;
    }

    setCreateModal((prev) => ({ ...prev, isExecuting: true }));
    const execId = `create-user-${Date.now()}`;
    const targetDb = connection.databaseName || getDefaultDatabase(connection.driver);
    const targetSchema = getDefaultSchema(connection.driver, targetDb || 'main');

    try {
      if (isMySQLLike(connection.driver)) {
        const host = createModal.host.trim() || '%';
        const pass = createModal.password;
        const account = quoteMySqlAccount(uname, host);
        const plugin = createModal.mysqlAuthPlugin.trim();
        let authClause = '';
        if (plugin) {
          if (connection.driver === 'mariadb') {
            authClause =
              plugin === 'unix_socket' || !pass
                ? ` IDENTIFIED VIA ${plugin}`
                : ` IDENTIFIED VIA ${plugin} USING PASSWORD(${quoteMySqlString(pass)})`;
          } else {
            authClause = pass
              ? ` IDENTIFIED WITH ${plugin} BY ${quoteMySqlString(pass)}`
              : ` IDENTIFIED WITH ${plugin}`;
          }
        } else if (pass) {
          authClause = ` IDENTIFIED BY ${quoteMySqlString(pass)}`;
        }
        const extraOpts = [
          createModal.mysqlRequireSsl ? 'REQUIRE SSL' : '',
          createModal.mysqlPasswordExpire ? 'PASSWORD EXPIRE' : '',
          createModal.mysqlAccountLock ? 'ACCOUNT LOCK' : '',
        ]
          .filter(Boolean)
          .join(' ');
        const createSql = `CREATE USER ${account}${authClause}${extraOpts ? ` ${extraOpts}` : ''};`;

        let grantSql = '';
        if (createModal.selectedPrivileges.length > 0) {
          const privsStr = createModal.selectedPrivileges.includes('ALL PRIVILEGES')
            ? 'ALL PRIVILEGES'
            : createModal.selectedPrivileges.join(', ');
          const scope = createModal.dbScope === '*.*' ? '*.*' : `${quoteSqlIdentifier('mysql', createModal.dbScope)}.*`;
          grantSql = `GRANT ${privsStr} ON ${scope} TO ${account};`;
        }

        const fullSql = `${createSql} ${grantSql}`;

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: fullSql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`User '${uname}'@'${host}' created successfully.`, 'User Created');
      } else if (connection.driver === 'postgres') {
        const pgUser = quoteSqlIdentifier('postgres', uname);
        const pgSchema = quoteSqlIdentifier('postgres', targetSchema);
        let passClause = '';
        if (createModal.password) {
          const safePgPassword = await buildPostgresPasswordValue(
            connection.id,
            targetDb,
            targetSchema,
            createModal.password
          );
          passClause = ` PASSWORD '${safePgPassword.replace(/'/g, "''")}'`;
        }
        const loginClause = createModal.pgCanLogin ? ' LOGIN' : ' NOLOGIN';
        const superClause = createModal.pgSuperuser ? ' SUPERUSER' : ' NOSUPERUSER';
        const dbClause = createModal.pgCreateDb ? ' CREATEDB' : ' NOCREATEDB';
        const roleClause = createModal.pgCreateRole ? ' CREATEROLE' : ' NOCREATEROLE';

        const createSql = `CREATE ROLE ${pgUser} WITH${loginClause}${superClause}${dbClause}${roleClause}${passClause};`;
        let grantSql = '';
        if (createModal.selectedPrivileges.length > 0 && !createModal.pgSuperuser) {
          const privsStr = createModal.selectedPrivileges.includes('ALL PRIVILEGES')
            ? 'ALL PRIVILEGES'
            : createModal.selectedPrivileges.join(', ');
          grantSql = ` GRANT USAGE ON SCHEMA ${pgSchema} TO ${pgUser}; GRANT ${privsStr} ON ALL TABLES IN SCHEMA ${pgSchema} TO ${pgUser};`;
          if (createModal.selectedPrivileges.some((p) => ['INSERT', 'UPDATE', 'ALL PRIVILEGES'].includes(p))) {
            grantSql += ` GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ${pgSchema} TO ${pgUser};`;
          }
        }

        const fullSql = `${createSql}${grantSql}`;

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql: fullSql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`Role/User "${uname}" created successfully.`, 'User Created');
      } else if (connection.driver === 'oracle') {
        const orclUser = quoteSqlIdentifier('oracle', uname);
        const safePass = createModal.password.replace(/"/g, '""');
        const tsName = createModal.oracleTablespace.trim() || 'USERS';
        const tsIdent = quoteSqlIdentifier('oracle', tsName);
        const quotaVal = (createModal.oracleQuota || '').trim().toUpperCase();
        const validQuota = quotaVal === 'UNLIMITED' || /^\d+[KMGTP]?$/.test(quotaVal) ? quotaVal : '';
        const tablespaceClause = ` DEFAULT TABLESPACE ${tsIdent}`;
        const quotaClause = validQuota ? ` QUOTA ${validQuota} ON ${tsIdent}` : '';
        const createSql = `CREATE USER ${orclUser} IDENTIFIED BY "${safePass}"${tablespaceClause}${quotaClause}`;
        const grantSql =
          createModal.preset === 'admin'
            ? `GRANT CONNECT, RESOURCE, DBA TO ${orclUser}`
            : createModal.preset === 'readwrite'
            ? `GRANT CREATE SESSION, CREATE TABLE, CREATE VIEW, CREATE SEQUENCE, CREATE PROCEDURE TO ${orclUser}`
            : `GRANT CREATE SESSION TO ${orclUser}`;

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: '',
          sql: createSql,
          limit: 10,
          offset: 0,
        } as any);

        await QueryService.ExecuteQuery({
          executionId: `${execId}-grant`,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: '',
          sql: grantSql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`Oracle user "${uname}" created successfully.`, 'User Created');
      } else if (connection.driver === 'mssql') {
        const mssqlUser = quoteSqlIdentifier('mssql', uname);
        const safePass = createModal.password.replace(/'/g, "''");
        let fullSql = `CREATE LOGIN ${mssqlUser} WITH PASSWORD = '${safePass}'; CREATE USER ${mssqlUser} FOR LOGIN ${mssqlUser};`;
        if (createModal.preset === 'admin') {
          fullSql += ` ALTER SERVER ROLE [sysadmin] ADD MEMBER ${mssqlUser};`;
        } else if (createModal.preset === 'readonly') {
          fullSql += ` ALTER ROLE [db_datareader] ADD MEMBER ${mssqlUser};`;
        } else {
          fullSql += ` ALTER ROLE [db_datareader] ADD MEMBER ${mssqlUser}; ALTER ROLE [db_datawriter] ADD MEMBER ${mssqlUser};`;
        }
        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'dbo',
          sql: fullSql,
          limit: 10,
          offset: 0,
        } as any);
        alertSuccess(`SQL Server login/user [${uname}] created successfully.`, 'User Created');
      } else if (connection.driver === 'clickhouse') {
        const chUser = quoteSqlIdentifier('clickhouse', uname);
        const passClause = createModal.password ? await buildClickHouseSha256AuthClause(createModal.password) : '';
        let fullSql = `CREATE USER IF NOT EXISTS ${chUser}${passClause};`;
        if (createModal.preset === 'admin') {
          fullSql += ` GRANT ALL ON *.* TO ${chUser} WITH GRANT OPTION;`;
        } else if (createModal.preset === 'readonly') {
          fullSql += ` GRANT SELECT ON *.* TO ${chUser};`;
        } else {
          fullSql += ` GRANT SELECT, INSERT, ALTER ON *.* TO ${chUser};`;
        }
        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'default',
          sql: fullSql,
          limit: 10,
          offset: 0,
        } as any);
        alertSuccess(`ClickHouse user "${uname}" created successfully.`, 'User Created');
      } else if (connection.driver === 'redis') {
        if (!uname || /[\s\0]/.test(uname)) {
          alertError('Redis ACL username cannot be empty or contain whitespace or null bytes.', 'Invalid Username');
          setCreateModal((prev) => ({ ...prev, isExecuting: false }));
          return;
        }
        const safePass = createModal.password ? quoteRedisArg(`>${createModal.password}`) : 'nopass';
        const perm =
          createModal.preset === 'admin'
            ? '+@all'
            : createModal.preset === 'readonly'
            ? '+@read -@write'
            : '+@read +@write';
        const fullSql = `ACL SETUSER ${quoteRedisArg(uname)} on ${safePass} ~* &* ${perm}`;
        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: 'db0',
          schema: 'db0',
          sql: fullSql,
          limit: 10,
          offset: 0,
        } as any);
        alertSuccess(`Redis ACL user "${uname}" created successfully.`, 'User Created');
      }

      setCreateModal((prev) => ({ ...prev, isOpen: false, isExecuting: false }));
      await loadUsers();
    } catch (err: any) {
      setCreateModal((prev) => ({ ...prev, isExecuting: false }));
      alertError(err?.message || String(err), 'Failed to Create User');
    }
  };

  // Open Permission Modal
  const handleOpenPermissionModal = async (u: DatabaseUser) => {
    if (!connection) return;
    if (connection.driver === 'clickhouse' && u.storage?.toLowerCase().includes('xml')) {
      alertWarning(
        `User "${u.username}" is defined in users.xml (read-only storage) and cannot be modified via SQL.`,
        'Read-Only User'
      );
      return;
    }
    if (connection.driver === 'oracle' && isOracleSystemUser(u)) {
      alertWarning(
        `Oracle system account "${u.username}" is protected and cannot have its privileges modified here.`,
        'System User Protected'
      );
      return;
    }

    setPermissionModal({
      isOpen: true,
      user: u,
      rawGrants: [],
      isLoadingGrants: true,
      dbScope: '*.*',
      chTableScope: '',
      selectedPrivileges: [],
      withGrantOption: false,
      pgSuperuser: !!u.isSuperuser,
      pgCreateDb: !!u.canCreateDb,
      pgCreateRole: !!u.canCreateRole,
      pgCanLogin: u.canLogin !== false,
      isExecuting: false,
    });

    if (isMySQLLike(connection.driver)) {
      try {
        const host = u.host || '%';
        const targetDb = connection.databaseName || '';
        const res = await QueryService.ExecuteQuery({
          executionId: `grants-${Date.now()}`,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'main',
          sql: `SHOW GRANTS FOR ${quoteMySqlAccount(u.username, host)};`,
          limit: 100,
          offset: 0,
        } as any);

        const grants = ((res?.rows || []) as any[]).filter(Boolean).map((r: any) => String(r[0] ?? ''));
        const hasAll = grants.some((g) => g.toUpperCase().includes('ALL PRIVILEGES'));
        const detectedPrivs: string[] = [];

        if (hasAll) {
          detectedPrivs.push('ALL PRIVILEGES');
        } else {
          [...MYSQL_OBJECT_PRIVILEGES, ...MYSQL_ADMIN_PRIVILEGES].forEach((p) => {
            if (p !== 'ALL PRIVILEGES' && grants.some((g) => g.toUpperCase().includes(p))) {
              detectedPrivs.push(p);
            }
          });
        }

        const withGrant = grants.some((g) => g.toUpperCase().includes('WITH GRANT OPTION'));

        setPermissionModal((prev) => ({
          ...prev,
          rawGrants: grants,
          selectedPrivileges: detectedPrivs,
          withGrantOption: withGrant,
          isLoadingGrants: false,
        }));
      } catch (err: any) {
        console.warn('Could not load raw grants:', err);
        setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
      }
    } else if (connection.driver === 'postgres') {
      try {
        const targetDb = connection.databaseName || 'postgres';
        const res = await QueryService.ExecuteQuery({
          executionId: `grants-${Date.now()}`,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'public',
          sql: `SELECT DISTINCT privilege_type FROM information_schema.role_table_grants WHERE grantee = '${u.username.replace(/'/g, "''")}';`,
          limit: 100,
          offset: 0,
        } as any);

        const privs = ((res?.rows || []) as any[]).filter(Boolean).map((r: any) => String(r[0] ?? '').toUpperCase());
        const detectedPrivs = privs.filter((p) => POSTGRES_OBJECT_PRIVILEGES.includes(p));

        setPermissionModal((prev) => ({
          ...prev,
          rawGrants: privs.map((p) => `TABLE: ${p}`),
          selectedPrivileges: detectedPrivs,
          isLoadingGrants: false,
        }));
      } catch (err: any) {
        console.warn('Could not load PostgreSQL grants:', err);
        setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
      }
    } else if (connection.driver === 'clickhouse') {
      try {
        const targetDb = connection.databaseName || 'default';
        const res = await QueryService.ExecuteQuery({
          executionId: `grants-${Date.now()}`,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'default',
          sql: `SHOW GRANTS FOR ${quoteSqlIdentifier('clickhouse', u.username)};`,
          limit: 100,
          offset: 0,
        } as any);

        const grants = ((res?.rows || []) as any[]).filter(Boolean).map((r: any) => String(r[0] ?? ''));
        const upperGrants = grants.map((g) => g.toUpperCase());
        const hasAll = upperGrants.some((g) => /\bGRANT\s+ALL(\s+PRIVILEGES)?\s+ON\b/.test(g));
        const detectedPrivs: string[] = [];

        if (hasAll) {
          detectedPrivs.push('ALL');
        } else {
          CLICKHOUSE_PRIVILEGES.forEach((p) => {
            if (p !== 'ALL') {
              const escaped = p.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
              const re = new RegExp(`\\b${escaped}\\b`, 'i');
              if (grants.some((g) => re.test(g))) {
                detectedPrivs.push(p);
              }
            }
          });
        }

        const withGrant = upperGrants.some((g) => g.includes('WITH GRANT OPTION'));

        setPermissionModal((prev) => ({
          ...prev,
          rawGrants: grants,
          selectedPrivileges: detectedPrivs,
          withGrantOption: withGrant,
          isLoadingGrants: false,
        }));
      } catch (err: any) {
        console.warn('Could not load ClickHouse grants:', err);
        setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
      }
    } else if (connection.driver === 'oracle') {
      try {
        const safeOrclUser = u.username.replace(/'/g, "''");
        const [sysRes, roleRes] = await Promise.allSettled([
          QueryService.ExecuteQuery({
            executionId: `orcl-sys-${Date.now()}`,
            skipHistory: true,
            connectionId: connection.id,
            database: connection.databaseName || '',
            schema: '',
            sql: `SELECT PRIVILEGE FROM DBA_SYS_PRIVS WHERE GRANTEE = '${safeOrclUser}'`,
            limit: 200,
            offset: 0,
          } as any),
          QueryService.ExecuteQuery({
            executionId: `orcl-role-${Date.now()}`,
            skipHistory: true,
            connectionId: connection.id,
            database: connection.databaseName || '',
            schema: '',
            sql: `SELECT GRANTED_ROLE FROM DBA_ROLE_PRIVS WHERE GRANTEE = '${safeOrclUser}'`,
            limit: 200,
            offset: 0,
          } as any),
        ]);

        const sysPrivs =
          sysRes.status === 'fulfilled'
            ? ((sysRes.value?.rows || []) as any[]).filter(Boolean).map((r: any) => String(r[0] ?? '').toUpperCase())
            : [];
        const roles =
          roleRes.status === 'fulfilled'
            ? ((roleRes.value?.rows || []) as any[]).filter(Boolean).map((r: any) => String(r[0] ?? '').toUpperCase())
            : [];

        const allGrants = Array.from(new Set([...sysPrivs, ...roles].filter(Boolean)));
        const detectedPrivs = allGrants.filter((p) => ORACLE_PRIVILEGES.includes(p));

        setPermissionModal((prev) => ({
          ...prev,
          rawGrants: allGrants,
          selectedPrivileges: detectedPrivs,
          isLoadingGrants: false,
        }));
      } catch (err: any) {
        console.warn('Could not load Oracle privileges:', err);
        setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
      }
    } else if (connection.driver === 'redis') {
      try {
        const res = await QueryService.ExecuteQuery({
          executionId: `redis-acl-${Date.now()}`,
          skipHistory: true,
          connectionId: connection.id,
          database: 'db0',
          schema: 'db0',
          sql: `ACL GETUSER ${quoteRedisArg(u.username)}`,
          limit: 100,
          offset: 0,
        } as any);
        const rawLines = ((res?.rows || []) as any[])
          .filter(Boolean)
          .map((r: any) => (Array.isArray(r) ? (r.length >= 2 ? `${r[0]}: ${r[1]}` : String(r[0] ?? '')) : String(r)));
        const joined = rawLines.join(' ');
        const detectedPrivs: string[] = [];
        if (u.isSuperuser || /\+@all\b/i.test(joined)) {
          detectedPrivs.push('+@all');
        } else {
          if (/\+@read\b/i.test(joined) || !/-\@read\b/i.test(joined)) detectedPrivs.push('+@read');
          if (/\+@write\b/i.test(joined)) detectedPrivs.push('+@write');
        }
        setPermissionModal((prev) => ({
          ...prev,
          rawGrants: rawLines,
          selectedPrivileges: detectedPrivs,
          pgCanLogin: !u.isLocked,
          isLoadingGrants: false,
        }));
      } catch (err: any) {
        console.warn('Could not load Redis ACL details:', err);
        setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
      }
    } else {
      setPermissionModal((prev) => ({ ...prev, isLoadingGrants: false }));
    }
  };

  // Toggle privilege checkbox in permission modal
  const handleTogglePrivilege = (priv: string) => {
    setPermissionModal((prev) => {
      const current = prev.selectedPrivileges;
      if (priv === 'ALL PRIVILEGES' || priv === 'ALL') {
        return {
          ...prev,
          selectedPrivileges: current.includes(priv) ? [] : [priv],
        };
      }
      const withoutAll = current.filter((p) => p !== 'ALL PRIVILEGES' && p !== 'ALL');
      if (withoutAll.includes(priv)) {
        return {
          ...prev,
          selectedPrivileges: withoutAll.filter((p) => p !== priv),
        };
      }
      return {
        ...prev,
        selectedPrivileges: [...withoutAll, priv],
      };
    });
  };

  // Submit Save Permissions
  const handleConfirmSavePermissions = async (e: React.FormEvent) => {
    e.preventDefault();
    const { user, dbScope, selectedPrivileges, withGrantOption, isExecuting } = permissionModal;
    if (!connection || !user || isExecuting) return;

    setPermissionModal((prev) => ({ ...prev, isExecuting: true }));
    const execId = `update-perm-${Date.now()}`;
    const targetDb = connection.databaseName || getDefaultDatabase(connection.driver);
    const targetSchema = getDefaultSchema(connection.driver, targetDb || 'main');

    try {
      if (isMySQLLike(connection.driver)) {
        const host = user.host || '%';
        const scope = dbScope === '*.*' ? '*.*' : `${quoteSqlIdentifier('mysql', dbScope)}.*`;
        const account = quoteMySqlAccount(user.username, host);
        const grantOpt = withGrantOption ? ' WITH GRANT OPTION' : '';

        // Revoke existing on this scope and re-grant chosen privileges
        let sql = '';
        if (selectedPrivileges.length === 0) {
          sql = `REVOKE ALL PRIVILEGES, GRANT OPTION FROM ${account};`;
        } else {
          const privsStr = selectedPrivileges.includes('ALL PRIVILEGES')
            ? 'ALL PRIVILEGES'
            : selectedPrivileges.join(', ');
          sql = `GRANT ${privsStr} ON ${scope} TO ${account}${grantOpt};`;
        }

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`Permissions updated for '${user.username}'@'${host}'.`, 'Permissions Updated');
      } else if (connection.driver === 'postgres') {
        const pgUser = quoteSqlIdentifier('postgres', user.username);
        const pgSchema = quoteSqlIdentifier('postgres', targetSchema);
        const superClause = permissionModal.pgSuperuser ? ' SUPERUSER' : ' NOSUPERUSER';
        const dbClause = permissionModal.pgCreateDb ? ' CREATEDB' : ' NOCREATEDB';
        const roleClause = permissionModal.pgCreateRole ? ' CREATEROLE' : ' NOCREATEROLE';
        const loginClause = permissionModal.pgCanLogin ? ' LOGIN' : ' NOLOGIN';

        let sql = `ALTER ROLE ${pgUser} WITH${superClause}${dbClause}${roleClause}${loginClause};`;

        if (!permissionModal.pgSuperuser) {
          sql += ` REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA ${pgSchema} FROM ${pgUser}; REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA ${pgSchema} FROM ${pgUser};`;
          if (selectedPrivileges.length > 0) {
            const privsStr = selectedPrivileges.includes('ALL PRIVILEGES')
              ? 'ALL PRIVILEGES'
              : selectedPrivileges.join(', ');
            sql += ` GRANT USAGE ON SCHEMA ${pgSchema} TO ${pgUser}; GRANT ${privsStr} ON ALL TABLES IN SCHEMA ${pgSchema} TO ${pgUser};`;
            if (selectedPrivileges.some((p) => ['INSERT', 'UPDATE', 'ALL PRIVILEGES'].includes(p))) {
              sql += ` GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ${pgSchema} TO ${pgUser};`;
            }
          }
        }

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: targetSchema,
          sql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`Permissions updated for role "${user.username}".`, 'Permissions Updated');
      } else if (connection.driver === 'clickhouse') {
        const qUser = quoteSqlIdentifier('clickhouse', user.username);
        const trimmedTable = permissionModal.chTableScope.trim();
        const scopeSql =
          dbScope === '*.*'
            ? '*.*'
            : trimmedTable
            ? `${quoteSqlIdentifier('clickhouse', dbScope)}.${quoteSqlIdentifier('clickhouse', trimmedTable)}`
            : `${quoteSqlIdentifier('clickhouse', dbScope)}.*`;

        let sql = `REVOKE ALL ON ${scopeSql} FROM ${qUser};`;
        if (selectedPrivileges.length > 0) {
          const privsSql =
            selectedPrivileges.includes('ALL') || selectedPrivileges.includes('ALL PRIVILEGES')
              ? 'ALL'
              : selectedPrivileges.join(', ');
          const grantOpt = withGrantOption ? ' WITH GRANT OPTION' : '';
          sql += ` GRANT ${privsSql} ON ${scopeSql} TO ${qUser}${grantOpt};`;
        }

        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: targetDb,
          schema: 'default',
          sql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`Permissions updated for ClickHouse user "${user.username}".`, 'Permissions Updated');
      } else if (connection.driver === 'oracle') {
        if (isOracleSystemUser(user)) {
          alertError(`Cannot modify protected Oracle system user "${user.username}".`, 'System User Protected');
          setPermissionModal((prev) => ({ ...prev, isExecuting: false }));
          return;
        }
        const orclUser = quoteSqlIdentifier('oracle', user.username);
        const existingManaged = permissionModal.rawGrants.filter((p) => ORACLE_PRIVILEGES.includes(p));
        const toRevoke = existingManaged.filter((p) => !selectedPrivileges.includes(p));
        const toGrant = selectedPrivileges.filter((p) => ORACLE_PRIVILEGES.includes(p) && !existingManaged.includes(p));

        if (toRevoke.length > 0) {
          await QueryService.ExecuteQuery({
            executionId: `${execId}-revoke`,
            skipHistory: true,
            connectionId: connection.id,
            database: targetDb,
            schema: '',
            sql: `REVOKE ${toRevoke.join(', ')} FROM ${orclUser}`,
            limit: 10,
            offset: 0,
          } as any);
        }

        if (toGrant.length > 0) {
          await QueryService.ExecuteQuery({
            executionId: `${execId}-grant`,
            skipHistory: true,
            connectionId: connection.id,
            database: targetDb,
            schema: '',
            sql: `GRANT ${toGrant.join(', ')} TO ${orclUser}`,
            limit: 10,
            offset: 0,
          } as any);
        }

        alertSuccess(`Privileges updated for Oracle user "${user.username}".`, 'Permissions Updated');
      } else if (connection.driver === 'redis') {
        if (!user.username || /[\s\0]/.test(user.username)) {
          alertError('Redis ACL username cannot be empty or contain whitespace or null bytes.', 'Invalid Username');
          setPermissionModal((prev) => ({ ...prev, isExecuting: false }));
          return;
        }
        const statusFlag = permissionModal.pgCanLogin ? 'on' : 'off';
        const permFlags = selectedPrivileges.includes('+@all')
          ? '+@all'
          : [
              selectedPrivileges.includes('+@read') ? '+@read' : '-@read',
              selectedPrivileges.includes('+@write') ? '+@write' : '-@write',
            ].join(' ');
        const sql = `ACL SETUSER ${quoteRedisArg(user.username)} ${statusFlag} ~* &* ${permFlags}`;
        await QueryService.ExecuteQuery({
          executionId: execId,
          skipHistory: true,
          connectionId: connection.id,
          database: 'db0',
          schema: 'db0',
          sql,
          limit: 10,
          offset: 0,
        } as any);

        alertSuccess(`ACL rules updated for Redis user "${user.username}".`, 'Permissions Updated');
      }

      setPermissionModal((prev) => ({ ...prev, isOpen: false, isExecuting: false }));
      await loadUsers();
    } catch (err: any) {
      setPermissionModal((prev) => ({ ...prev, isExecuting: false }));
      alertError(err?.message || String(err), 'Failed to Update Permissions');
    }
  };

  // Toggle Account Lock (MySQL / MariaDB only)
  const handleToggleLockAccount = async (u: DatabaseUser) => {
    if (!connection || !isMySQLLike(connection.driver)) return;
    const host = u.host || '%';
    const action = u.isLocked ? 'ACCOUNT UNLOCK' : 'ACCOUNT LOCK';
    const actionLabel = u.isLocked ? 'Unlock' : 'Lock';

    const ok = await confirmDialog({
      title: `${actionLabel} User Account`,
      message: `Are you sure you want to ${actionLabel.toLowerCase()} user account '${u.username}'@'${host}'?`,
      confirmLabel: actionLabel,
    });
    if (!ok) return;

    try {
      const sql = `ALTER USER ${quoteMySqlAccount(u.username, host)} ${action};`;
      await QueryService.ExecuteQuery({
        executionId: `lock-${Date.now()}`,
        skipHistory: true,
        connectionId: connection.id,
        database: connection.databaseName || '',
        schema: 'main',
        sql,
        limit: 10,
        offset: 0,
      } as any);

      alertSuccess(`Account '${u.username}'@'${host}' has been ${u.isLocked ? 'unlocked' : 'locked'}.`);
      await loadUsers();
    } catch (err: any) {
      alertError(err?.message || String(err), `Failed to ${actionLabel} Account`);
    }
  };

  // Open Password Modal
  const handleOpenPasswordModal = (u: DatabaseUser) => {
    if (connection?.driver === 'clickhouse' && u.storage?.toLowerCase().includes('xml')) {
      alertWarning(
        `User "${u.username}" is defined in users.xml (read-only storage) and cannot have its password changed via SQL.`,
        'Read-Only User'
      );
      return;
    }
    if (connection?.driver === 'oracle' && isOracleSystemUser(u)) {
      alertWarning(
        `Oracle system account "${u.username}" is protected and cannot have its password changed here.`,
        'System User Protected'
      );
      return;
    }
    setPasswordModal({
      isOpen: true,
      user: u,
      password: '',
      showPassword: false,
      isExecuting: false,
    });
  };

  // Confirm Change Password
  const handleConfirmChangePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    const { user, password, isExecuting } = passwordModal;
    if (!connection || !user || isExecuting) return;

    if (!password) {
      alertWarning('Password cannot be empty.');
      return;
    }

    setPasswordModal((prev) => ({ ...prev, isExecuting: true }));
    const execId = `chpass-${Date.now()}`;
    const targetDb = connection.databaseName || getDefaultDatabase(connection.driver);
    const targetSchema = getDefaultSchema(connection.driver, targetDb || 'main');

    try {
      let sql = '';
      if (isMySQLLike(connection.driver)) {
        const host = user.host || '%';
        sql = `ALTER USER ${quoteMySqlAccount(user.username, host)} IDENTIFIED BY ${quoteMySqlString(password)};`;
      } else if (connection.driver === 'postgres') {
        const pgUser = quoteSqlIdentifier('postgres', user.username);
        const safePgPassword = await buildPostgresPasswordValue(
          connection.id,
          targetDb,
          targetSchema,
          password
        );
        sql = `ALTER ROLE ${pgUser} WITH PASSWORD '${safePgPassword.replace(/'/g, "''")}';`;
      } else if (connection.driver === 'mssql') {
        const mssqlUser = quoteSqlIdentifier('mssql', user.username);
        sql = `ALTER LOGIN ${mssqlUser} WITH PASSWORD = '${password.replace(/'/g, "''")}';`;
      } else if (connection.driver === 'clickhouse') {
        const chUser = quoteSqlIdentifier('clickhouse', user.username);
        const authClause = await buildClickHouseSha256AuthClause(password);
        sql = `ALTER USER ${chUser}${authClause};`;
      } else if (connection.driver === 'oracle') {
        const orclUser = quoteSqlIdentifier('oracle', user.username);
        sql = `ALTER USER ${orclUser} IDENTIFIED BY "${password.replace(/"/g, '""')}"`;
      } else if (connection.driver === 'redis') {
        if (!user.username || /[\s\0]/.test(user.username)) {
          alertError('Redis ACL username cannot be empty or contain whitespace or null bytes.', 'Invalid Username');
          setPasswordModal((prev) => ({ ...prev, isExecuting: false }));
          return;
        }
        sql = `ACL SETUSER ${quoteRedisArg(user.username)} ${quoteRedisArg(`>${password}`)}`;
      }

      await QueryService.ExecuteQuery({
        executionId: execId,
        skipHistory: true,
        connectionId: connection.id,
        database: targetDb,
        schema: targetSchema,
        sql,
        limit: 10,
        offset: 0,
      } as any);

      alertSuccess(`Password updated for user "${user.username}".`, 'Password Changed');
      setPasswordModal((prev) => ({ ...prev, isOpen: false, isExecuting: false }));
    } catch (err: any) {
      setPasswordModal((prev) => ({ ...prev, isExecuting: false }));
      alertError(err?.message || String(err), 'Failed to Change Password');
    }
  };

  // Delete User
  const handleDeleteUser = async (u: DatabaseUser) => {
    if (!connection) return;
    if (connection.driver === 'clickhouse' && u.storage?.toLowerCase().includes('xml')) {
      alertWarning(
        `User "${u.username}" is defined in users.xml (read-only storage) and cannot be dropped via SQL.`,
        'Read-Only User'
      );
      return;
    }
    if (connection.driver === 'postgres' && u.username.startsWith('pg_')) {
      alertError(`Cannot drop predefined PostgreSQL system role "${u.username}".`, 'System Role Protected');
      return;
    }
    if (connection.driver === 'oracle' && isOracleSystemUser(u)) {
      alertError(`Cannot drop protected Oracle system user "${u.username}".`, 'System User Protected');
      return;
    }
    if (connection.driver === 'redis' && u.username === 'default') {
      alertError('Cannot delete built-in Redis "default" user.', 'System User Protected');
      return;
    }

    const identifier =
      isMySQLLike(connection.driver)
        ? `'${u.username}'@'${u.host || '%'}'`
        : `"${u.username}"`;

    const ok = await confirmDialog({
      title: 'Delete User Account',
      message: `Are you sure you want to permanently delete user account ${identifier}? All privileges granted to this user will be revoked immediately. This action cannot be undone.`,
      confirmLabel: 'Delete User',
      isDanger: true,
    });
    if (!ok) return;

    const execId = `del-user-${Date.now()}`;
    const targetDb = connection.databaseName || getDefaultDatabase(connection.driver);
    const targetSchema = getDefaultSchema(connection.driver, targetDb || 'main');

    try {
      const sql =
        isMySQLLike(connection.driver)
          ? `DROP USER ${quoteMySqlAccount(u.username, u.host || '%')};`
          : connection.driver === 'mssql'
          ? `DROP USER IF EXISTS [${u.username.replace(/\]/g, ']]')}]; DROP LOGIN [${u.username.replace(/\]/g, ']]')}];`
          : connection.driver === 'clickhouse'
          ? `DROP USER IF EXISTS \`${u.username.replace(/`/g, '``')}\`;`
          : connection.driver === 'oracle'
          ? `DROP USER "${u.username.replace(/"/g, '""')}" CASCADE`
          : connection.driver === 'redis'
          ? `ACL DELUSER ${quoteRedisArg(u.username)}`
          : `DROP ROLE "${u.username.replace(/"/g, '""')}";`;

      await QueryService.ExecuteQuery({
        executionId: execId,
        skipHistory: true,
        connectionId: connection.id,
        database: targetDb,
        schema: targetSchema,
        sql,
        limit: 10,
        offset: 0,
      } as any);

      alertSuccess(`User ${identifier} has been deleted.`, 'User Deleted');
      await loadUsers();
    } catch (err: any) {
      alertError(err?.message || String(err), 'Failed to Delete User');
    }
  };

  // Filtered users
  const filteredUsers = useMemo(() => {
    const q = searchQuery.toLowerCase().trim();
    if (!q) return users;
    return users.filter(
      (u) =>
        u.username.toLowerCase().includes(q) ||
        (u.host && u.host.toLowerCase().includes(q)) ||
        (u.plugin && u.plugin.toLowerCase().includes(q))
    );
  }, [users, searchQuery]);

  if (!connection) {
    return (
      <div className="flex-1 flex items-center justify-center bg-[#191a20] text-zinc-500 text-sm">
        Connection not found or no longer available.
      </div>
    );
  }

  // MongoDB RBAC Manager
  if (connection.driver === 'mongodb') {
    return <MongoUserManagerPanel connection={connection} />;
  }

  // SQLite Message
  if (connection.driver === 'sqlite') {
    return (
      <div className="flex-1 flex flex-col items-center justify-center bg-[#191a20] p-6 text-center select-none">
        <div className="w-14 h-14 rounded-2xl bg-amber-500/10 border border-amber-500/20 flex items-center justify-center text-amber-400 mb-4 shadow-lg">
          <AlertCircle className="h-7 w-7" />
        </div>
        <h3 className="text-base font-semibold text-zinc-100 mb-1">
          SQLite User Management
        </h3>
        <p className="text-xs text-zinc-400 max-w-md leading-relaxed mb-4">
          SQLite is a local, serverless database engine that does not maintain network user accounts or grant-based permissions. File permissions are handled directly by the operating system.
        </p>
        <span className="text-[11px] font-mono text-zinc-500 bg-[#14151a] px-3 py-1.5 rounded border border-[#272932]">
          File: {connection.filePath || connection.name}
        </span>
      </div>
    );
  }

  const connEnv = resolveConnectionEnv(connection);

  return (
    <div className="flex-1 flex flex-col bg-[#191a20] text-zinc-200 min-h-0 select-none">
      {/* Header Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 border-b border-[#272932] bg-[#14151a]">
        <div className="flex items-center gap-2.5 min-w-0">
          <div className="p-1.5 rounded-lg bg-amber-500/15 border border-amber-500/30 text-amber-400">
            <Users className="h-4 w-4" />
          </div>
          <div className="flex items-center gap-2 min-w-0">
            <h2 className="text-xs font-semibold text-white truncate">
              {connection.name}
            </h2>
            <span className="text-[10px] font-mono uppercase bg-[#22242c] text-zinc-400 px-1.5 py-0.5 rounded border border-[#2e313d]">
              {connection.driver}
            </span>
            {connEnv !== 'local' && (
              <span
                className={`text-[9px] font-mono font-bold uppercase px-1.5 py-0.5 rounded border ${
                  connEnv === 'prod'
                    ? 'bg-rose-500/20 text-rose-300 border-rose-500/30'
                    : 'bg-emerald-500/20 text-emerald-300 border-emerald-500/30'
                }`}
              >
                {connEnv}
              </span>
            )}
            <span className="text-[11px] text-zinc-400 font-mono">
              • {users.length} {users.length === 1 ? 'user' : 'users'}
            </span>
          </div>
        </div>

        {/* Search & Actions */}
        <div className="flex items-center gap-2">
          <div className="relative flex items-center">
            <Search className="absolute left-2.5 h-3.5 w-3.5 text-zinc-500 pointer-events-none" />
            <input
              type="text"
              placeholder="Search users..."
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              className="bg-[#191a20] pl-8 pr-3 py-1 rounded text-xs text-zinc-200 placeholder-zinc-500 border border-[#272932] focus:border-blue-500 focus:outline-none w-48 sm:w-60 transition-all"
            />
          </div>

          <button
            type="button"
            onClick={loadUsers}
            disabled={isLoading}
            className="flex items-center gap-1.5 px-2.5 py-1 rounded text-xs bg-[#22242c] hover:bg-[#2c303c] text-zinc-300 border border-[#272932] transition-colors cursor-pointer disabled:opacity-50"
            title="Refresh Users"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${isLoading ? 'animate-spin text-blue-400' : ''}`} />
            <span>Refresh</span>
          </button>

          <button
            type="button"
            onClick={handleOpenCreateModal}
            className="flex items-center gap-1.5 px-3 py-1 rounded text-xs bg-amber-500 hover:bg-amber-400 text-zinc-950 font-semibold shadow transition-colors cursor-pointer"
          >
            <UserPlus className="h-3.5 w-3.5" />
            <span>Create User</span>
          </button>
        </div>
      </div>

      {/* Error Notice */}
      {errorMessage && (
        <div className="mx-4 mt-3 p-3 rounded-lg bg-rose-950/40 border border-rose-800/50 text-rose-200 text-xs flex items-center justify-between">
          <div className="flex items-center gap-2 min-w-0">
            <AlertCircle className="h-4 w-4 text-rose-400 shrink-0" />
            <span className="truncate">{errorMessage}</span>
          </div>
          <button
            onClick={loadUsers}
            className="text-rose-400 hover:underline font-medium ml-3 shrink-0"
          >
            Retry
          </button>
        </div>
      )}

      {/* Users Table */}
      <div className="flex-1 overflow-auto p-4 min-h-0">
        <div className="rounded-lg border border-[#272932] bg-[#14151a] overflow-hidden shadow-sm">
          <table className="w-full text-left text-xs border-collapse">
            <thead>
              <tr className="border-b border-[#272932] bg-[#191a20] text-zinc-400 font-medium">
                <th className="py-2.5 px-3.5">User</th>
                {isMySQLLike(connection.driver) && <th className="py-2.5 px-3">Host</th>}
                <th className="py-2.5 px-3">{connection.driver === 'clickhouse' ? 'Storage / Roles' : 'Roles / Status'}</th>
                {(isMySQLLike(connection.driver) || connection.driver === 'clickhouse') && (
                  <th className="py-2.5 px-3">{isMySQLLike(connection.driver) ? 'Plugin' : 'Auth Type'}</th>
                )}
                <th className="py-2.5 px-3 text-right">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#23252f]">
              {isLoading && users.length === 0 ? (
                <tr>
                  <td colSpan={5} className="py-12 text-center text-zinc-500">
                    <RefreshCw className="h-5 w-5 animate-spin mx-auto text-amber-400 mb-2" />
                    <span>Loading users from database...</span>
                  </td>
                </tr>
              ) : filteredUsers.length === 0 ? (
                <tr>
                  <td colSpan={5} className="py-12 text-center text-zinc-500">
                    {searchQuery ? `No users matching "${searchQuery}"` : 'No users found'}
                  </td>
                </tr>
              ) : (
                filteredUsers.map((u) => {
                  const isCurrent =
                    connection.username &&
                    u.username.toLowerCase() === connection.username.toLowerCase();
                  const isClickHouseReadOnly =
                    connection.driver === 'clickhouse' && !!u.storage && u.storage.toLowerCase().includes('xml');
                  const isOracleProtected =
                    connection.driver === 'oracle' && isOracleSystemUser(u);
                  const isRedisDefault =
                    connection.driver === 'redis' && u.username === 'default';
                  const isEditProtected = isClickHouseReadOnly || isOracleProtected;
                  const isDeleteProtected = isEditProtected || isRedisDefault;

                  return (
                    <tr
                      key={`${u.username}@${u.host || 'pg'}`}
                      className="hover:bg-[#1d1f27] transition-colors group"
                    >
                      {/* Username Column */}
                      <td className="py-2.5 px-3.5">
                        <div className="flex items-center gap-2">
                          <div className="w-6 h-6 rounded-full bg-amber-500/10 border border-amber-500/20 flex items-center justify-center text-amber-400 shrink-0">
                            <User className="h-3 w-3" />
                          </div>
                          <span className="font-semibold text-zinc-100 font-mono">
                            {u.username}
                          </span>
                          {isCurrent && (
                            <span className="text-[9px] font-mono text-emerald-400 bg-emerald-500/10 border border-emerald-500/20 px-1 rounded">
                              Current
                            </span>
                          )}
                        </div>
                      </td>

                      {/* Host Column (MySQL / MariaDB) */}
                      {isMySQLLike(connection.driver) && (
                        <td className="py-2.5 px-3 font-mono text-zinc-300">
                          {u.host === '%' ? (
                            <span className="text-zinc-400" title="Any Host">% (any host)</span>
                          ) : (
                            u.host
                          )}
                        </td>
                      )}

                      {/* Roles / Status Column */}
                      <td className="py-2.5 px-3">
                        <div className="flex flex-wrap items-center gap-1">
                          {isMySQLLike(connection.driver) ? (
                            u.isLocked ? (
                              <span className="inline-flex items-center gap-1 text-[10px] font-mono px-1.5 py-0.2 rounded bg-rose-500/15 border border-rose-500/30 text-rose-300">
                                <Lock className="h-2.5 w-2.5" /> Locked
                              </span>
                            ) : (
                              <span className="inline-flex items-center gap-1 text-[10px] font-mono px-1.5 py-0.2 rounded bg-emerald-500/15 border border-emerald-500/30 text-emerald-300">
                                <Check className="h-2.5 w-2.5" /> Active
                              </span>
                            )
                          ) : connection.driver === 'clickhouse' ? (
                            <>
                              {u.storage && (
                                <span
                                  className={`inline-flex items-center gap-1 text-[10px] font-mono px-1.5 py-0.2 rounded border ${
                                    isClickHouseReadOnly
                                      ? 'bg-amber-500/15 border-amber-500/30 text-amber-300'
                                      : 'bg-emerald-500/15 border-emerald-500/30 text-emerald-300'
                                  }`}
                                  title={
                                    isClickHouseReadOnly
                                      ? 'Defined in users.xml (read-only; cannot be altered or dropped via SQL)'
                                      : `Storage: ${u.storage}`
                                  }
                                >
                                  {isClickHouseReadOnly && <Lock className="h-2.5 w-2.5" />}
                                  {isClickHouseReadOnly ? `${u.storage} (read-only)` : u.storage}
                                </span>
                              )}
                              {u.defaultRolesAll && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-purple-500/15 border border-purple-500/30 text-purple-300">
                                  DEFAULT ROLES ALL
                                </span>
                              )}
                            </>
                          ) : (
                            <>
                              {isOracleProtected && (
                                <span
                                  className="inline-flex items-center gap-1 text-[10px] font-mono px-1.5 py-0.2 rounded bg-amber-500/15 border border-amber-500/30 text-amber-300 font-semibold"
                                  title="Protected Oracle system account"
                                >
                                  <Lock className="h-2.5 w-2.5" /> SYSTEM
                                </span>
                              )}
                              {u.isSuperuser && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-rose-500/20 border border-rose-500/30 text-rose-300 font-bold">
                                  SUPERUSER
                                </span>
                              )}
                              {u.isLocked && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-zinc-500/15 border border-zinc-500/30 text-zinc-400">
                                  LOCKED
                                </span>
                              )}
                              {u.canLogin && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-blue-500/15 border border-blue-500/30 text-blue-300">
                                  LOGIN
                                </span>
                              )}
                              {u.canCreateDb && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-emerald-500/15 border border-emerald-500/30 text-emerald-300">
                                  CREATEDB
                                </span>
                              )}
                              {u.canCreateRole && (
                                <span className="text-[10px] font-mono px-1.5 py-0.2 rounded bg-purple-500/15 border border-purple-500/30 text-purple-300">
                                  CREATEROLE
                                </span>
                              )}
                            </>
                          )}
                        </div>
                      </td>

                      {/* Auth Plugin / Type (MySQL / MariaDB / ClickHouse) */}
                      {(isMySQLLike(connection.driver) || connection.driver === 'clickhouse') && (
                        <td className="py-2.5 px-3 font-mono text-[11px] text-zinc-400">
                          {u.plugin || '-'}
                        </td>
                      )}

                      {/* Actions Column */}
                      <td className="py-2.5 px-3 text-right">
                        <div className="flex items-center justify-end gap-1.5">
                          {isMySQLLike(connection.driver) && (
                            <button
                              type="button"
                              onClick={() => handleToggleLockAccount(u)}
                              className={`p-1.5 rounded transition-colors cursor-pointer ${
                                u.isLocked
                                  ? 'text-amber-400 hover:text-white hover:bg-amber-600'
                                  : 'text-zinc-400 hover:text-white hover:bg-[#2d303b]'
                              }`}
                              title={u.isLocked ? 'Unlock Account' : 'Lock Account'}
                            >
                              {u.isLocked ? <Unlock className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
                            </button>
                          )}

                          <button
                            type="button"
                            disabled={isEditProtected}
                            onClick={() => handleOpenPermissionModal(u)}
                            className={`flex items-center gap-1 px-2 py-1 rounded text-[11px] bg-[#22242c] text-zinc-300 border border-[#2b2e3b] transition-colors ${
                              isEditProtected
                                ? 'opacity-40 cursor-not-allowed'
                                : 'hover:bg-[#2c303c] hover:text-white cursor-pointer'
                            }`}
                            title={
                              isClickHouseReadOnly
                                ? 'Read-only user from users.xml cannot be modified via SQL'
                                : isOracleProtected
                                ? 'Protected Oracle system account cannot be modified'
                                : 'Edit Permissions & Roles'
                            }
                          >
                            <Shield className="h-3 w-3 text-amber-400" />
                            <span>Permissions</span>
                          </button>

                          <button
                            type="button"
                            disabled={isEditProtected}
                            onClick={() => handleOpenPasswordModal(u)}
                            className={`p-1.5 rounded text-zinc-400 transition-colors ${
                              isEditProtected
                                ? 'opacity-40 cursor-not-allowed'
                                : 'hover:text-white hover:bg-[#2d303b] cursor-pointer'
                            }`}
                            title={
                              isClickHouseReadOnly
                                ? 'Read-only user from users.xml cannot have password changed via SQL'
                                : isOracleProtected
                                ? 'Protected Oracle system account cannot have password changed'
                                : 'Change Password'
                            }
                          >
                            <Key className="h-3.5 w-3.5" />
                          </button>

                          <button
                            type="button"
                            disabled={isDeleteProtected}
                            onClick={() => handleDeleteUser(u)}
                            className={`p-1.5 rounded text-zinc-400 transition-colors ${
                              isDeleteProtected
                                ? 'opacity-40 cursor-not-allowed'
                                : 'hover:text-rose-400 hover:bg-[#2d303b] cursor-pointer'
                            }`}
                            title={
                              isClickHouseReadOnly
                                ? 'Read-only user from users.xml cannot be dropped via SQL'
                                : isOracleProtected
                                ? 'Protected Oracle system account cannot be dropped'
                                : isRedisDefault
                                ? 'Built-in Redis "default" user cannot be deleted'
                                : 'Delete User'
                            }
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })
              )}
            </tbody>
          </table>
        </div>
      </div>

      {/* ========================================================================= */}
      {/* CREATE NEW USER MODAL */}
      {/* ========================================================================= */}
      {createModal.isOpen && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 overflow-y-auto"
          onClick={() => !createModal.isExecuting && setCreateModal((prev) => ({ ...prev, isOpen: false }))}
        >
          <div
            className="w-full max-w-md bg-[#1e1f26] border border-[#2f3241] rounded-xl shadow-2xl flex flex-col text-xs text-zinc-200 overflow-hidden"
            onClick={(e) => e.stopPropagation()}
          >
            {/* Modal Header */}
            <div className="flex items-center justify-between px-4 py-3 border-b border-[#282a36] bg-[#16171d]">
              <div className="flex items-center gap-2">
                <div className="p-1 rounded bg-amber-500/20 text-amber-400">
                  <UserPlus className="h-4 w-4" />
                </div>
                <h3 className="font-semibold text-sm text-white">Create New User</h3>
              </div>
              <button
                type="button"
                onClick={() => setCreateModal((prev) => ({ ...prev, isOpen: false }))}
                className="text-zinc-400 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {/* Modal Body */}
            <form onSubmit={handleConfirmCreateUser} className="p-4 space-y-3.5">
              {/* Username */}
              <div>
                <label className="block text-zinc-300 font-medium mb-1">
                  Username <span className="text-rose-400">*</span>
                </label>
                <input
                  type="text"
                  placeholder="e.g. app_user"
                  value={createModal.username}
                  onChange={(e) => setCreateModal((prev) => ({ ...prev, username: e.target.value }))}
                  required
                  autoFocus
                  className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                />
              </div>

              {/* Host (MySQL / MariaDB) */}
              {isMySQLLike(connection.driver) && (
                <div>
                  <div className="flex items-center justify-between mb-1">
                    <label className="text-zinc-300 font-medium">Host / Hostmask</label>
                    <div className="flex items-center gap-1.5 text-[10px]">
                      <button
                        type="button"
                        onClick={() => setCreateModal((prev) => ({ ...prev, host: '%' }))}
                        className={`px-1.5 py-0.2 rounded border ${
                          createModal.host === '%'
                            ? 'bg-blue-600/30 border-blue-500 text-blue-300'
                            : 'border-zinc-700 hover:border-zinc-500 text-zinc-400'
                        }`}
                      >
                        % (Any)
                      </button>
                      <button
                        type="button"
                        onClick={() => setCreateModal((prev) => ({ ...prev, host: 'localhost' }))}
                        className={`px-1.5 py-0.2 rounded border ${
                          createModal.host === 'localhost'
                            ? 'bg-blue-600/30 border-blue-500 text-blue-300'
                            : 'border-zinc-700 hover:border-zinc-500 text-zinc-400'
                        }`}
                      >
                        localhost
                      </button>
                    </div>
                  </div>
                  <input
                    type="text"
                    value={createModal.host}
                    onChange={(e) => setCreateModal((prev) => ({ ...prev, host: e.target.value }))}
                    placeholder="%"
                    className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                  />
                </div>
              )}

              {/* Password */}
              <div>
                <div className="flex items-center justify-between mb-1">
                  <label className="text-zinc-300 font-medium">Password</label>
                  <button
                    type="button"
                    onClick={() =>
                      setCreateModal((prev) => ({
                        ...prev,
                        password: generateSecurePassword(14),
                        showPassword: true,
                      }))
                    }
                    className="flex items-center gap-1 text-[10px] text-amber-400 hover:underline cursor-pointer"
                  >
                    <Sparkles className="h-3 w-3" />
                    <span>Generate</span>
                  </button>
                </div>
                <div className="relative flex items-center">
                  <input
                    type={createModal.showPassword ? 'text' : 'password'}
                    placeholder="Enter password"
                    value={createModal.password}
                    onChange={(e) => setCreateModal((prev) => ({ ...prev, password: e.target.value }))}
                    className="w-full bg-[#131419] px-2.5 py-1.5 pr-8 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                  />
                  <button
                    type="button"
                    onClick={() => setCreateModal((prev) => ({ ...prev, showPassword: !prev.showPassword }))}
                    className="absolute right-2 text-zinc-400 hover:text-white"
                  >
                    {createModal.showPassword ? <Eye className="h-3.5 w-3.5" /> : <EyeOff className="h-3.5 w-3.5" />}
                  </button>
                </div>
              </div>

              {isMySQLLike(connection.driver) && (
                <div className="space-y-2 pt-1 border-t border-[#232530]">
                  <div>
                    <label className="block text-zinc-300 font-medium mb-1">Authentication Plugin</label>
                    <select
                      value={createModal.mysqlAuthPlugin}
                      onChange={(e) => setCreateModal((prev) => ({ ...prev, mysqlAuthPlugin: e.target.value }))}
                      className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                    >
                      <option value="">Server Default</option>
                      {connection.driver === 'mariadb' ? (
                        <>
                          <option value="mysql_native_password">mysql_native_password</option>
                          <option value="ed25519">ed25519</option>
                          <option value="unix_socket">unix_socket</option>
                        </>
                      ) : (
                        <>
                          <option value="caching_sha2_password">caching_sha2_password (MySQL 8+)</option>
                          <option value="mysql_native_password">mysql_native_password (disabled in 8.4+)</option>
                          <option value="auth_socket">auth_socket</option>
                        </>
                      )}
                    </select>
                  </div>
                  <div className="flex flex-wrap items-center gap-3 text-[11px] text-zinc-300">
                    <label className="flex items-center gap-1.5 cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={createModal.mysqlRequireSsl}
                        onChange={(e) => setCreateModal((prev) => ({ ...prev, mysqlRequireSsl: e.target.checked }))}
                      />
                      <span>REQUIRE SSL</span>
                    </label>
                    <label className="flex items-center gap-1.5 cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={createModal.mysqlPasswordExpire}
                        onChange={(e) => setCreateModal((prev) => ({ ...prev, mysqlPasswordExpire: e.target.checked }))}
                      />
                      <span>PASSWORD EXPIRE</span>
                    </label>
                    <label className="flex items-center gap-1.5 cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={createModal.mysqlAccountLock}
                        onChange={(e) => setCreateModal((prev) => ({ ...prev, mysqlAccountLock: e.target.checked }))}
                      />
                      <span>ACCOUNT LOCK</span>
                    </label>
                  </div>
                </div>
              )}

              {/* Privileges Presets (MySQL, PostgreSQL, Oracle, Redis) */}
              {(isMySQLLike(connection.driver) ||
                connection.driver === 'postgres' ||
                connection.driver === 'oracle' ||
                connection.driver === 'redis') && (
                <div>
                  <label className="block text-zinc-300 font-medium mb-1">Privilege Preset</label>
                  <div className="grid grid-cols-3 gap-2">
                    <button
                      type="button"
                      onClick={() => handleSelectCreatePreset('readonly')}
                      className={`p-2 rounded border text-left cursor-pointer transition-colors ${
                        createModal.preset === 'readonly'
                          ? 'border-blue-500 bg-blue-500/15 text-blue-200'
                          : 'border-[#2c303c] bg-[#14151a] hover:bg-[#252733] text-zinc-400'
                      }`}
                    >
                      <div className="font-semibold text-[11px]">Read Only</div>
                      <div className="text-[10px] text-zinc-500">SELECT</div>
                    </button>
                    <button
                      type="button"
                      onClick={() => handleSelectCreatePreset('readwrite')}
                      className={`p-2 rounded border text-left cursor-pointer transition-colors ${
                        createModal.preset === 'readwrite'
                          ? 'border-blue-500 bg-blue-500/15 text-blue-200'
                          : 'border-[#2c303c] bg-[#14151a] hover:bg-[#252733] text-zinc-400'
                      }`}
                    >
                      <div className="font-semibold text-[11px]">Read & Write</div>
                      <div className="text-[10px] text-zinc-500">CRUD</div>
                    </button>
                    <button
                      type="button"
                      onClick={() => handleSelectCreatePreset('admin')}
                      className={`p-2 rounded border text-left cursor-pointer transition-colors ${
                        createModal.preset === 'admin'
                          ? 'border-blue-500 bg-blue-500/15 text-blue-200'
                          : 'border-[#2c303c] bg-[#14151a] hover:bg-[#252733] text-zinc-400'
                      }`}
                    >
                      <div className="font-semibold text-[11px]">All Privileges</div>
                      <div className="text-[10px] text-zinc-500">Full Admin</div>
                    </button>
                  </div>
                </div>
              )}

              {/* Oracle Options */}
              {connection.driver === 'oracle' && (
                <div className="space-y-2.5 border border-[#2c303c] p-2.5 rounded bg-[#14151a]">
                  <div className="grid grid-cols-2 gap-2.5">
                    <div>
                      <label className="block text-zinc-300 font-medium mb-1">Default Tablespace</label>
                      <input
                        type="text"
                        value={createModal.oracleTablespace}
                        onChange={(e) => setCreateModal((prev) => ({ ...prev, oracleTablespace: e.target.value }))}
                        placeholder="USERS"
                        className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                      />
                    </div>
                    <div>
                      <label className="block text-zinc-300 font-medium mb-1">Tablespace Quota</label>
                      <select
                        value={createModal.oracleQuota}
                        onChange={(e) => setCreateModal((prev) => ({ ...prev, oracleQuota: e.target.value }))}
                        className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                      >
                        <option value="UNLIMITED">UNLIMITED</option>
                        <option value="100M">100M</option>
                        <option value="500M">500M</option>
                        <option value="1G">1G</option>
                        <option value="NONE">None (Read-only)</option>
                      </select>
                    </div>
                  </div>
                  <p className="text-[10px] text-zinc-400">
                    Tip: In Oracle 12c+ CDB root (<code className="font-mono text-zinc-300">CDB$ROOT</code>), common usernames must start with <code className="font-mono text-zinc-300">C##</code>.
                  </p>
                </div>
              )}

              {/* Postgres Options */}
              {connection.driver === 'postgres' && (
                <div className="space-y-3">
                  <div className="space-y-2 border border-[#2c303c] p-2.5 rounded bg-[#14151a]">
                    <span className="text-[11px] font-semibold text-zinc-300 block">Role Attributes</span>
                    <div className="grid grid-cols-2 gap-2">
                      <label className="flex items-center gap-2 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={createModal.pgCanLogin}
                          onChange={(e) => setCreateModal((prev) => ({ ...prev, pgCanLogin: e.target.checked }))}
                          className="rounded"
                        />
                        <span className="text-zinc-200 font-medium">Can Login (LOGIN)</span>
                      </label>
                      <label className="flex items-center gap-2 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={createModal.pgSuperuser}
                          onChange={(e) => setCreateModal((prev) => ({ ...prev, pgSuperuser: e.target.checked }))}
                          className="rounded"
                        />
                        <span className="text-zinc-200 font-medium">Superuser</span>
                      </label>
                      <label className="flex items-center gap-2 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={createModal.pgCreateDb}
                          onChange={(e) => setCreateModal((prev) => ({ ...prev, pgCreateDb: e.target.checked }))}
                          className="rounded"
                        />
                        <span className="text-zinc-200 font-medium">Create DB</span>
                      </label>
                      <label className="flex items-center gap-2 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={createModal.pgCreateRole}
                          onChange={(e) => setCreateModal((prev) => ({ ...prev, pgCreateRole: e.target.checked }))}
                          className="rounded"
                        />
                        <span className="text-zinc-200 font-medium">Create Roles</span>
                      </label>
                    </div>
                  </div>

                  {!createModal.pgSuperuser && (
                    <div className="border border-[#2c303c] p-2.5 rounded bg-[#14151a]">
                      <span className="text-[11px] font-semibold text-zinc-300 block mb-1.5">
                        Table Privileges (public schema)
                      </span>
                      <div className="grid grid-cols-3 sm:grid-cols-4 gap-1.5">
                        {POSTGRES_OBJECT_PRIVILEGES.map((priv) => {
                          const isChecked =
                            createModal.selectedPrivileges.includes('ALL PRIVILEGES') ||
                            createModal.selectedPrivileges.includes(priv);
                          return (
                            <label
                              key={priv}
                              className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                                isChecked ? 'text-zinc-100 bg-blue-500/10' : 'text-zinc-400 hover:text-zinc-200'
                              }`}
                            >
                              <input
                                type="checkbox"
                                checked={isChecked}
                                onChange={() => {
                                  setCreateModal((prev) => {
                                    const curr = prev.selectedPrivileges;
                                    const next = curr.includes(priv)
                                      ? curr.filter((p) => p !== priv && p !== 'ALL PRIVILEGES')
                                      : [...curr.filter((p) => p !== 'ALL PRIVILEGES'), priv];
                                    return { ...prev, selectedPrivileges: next };
                                  });
                                }}
                                className="rounded"
                              />
                              <span className="truncate text-[11px] font-mono">{priv}</span>
                            </label>
                          );
                        })}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {/* Modal Footer */}
              <div className="pt-2 flex items-center justify-end gap-2 border-t border-[#282a36]">
                <button
                  type="button"
                  disabled={createModal.isExecuting}
                  onClick={() => setCreateModal((prev) => ({ ...prev, isOpen: false }))}
                  className="px-3 py-1.5 rounded text-zinc-400 hover:text-white hover:bg-[#282a36] cursor-pointer"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={createModal.isExecuting || !createModal.username.trim()}
                  className="px-4 py-1.5 rounded bg-amber-500 hover:bg-amber-400 text-zinc-950 font-semibold shadow transition-colors cursor-pointer disabled:opacity-50"
                >
                  {createModal.isExecuting ? 'Creating...' : 'Create User'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* ========================================================================= */}
      {/* EDIT PERMISSIONS MODAL */}
      {/* ========================================================================= */}
      {permissionModal.isOpen && permissionModal.user && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 overflow-y-auto"
          onClick={() => !permissionModal.isExecuting && setPermissionModal((prev) => ({ ...prev, isOpen: false }))}
        >
          <div
            className="w-full max-w-xl bg-[#1e1f26] border border-[#2f3241] rounded-xl shadow-2xl flex flex-col text-xs text-zinc-200 overflow-hidden"
            onClick={(e) => e.stopPropagation()}
          >
            {/* Header */}
            <div className="flex items-center justify-between px-4 py-3 border-b border-[#282a36] bg-[#16171d]">
              <div className="flex items-center gap-2">
                <Shield className="h-4 w-4 text-amber-400" />
                <h3 className="font-semibold text-sm text-white">
                  Permissions: <span className="font-mono text-amber-300">{permissionModal.user.username}</span>
                  {permissionModal.user.host && <span className="font-mono text-zinc-400">@{permissionModal.user.host}</span>}
                </h3>
              </div>
              <button
                type="button"
                onClick={() => setPermissionModal((prev) => ({ ...prev, isOpen: false }))}
                className="text-zinc-400 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {/* Body */}
            <form onSubmit={handleConfirmSavePermissions} className="p-4 space-y-4">
              {/* MySQL / MariaDB Section */}
              {isMySQLLike(connection.driver) ? (
                <>
                  {/* Database Scope */}
                  <div>
                    <label className="block text-zinc-300 font-medium mb-1">Database Scope</label>
                    <select
                      value={permissionModal.dbScope}
                      onChange={(e) => setPermissionModal((prev) => ({ ...prev, dbScope: e.target.value }))}
                      className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:outline-none"
                    >
                      <option value="*.*">*.* (All Databases & Tables)</option>
                      {availableDatabases.map((db) => (
                        <option key={db} value={db}>
                          {db}.* (Database: {db})
                        </option>
                      ))}
                    </select>
                  </div>

                  {/* Object Privileges */}
                  <div>
                    <div className="flex items-center justify-between mb-1.5">
                      <span className="font-semibold text-zinc-300">Database Object Privileges</span>
                      <div className="flex items-center gap-2 text-[10px]">
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['SELECT'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read Only
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['SELECT', 'INSERT', 'UPDATE', 'DELETE'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read & Write
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['ALL PRIVILEGES'],
                            }))
                          }
                          className="text-amber-400 hover:underline cursor-pointer"
                        >
                          All Privileges
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: [],
                            }))
                          }
                          className="text-zinc-400 hover:underline cursor-pointer"
                        >
                          Clear
                        </button>
                      </div>
                    </div>
                    <div className="grid grid-cols-3 sm:grid-cols-4 gap-1.5 p-2.5 bg-[#14151a] rounded border border-[#282a36]">
                      {MYSQL_OBJECT_PRIVILEGES.map((priv) => {
                        const isChecked =
                          permissionModal.selectedPrivileges.includes('ALL PRIVILEGES') ||
                          permissionModal.selectedPrivileges.includes(priv);
                        return (
                          <label
                            key={priv}
                            className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                              isChecked ? 'text-zinc-100 bg-blue-500/10' : 'text-zinc-400 hover:text-zinc-200'
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={() => handleTogglePrivilege(priv)}
                              className="rounded"
                            />
                            <span className="truncate text-[11px] font-mono">{priv}</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>

                  {/* Administrative Privileges */}
                  <div>
                    <span className="font-semibold text-zinc-300 block mb-1.5">Administrative Privileges</span>
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-1.5 p-2.5 bg-[#14151a] rounded border border-[#282a36]">
                      {MYSQL_ADMIN_PRIVILEGES.map((priv) => {
                        const isChecked =
                          permissionModal.selectedPrivileges.includes('ALL PRIVILEGES') ||
                          permissionModal.selectedPrivileges.includes(priv);
                        return (
                          <label
                            key={priv}
                            className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                              isChecked ? 'text-amber-200 bg-amber-500/10' : 'text-zinc-400 hover:text-zinc-200'
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={() => handleTogglePrivilege(priv)}
                              className="rounded"
                            />
                            <span className="truncate text-[11px] font-mono">{priv}</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>

                  {/* Grant Option */}
                  <label className="flex items-center gap-2 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={permissionModal.withGrantOption}
                      onChange={(e) => setPermissionModal((prev) => ({ ...prev, withGrantOption: e.target.checked }))}
                      className="rounded"
                    />
                    <span className="text-zinc-300">WITH GRANT OPTION (Allow user to grant permissions to others)</span>
                  </label>

                  {/* Existing Grants Output */}
                  {permissionModal.rawGrants.length > 0 && (
                    <div>
                      <span className="text-zinc-400 block mb-1 font-medium">Current Grants on Server:</span>
                      <pre className="p-2 bg-[#101115] rounded border border-[#22242c] font-mono text-[10px] text-zinc-400 overflow-x-auto max-h-24">
                        {permissionModal.rawGrants.join('\n')}
                      </pre>
                    </div>
                  )}
                </>
              ) : connection.driver === 'clickhouse' ? (
                <>
                  {/* ClickHouse Scope Selection (*.*, <db>.*, <db>.<table>) */}
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-zinc-300 font-medium mb-1">Database Scope</label>
                      <select
                        value={permissionModal.dbScope}
                        onChange={(e) =>
                          setPermissionModal((prev) => ({
                            ...prev,
                            dbScope: e.target.value,
                            chTableScope: e.target.value === '*.*' ? '' : prev.chTableScope,
                          }))
                        }
                        className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:outline-none"
                      >
                        <option value="*.*">*.* (All Databases &amp; Tables)</option>
                        {availableDatabases.map((db) => (
                          <option key={db} value={db}>
                            {db}.* (Database: {db})
                          </option>
                        ))}
                      </select>
                    </div>

                    <div>
                      <label className="block text-zinc-300 font-medium mb-1">
                        Table Scope <span className="text-zinc-500 font-normal">(optional, for db.table)</span>
                      </label>
                      <input
                        type="text"
                        disabled={permissionModal.dbScope === '*.*'}
                        value={permissionModal.chTableScope}
                        onChange={(e) =>
                          setPermissionModal((prev) => ({ ...prev, chTableScope: e.target.value }))
                        }
                        placeholder={permissionModal.dbScope === '*.*' ? 'Select a database first' : 'Leave blank for *'}
                        className="w-full bg-[#131419] px-2.5 py-1.5 rounded text-xs text-zinc-100 border border-[#2c303c] focus:outline-none disabled:opacity-50"
                      />
                    </div>
                  </div>

                  {/* ClickHouse Privileges */}
                  <div>
                    <div className="flex items-center justify-between mb-1.5">
                      <span className="font-semibold text-zinc-300">ClickHouse Privileges</span>
                      <div className="flex items-center gap-2 text-[10px]">
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['SELECT', 'SHOW'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read Only
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['SELECT', 'INSERT', 'ALTER', 'SHOW'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read &amp; Write
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['ALL'],
                            }))
                          }
                          className="text-amber-400 hover:underline cursor-pointer"
                        >
                          All
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: [],
                            }))
                          }
                          className="text-zinc-400 hover:underline cursor-pointer"
                        >
                          Clear
                        </button>
                      </div>
                    </div>
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-1.5 p-2.5 bg-[#14151a] rounded border border-[#282a36]">
                      {CLICKHOUSE_PRIVILEGES.map((priv) => {
                        const isChecked =
                          permissionModal.selectedPrivileges.includes('ALL') ||
                          permissionModal.selectedPrivileges.includes(priv);
                        return (
                          <label
                            key={priv}
                            className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                              isChecked ? 'text-zinc-100 bg-blue-500/10' : 'text-zinc-400 hover:text-zinc-200'
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={() => handleTogglePrivilege(priv)}
                              className="rounded"
                            />
                            <span className="truncate text-[11px] font-mono">{priv}</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>

                  {/* Grant Option */}
                  <label className="flex items-center gap-2 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={permissionModal.withGrantOption}
                      onChange={(e) => setPermissionModal((prev) => ({ ...prev, withGrantOption: e.target.checked }))}
                      className="rounded"
                    />
                    <span className="text-zinc-300">WITH GRANT OPTION (Allow user to grant permissions to others)</span>
                  </label>

                  {/* Existing Grants Output */}
                  {permissionModal.isLoadingGrants ? (
                    <div className="text-[11px] text-zinc-400 font-mono">Loading current grants...</div>
                  ) : (
                    permissionModal.rawGrants.length > 0 && (
                      <div>
                        <span className="text-zinc-400 block mb-1 font-medium">Current Grants on Server:</span>
                        <pre className="p-2 bg-[#101115] rounded border border-[#22242c] font-mono text-[10px] text-zinc-400 overflow-x-auto max-h-24">
                          {permissionModal.rawGrants.join('\n')}
                        </pre>
                      </div>
                    )
                  )}
                </>
              ) : connection.driver === 'oracle' ? (
                <div className="space-y-3">
                  <div>
                    <div className="flex items-center justify-between mb-1.5">
                      <span className="font-semibold text-zinc-300">Oracle System Privileges &amp; Roles</span>
                      <div className="flex items-center gap-2 text-[10px]">
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['CREATE SESSION'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read Only
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['CREATE SESSION', 'CREATE TABLE', 'CREATE VIEW', 'CREATE SEQUENCE', 'CREATE PROCEDURE'],
                            }))
                          }
                          className="text-blue-400 hover:underline cursor-pointer"
                        >
                          Read &amp; Write
                        </button>
                        <span>•</span>
                        <button
                          type="button"
                          onClick={() =>
                            setPermissionModal((prev) => ({
                              ...prev,
                              selectedPrivileges: ['CONNECT', 'RESOURCE', 'DBA'],
                            }))
                          }
                          className="text-amber-400 hover:underline cursor-pointer"
                        >
                          DBA
                        </button>
                      </div>
                    </div>
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-1.5 p-2.5 bg-[#14151a] rounded border border-[#282a36]">
                      {ORACLE_PRIVILEGES.map((priv) => {
                        const isChecked = permissionModal.selectedPrivileges.includes(priv);
                        return (
                          <label
                            key={priv}
                            className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                              isChecked ? 'text-zinc-100 bg-blue-500/10' : 'text-zinc-400 hover:text-zinc-200'
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={() => handleTogglePrivilege(priv)}
                              className="rounded"
                            />
                            <span className="truncate text-[11px] font-mono">{priv}</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>
                  {permissionModal.isLoadingGrants ? (
                    <div className="text-[11px] text-zinc-400 font-mono">Loading current grants...</div>
                  ) : (
                    permissionModal.rawGrants.length > 0 && (
                      <div>
                        <span className="text-zinc-400 block mb-1 font-medium">Current Privileges &amp; Roles:</span>
                        <pre className="p-2 bg-[#101115] rounded border border-[#22242c] font-mono text-[10px] text-zinc-400 overflow-x-auto max-h-24">
                          {permissionModal.rawGrants.join(', ')}
                        </pre>
                      </div>
                    )
                  )}
                </div>
              ) : connection.driver === 'redis' ? (
                <div className="space-y-3">
                  <div className="border border-[#2c303c] p-3 rounded-lg bg-[#14151a]">
                    <label className="flex items-center gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={permissionModal.pgCanLogin}
                        onChange={(e) => setPermissionModal((prev) => ({ ...prev, pgCanLogin: e.target.checked }))}
                        className="rounded"
                      />
                      <div>
                        <span className="font-semibold text-zinc-200">User Active (on / off)</span>
                        <p className="text-[10px] text-zinc-500">Enable or disable this Redis ACL user.</p>
                      </div>
                    </label>
                  </div>
                  <div>
                    <span className="font-semibold text-zinc-300 block mb-1.5">Redis ACL Command Categories</span>
                    <div className="grid grid-cols-3 gap-2">
                      {(['+@all', '+@read', '+@write'] as const).map((flag) => {
                        const isChecked =
                          permissionModal.selectedPrivileges.includes('+@all') ||
                          permissionModal.selectedPrivileges.includes(flag);
                        return (
                          <label
                            key={flag}
                            className={`flex items-center gap-1.5 p-2 rounded border cursor-pointer transition-colors ${
                              isChecked
                                ? 'border-blue-500/40 bg-blue-500/10 text-zinc-100'
                                : 'border-[#282a36] bg-[#14151a] text-zinc-400 hover:text-zinc-200'
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={isChecked}
                              onChange={() =>
                                setPermissionModal((prev) => {
                                  if (flag === '+@all') {
                                    return {
                                      ...prev,
                                      selectedPrivileges: prev.selectedPrivileges.includes('+@all') ? [] : ['+@all'],
                                    };
                                  }
                                  const withoutAll = prev.selectedPrivileges.filter((p) => p !== '+@all');
                                  return {
                                    ...prev,
                                    selectedPrivileges: withoutAll.includes(flag)
                                      ? withoutAll.filter((p) => p !== flag)
                                      : [...withoutAll, flag],
                                  };
                                })
                              }
                              className="rounded"
                            />
                            <span className="text-[11px] font-mono">{flag}</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>
                  {permissionModal.isLoadingGrants ? (
                    <div className="text-[11px] text-zinc-400 font-mono">Loading Redis ACL details...</div>
                  ) : (
                    permissionModal.rawGrants.length > 0 && (
                      <div>
                        <span className="text-zinc-400 block mb-1 font-medium">Current ACL Details:</span>
                        <pre className="p-2 bg-[#101115] rounded border border-[#22242c] font-mono text-[10px] text-zinc-400 overflow-x-auto max-h-24">
                          {permissionModal.rawGrants.join('\n')}
                        </pre>
                      </div>
                    )
                  )}
                </div>
              ) : (
                /* PostgreSQL Section */
                <div className="space-y-3">
                  <div className="border border-[#2c303c] p-3 rounded-lg bg-[#14151a] space-y-2.5">
                    <label className="flex items-center gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={permissionModal.pgCanLogin}
                        onChange={(e) => setPermissionModal((prev) => ({ ...prev, pgCanLogin: e.target.checked }))}
                        className="rounded"
                      />
                      <div>
                        <span className="font-semibold text-zinc-200">Can Login (LOGIN)</span>
                        <p className="text-[10px] text-zinc-500">Allows role to connect to the database directly.</p>
                      </div>
                    </label>

                    <label className="flex items-center gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={permissionModal.pgSuperuser}
                        onChange={(e) => setPermissionModal((prev) => ({ ...prev, pgSuperuser: e.target.checked }))}
                        className="rounded"
                      />
                      <div>
                        <span className="font-semibold text-rose-300">Superuser (SUPERUSER)</span>
                        <p className="text-[10px] text-zinc-500">Full administrative powers across the entire database cluster.</p>
                      </div>
                    </label>

                    <label className="flex items-center gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={permissionModal.pgCreateDb}
                        onChange={(e) => setPermissionModal((prev) => ({ ...prev, pgCreateDb: e.target.checked }))}
                        className="rounded"
                      />
                      <div>
                        <span className="font-semibold text-zinc-200">Create Database (CREATEDB)</span>
                        <p className="text-[10px] text-zinc-500">Permits role to create new PostgreSQL databases.</p>
                      </div>
                    </label>

                    <label className="flex items-center gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={permissionModal.pgCreateRole}
                        onChange={(e) => setPermissionModal((prev) => ({ ...prev, pgCreateRole: e.target.checked }))}
                        className="rounded"
                      />
                      <div>
                        <span className="font-semibold text-zinc-200">Create Roles (CREATEROLE)</span>
                        <p className="text-[10px] text-zinc-500">Permits role to create other users and roles.</p>
                      </div>
                    </label>
                  </div>

                  {!permissionModal.pgSuperuser && (
                    <div>
                      <div className="flex items-center justify-between mb-1.5">
                        <span className="font-semibold text-zinc-300">Schema &amp; Table Privileges (public schema)</span>
                        <div className="flex items-center gap-2 text-[10px]">
                          <button
                            type="button"
                            onClick={() =>
                              setPermissionModal((prev) => ({
                                ...prev,
                                selectedPrivileges: ['SELECT'],
                              }))
                            }
                            className="text-blue-400 hover:underline cursor-pointer"
                          >
                            Read Only
                          </button>
                          <span>•</span>
                          <button
                            type="button"
                            onClick={() =>
                              setPermissionModal((prev) => ({
                                ...prev,
                                selectedPrivileges: ['SELECT', 'INSERT', 'UPDATE', 'DELETE'],
                              }))
                            }
                            className="text-blue-400 hover:underline cursor-pointer"
                          >
                            Read &amp; Write
                          </button>
                          <span>•</span>
                          <button
                            type="button"
                            onClick={() =>
                              setPermissionModal((prev) => ({
                                ...prev,
                                selectedPrivileges: ['ALL PRIVILEGES'],
                              }))
                            }
                            className="text-amber-400 hover:underline cursor-pointer"
                          >
                            All Privileges
                          </button>
                          <span>•</span>
                          <button
                            type="button"
                            onClick={() =>
                              setPermissionModal((prev) => ({
                                ...prev,
                                selectedPrivileges: [],
                              }))
                            }
                            className="text-zinc-400 hover:underline cursor-pointer"
                          >
                            Clear
                          </button>
                        </div>
                      </div>
                      <div className="grid grid-cols-3 sm:grid-cols-4 gap-1.5 p-2.5 bg-[#14151a] rounded border border-[#282a36]">
                        {POSTGRES_OBJECT_PRIVILEGES.map((priv) => {
                          const isChecked =
                            permissionModal.selectedPrivileges.includes('ALL PRIVILEGES') ||
                            permissionModal.selectedPrivileges.includes(priv);
                          return (
                            <label
                              key={priv}
                              className={`flex items-center gap-1.5 p-1 rounded cursor-pointer transition-colors ${
                                isChecked ? 'text-zinc-100 bg-blue-500/10' : 'text-zinc-400 hover:text-zinc-200'
                              }`}
                            >
                              <input
                                type="checkbox"
                                checked={isChecked}
                                onChange={() => handleTogglePrivilege(priv)}
                                className="rounded"
                              />
                              <span className="truncate text-[11px] font-mono">{priv}</span>
                            </label>
                          );
                        })}
                      </div>
                    </div>
                  )}

                  {/* Existing Grants Output */}
                  {permissionModal.rawGrants.length > 0 && (
                    <div>
                      <span className="text-zinc-400 block mb-1 font-medium">Detected Table Grants:</span>
                      <pre className="p-2 bg-[#101115] rounded border border-[#22242c] font-mono text-[10px] text-zinc-400 overflow-x-auto max-h-24">
                        {permissionModal.rawGrants.join('\n')}
                      </pre>
                    </div>
                  )}
                </div>
              )}

              {/* Footer */}
              <div className="pt-2 flex items-center justify-end gap-2 border-t border-[#282a36]">
                <button
                  type="button"
                  disabled={permissionModal.isExecuting}
                  onClick={() => setPermissionModal((prev) => ({ ...prev, isOpen: false }))}
                  className="px-3 py-1.5 rounded text-zinc-400 hover:text-white hover:bg-[#282a36] cursor-pointer"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={permissionModal.isExecuting}
                  className="px-4 py-1.5 rounded bg-blue-600 hover:bg-blue-500 text-white font-medium shadow transition-colors cursor-pointer disabled:opacity-50"
                >
                  {permissionModal.isExecuting ? 'Applying...' : 'Save Permissions'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* ========================================================================= */}
      {/* CHANGE PASSWORD MODAL */}
      {/* ========================================================================= */}
      {passwordModal.isOpen && passwordModal.user && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 overflow-y-auto"
          onClick={() => !passwordModal.isExecuting && setPasswordModal((prev) => ({ ...prev, isOpen: false }))}
        >
          <div
            className="w-full max-w-sm bg-[#1e1f26] border border-[#2f3241] rounded-xl shadow-2xl flex flex-col text-xs text-zinc-200 overflow-hidden"
            onClick={(e) => e.stopPropagation()}
          >
            {/* Header */}
            <div className="flex items-center justify-between px-4 py-3 border-b border-[#282a36] bg-[#16171d]">
              <div className="flex items-center gap-2">
                <Key className="h-4 w-4 text-amber-400" />
                <h3 className="font-semibold text-sm text-white">
                  Change Password: <span className="font-mono text-zinc-200">{passwordModal.user.username}</span>
                </h3>
              </div>
              <button
                type="button"
                onClick={() => setPasswordModal((prev) => ({ ...prev, isOpen: false }))}
                className="text-zinc-400 hover:text-white"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            {/* Body */}
            <form onSubmit={handleConfirmChangePassword} className="p-4 space-y-3.5">
              <div>
                <div className="flex items-center justify-between mb-1">
                  <label className="text-zinc-300 font-medium">New Password</label>
                  <button
                    type="button"
                    onClick={() =>
                      setPasswordModal((prev) => ({
                        ...prev,
                        password: generateSecurePassword(14),
                        showPassword: true,
                      }))
                    }
                    className="flex items-center gap-1 text-[10px] text-amber-400 hover:underline cursor-pointer"
                  >
                    <Sparkles className="h-3 w-3" />
                    <span>Generate</span>
                  </button>
                </div>
                <div className="relative flex items-center">
                  <input
                    type={passwordModal.showPassword ? 'text' : 'password'}
                    placeholder="Enter new password"
                    value={passwordModal.password}
                    onChange={(e) => setPasswordModal((prev) => ({ ...prev, password: e.target.value }))}
                    required
                    autoFocus
                    className="w-full bg-[#131419] px-2.5 py-1.5 pr-8 rounded text-xs text-zinc-100 border border-[#2c303c] focus:border-blue-500 focus:outline-none font-mono"
                  />
                  <button
                    type="button"
                    onClick={() => setPasswordModal((prev) => ({ ...prev, showPassword: !prev.showPassword }))}
                    className="absolute right-2 text-zinc-400 hover:text-white"
                  >
                    {passwordModal.showPassword ? <Eye className="h-3.5 w-3.5" /> : <EyeOff className="h-3.5 w-3.5" />}
                  </button>
                </div>
              </div>

              {/* Footer */}
              <div className="pt-2 flex items-center justify-end gap-2 border-t border-[#282a36]">
                <button
                  type="button"
                  disabled={passwordModal.isExecuting}
                  onClick={() => setPasswordModal((prev) => ({ ...prev, isOpen: false }))}
                  className="px-3 py-1.5 rounded text-zinc-400 hover:text-white hover:bg-[#282a36] cursor-pointer"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={passwordModal.isExecuting || !passwordModal.password}
                  className="px-4 py-1.5 rounded bg-blue-600 hover:bg-blue-500 text-white font-medium shadow transition-colors cursor-pointer disabled:opacity-50"
                >
                  {passwordModal.isExecuting ? 'Saving...' : 'Change Password'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
    </div>
  );
};
