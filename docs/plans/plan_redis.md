# Rencana Perbaikan Driver Redis — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/redis/redis.go` (1.351 baris), `internal/driver/redis/redisearch.go` (463 baris) | Seluruh file direview |
| Test driver | `internal/driver/redis/redis_test.go` (167 baris, 5 test), `internal/driver/redis/redisearch_test.go` (56 baris, 1 test) | Hanya unit test fungsi murni; belum ada test koneksi/mock server |
| Pembuatan driver & SSH | `internal/manager/session_manager.go:414-485` (`createDriver`, `case "redis"`), `:708-746` (`resolveSSHRemoteTarget`) | Cek pool, TLS, read-only, URI, port default SSH |
| Kode bersama (cabang `redis`) | `internal/driver/splitter.go:1023-1025, 1591-1821` (`SplitRedisStatements`, `parseRedisArgsForCheck`, `IsReadOnlySafeRedisQuery`, `ValidateReadOnlyScript`) | Akar masalah lintas driver dirujuk ke plan_shared.md |
| Service (cabang `redis`) | `internal/services/query_service.go:65-89, 536-560`, `internal/services/schema_service.go:78-170`, `internal/services/backup_tools.go:88-90, 180-186, 211`, `internal/services/schema_backup_service.go:52-74, 965-991, 1085-1103, 1503-1527`, `internal/services/export_service.go:283-299, 325-360`, `internal/services/data_diff_service.go:50-67, 175-186, 254-262` | Backup/restore, export, data diff, read-only check |
| Frontend | `frontend/src/utils/driverCapabilities.ts:257-281`, `components/modals/ConnectionDialog.tsx:277-282, 980-1037`, `components/layout/DatabaseExplorer.tsx:1558-1585, 1707-1722, 2326-2432, 3080-3082, 3640-3770, 4565-4610, 5948-5997, 6117-6257, 6464, 6950-7030, 8327-8358`, `components/grid/DataGrid.tsx:143-195, 354-476, 540-555, 3757-3790`, `components/grid/GridToolbar.tsx:175-235, 355-428`, `components/grid/GridContextMenu.tsx:540-600`, `components/grid/GridModals.tsx:457-560`, `components/modals/RedisAddKeyModal.tsx` (555 baris), `components/modals/RedisFlushModal.tsx` (145 baris), `components/modals/RedisInfoModal.tsx` (358 baris), `components/modals/RedisRenameKeyModal.tsx` (145 baris), `components/grid/VectorSearchPanel.tsx:1110-1120`, `components/monitor/ActivityMonitor.tsx:60-65, 105-152, 300-328`, `components/users/UserManager.tsx:407-438, 677-697, 987-989, 1045-1047`, `App.tsx:1985-2000, 3266-3268, 3547-3565, 4110-4120` | Seluruh alur UI Redis direview |
| Library | `github.com/redis/go-redis/v9 v9.23.0` (`go.mod:12`) | Default `Protocol: 3` (RESP3, `options.go:685-687`); `Client.Conn()` mewariskan state sesi ke pool (`redis.go:2679-2696`); mendukung `ParseURL`, `NewClusterClient`, `NewFailoverClient`, `EphemeralConn`, `Hook` |

Hasil verifikasi:
- `/home/tss/sdk/go1.25.0/bin/go test -v ./internal/driver/redis/...` → **lulus** (`ok dhub/internal/driver/redis 0.117s`, 6 test).
- `/home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/... ./internal/manager/... ./internal/services/...` → **bersih** (exit 0).
- Probe verifikasi eksperimen dijalankan via `go test -overlay /tmp/probe_rd/overlay.json` (tanpa mengubah file repositori) terhadap mock TCP server RESP2/RESP3. Seluruh klaim bertanda **(Terverifikasi)** di bawah sudah dibuktikan dengan eksekusi nyata.

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| RD-01 | Mode read-only bisa dibobol (`SELECT * FROM ; FLUSHALL`, `HELLO 3 AUTH`, dan tidak ada guard di level driver) | BUG | P0 | M |
| RD-02 | Command injection & penghapusan/penimpaan key di `DatabaseExplorer` (`DEL`), `UserManager` (`ACL`), `RedisRenameKeyModal` (`RENAME`), dan `RedisAddKeyModal` (`SET`) | BUG | P0 | M |
| RD-03 | Korupsi data di `ParseRedisCommandArgs`: escape `\n`/`\t`/`\x..` rusak (Prettify JSON merusak JSON) dan argumen kosong `""` hilang | BUG | P0 | S |
| RD-04 | Pencemaran pool koneksi (`r.client.Conn()`) akibat `SELECT`/`MULTI`/`AUTH` dan kegagalan `SELECT 0` pada Redis Cluster / Cloud proxy | BUG | P0 | M |
| RD-05 | Kehilangan/korupsi data di `ApplyChanges`: hapus baris Stream/JSON menghapus seluruh key (`DEL`), hapus List non-atomik, dan presisi `PTTL` hilang | BUG | P0 | M |
| RD-06 | Backup & Restore Redis rusak: `redis-cli --rdb` abaikan ACL/TLS, gagal di Cloud Redis, dan file `.rdb` ditolak oleh Restore DHub sendiri | BUG | P0 | L |
| RD-07 | Balasan RESP3 (`map[any]any`, `float64`, `*big.Int`, nested slice) rusak di `formatRedisResult` (`HGETALL` & `CONFIG GET` tampil `"map[...]"`) | BUG | P1 | S |
| RD-08 | Nama key mengandung titik `.` (mis. IP `rate:192.168.1.1`), spasi, atau `;` terpotong di `extractKeyName` dan regex pseudo-SQL | BUG | P1 | S |
| RD-09 | Scan/Filter bar di DataGrid (`WHERE key LIKE 'user:*'`) selalu mengembalikan 0 baris untuk pola wildcard `*` | BUG | P1 | S |
| RD-10 | Edit & tambah item pada Hash, List, Set, ZSet, JSON, Stream, dan RediSearch terkunci/rusak di DataGrid & GridToolbar | BUG | P1 | M |
| RD-11 | `UserManager` Redis menampilkan nomor urut `"1"`, `"2"` sebagai username (`ACL LIST` kolom `#` vs `Value`) dan gagal hapus/ubah user | BUG | P1 | S |
| RD-12 | `ListDatabases` dan UI memaksa hardcoded `db0`–`db15`: error pada Redis Cluster / Cloud single-DB dan memotong `databases > 16` | BUG | P1 | M |
| RD-13 | SSH tunnel gagal bila port Redis dikosongkan (`resolveSSHRemoteTarget` tidak menangani `redis` → port `0`) | BUG | P1 | S |
| RD-14 | State basi pada modal Redis (`Rename`, `Flush`, `AddKey`, `TTL`) dan menu mutasi tetap tampil pada koneksi Read-Only | BUG | P1 | S |
| RD-15 | Template awal Query Console mengisi otomatis `KEYS *` yang memblokir Redis produksi | HAPUS | P1 | S |
| RD-16 | `VectorSearchPanel` gagal saat filter mengandung `"` dan `supportsVectorSearch` bernilai `false` untuk Redis | BUG | P1 | S |
| RD-17 | Key/value biner non-UTF8 rusak oleh konversi UTF-8 (`\ufffd`) dan `executeKeysListQuery` memanggil `GET` penuh pada value besar | BUG | P2 | M |
| RD-18 | Dukungan koneksi Redis URI (`redis://`, `rediss://`, `unix://`), Redis Cluster, dan Redis Sentinel | FITUR | P2 | L |
| RD-19 | Tree view namespace key berdasarkan delimiter (`:`) dan paginasi cursor `SCAN` ("Load More") di DatabaseExplorer | FITUR | P2 | M |
| RD-20 | Viewer/editor native RedisJSON (`JSON.SET`/`JSON.DEL`) serta Redis Stream & Consumer Groups (`XADD`, `XDEL`, `XINFO GROUPS`) | FITUR | P2 | M |
| RD-21 | Live Pub/Sub Monitor & Publisher (`SUBSCRIBE`, `PSUBSCRIBE`, `PUBLISH`) melalui koneksi khusus | FITUR | P2 | M |
| RD-22 | Tab Slowlog (`SLOWLOG GET`) dan Memory / Big Keys Analyzer per prefix (`MEMORY USAGE`) di `RedisInfoModal` | FITUR | P2 | M |
| RD-23 | Implementasi `ServerInfoProvider`: deteksi Valkey, Dragonfly, KeyDB, Garnet, dan modul aktif (`MODULE LIST`) | FITUR | P2 | S |
| RD-24 | Peningkatan ACL User Manager Redis 6+/7+ (`ACL GETUSER`, pola key `~`, channel `&`, kategori `+@`/`-@`, `ACL LOG`) | FITUR | P3 | M |
| RD-25 | Inspector Lua Functions & Libraries Redis 7+ (`FUNCTION LIST WITHCODE`, `FUNCTION STATS`, `FUNCTION LOAD`) | FITUR | P3 | M |
| RD-26 | Skor `ZSET` `+inf`/`-inf` gagal diserialisasi ke JSON Wails (`+Inf` error) dan tidak didukung di form UI | BUG | P3 | S |
| RD-27 | Perilaku SQL relasional yang menyesatkan pada Redis (`CompareTableData` `ORDER BY`/case-insensitive/ringkasan `keys`) | HAPUS | P3 | S |
| RD-28 | Hutang teknis: duplikasi parser argumen (`redis.go` vs `splitter.go`) dan duplikasi logika `GenerateDMLPreview` vs `ApplyChanges` | TEKNIS | P3 | S |
| RD-29 | Cakupan test driver Redis sangat minim (6 unit test murni tanpa mock server RESP2/RESP3) | TEKNIS | P3 | M |

Jumlah: **P0 = 6**, **P1 = 10**, **P2 = 7**, **P3 = 6** (Total = **29** temuan).

---

## 2. Detail temuan

### RD-01 — Mode read-only bisa dibobol (`SELECT * FROM ; FLUSHALL`, `HELLO 3 AUTH`, dan tidak ada guard di level driver)
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - Kode bersama: `internal/driver/splitter.go:1690-1700` (`IsReadOnlySafeRedisQuery`), `:1708` (`HELLO`), `:1794-1802` (`ValidateReadOnlyScript`) — lihat plan_shared.md.
  - `internal/driver/redis/redis.go:17-28` (`RedisDriver`, `NewRedisDriver`), `:249-251, 285-330` (`Execute`), `:1108` (`ApplyChanges`).
  - `internal/manager/session_manager.go:414-485` (`createDriver`, `case "redis"`).
- **Masalah**:
  1. Di `ValidateReadOnlyScript` (`splitter.go:1798`), input tanpa newline yang diawali `SELECT` dan mengandung `" FROM "` **tidak dipecah** pada titik koma (`;`), melainkan dianggap satu statement utuh:
     ```go
     if (hasLeadingKeyword(upper, "SELECT") && strings.Contains(upper, " FROM ")) && !strings.ContainsAny(trimmed, "\n\r") {
         statements = []string{trimmed}
     }
     ```
     Lalu di `IsReadOnlySafeRedisQuery` (`splitter.go:1691-1694`), `fields := strings.Fields(upper)` meloloskan `SELECT * FROM ; FLUSHALL` karena `len(fields) >= 4`, `fields[1] == "*"`, dan `fields[2] == "FROM"`. Namun saat masuk `RedisDriver.Execute` (`redis.go:324`), `selectStarRegex` (`(?i)^\s*SELECT\s+\*\s+FROM\s+([^\s;]+)`) **tidak cocok** karena karakter setelah `FROM ` adalah `;`. Eksekusi pun jatuh ke langkah 3 (`splitRedisStatements(rawSQL)` di `:330`), memecah `;`, mengabaikan error pada `SELECT * FROM`, dan **menjalankan `FLUSHALL` ke server Redis**!
  2. `IsReadOnlySafeRedisQuery` (`splitter.go:1708`) mengizinkan perintah `HELLO` tanpa memeriksa argumennya. Perintah `HELLO 3 AUTH admin supersecret` mengubah identitas ACL pada koneksi pool menjadi admin, sedangkan `HELLO 2` mengubah protokol wire koneksi dari RESP3 ke RESP2.
  3. `session_manager.go:414-485` mengabaikan `cfg.IsReadOnly` sama sekali. `RedisDriver` tidak menyimpan status `readOnly` dan tidak memasang `redis.Hook` penolak perintah tulis di level koneksi `go-redis`, sehingga pemanggilan internal ke `Execute` atau `ApplyChanges` tidak memiliki pertahanan lapis kedua.
- **Dampak**: User pada koneksi Redis yang ditandai Read-Only (mis. produksi) dapat menghapus seluruh database (`FLUSHALL`), menulis/menghapus key (`SET`, `DEL`, `CONFIG SET`), atau melakukan eskalasi hak akses koneksi pool lewat `HELLO ... AUTH`.
- **Cara reproduksi** (Terverifikasi):
  1. Buat koneksi Redis dengan centang **Read-Only** aktif.
  2. Di Query Console jalankan satu baris:
     ```sql
     SELECT * FROM ; FLUSHALL
     ```
  3. `ValidateReadOnlyScript("SELECT * FROM ; FLUSHALL", "redis")` mengembalikan `("", true)`.
  4. `RedisDriver.Execute` mengirim `SELECT * FROM` (error diabaikan oleh loop `:346-394`) lalu mengirim `FLUSHALL` yang dieksekusi penuh oleh server Redis.
  5. Jalankan `HELLO 3 AUTH admin secret` → lolos `ValidateReadOnlyScript` tanpa error.
- **Langkah perbaikan**:
  1. Di kode bersama (`internal/driver/splitter.go`, koordinasi dengan plan_shared.md):
     - Hapus pengecualian bypass `SplitRedisStatements` di `ValidateReadOnlyScript` (`:1796-1802`); selalu jalankan `SplitRedisStatements(script)` terlebih dahulu karena `SELECT * FROM mykey` yang valid memang tidak boleh memiliki statement kedua setelah `;`.
     - Di `IsReadOnlySafeRedisQuery`, validasi pseudo-SQL hanya boleh meloloskan tepat `SELECT * FROM <key>` atau `SELECT COUNT(*) FROM <key>` (opsional `WHERE ...` tanpa `;`), dan untuk `HELLO` tolak semua pemanggilan dengan `len(args) > 2` (tidak boleh ada `AUTH` atau `SETNAME`) atau tolak `HELLO` seluruhnya dari console user.
  2. Di `internal/driver/redis/redis.go`:
     - Tambahkan field `readOnly bool` pada `RedisDriver` dan konstruktor `NewRedisDriverWithOptions(opts *redis.Options, readOnly bool) (*RedisDriver, error)`.
     - Di `ApplyChanges`, tolak langsung bila `r.readOnly`:
       ```go
       if r.readOnly {
           return 0, fmt.Errorf("redis connection is configured as read-only")
       }
       ```
     - Pasang `redis.Hook` (`readOnlyRedisHook`) pada setiap `*redis.Client` milik driver ketika `r.readOnly == true`. Di dalam `ProcessHook` dan `ProcessPipelineHook`, periksa `cmd.Args()` menggunakan whitelist command read-only yang sama (mengizinkan `HELLO`/`AUTH`/`CLIENT`/`SELECT`/`PING` hanya saat inisialisasi koneksi internal, dan menolak semua command mutasi di `Execute`).
  3. Di `internal/manager/session_manager.go:484`, panggil `redisdriver.NewRedisDriverWithOptions(redisOpts, cfg.IsReadOnly)`.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go` & `internal/driver/splitter_test.go`):
  - `TestReadOnlyBlocksPseudoSQLSemicolonBypass`: input `"SELECT * FROM ; FLUSHALL"`, `"SELECT COUNT(*) FROM ; SET a 1"`, `"/* c */ SELECT * FROM k; DEL k"`, `"HELLO 3 AUTH admin pass"`, `"HELLO 2"` → `ValidateReadOnlyScript` mengembalikan `false`, dan `RedisDriver` dengan `readOnly=true` menolak eksekusi serta tidak pernah mengirim `FLUSHALL`/`SET`/`DEL` ke mock server.
  - `TestReadOnlyDriverHookBlocksApplyChangesAndRawWrites`: panggil langsung `drv.ApplyChanges(...)` dan `drv.Execute(..., {SQL: "SET k v"})` pada driver `readOnly=true` → keduanya mengembalikan error dan mock server hanya menerima perintah handshake.
- **Kriteria selesai**:
  - [ ] Semua varian injeksi `;` setelah `SELECT ... FROM` ditolak oleh `ValidateReadOnlyScript` dan `RedisDriver`.
  - [ ] `HELLO` dengan `AUTH`/`SETNAME`/protokol ditolak pada mode read-only.
  - [ ] `RedisDriver` menegakkan `readOnly` melalui `redis.Hook` dan guard di `ApplyChanges`.

### RD-02 — Command injection & penghapusan/penimpaan key di `DatabaseExplorer` (`DEL`), `UserManager` (`ACL`), `RedisRenameKeyModal` (`RENAME`), dan `RedisAddKeyModal` (`SET`)
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2377-2379` (`handleDeleteTable`)
  - `frontend/src/components/users/UserManager.tsx:677-697` (`handleCreateUser`), `:987-989` (`handleChangePassword`), `:1045-1047` (`handleDeleteUser`)
  - `frontend/src/components/modals/RedisRenameKeyModal.tsx:42` (`handleSubmit`)
  - `frontend/src/components/modals/RedisAddKeyModal.tsx:77-121, 144-157` (`generatedCommands`, `handleSubmit`)
- **Masalah**:
  1. `DatabaseExplorer.tsx:2378` merakit perintah hapus key tanpa kuotasi sama sekali:
     ```ts
     if (isRedis) {
       sql = `DEL ${obj.name}`;
     }
     ```
     - Jika nama key mengandung spasi (mis. `session admin`), Redis mengeksekusi `DEL session admin` — menghapus key `session` dan key `admin` milik data lain, sedangkan key `session admin` tidak terhapus!
     - Jika nama key mengandung `;` atau `\n` (mis. `tmp;FLUSHDB`), `SplitRedisStatements` memecahnya dan menjalankan `FLUSHDB`!
     - Jika `obj` adalah RediSearch index (`obj.comment === 'RediSearch index'`), `DEL <index>` tidak menghapus index (RediSearch index memerlukan `FT.DROPINDEX <index>`).
  2. `UserManager.tsx:678-685, 988, 1046` merakit perintah ACL tanpa kuotasi/validasi:
     ```ts
     const safePass = createModal.password ? `>${createModal.password}` : 'nopass';
     const fullSql = `ACL SETUSER ${uname} on ${safePass} ~* ${perm}`;
     ```
     Password yang mengandung spasi, kutip, atau `;` (mis. `my pass +@all` atau `p; CONFIG SET ...`) terpecah menjadi argumen ACL tambahan (eskalasi hak akses ke `+@all`) atau perintah Redis baru!
  3. `RedisRenameKeyModal.tsx:42` menjalankan `RENAME` alih-alih `RENAMENX`. Di Redis, `RENAME old new` **secara diam-diam menimpa dan menghancurkan** key `new` apabila sudah ada.
  4. `RedisAddKeyModal.tsx:79` menjalankan `SET key val` tanpa `NX`. Bila nama key sudah dipakai oleh Hash/ZSet/List penting, `SET` langsung menghapus struktur lama dan menggantinya dengan string tanpa peringatan.
- **Dampak**: Eksekusi perintah Redis arbitrer (command injection), penghapusan key lain yang namanya kebetulan cocok dengan potongan spasi, eskalasi privilege ACL, dan kehilangan key yang tertimpa diam-diam saat Rename/Add Key.
- **Cara reproduksi**:
  1. Buat 3 key: `SET a 1`, `SET b 2`, `SET "a b" 3`. Klik kanan key `a b` di Explorer → **Delete Key**. Key `a` dan `b` hilang, sedangkan key `a b` tetap ada!
  2. Buat key `target` berisi Hash penting dan key `temp` berisi `"x"`. Rename `temp` menjadi `target` lewat `RedisRenameKeyModal` → seluruh Hash `target` lenyap tanpa konfirmasi.
  3. Di `UserManager`, buat user `readonly` dengan password `secret +@all` → user tersebut memperoleh hak akses penuh `+@all`!
- **Langkah perbaikan**:
  1. Buat helper bersama di frontend `frontend/src/utils/redisQuote.ts`:
     ```ts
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
     ```
     (Dipasangkan dengan dukungan unescape penuh di `RD-03`.)
  2. Di `DatabaseExplorer.tsx:2377`:
     - Jika `obj.comment === 'RediSearch index'`, gunakan `FT.DROPINDEX ${quoteRedisArg(obj.name)}` (dengan opsi checkbox "Delete underlying document hashes (`DD`)" di konfirmasi bila diinginkan, default tanpa `DD` agar aman).
     - Selain itu gunakan `UNLINK ${quoteRedisArg(obj.name)}` (atau `DEL ${quoteRedisArg(obj.name)}`).
  3. Di `UserManager.tsx`: tolak `uname` kosong atau mengandung whitespace/`\0`, dan bungkus semua argumen dinamis dengan `quoteRedisArg(uname)` serta `quoteRedisArg('>' + password)`! Contoh: `ACL SETUSER "alice" on ">my pass +@all" ~* &* +@read -@write` — di Redis, seluruh token `">my pass +@all"` yang dikutip diparse sebagai satu password literal, bukan argumen `+@all`!
  4. Di `RedisRenameKeyModal.tsx`: gunakan **`RENAMENX`** secara default (`RENAMENX ${quoteRedisArg(oldKeyName)} ${quoteRedisArg(finalNew)}`). Jika balasan integer `0` (key tujuan sudah ada), tampilkan pesan jelas atau sediakan checkbox eksplisit *"Overwrite if target key already exists"* yang baru memakai `RENAME`.
  5. Di `RedisAddKeyModal.tsx`: cek `EXISTS` terlebih dahulu (atau gunakan `SET ... NX` secara default dan tampilkan checkbox *"Overwrite existing key"* jika key sudah ada).
- **Test yang harus ditambah**:
  - Test frontend/unit `quoteRedisArg`: input `'a b; FLUSHALL\n"x"'` → `'"a b; FLUSHALL\\n\\"x\\""'`.
  - Test backend `TestExecuteQuotedSpecialKeyAndACL`: eksekusi `DEL "a b; FLUSHALL"` dan `ACL SETUSER "alice" on ">sec ret +@all" ~* +@read` lewat `Execute` → mock server menerima tepat `["DEL", "a b; FLUSHALL"]` dan `["ACL", "SETUSER", "alice", "on", ">sec ret +@all", "~*", "+@read"]`.
- **Kriteria selesai**:
  - [ ] Tidak ada interpolasi nama key/username/password Redis tanpa `quoteRedisArg` di seluruh `frontend/src`.
  - [ ] `RedisRenameKeyModal` memakai `RENAMENX` secara default; `RedisAddKeyModal` mencegah penimpaan key tanpa sengaja.
  - [ ] Menghapus RediSearch index dari Explorer memakai `FT.DROPINDEX`.

### RD-03 — Korupsi data di `ParseRedisCommandArgs`: escape `\n`/`\t`/`\x..` rusak (Prettify JSON merusak JSON) dan argumen kosong `""` hilang
- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:915-951` (`ParseRedisCommandArgs`)
  - `internal/driver/splitter.go:1641-1680` (`parseRedisArgsForCheck`) — lihat plan_shared.md.
  - `frontend/src/components/modals/RedisAddKeyModal.tsx:66-71, 79-121` (`handlePrettifyJson`, `generatedCommands`)
- **Masalah**:
  1. Di `ParseRedisCommandArgs` (`redis.go:927-929`):
     ```go
     } else if r == '\\' && i+1 < len(runes) {
         i++
         current.WriteRune(runes[i])
     ```
     Semua escape sequence setelah `\` disalin sebagai huruf literalnya: `\n` menjadi `'n'`, `\r` menjadi `'r'`, `\t` menjadi `'t'`, `\x00` menjadi `'x00'`, dan `\u001b` menjadi `'u001b'`. Ketika user menekan tombol **"Prettify JSON"** di `RedisAddKeyModal`, string JSON menjadi multiline, di-encode oleh `JSON.stringify` menjadi `"{\\n  \\\"a\\\": 1\\n}"`, lalu di-parse oleh `ParseRedisCommandArgs` menjadi `"{n  \"a\": 1n}"` — **merusak setiap dokumen JSON yang dibuat lewat modal**!
  2. `ParseRedisCommandArgs` hanya mengecek `if current.Len() > 0` (`:938, 947`) tanpa flag `hadQuote`. Akibatnya argumen kosong yang dikutip (`""` atau `''`) dibuang seluruhnya! `SET "my_key" ""` berubah menjadi `["SET", "my_key"]` dan ditolak Redis dengan `ERR wrong number of arguments for 'set' command`.
- **Dampak**: Korupsi diam-diam pada semua teks multiline, tab, byte hex, dan JSON yang dimasukkan lewat `RedisAddKeyModal` maupun Query Console; kegagalan menyimpan nilai string kosong `""`.
- **Cara reproduksi** (Terverifikasi):
  1. Buka `RedisAddKeyModal`, pilih tipe `String`, isi `{"a":1}`, klik **Prettify JSON**, lalu klik **Create Key**.
  2. Buka key tersebut: nilainya rusak menjadi `{n  "a": 1n}`.
  3. Coba buat key `String` dengan value dikosongkan (`""`) → gagal dengan `ERR wrong number of arguments for 'set' command`.
- **Langkah perbaikan**:
  1. Buat satu fungsi parser terpusat `ParseRedisArgs(cmdStr string) ([]string, error)` di `internal/driver/splitter.go` (lihat `RD-28` & plan_shared.md) yang mengikuti spesifikasi `sdssplitargs` milik `redis-cli` ditambah `\uXXXX` dari `JSON.stringify`:
     - Di dalam `"..."` (double quotes): dukung `\n` (`0x0a`), `\r` (`0x0d`), `\t` (`0x09`), `\b` (`0x08`), `\a` (`0x07`), `\\`, `\"`, `\xHH` (2 digit hex → 1 byte mentah pada `bytes.Buffer` agar binary-safe!), dan `\uXXXX` (4 digit hex UTF-8, termasuk pasangan surrogate UTF-16).
     - Di dalam `'...'` (single quotes): sesuai `redis-cli`, hanya `\'` dan `\\` yang di-unescape; karakter lain seperti `\n` tetap literal `\n`.
     - Lacak `hadQuote = true` saat membuka kutip sehingga `""` dan `''` menghasilkan elemen string kosong `""` di slice hasil.
     - Kembalikan error eksplisit bila tanda kutip tidak ditutup sampai akhir baris (`unclosed quote in Redis command`), bukan diam-diam menelan argumen.
  2. Ubah `ParseRedisCommandArgs` di `internal/driver/redis/redis.go` agar memanggil `driver.ParseRedisArgs` dan mengembalikan error pada `Execute` bila ada kutip tidak tertutup.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestParseRedisCommandArgs_EscapesAndEmpty`:
    - `SET "k" ""` → `["SET", "k", ""]`
    - `SET "k" "{\n\t\"a\": 1\r\n}"` → argumen ke-3 sama persis dengan `"{\n\t\"a\": 1\r\n}"`
    - `SET "bin" "\x00\xff\x41"` → argumen ke-3 berisi 3 byte `[]byte{0x00, 0xff, 'A'}` (`"\x00\xffA"`)
    - `SET "uni" "\u001b\u2713"` → `"\x1b✓"`
    - `SET 'raw' 'a\nb\'c'` → `"a\\nb'c"`
    - `SET "unclosed` → mengembalikan error kutip tidak tertutup.
- **Kriteria selesai**:
  - [ ] Prettify JSON di `RedisAddKeyModal` menyimpan JSON valid dengan newline asli.
  - [ ] Menyimpan string kosong `""` berhasil di `RedisAddKeyModal` dan Query Console.
  - [ ] Byte biner `\xHH` tetap utuh tanpa rusak oleh konversi `[]rune` UTF-8.

### RD-04 — Pencemaran pool koneksi (`r.client.Conn()`) akibat `SELECT`/`MULTI`/`AUTH` dan kegagalan `SELECT 0` pada Redis Cluster / Cloud proxy
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/redis/redis.go:17-39` (`RedisDriver`), `:79-84` (`ListObjects`), `:155-160` (`GetTableStructure`), `:267-272, 346-394` (`Execute`), `:1110-1115` (`ApplyChanges`).
  - `github.com/redis/go-redis/v9@v9.23.0/redis.go:2679-2696` (`Client.Conn()` vs `Client.EphemeralConn()`).
- **Masalah**:
  1. `ListObjects`, `GetTableStructure`, `Execute`, dan `ApplyChanges` semuanya meminjam koneksi via `conn := r.client.Conn(); defer conn.Close()` lalu menjalankan `conn.Select(ctx, dbNum)`. Sesuai kontrak `go-redis/v9` (`redis.go:2679-2683`), `conn.Close()` **mengembalikan soket tersebut ke pool bersama tanpa me-reset state sesi**!
  2. Jika user menjalankan `MULTI` tanpa `EXEC`/`DISCARD` di Query Console, soket dikembalikan ke pool dalam keadaan mengantre transaksi (`MULTI`). Operasi berikutnya dari Explorer atau DataGrid yang kebetulan mendapat soket tersebut akan menerima balasan `+QUEUED` (bukan hasil sebenarnya): terverifikasi `ApplyChanges` membatalkan edit dengan error aneh `cannot overwrite QUEUED key "..."`, atau perintah `LSET`/`EXPIRE` menganggap `+QUEUED` sukses lalu baru tereksekusi saat tab lain menjalankan `EXEC`! Demikian pula `AUTH <user_lain>`, `CLIENT TRACKING`, `READONLY`, atau `SUBSCRIBE` meracuni koneksi pool.
  3. Memanggil `conn.Select(ctx, dbNum)` tanpa syarat bahkan saat `dbNum == 0` membuat DHub **selalu gagal terhubung/membaca data** pada endpoint Redis Cluster (`ERR SELECT is not allowed in cluster mode`), Upstash, Redis Cloud single-DB, dan user ACL yang tidak diberi izin `@admin`/`+select`! (Sebagai perbandingan, `go-redis` sendiri sengaja **tidak** mengirim `SELECT` saat `Options.DB == 0`).
  4. Bila user mengetik `SELECT 2` di Query Console pada satu eksekusi lalu mengetik `GET k` pada eksekusi berikutnya, `Execute` selalu menimpa kembali dengan `conn.Select(ctx, ParseDB(req.Database))` di awal fungsi sehingga `SELECT 2` milik user hilang.
- **Dampak**: Korupsi/antrean perintah lintas fitur akibat kebocoran `MULTI`/`AUTH`/`SELECT` di pool, serta ketidakmampuan memakai DHub sama sekali pada Redis Cluster dan layanan cloud Redis populer.
- **Cara reproduksi** (Terverifikasi):
  1. Buka Query Console (`PoolSize` terbatas) dan jalankan `MULTI` (tanpa `EXEC`).
  2. Buka DataGrid atau jalankan `ApplyChanges` → perintah masuk ke antrean `QUEUED` milik sesi sebelumnya dan gagal dengan `cannot overwrite QUEUED key` atau tertahan tanpa tereksekusi!
  3. Hubungkan DHub ke node Redis Cluster atau user ACL dengan `ACL SETUSER u on >p ~* +@read -select`, lalu perluas `db0` di Explorer → `ListObjects` langsung gagal karena `conn.Select(ctx, 0)` ditolak server.
- **Langkah perbaikan**:
  1. Ganti satu `client *redis.Client` di `RedisDriver` dengan cache client per indeks database yang thread-safe:
     ```go
     type RedisDriver struct {
         mu       sync.Mutex
         baseOpts *redis.Options
         readOnly bool
         clients  map[int]*redis.Client // key: db index (0, 1, ...)
         tabDB    map[string]int        // opsional: melacak SELECT <n> per TabID
     }

     func (r *RedisDriver) clientForDB(dbNum int) *redis.Client {
         r.mu.Lock()
         defer r.mu.Unlock()
         if c, ok := r.clients[dbNum]; ok {
             return c
         }
         cp := *r.baseOpts
         cp.DB = dbNum // go-redis otomatis melewati SELECT saat DB == 0!
         c := redis.NewClient(&cp)
         if r.readOnly {
             c.AddHook(readOnlyRedisHook{})
         }
         r.clients[dbNum] = c
         return c
     }
     ```
     Saat `Close()`, tutup semua client di `r.clients`.
  2. Di `ListObjects`, `GetTableStructure`, dan `ApplyChanges`, gunakan langsung `cli := r.clientForDB(dbNum)` (tidak perlu `Conn()` maupun `conn.Select` manual sama sekali!). Pipelining `cli.Pipeline()` langsung berjalan aman pada pool khusus DB tersebut.
  3. Di `Execute`:
     - Untuk pseudo-SQL (`SELECT *`, `SELECT COUNT(*)`), gunakan `r.clientForDB(dbNum)`.
     - Untuk eksekusi skrip perintah CLI mentah: periksa apakah skrip mengandung perintah pengubah state koneksi (`MULTI`, `EXEC`, `DISCARD`, `WATCH`, `UNWATCH`, `SELECT`, `AUTH`, `HELLO`, `CLIENT`, `RESET`) atau perintah blocking/streaming berbahaya (`SUBSCRIBE`, `PSUBSCRIBE`, `SSUBSCRIBE`, `MONITOR`, `SYNC`, `PSYNC` — tolak `MONITOR`/`SYNC`/`SUBSCRIBE` di Query Console biasa dengan pesan mengarahkan ke Pub/Sub panel `RD-21`).
     - Bila skrip mengandung perintah stateful (`MULTI`..`EXEC`, `SELECT`, dll.), jalankan seluruh batch di atas **`cli.EphemeralConn()`** (`defer conn.Close()`, fitur bawaan `go-redis/v9.23.0` yang membuang soket dari pool saat selesai sehingga **tidak pernah mencemari pool**!). Bila batch berakhir masih di dalam `MULTI` tanpa `EXEC`/`DISCARD`, tambahkan informasi peringatan pada hasil bahwa koneksi ephemeral ditutup dan transaksi yang belum di-`EXEC` otomatis dibatalkan oleh Redis.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestNoSelectSentForDB0`: hubungkan ke mock server yang mengembalikan `-ERR SELECT is not allowed in cluster mode` untuk setiap perintah `SELECT`. Panggil `ListObjects(ctx, "db0", "db0")`, `GetTableStructure`, `Execute("GET foo")`, dan `ApplyChanges` pada `"db0"` → semuanya **sukses** tanpa pernah mengirim `SELECT`.
  - `TestMultiWithoutExecDoesNotPoisonPool`: pada `PoolSize: 1`, jalankan `Execute("MULTI")` lalu panggil `ApplyChanges` (`SET k v`) dan `ListObjects` → operasi berikutnya berjalan di koneksi bersih (bukan `+QUEUED`).
  - `TestBlockingMonitorAndSubscribeRejectedInConsole`: `Execute("MONITOR")` dan `Execute("SUBSCRIBE ch")` langsung mengembalikan pesan error ramah tanpa menggantung koneksi.
- **Kriteria selesai**:
  - [ ] Koneksi ke `db0` tidak pernah mengirim `SELECT 0`.
  - [ ] Tiap DB (`db0`, `db1`, dst.) memiliki pool terisolasi tanpa `conn.Select` manual pada koneksi bersama.
  - [ ] `MULTI` tanpa `EXEC` atau `AUTH` di Query Console tidak pernah merusak operasi lain.

### RD-05 — Kehilangan/korupsi data di `ApplyChanges`: hapus baris Stream/JSON menghapus seluruh key (`DEL`), hapus List non-atomik, dan presisi `PTTL` hilang
- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/redis/redis.go:599-608, 771-781` (`executeTableQuery`, `executeKeysListQuery`)
  - `internal/driver/redis/redis.go:1043-1106` (`parseRedisTTL`)
  - `internal/driver/redis/redis.go:1207-1348` (`ApplyChanges`)
- **Masalah**:
  1. **Hapus 1 baris Stream atau JSON menghancurkan seluruh key**: `executeTableQuery` (`:563-590, 616`) menandai key `stream` (`PrimaryKeys: ["id"]`) dan `ReJSON-RL`/`json` (`PrimaryKeys: ["path"]`) sebagai `IsEditable: true`. Tetapi pada `ApplyChanges` (`case "delete"`, `:1303-1346`), hanya `PrimaryKey["field"]`, `PrimaryKey["index"]`, dan `PrimaryKey["member"]` yang ditangani. Untuk `stream` (`PrimaryKey["id"]`) dan `json` (`PrimaryKey["path"]`), kode masuk ke cabang `else:` (`:1341: conn.Del(ctx, targetKey)`) dan mengirim **`DEL <nama_key>`** — menghapus seluruh Stream beserta ribuan pesan & consumer group-nya, bukan satu entry `XDEL`!
  2. **Hapus elemen List berdasarkan index tidak atomik & salah saat multi-delete**: `redis.go:1315-1322` menjalankan dua perintah terpisah (`LSET key idx "__dhub_del_<ns>__"` diikuti `LREM key 1 sentinel`). Jika ada `LPUSH`/`LPOP` konkuren dari aplikasi di antara dua perintah tersebut, `LSET` menimpa elemen lain! Selain itu jika user menghapus index `1` dan `3` sekaligus dalam satu submit, setelah index `1` dihapus panjang list berkurang 1 sehingga penghapusan kedua pada index `3` menghapus elemen yang awalnya berada di index `4`!
  3. **Rename member Set/ZSet berisiko menghilangkan data**: `redis.go:1207-1225` menghapus member lama (`ZREM`/`SREM`) sebelum menambah member baru (`ZADD`/`SADD`) tanpa transaksi `TxPipelined`.
  4. **Presisi TTL milidetik hilang & durasi `< 1s` berubah menjadi `PERSIST` (abadi)**:
     - `executeKeysListQuery` (`:779`) membulatkan TTL ke detik (`dur.Round(time.Second)`). Key dengan sisa hidup `400ms` ditampilkan `"0s"`.
     - Jika nilai `"0s"` atau `"500ms"` masuk ke `ApplyChanges`: di `parseRedisTTL` (`:1052`), `"0"` diklasifikasikan `isPersist = true` (menjalankan `PERSIST` sehingga key tidak pernah kedaluwarsa!), sedangkan di `GenerateDMLPreview` (`:1025`) `int64((500*time.Millisecond).Seconds())` menghasilkan `EXPIRE key 0` (**yang di Redis langsung menghapus key seketika!**).
     - Saat mengedit `value` dan `ttl` bersamaan pada String (`:1274` dan `:1281`), driver menjalankan `SET key val exp` lalu menjalankan `EXPIRE key dur` sekali lagi (redundan).
- **Dampak**: Kehilangan seluruh Redis Stream saat menghapus satu pesan, penghapusan elemen List yang salah pada sistem aktif, dan key yang tidak sengaja terhapus (`EXPIRE 0`) atau menjadi permanen (`PERSIST`).
- **Cara reproduksi** (Terverifikasi):
  1. Buat Stream `XADD mystream 1-0 a 1` dan `XADD mystream 2-0 a 2`. Buka `mystream` di DataGrid, hapus baris `1-0`, klik Submit → `ApplyChanges` mengirim `DEL mystream`, seluruh stream hilang (`EXISTS mystream` = 0).
  2. Buat List `[a, b, c, d]`, tandai hapus baris index `1` (`b`) dan index `2` (`c`), klik Submit → yang terhapus adalah `b` dan `d` (`c` tersisa!).
  3. Preview perubahan TTL `"500ms"` menghasilkan `EXPIRE mykey 0` yang bila dijalankan menghapus `mykey`.
- **Langkah perbaikan**:
  1. Di `ApplyChanges` (`case "delete"`):
     - Periksa `idVal, okID := c.PrimaryKey["id"]` ketika `isSingleKeyView`: jalankan `conn.XDel(ctx, targetKey, fmt.Sprint(idVal))`!
     - Periksa `pathVal, okPath := c.PrimaryKey["path"]` ketika `isSingleKeyView`: bila `path == "$"`, tolak penghapusan root lewat hapus baris (minta user memakai Delete Key) atau konfirmasi; untuk sub-path jalankan `conn.Do(ctx, "JSON.DEL", targetKey, fmt.Sprint(pathVal))`.
     - Jangan pernah jatuh ke `conn.Del(ctx, targetKey)` ketika `isSingleKeyView && kType != "string"` kecuali `c.PrimaryKey["key"]` memang dikirim secara eksplisit!
  2. Untuk penghapusan elemen List berdasarkan index:
     - Kumpulkan semua perubahan `delete` pada List yang sama, **urutkan index secara menurun (`DESC`, mis. 3 lalu 1)** agar pergeseran posisi tidak menggeser elemen di depannya!
     - Jalankan penghapusan secara **atomik** menggunakan satu Lua script via `EVAL` (dengan verifikasi opsional nilai asli bila tersedia di `PrimaryKey` atau token unik CSPRNG di dalam Lua):
       ```lua
       -- KEYS[1] = list key, ARGV[1] = index, ARGV[2] = unique_token
       redis.call('LSET', KEYS[1], tonumber(ARGV[1]), ARGV[2])
       return redis.call('LREM', KEYS[1], 1, ARGV[2])
       ```
       Karena Lua dieksekusi atomik oleh Redis, tidak mungkin ada `LPOP`/`LPUSH` dari klien lain di antara `LSET` dan `LREM`! (Sediakan fallback `MULTI`/`EXEC` bila server menonaktifkan `EVAL`.)
  3. Bungkus rename member Set (`SREM`+`SADD`) dan ZSet (`ZREM`+`ZADD`) menggunakan `cli.TxPipelined` (`MULTI`/`EXEC`).
  4. Gunakan `PTTL` dan `PEXPIRE` (`time.Millisecond`) saat membaca dan menulis TTL sub-menit:
     - Di `parseRedisTTL`, jangan jadikan `"0"` sebagai `isPersist`; kembalikan error untuk TTL `<= 0` kecuali kata eksplisit `"no ttl"`, `"persist"`, `"none"`, `"-1"`.
     - Di `GenerateDMLPreview`, gunakan `PEXPIRE <key> <ms>` bila `dur % time.Second != 0` atau `dur < time.Second`, dan gunakan `SET <key> <val> KEEPTTL` pada update string tanpa perubahan TTL agar akurat sesuai perilaku `ApplyChanges`.
     - Hindari menjalankan `EXPIRE` kedua bila `SET` di baris sebelumnya sudah menyertakan `exp`.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestApplyChangesStreamDeleteUsesXDel`: hapus baris `PrimaryKey{"id": "1-0"}` pada `mystream` → mengirim `XDEL mystream 1-0`, bukan `DEL mystream`.
  - `TestApplyChangesListMultiDeleteDescendingAndAtomic`: list `["a","b","c","d"]`, hapus index `1` dan `2` dalam satu panggilan `ApplyChanges` → hasil akhir `["a","d"]` dan dieksekusi atomik.
  - `TestParseAndPreviewSubSecondTTL`: input `"500ms"` → `dur = 500ms, isPersist = false`, preview menghasilkan `PEXPIRE mykey 500` (bukan `EXPIRE mykey 0`).
- **Kriteria selesai**:
  - [ ] Menghapus baris pada Stream/JSON tidak pernah memanggil `DEL` pada key induk.
  - [ ] Multi-delete pada List menghapus elemen yang tepat secara atomik.
  - [ ] TTL milidetik menggunakan `PEXPIRE` dan update String menampilkan `KEEPTTL` di preview.

### RD-06 — Backup & Restore Redis rusak: `redis-cli --rdb` abaikan ACL/TLS, gagal di Cloud Redis, dan file `.rdb` ditolak oleh Restore DHub sendiri
- **Kategori / Prio / Effort**: BUG / P0 / L
- **Lokasi**:
  - `internal/services/schema_backup_service.go:52-74` (`withSSHTunnel`), `:965-991` (`BackupDatabase` cabang `"redis"`), `:1503-1527` (`RestoreDatabase` cabang `"redis"`).
  - `internal/services/backup_tools.go:88-90, 180-186, 211`.
  - `frontend/src/components/layout/DatabaseExplorer.tsx:6464` (menyembunyikan menu Backup/Restore pada database Redis).
- **Masalah**:
  1. **Dead-end Backup → Restore**: `BackupDatabase` hanya menghasilkan file `.rdb` melalui `redis-cli --rdb` (`schema_backup_service.go:978`), tetapi `RestoreDatabase` (`:1504-1505`) langsung menolak semua file `.rdb`! User tidak dapat memulihkan backup yang baru saja mereka buat di DHub.
  2. **`redis-cli --rdb` mengabaikan konfigurasi koneksi & ditolak layanan Cloud**:
     - Tidak menyertakan `--user <conn.Username>` (gagal `WRONGPASS` untuk user ACL Redis 6+).
     - Tidak menyertakan `--tls`, `--cacert`, `--cert`, `--key`, `--insecure` saat `conn.SSLMode` aktif.
     - `withSSHTunnel` (`:65`) memakai `RemotePort: conn.Port` tanpa `resolveSSHRemoteTarget` (gagal bila `Port == 0`, lihat `RD-13` & plan_shared.md).
     - `--rdb` memakai perintah replikasi internal `SYNC` yang dinonaktifkan di AWS ElastiCache, GCP Memorystore, Azure Cache, Upstash, dan Redis Cloud, serta mem-backup seluruh instance (bukan `database` `dbN` atau daftar key yang dipilih).
  3. **Restore `.redis`/`.txt` tidak aman untuk file besar & menelan error**:
     - `os.ReadFile(filePath)` (`:1507`) memuat seluruh file ke memori sekaligus.
     - `drv.Execute` (`:1515`) hanya menyimpan error dari perintah **terakhir** ke `res.Error` (`redis.go:393, 402`). Jika perintah ke-1 sampai ke-999 gagal tetapi perintah ke-1000 (`PING` atau `SET` terakhir) sukses, `res.Error == ""` dan `RestoreDatabase` melaporkan **"Database restored successfully"**!
  4. Di UI (`DatabaseExplorer.tsx:6464`), menu Backup/Restore disembunyikan dengan `contextMenu.connection.driver !== 'redis'`, sehingga fitur tersebut bahkan tidak bisa diakses dari klik kanan database.
- **Dampak**: Fitur Backup & Restore untuk Redis praktis tidak dapat dipakai end-to-end, gagal pada koneksi TLS/ACL/Cloud, dan berisiko melaporkan sukses palsu saat restore gagal di tengah jalan.
- **Cara reproduksi**:
  1. Panggil `BackupDatabase` pada koneksi Redis lokal → menghasilkan `db0_backup_....rdb`.
  2. Panggil `RestoreDatabase` dengan file `.rdb` tersebut → langsung ditolak error *"binary .rdb snapshots cannot be restored over the Redis protocol"*.
  3. Buat file `bad.redis` berisi `SET_SALAH foo bar\nSET ok 1` lalu jalankan `RestoreDatabase` → mengembalikan pesan sukses padahal baris pertama gagal!
- **Langkah perbaikan**:
  1. Tambahkan metode native portabel di `RedisDriver` (`internal/driver/redis/backup.go` baru):
     - **`BackupKeysPortable(ctx, database, w io.Writer, opts, onProgress)`**: iterasi `SCAN` (dengan filter key bila `TableSelection == "include"`/`"exclude"`), lalu per batch 200 key jalankan pipeline `PTTL` + `DUMP`. Tulis header metadata + satu baris JSON per key (`.rdump` / `.jsonl`, mendukung kompresi `.gz`):
       ```json
       {"dhub_redis_dump":1,"db":"db0","created_at":"2026-11-27T00:00:00Z"}
       {"k":"dXNlcjoxMDAx","pttl":3599120,"d":"AAx...base64_dump_payload..."}
       ```
       (`DUMP` + `RESTORE` bekerja 100% di AWS ElastiCache, Memorystore, Upstash, Redis Cloud, mendukung **semua** tipe data termasuk String biner, Hash, List, Set, ZSet, Stream beserta metadata, HyperLogLog, Bitmap, melewati SSH tunnel & TLS milik `RedisDriver`, dan tidak membutuhkan instalasi `redis-cli`!).
     - **`RestoreKeysPortable(ctx, database, r io.Reader, replace bool, onProgress)`**: baca `.rdump` (atau `.rdump.gz`) secara streaming (`bufio.Scanner` dengan buffer 64 MB), jalankan pipeline `RESTORE <key_bytes> <ttl_ms> <dump_bytes> REPLACE` per 100 key (untuk `pttl < 0`, kirim `ttl = 0`), dan **hentikan/laporkan error segera** bila ada satu pun perintah yang gagal.
  2. Untuk restore skrip teks `.redis`/`.txt`: streaming baris demi baris dalam batch, periksa `stmtRes.Error` pada **setiap** `res.Results` (bukan hanya `res.Error` terakhir!), dan gagal segera bila ada statement error.
  3. Pertahankan opsi format sekunder `"rdb"` (hanya saat `redis-cli` tersedia dan user memilih RDB snapshot): teruskan `--user`, `--tls`, `--cacert`, `--cert`, `--key`, `--insecure`, serta beri keterangan jelas di UI bahwa `.rdb` adalah snapshot level server, sedangkan `.rdump` (default) bisa di-backup & di-restore langsung dari DHub.
  4. Di `DatabaseExplorer.tsx:6464`, aktifkan kembali menu Backup & Restore untuk `redis` (sembunyikan Restore bila `conn.isReadOnly`), dan di `GetDefaultBackupPath` gunakan ekstensi `.rdump` untuk driver `redis`.
- **Test yang harus ditambah**:
  - `TestRedisPortableBackupAndRestoreRoundTrip`: backup key String biner `[]byte{0, 255}`, Hash, ZSet, Stream, dan key dengan `PTTL` → flush DB → restore `.rdump.gz` → semua key, tipe, isi biner, dan TTL kembali utuh.
  - `TestRedisScriptRestoreFailsOnMiddleError`: restore skrip `INVALIDCMD\nSET k v` → `RestoreDatabase` wajib mengembalikan error (bukan sukses).
- **Kriteria selesai**:
  - [ ] Backup `.rdump` / `.rdump.gz` berjalan tanpa perlu `redis-cli` eksternal, mendukung TLS/SSH/ACL/Cloud, dan bisa di-restore kembali via DHub.
  - [ ] Error di tengah skrip restore tidak pernah tertelan oleh kesuksesan perintah terakhir.
  - [ ] Menu Backup & Restore muncul pada klik kanan database Redis (Restore disembunyikan saat Read-Only).

### RD-07 — Balasan RESP3 (`map[any]any`, `float64`, `*big.Int`, nested slice) rusak di `formatRedisResult` (`HGETALL` & `CONFIG GET` tampil `"map[...]"`)
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:831-909` (`formatRedisResult`)
  - `github.com/redis/go-redis/v9@v9.23.0/options.go:685-687` & `internal/proto/reader.go:349-365, 451-488`
- **Masalah**:
  `go-redis/v9` secara default menggunakan `Protocol: 3` (RESP3). Pada Redis 6.0+, Redis 7.x, dan Valkey, perintah `conn.Do(ctx, "HGETALL", "k").Result()`, `CONFIG GET *`, `XINFO STREAM`, `ACL GETUSER`, `HELLO`, dan `MEMORY STATS` mengembalikan tipe Go **`map[any]any`** (dari `RespMap`), `ZSCORE`/`INCRBYFLOAT` mengembalikan **`float64`** (`RespFloat`), dan `RespBigInt` mengembalikan `*big.Int`. Namun `formatRedisResult` hanya menangani `string`, `int64`, `bool`, `[]any`, dan `map[string]string` (dengan urutan iterasi map yang tidak diurutkan!). Akibatnya semua balasan RESP3 Map jatuh ke `default:` dan menghasilkan 1 baris teks `"map[field1:val1 field2:val2]"`. Selain itu balasan nested `[]any` seperti `SCAN 0` (`[cursor, [k1, k2]]`), `XRANGE`, atau `SLOWLOG GET` hanya diformat dengan `fmt.Sprintf("%v", item)` sehingga list key menyatu dalam satu baris `[k1 k2 ...]`.
- **Dampak**: Menjalankan `HGETALL`, `CONFIG GET`, `XINFO`, atau `SCAN` di Query Console pada hampir semua server Redis modern (6.0+) menghasilkan tampilan mentah Go `"map[...]"` yang sulit dibaca dan tidak bisa disalin per kolom.
- **Cara reproduksi** (Terverifikasi):
  1. Hubungkan DHub ke Redis 6+ / 7+ (RESP3 aktif otomatis).
  2. Jalankan `HSET user:1 name Alice age 30` lalu `HGETALL user:1` di Query Console.
  3. Grid hanya menampilkan 1 kolom `Result` dengan 1 sel `"map[age:30 name:Alice]"`, bukan tabel 2 kolom `Key | Value`.
- **Langkah perbaikan**:
  1. Tambahkan `case map[any]any:` pada `formatRedisResult` (serta urutkan key secara alfabetis baik di `map[any]any` maupun `map[string]string` agar hasil deterministik!):
     ```go
     case map[any]any:
         keys := make([]string, 0, len(v))
         strMap := make(map[string]any, len(v))
         for k, val := range v {
             ks := fmt.Sprint(k)
             keys = append(keys, ks)
             strMap[ks] = val
         }
         sort.Strings(keys)
         rows := make([][]any, 0, len(keys))
         for _, k := range keys {
             rows = append(rows, []any{k, formatNestedRedisValue(strMap[k])})
         }
         return []driver.ColumnMeta{
             {Name: "Key", DataType: "string"},
             {Name: "Value", DataType: "string"},
         }, rows, int64(len(rows)), ""
     ```
  2. Tambahkan `case float64:` (dengan penanganan `math.IsInf`/`math.IsNaN` menjadi `"+inf"`/`"-inf"`/`"nan"` agar aman di JSON, lihat `RD-26`) dan `case *big.Int:` (`v.String()`).
  3. Tambahkan fungsi `formatNestedRedisValue(v any) string` yang memformat slice/map bersarang sebagai JSON rapi (`json.Marshal`), serta tangani khusus pola `SCAN`/`HSCAN`/`SSCAN`/`ZSCAN` (`len(v) == 2` di mana `v[1]` adalah `[]any`) agar menampilkan kolom `Cursor | # | Member/Key` per baris!
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestFormatRedisResult_RESP3Types`: uji `formatRedisResult` dengan `map[any]any{"b": "2", "a": int64(1)}`, `float64(3.14)`, `math.Inf(1)`, `*big.NewInt(999)`, dan hasil `SCAN` `[ "42", []any{"k1", "k2"} ]` → memverifikasi kolom `Key | Value` terurut `["a","1"]`, `["b","2"]`, float valid, dan baris `SCAN` terpecah rapi.
- **Kriteria selesai**:
  - [ ] `HGETALL` dan `CONFIG GET` menampilkan tabel `Key | Value` terurut baik pada RESP2 maupun RESP3.
  - [ ] Nilai nested (`XINFO`, `ACL GETUSER`, `SCAN`, `XRANGE`) tampil sebagai JSON/tabel rapi, bukan `map[...]`.

### RD-08 — Nama key mengandung titik `.` (mis. IP `rate:192.168.1.1`), spasi, atau `;` terpotong di `extractKeyName` dan regex pseudo-SQL
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:162` (`GetTableStructure`), `:248-262` (`selectCountRegex`, `selectStarRegex`, `extractKeyName`), `:285-327` (`Execute`), `:965` (`GenerateDMLPreview`), `:1121` (`ApplyChanges`).
  - `internal/services/export_service.go:294-295, 351-358`.
- **Masalah**:
  1. `extractKeyName` (`redis.go:253-262`) membuang semua karakter sebelum titik pertama:
     ```go
     if strings.Contains(raw, ".") {
         parts := strings.SplitN(raw, ".", 2)
         raw = parts[1]
     }
     ```
     Di Redis, titik `.` adalah karakter biasa yang sangat sering muncul pada nama key (mis. alamat IP rate-limiter `ratelimit:192.168.1.1`, domain `site:example.com`, versi `cache.v2`, file `doc.pdf`). `extractKeyName("\"ratelimit:192.168.1.1\"")` memotongnya menjadi `"168.1.1"`! Bahkan jika ada key bernama `user.keys`, `cleanTable := extractKeyName(table)` menghasilkan `"keys"`, sehingga `GetTableStructure` dan `ApplyChanges` salah mengira key tersebut adalah tampilan daftar seluruh key database!
  2. `selectStarRegex` dan `selectCountRegex` (`:249-250`) memakai pola `([^\s;]+)` yang berhenti pada spasi atau `;` pertama meskipun nama key dikutip (`SELECT * FROM "my key"` menangkap `"my` → mencari key `my`).
  3. `export_service.go:295` (`quoteIdentifier`) tidak mengutip nama key Redis saat menyusun `SELECT * FROM %s.%s` (`:355`), memperparah pemotongan pada key yang mengandung spasi atau titik.
- **Dampak**: Membuka, menghitung baris, mengekspor, atau mengedit key Redis apa pun yang mengandung `.` (seperti IP address), spasi, atau `;` membaca/menulis key yang salah atau kosong.
- **Cara reproduksi** (Terverifikasi):
  1. Jalankan `SET "ratelimit:192.168.1.1" "99"` di Redis.
  2. Klik key `ratelimit:192.168.1.1` di Explorer (yang mengeksekusi `SELECT * FROM "ratelimit:192.168.1.1"`).
  3. `extractKeyName` mengembalikan `"168.1.1"` → DataGrid tampil kosong karena key `"168.1.1"` tidak ada!
- **Langkah perbaikan**:
  1. Ubah `extractKeyName(raw, currentDB string)` agar **hanya** melepas prefix sebelum titik apabila prefix tersebut berada di **luar** tanda kutip (atau berupa segmen kutip terpisah seperti `"db0"."my.key"` / `` `db0`.`my.key` ``) **dan** cocok dengan pola nama database Redis (`^db\d+$` atau sama dengan `currentDB`):
     ```go
     // Contoh:
     //   `"db0"."rate:1.2.3.4"` -> "rate:1.2.3.4"
     //   `db0.mykey`            -> "mykey"
     //   `"rate:1.2.3.4"`       -> "rate:1.2.3.4"
     //   `rate:1.2.3.4`         -> "rate:1.2.3.4"
     ```
  2. Di `GetTableStructure`, `GenerateDMLPreview`, dan `ApplyChanges`, parameter `table` dari Wails sudah berupa nama key murni (bukan SQL!), jadi cek langsung `table == "keys" || table == "*"` tanpa memotong titik pada `table`!
  3. Ganti `selectStarRegex` dan `selectCountRegex` dengan parser token tabel yang menghormati tanda kutip `"` / `` ` `` / `'` (mis. mendukung `SELECT * FROM "my key;1"` dan opsional `WHERE ...` di belakangnya).
  4. Di `export_service.go:294`, kutip identifier `redis` dengan `"` dan escape `\"` bila nama key mengandung spasi, `;`, atau kutip (koordinasi dengan plan_shared.md).
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestExtractKeyNameWithDotsSpacesSemicolons`: uji `"ratelimit:192.168.1.1"`, `"db0"."ratelimit:192.168.1.1"`, `` `db0`.`user.keys` ``, `"my key;v1"`, dan `app.config` → semuanya menghasilkan nama key utuh tanpa terpotong.
  - `TestExecuteSelectStarOnDottedAndSpacedKey`: `SELECT * FROM "ratelimit:192.168.1.1"` dan `SELECT * FROM "my key"` mengambil nilai key yang benar dari mock server.
- **Kriteria selesai**:
  - [ ] Key dengan titik (IP, domain, `*.keys`), spasi, dan `;` dapat dibuka, diedit, dan diekspor dengan benar.

### RD-09 — Scan/Filter bar di DataGrid (`WHERE key LIKE 'user:*'`) selalu mengembalikan 0 baris untuk pola wildcard `*`
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:623-702` (`extractScanPattern`, `executeKeysListQuery`)
  - `frontend/src/components/grid/DataGrid.tsx:545-552` (`applyWhereValue`)
- **Masalah**:
  1. Saat user mengetik pola glob Redis `user:*` di Scan bar DataGrid (sesuai teks panduan UI `'Redis pattern, e.g. user:* or *session*'`), `DataGrid.tsx:551` mengubahnya menjadi `key LIKE 'user:*'`, sehingga query yang dikirim adalah `SELECT * FROM keys WHERE (key LIKE 'user:*')`.
  2. Di `executeKeysListQuery` (`redis.go:663-677`), `extractScanPattern` berhasil mengekstrak `user:*` dan `conn.Scan` mengembalikan `["user:1", "user:2"]`. Namun tepat setelah itu, blok filter in-memory di baris `682-701` mengekstrak `filterPattern` dengan `keysFilterPatternRegex` (yang hanya membuang `%`, **tidak** membuang `*` atau `?`) sehingga `filterPattern = "user:*"`, lalu menjalankan:
     ```go
     if strings.Contains(strings.ToLower(k), filterPattern) {
         filtered = append(filtered, k)
     }
     ```
     Karena `"user:1"` tidak mengandung karakter bintang literal `"user:*"`, **seluruh hasil `SCAN` terhapus dan DataGrid menampilkan 0 baris**!
  3. Di `DataGrid.tsx:547`, kondisi `!finalVal.toLowerCase().includes('key')` gagal membungkus pola nama key yang kebetulan memuat suku kata `"key"` (seperti `apikey:*`, `monkey:*`, `keyboard:*`), sehingga dikirim sebagai `WHERE (apikey:*)` yang gagal dikenali `extractScanPattern`!
  4. Selain itu, bila user ingin memfilter berdasarkan tipe (`type = 'hash'`) di Scan bar, `SCAN` Redis 6.0+ sebenarnya mendukung argumen `TYPE <type>` (`ScanType`), tetapi belum dimanfaatkan.
- **Dampak**: Fitur pencarian key utama di DataGrid (`Scan`) rusak total untuk semua pola glob standar Redis (`prefix:*`, `*:suffix`, `u?er:*`, dan `*key*`).
- **Cara reproduksi** (Terverifikasi):
  1. Tambahkan key `user:1` dan `user:2`. Buka `View Keys` pada `db0`.
  2. Ketik `user:*` di kotak Scan atas grid lalu tekan Enter.
  3. Grid menampilkan 0 baris meskipun `SCAN 0 MATCH user:*` dari server mengembalikan kedua key tersebut.
- **Langkah perbaikan**:
  1. Di `frontend/src/components/grid/DataGrid.tsx:545-552`, ganti heuristik `.includes('key')` yang rapuh dengan regex kata utuh: hanya lewati pembungkusan apabila input sudah berbentuk ekspresi kolom (`^\s*(?:key|type)\s+(?:like|match|=)/i`); selain itu selalu bungkus sebagai `key MATCH '${finalVal.replace(/'/g, "''")}'`.
  2. Di `internal/driver/redis/redis.go`:
     - Dukung juga filter `type = 'hash'` lewat `conn.ScanType(ctx, cursor, scanPattern, 500, typeFilter)` (dengan fallback ke `Scan` + filter tipe bila server Redis < 6.0 menolak `TYPE`).
     - Untuk pencocokan in-memory (case-insensitive atau saat `SCAN` mengembalikan superset), gunakan pencocok glob nyata (`matchRedisGlob(pattern, key string) bool` yang menerjemahkan `*`, `?`, `[abc]` secara benar, bukan `strings.Contains` dengan `*` literal!). Jika `scanPattern` sudah dieksekusi oleh `SCAN MATCH` secara case-sensitive sesuai perilaku asli Redis, cukup lewati filter substring yang salah tersebut.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestExecuteKeysListQueryWithGlobPatterns`: uji `SELECT * FROM keys WHERE (key LIKE 'user:*')`, `WHERE (key MATCH 'apikey:*')`, dan `WHERE (key LIKE '*session*')` terhadap mock server yang mengembalikan `["user:1", "apikey:abc", "my_session_1", "other"]` → masing-masing mengembalikan baris yang tepat (bukan 0 baris).
- **Kriteria selesai**:
  - [ ] Pola `user:*`, `*session*`, `apikey:*`, dan `u?er:[0-9]` di Scan bar mengembalikan key yang cocok.
  - [ ] Filter `type = 'hash'` berfungsi di Scan bar.

### RD-10 — Edit & tambah item pada Hash, List, Set, ZSet, JSON, Stream, dan RediSearch terkunci/rusak di DataGrid & GridToolbar
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `frontend/src/components/grid/DataGrid.tsx:358-363` (`isColumnEditable`)
  - `frontend/src/components/grid/GridToolbar.tsx:177-225` (tombol `Add Key` menggantikan `onAddRow`)
  - `internal/driver/redis/redis.go:1134-1280` (`ApplyChanges`), `internal/driver/redis/redisearch.go:428-463`
- **Masalah**:
  1. `DataGrid.tsx:358-363` membatasi kolom editable Redis secara kaku:
     ```ts
     if (isRedis) {
       if (isInsert) {
         return colNameLower === 'key' || colNameLower === 'value' || colNameLower === 'ttl';
       }
       return colNameLower === 'value' || colNameLower === 'ttl';
     }
     ```
     Akibatnya:
     - **Hash** (`field`, `value`): saat insert baris baru, kolom `field` terkunci sehingga user tidak bisa mengisi nama field! Saat update, rename nama `field` juga tidak bisa dilakukan.
     - **Set** (`member`): tidak ada satu pun kolom yang bisa diedit/ditambah!
     - **ZSet** (`member`, `score`): baik `member` maupun `score` terkunci total!
     - **RediSearch** (`_key`, atribut dokumen): semua kolom terkunci kecuali kebetulan bernama `value` atau `ttl`.
     - Pada tampilan daftar **`keys`** (`key`, `type`, `ttl`, `size`, `value`), sel `value` milik key bertipe `hash`/`list`/`set`/`zset` (yang berisi teks ringkasan `"(5 fields)"`) tetap terlihat editable di UI, lalu gagal saat Submit!
  2. `GridToolbar.tsx:177` mengganti tombol `+` (`onAddRow`) menjadi tombol **`Add Key`** (`RedisAddKeyModal`) untuk **semua** tab Redis karena hanya memeriksa `isRedis`. Ketika user membuka tab satu key Hash/List/Set/ZSet (`tableName !== 'keys'`), tidak ada tombol untuk menyisipkan field/item/member baru ke dalam key yang sedang dibuka!
  3. Untuk key `ReJSON-RL` / `json`, `ApplyChanges` belum memiliki cabang `JSON.SET`, sehingga mengedit kolom `value` gagal dengan `cannot overwrite ReJSON-RL key ... with string SET`.
- **Dampak**: Seluruh pengalaman CRUD koleksi Redis (Hash, List, Set, ZSet, JSON, RediSearch) di DataGrid lumpuh meskipun sebagian besar logika backend-nya sudah tersedia.
- **Cara reproduksi**:
  1. Buat ZSet `ZADD leaderboard 100 "alice"` dan Set `SADD tags "go"`.
  2. Buka `leaderboard` atau `tags` dari Explorer → klik dua kali sel `score` atau `member` → sel terkunci (read-only badge), dan tombol `+` di toolbar justru membuka modal "Add New Key to Redis" (key baru), bukan menambah member ke `leaderboard`/`tags`.
- **Langkah perbaikan**:
  1. Di `DataGrid.tsx` (`isColumnEditable` & `isCellEditable`):
     - Bedakan tampilan daftar `keys` (`tableName === 'keys' || tableName === '*'`) vs tampilan satu key / RediSearch index:
       - Pada tampilan `keys`: saat `isInsert`, izinkan `key`, `value`, `ttl`; saat update baris yang sudah ada, izinkan `ttl`, dan izinkan `value` **hanya** jika kolom `type` pada baris tersebut bernilai `'string'`.
       - Pada tampilan satu key / RediSearch:
         - Hash (`field`, `value`): izinkan `field` (saat insert, atau saat update dengan `HDEL`+`HSET` di backend) dan `value`.
         - List (`index`, `value`): izinkan `value` (kolom `index` otomatis saat `RPUSH`).
         - Set (`member`): izinkan `member` baik insert maupun update.
         - ZSet (`member`, `score`): izinkan `member` dan `score` baik insert maupun update.
         - JSON (`path`, `value`): izinkan `path` (saat insert) dan `value`.
         - Stream (`id`, `fields`): izinkan `id` (default `*` saat insert) dan `fields` **hanya** saat `isInsert` (karena entri Redis Stream bersifat append-only/immutable setelah ditulis; hanya bisa `XADD` dan `XDEL`!).
         - RediSearch (`_key`, ...): izinkan `_key` saat `isInsert`, tolak `score`, dan izinkan atribut lainnya.
  2. Di `GridToolbar.tsx:177`: tampilkan tombol **`Add Key`** (`onOpenRedisAddKey`) hanya ketika `isRedis && (tableName === 'keys' || tableName === '*' || !tableName)`. Ketika membuka satu key (`Hash`/`List`/`Set`/`ZSet`/`Stream`/`RediSearch`), tampilkan tombol **`Add Entry` / `+`** (`onAddRow`)!
  3. Di `internal/driver/redis/redis.go` (`ApplyChanges` & `GenerateDMLPreview`):
     - Tambahkan dukungan rename `field` Hash bila `c.Changes["field"]` berbeda dari `c.PrimaryKey["field"]` (`HSET` baru + `HDEL` lama dalam `TxPipelined`).
     - Tambahkan dukungan `ReJSON-RL`/`json`: validasi JSON lalu jalankan `conn.Do(ctx, "JSON.SET", targetKey, path, jsonStr)`.
     - Tambahkan dukungan `stream` insert (`case kType == "stream"`): parse JSON map dari `c.Changes["fields"]`, ambil ID dari `c.Changes["id"]` (default `"*"`), dan jalankan `conn.XAdd`. Tolak `update` pada baris Stream dengan pesan jelas bahwa entri Stream bersifat immutable.
- **Test yang harus ditambah**:
  - `TestApplyChangesAllCollectionTypes`: uji insert & update pada Hash (termasuk rename field), List, Set, ZSet, JSON (`JSON.SET`), dan Stream (`XADD`) terhadap mock server → seluruh perintah sesuai spesifikasi.
- **Kriteria selesai**:
  - [ ] User dapat menambah, mengedit, dan menghapus item pada Hash, List, Set, ZSet, JSON, dan RediSearch langsung dari DataGrid.
  - [ ] Stream mendukung tambah pesan (`XADD` dengan ID `*`) dan hapus pesan (`XDEL`), serta mengunci edit in-place karena sifat immutable Stream.

### RD-11 — `UserManager` Redis menampilkan nomor urut `"1"`, `"2"` sebagai username (`ACL LIST` kolom `#` vs `Value`) dan gagal hapus/ubah user
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:407-438` (`loadUsers`), `:1011-1060` (`handleDeleteUser`)
  - `internal/driver/redis/redis.go:885-892` (`formatRedisResult`)
- **Masalah**:
  `ACL LIST` mengembalikan slice string `[]any{"user default on ...", "user alice on ..."}`. Di `formatRedisResult` (`redis.go:885-892`), setiap balasan `[]any` dibungkus menjadi 2 kolom `[#, Value]`, yaitu baris `[1, "user default on ..."]`, `[2, "user alice on ..."]`. Namun `UserManager.tsx:423` mengambil `r[0]` (indeks angka `1`, `2`), bukan `r[1]`! Akibatnya:
  - `line` bernilai `"1"`, `parts` = `["1"]`, `uname` = `parts[1] || line` = **`"1"`**!
  - Seluruh daftar user Redis tampil sebagai `"1"`, `"2"`, `"3"`, status `off`/`+@all` tidak terbaca, ganti password menjalankan `ACL SETUSER 1 >...` (membuat user sampah bernama `"1"`!), dan hapus user menjalankan `ACL DELUSER 1`.
  - Selain itu `handleDeleteUser` tidak memblokir penghapusan akun bawaan `"default"` (yang selalu ditolak Redis dengan `ERR The 'default' user cannot be removed`).
- **Dampak**: Manajemen user ACL Redis rusak 100% dan dapat membuat user ACL baru bernama `"1"`, `"2"` secara tidak sengaja saat admin mencoba mengganti password.
- **Cara reproduksi**:
  1. Klik kanan koneksi Redis 6+/7+ di Explorer → **Manage Users & Permissions...**.
  2. Tabel user menampilkan user bernama `1` (bukan `default`).
- **Langkah perbaikan**:
  1. Di `UserManager.tsx:423`: ambil kolom nilai dengan aman:
     ```ts
     const line = String((r.length >= 2 ? r[1] : r[0]) ?? '');
     // Format resmi Redis ACL LIST: "user <username> <on|off> <flags...>"
     const match = line.match(/^user\s+(\S+)\s+(.*)$/);
     const uname = match ? match[1] : (line.split(/\s+/)[1] || line);
     const restTokens = (match ? match[2] : line).split(/\s+/);
     ```
  2. Di `handleDeleteUser` (`:1013`), tambahkan proteksi `if (connection.driver === 'redis' && u.username === 'default') { alertError('Cannot delete built-in Redis "default" user.'); return; }`.
  3. Di `handleCreateUser` (`:685`), sertakan `&*` untuk kompatibilitas default Pub/Sub Redis 7.0+ (atau sesuai opsi channel di `RD-24`), dan gunakan `quoteRedisArg` dari `RD-02`.
- **Test yang harus ditambah**:
  - Ekstrak fungsi murni `parseRedisAclListRows(rows: any[][]): DatabaseUser[]` dan tambahkan unit test dengan input `[[1, "user default on nopass ~* &* +@all"], [2, "user reader off #abc ~cache:* +@read -@write"]]` → menghasilkan `[{username: "default", isLocked: false, isSuperuser: true}, {username: "reader", isLocked: true, isSuperuser: false}]`.
- **Kriteria selesai**:
  - [ ] Daftar user ACL menampilkan nama user, status aktif/nonaktif, dan ringkasan aturan yang akurat.
  - [ ] User `default` terlindungi dari aksi Delete.

### RD-12 — `ListDatabases` dan UI memaksa hardcoded `db0`–`db15`: error pada Redis Cluster / Cloud single-DB dan memotong `databases > 16`
- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/redis/redis.go:65-71` (`ListDatabases`)
  - `frontend/src/App.tsx:1986-1990`
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1572-1584, 1709-1721, 3145-3151`
- **Masalah**:
  1. `RedisDriver.ListDatabases` mengembalikan hardcoded `db0`..`db15` tanpa memeriksa konfigurasi server. Lebih buruk lagi, `App.tsx:1987-1989` mem-bypass pemanggilan `SchemaService.GetDatabases(c.id)` untuk Redis dan langsung mengisi store dengan `db0`..`db15`!
  2. Pada **Redis Cluster**, **Upstash**, **Redis Cloud**, **ElastiCache Serverless**, atau instance dengan `databases 1`, hanya `db0` yang valid. Menampilkan `db1`–`db15` menyebabkan setiap klik pada node tersebut menghasilkan error `ERR DB index is out of range` atau `ERR SELECT is not allowed in cluster mode`.
  3. Sebaliknya, pada instance Redis dengan `databases 32` atau `64` di `redis.conf`, database `db16` ke atas tidak pernah muncul di Explorer maupun dropdown console.
- **Dampak**: Error konstan di Explorer pada layanan Cloud/Cluster Redis, dan ketidakmampuan mengakses `db16+` pada konfigurasi kustom.
- **Cara reproduksi**:
  1. Jalankan Redis dengan `--databases 4` (atau Redis Cluster).
  2. Buka koneksi di DHub → Explorer tetap menampilkan `db0` s/d `db15`. Klik `db4` → gagal dengan `ERR DB index is out of range`.
- **Langkah perbaikan**:
  1. Di `internal/driver/redis/redis.go` (`ListDatabases`):
     - Jalankan `INFO server` + `INFO keyspace` (1 panggilan `r.clientForDB(0).Info(ctx, "server", "keyspace")`).
     - Bila `redis_mode:cluster` terdeteksi, langsung kembalikan `[]string{"db0"}`.
     - Coba baca jumlah DB dari `CONFIG GET databases` (`r.clientForDB(0).ConfigGet(ctx, "databases").Result()`). Bila berhasil dan `n > 0` (batasi wajar mis. `min(n, 256)`), kembalikan `db0`..`db(n-1)`.
     - Bila `CONFIG GET` dinonaktifkan oleh cloud/ACL (`NOPERM` / `unknown command`): periksa indeks tertinggi di `INFO keyspace` (`dbN:keys=...`), lalu uji apakah multi-DB diizinkan dengan satu koneksi ephemeral `SELECT 1`: bila `SELECT 1` gagal (`out of range` / `not allowed`), kembalikan hanya `[]string{"db0"}`; bila berhasil, kembalikan `max(16, maxKeyspaceDB+1)`.
  2. Di `frontend/src/App.tsx:1986-1998` dan `DatabaseExplorer.tsx:1572-1584, 1709-1721, 3145-3151`: hapus pemaksaan hardcoded 16 DB! Panggil `SchemaService.GetDatabases(c.id)` sama seperti driver lain, dan gunakan `['db0']` hanya sebagai fallback sementara sebelum respons backend tiba.
  3. Opsional bernilai tinggi: sertakan ringkasan jumlah key dari `INFO keyspace` pada label/badge samping `db0 (1.240)` di Explorer agar user langsung tahu DB mana yang berisi data tanpa membuka satu per satu.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestListDatabases_ClusterMode`: mock `INFO` mengembalikan `redis_mode:cluster` → `ListDatabases` = `["db0"]`.
  - `TestListDatabases_CustomCount`: mock `CONFIG GET databases` mengembalikan `["databases", "4"]` → `["db0","db1","db2","db3"]`.
  - `TestListDatabases_CloudConfigDisabledSingleDB`: `CONFIG GET` mengembalikan `-NOPERM`, `SELECT 1` mengembalikan `-ERR DB index is out of range` → `["db0"]`.
- **Kriteria selesai**:
  - [ ] Redis Cluster dan Cloud single-DB hanya menampilkan `db0`.
  - [ ] Server dengan `databases N` menampilkan tepat `db0`..`db(N-1)`.

### RD-13 — SSH tunnel gagal bila port Redis dikosongkan (`resolveSSHRemoteTarget` tidak menangani `redis` → port `0`)
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - Kode bersama: `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`) dan `internal/services/schema_backup_service.go:52-74` (`withSSHTunnel`) — lihat plan_shared.md.
- **Masalah**:
  Di `createDriver` (`session_manager.go:415-417`), port kosong (`port <= 0`) otomatis di-fallback ke `6379`. Namun ketika `cfg.SSHEnabled == true`, `TestConnection` dan `connect` memanggil `resolveSSHRemoteTarget(cfg)` terlebih dahulu (`:107, 143, 255`). Fungsi `resolveSSHRemoteTarget` memiliki fallback port untuk `postgres`, `qdrant`, `clickhouse`, `elasticsearch`, dan `mongodb`, tetapi **lupa menangani `redis` (serta URI `redis://` / `rediss://`)**! Akibatnya `remotePort` bernilai `0`, dan SSH tunnel gagal melakukan forwarding ke `remoteHost:0`. Hal serupa terjadi di `withSSHTunnel` pada `schema_backup_service.go:65`.
- **Dampak**: Koneksi Redis melalui SSH Tunnel (maupun URI `redis://host/0` lewat SSH) gagal terhubung apabila field Port dikosongkan / mengandalkan default `6379`.
- **Cara reproduksi**:
  1. Buat konfigurasi `ConnectionConfig{Driver: "redis", Host: "10.0.0.5", Port: 0, SSHEnabled: true, ...}` (atau `Host: "redis://10.0.0.5/0"`).
  2. Panggil `resolveSSHRemoteTarget(cfg)` → mengembalikan `("10.0.0.5", 0)` atau `("redis://10.0.0.5/0", 0)` alih-alih `("10.0.0.5", 6379)`.
- **Langkah perbaikan**:
  1. Di `internal/manager/session_manager.go:712-745` (koordinasi dengan plan_shared.md):
     - Tambahkan skema `redis://` dan `rediss://` ke cabang `url.Parse(rawHost)` dengan port default `6379`.
     - Tambahkan fallback `else if remotePort <= 0 && strings.EqualFold(strings.TrimSpace(cfg.Driver), "redis") { remotePort = 6379 }`.
  2. Di `internal/services/schema_backup_service.go:52-74`, gunakan helper resolusi host/port yang sama di dalam `withSSHTunnel`.
- **Test yang harus ditambah** (`internal/manager/session_manager_test.go`):
  - `TestResolveSSHRemoteTarget_Redis`: uji `{Driver: "redis", Host: "cache.internal", Port: 0}` → `("cache.internal", 6379)` dan `{Driver: "redis", Host: "rediss://cache.internal/2", Port: 0}` → `("cache.internal", 6379)`.
- **Kriteria selesai**:
  - [ ] `resolveSSHRemoteTarget` dan `withSSHTunnel` selalu menghasilkan port `6379` untuk Redis saat port tidak diisi.

### RD-14 — State basi pada modal Redis (`Rename`, `Flush`, `AddKey`, `TTL`) dan menu mutasi tetap tampil pada koneksi Read-Only
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/modals/RedisRenameKeyModal.tsx:23`
  - `frontend/src/components/modals/RedisFlushModal.tsx:23, 37`
  - `frontend/src/components/modals/RedisAddKeyModal.tsx:34-51`
  - `frontend/src/components/grid/DataGrid.tsx:431-451, 3771-3790`
  - `frontend/src/components/layout/DatabaseExplorer.tsx:6137-6154, 6200-6217, 6237-6254, 7014-7030`
  - `frontend/src/components/grid/GridContextMenu.tsx:571-599`
- **Masalah**:
  1. **State basi pada modal yang tetap ter-mount**:
     - `RedisRenameKeyModal` dirender permanen di `DataGrid.tsx:3781` saat `isRedis === true` (awal mount `oldKeyName = ""`). Di dalam `RedisRenameKeyModal.tsx:23`, `useState(oldKeyName)` hanya dievaluasi sekali saat mount! Saat user klik kanan `"user:1001"` → **Rename Key**, kotak input nama baru tampil kosong `""` (atau berisi sisa nama key dari rename sebelumnya)!
     - `RedisFlushModal` dirender permanen di `DatabaseExplorer.tsx:8338` dan tidak pernah memanggil `setConfirmText('')` setelah submit/close. Jika user pernah mem-flush `db1`, saat membuka kembali modal Flush pada `db1`, teks konfirmasi `"db1"` masih terisi dan tombol merah **Flush Database langsung aktif tanpa mengetik ulang**! Selain itu `RedisFlushModal` tidak menyediakan opsi `ASYNC` (`FLUSHDB ASYNC` / `FLUSHALL ASYNC` non-blocking Redis 4+).
     - `RedisAddKeyModal` tidak me-reset input setelah `onClose()`/`onSuccess()`.
  2. **Parsing TTL gagal untuk durasi majemuk di `handleOpenTtlModal` (`DataGrid.tsx:431-451`)**:
     `redis.go:603, 779` memformat TTL dengan `time.Duration.String()`, menghasilkan `"1h30m0s"` atau `"5m20s"`. Di `DataGrid.tsx:441`, `"1h30m0s".endsWith('s')` bernilai `true`, lalu `.replace(/(seconds|second|s)/g, '')` mengubahnya menjadi `"1h30m0"` yang dimasukkan ke `<input type="number" value={ttlAmount} />` — tidak valid untuk input numerik HTML sehingga kotak angka menjadi kosong!
  3. **Menu aksi destruktif tetap tampil pada koneksi Read-Only**:
     `DatabaseExplorer.tsx` menampilkan **Flush All Databases (`FLUSHALL`)**, **Flush Database (`FLUSHDB`)**, **Add New Key**, dan **Delete Key**, serta `GridContextMenu.tsx:571` menampilkan **Rename Key**, meskipun `connection.isReadOnly === true`!
- **Dampak**: Risiko salah flush tanpa konfirmasi ulang, input Rename Key kosong/salah, modal TTL mengosongkan angka durasi, dan UX membingungkan pada koneksi Read-Only.
- **Cara reproduksi**:
  1. Buka `View Keys` pada `db0`, klik kanan key `user:1` → **Rename Key...** → input New Key Name kosong, bukan `user:1`.
  2. Set `EXPIRE user:1 90` (`1m30s`), klik dua kali sel `ttl` → input angka di `RedisTtlModal` kosong karena `"1m30"` bukan angka.
  3. Aktifkan Read-Only pada koneksi Redis, klik kanan koneksi/database/key → menu `Flush All Databases`, `Flush Database`, `Add New Key`, dan `Delete Key` masih muncul semua.
- **Langkah perbaikan**:
  1. Tambahkan `useEffect` reset saat `isOpen` berubah menjadi `true`:
     - `RedisRenameKeyModal.tsx`: `useEffect(() => { if (isOpen) setNewKeyName(oldKeyName); }, [isOpen, oldKeyName]);`
     - `RedisFlushModal.tsx`: `useEffect(() => { if (isOpen) setConfirmText(''); }, [isOpen, database, mode]);` serta tambahkan checkbox `Flush asynchronously (ASYNC — non-blocking, recommended)` (default dicentang → mengirim `FLUSHDB ASYNC` / `FLUSHALL ASYNC`).
     - `RedisAddKeyModal.tsx`: reset seluruh field ke nilai awal saat `isOpen` berubah dari `false` ke `true`.
  2. Di `DataGrid.tsx:430-451` (`handleOpenTtlModal`), parse format durasi Go majemuk `(\d+h)?(\d+m)?(\d+s)?` menjadi total detik: bila habis dibagi `86400` pakai `'d'`, habis dibagi `3600` pakai `'h'`, habis dibagi `60` pakai `'m'`, selain itu tampilkan total detik utuh dengan unit `'s'` (mis. `"1m30s"` → `ttlAmount = "90"`, `ttlUnit = "s"`).
  3. Tambahkan guard `!contextMenu.connection.isReadOnly` pada tombol `FLUSHALL` (`DatabaseExplorer.tsx:6137`), `Add New Key` (`:6200`), `FLUSHDB` (`:6237`), `Delete Key` (`:7014`), serta `!isReadOnly && hasKeyCol` pada `Rename Key` di `GridContextMenu.tsx:571` (atau gunakan `tableName` saat berada di tampilan single-key).
- **Test yang harus ditambah**:
  - Unit test fungsi murni `parseDisplayTtlToModal("1h30m0s")` → `{ mode: 'custom', amount: '5400', unit: 's' }`, `"2h0m0s"` → `{ mode: 'custom', amount: '2', unit: 'h' }`, `"no ttl"` → `{ mode: 'persist', amount: '3600', unit: 's' }`.
- **Kriteria selesai**:
  - [ ] Semua modal Redis selalu tersinkronisasi/ter-reset saat dibuka ulang.
  - [ ] `RedisFlushModal` mereset teks konfirmasi dan mendukung flag `ASYNC`.
  - [ ] Tidak ada menu tulis/hapus/flush/rename yang muncul saat `isReadOnly === true`.

### RD-15 — Template awal Query Console mengisi otomatis `KEYS *` yang memblokir Redis produksi
- **Kategori / Prio / Effort**: HAPUS / P1 / S
- **Lokasi**:
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3080-3081`
  - `frontend/src/components/layout/RightSidebar.tsx:97-98`
  - `frontend/src/components/layout/ConsoleList.tsx:280`
  - `frontend/src/components/modals/HelpModal.tsx:103-130`
- **Masalah**:
  Ketiga pembuka Query Console Redis mengisi editor secara otomatis dengan:
  ```sql
  -- Redis Query Console for db0
  -- Type Redis commands directly (e.g. GET key, SET key val, KEYS *)
  -- Ctrl+Enter to execute

  KEYS *
  ```
  Di Redis, `KEYS *` memindai seluruh keyspace secara sinkron di thread utama (O(N)). Pada server produksi dengan 10 juta key, menekan `Ctrl+Enter` pada tab baru akan membekukan seluruh server Redis selama beberapa detik, menyebabkan timeout aplikasi dan failover cluster/sentinel!
- **Dampak**: Risiko outage produksi akibat satu tekanan pintasan keyboard pada tab console yang baru dibuka.
- **Cara reproduksi**:
  1. Klik **New Query Console** pada koneksi Redis mana pun.
  2. Baris aktif berisi `KEYS *`. Tekan `Ctrl+Enter` → server langsung mengeksekusi `KEYS *`.
- **Langkah perbaikan**:
  1. Ganti seluruh starter template di `DatabaseExplorer.tsx:3081`, `RightSidebar.tsx:98`, dan `ConsoleList.tsx:280` menjadi perintah non-blocking yang aman:
     ```
     -- Redis Query Console for ${targetDb}
     -- Type Redis commands directly (e.g. SCAN 0 MATCH user:* COUNT 100, GET key, HGETALL key)
     -- ${isMac ? 'Cmd' : 'Ctrl'}+Enter to execute

     SCAN 0 MATCH * COUNT 100
     ```
  2. Di `HelpModal.tsx:103-130` dan cheat-sheet `SqlWorksheet.tsx`, ganti contoh `KEYS *` dengan `SCAN 0 MATCH * COUNT 100` (atau tambahkan catatan peringatan bahwa `KEYS` memblokir server besar).
  3. Opsional pengaman tambahan: saat koneksi bertipe `envType === 'prod'` dan user mengeksekusi `KEYS *` di editor, tampilkan dialog konfirmasi singkat yang menyarankan `SCAN 0 COUNT 100`.
- **Test yang harus ditambah**:
  - Verifikasi via grep (`grep -rn "KEYS \*" frontend/src/`) bahwa tidak ada lagi starter console yang mengisi `KEYS *`.
- **Kriteria selesai**:
  - [ ] Console baru Redis mengisi `SCAN 0 MATCH * COUNT 100`, bukan `KEYS *`.

### RD-16 — `VectorSearchPanel` gagal saat filter mengandung `"` dan `supportsVectorSearch` bernilai `false` untuk Redis
- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/utils/driverCapabilities.ts:257-281`
  - `frontend/src/components/grid/VectorSearchPanel.tsx:1110-1120`
  - `internal/driver/redis/redisearch.go:230-258` (`decodePossibleFloat32Vector`)
- **Masalah**:
  1. Di `driverCapabilities.ts:257-281`, entri `redis` mewarisi `supportsVectorSearch: false` dari `DEFAULT_RELATIONAL`, padahal driver Redis sudah mengimplementasikan RediSearch vector index (`FT.SEARCH` KNN & `VECTOR_RANGE` di `redisearch.go` dan `VectorSearchPanel.tsx:1110`)! Semua komponen UI yang mengecek `getDriverCapabilities('redis').supportsVectorSearch` menganggap Redis tidak mendukung vector search.
  2. Di `VectorSearchPanel.tsx:1117-1119`, filter RediSearch disisipkan mentah ke dalam string berkuotasi ganda:
     ```ts
     return `FT.SEARCH ${tableName} "${prefix}=>[KNN $K @${activeVectorCol} $vec AS score]" ...`;
     ```
     Query filter RediSearch standar hampir selalu memakai tanda kutip ganda untuk frasa teks (`@title:"deep learning"`). Tanda `"` yang tidak di-escape memutus argumen kedua `FT.SEARCH` di `ParseRedisCommandArgs`, menyebabkan syntax error di RediSearch! Nama index `tableName` dengan karakter khusus juga tidak dikutip.
  3. Di `redisearch.go:230-258`, `decodePossibleFloat32Vector` mencoba mendekode **setiap** string dengan panjang `>= 16` dan `len%4 == 0` yang memiliki satu saja control byte (`< 0x20`) menjadi `[]float32`! Jika dokumen Hash menyimpan payload biner biasa (mis. UUID 16 byte atau ciphertext AES 32 byte), fungsi tersebut salah mengubahnya menjadi array angka float acak (atau gagal `json.Marshal` bila pola bit menghasilkan `NaN`/`Inf`).
- **Dampak**: Pencarian vektor RediSearch dengan filter teks gagal dieksekusi, kapabilitas vector Redis tidak konsisten, dan field biner non-vektor di dokumen RediSearch berubah menjadi array float palsu.
- **Cara reproduksi**:
  1. Buka index RediSearch di DataGrid, isi filter `@title:"redis vector"` di `VectorSearchPanel`, klik Search → gagal `Syntax error at offset ...`.
  2. Panggil `decodePossibleFloat32Vector(string(make([]byte, 16)))` pada field non-vektor → berubah menjadi `"[0,0,0,0]"`!
- **Langkah perbaikan**:
  1. Di `driverCapabilities.ts:280`, tambahkan `supportsVectorSearch: true` pada `redis`.
  2. Di `VectorSearchPanel.tsx:1110-1120`, gunakan `quoteRedisArg` (`RD-02`) untuk `tableName` dan seluruh string query `FT.SEARCH` sehingga `"` di dalam `filter` otomatis di-escape menjadi `\"`.
  3. Di `redisearch.go`: teruskan himpunan nama kolom bertipe `VECTOR` dari `FT.INFO` (atau periksa `!math.IsNaN(float64(f)) && !math.IsInf(float64(f), 0)` sebelum `json.Marshal`) sehingga hanya atribut yang benar-benar bertipe `VECTOR` (atau float32 valid tanpa `NaN`/`Inf`) yang didekode menjadi JSON array vektor.
- **Test yang harus ditambah** (`internal/driver/redis/redisearch_test.go`):
  - `TestDecodeFloat32VectorSkipsNaNInfAndRespectsVectorFields`: byte sequence dengan pola `0x7f, 0xc0, 0x00, 0x00` (`NaN`) pada panjang 16 byte tidak merusak hasil dan tidak dianggap vektor JSON.
  - Test `ParseRedisArgs` + `encodeVectorParamsIfPresent` dengan query berfilter `"(@title:\"hello world\")=>[KNN $K @vec $blob AS score]"` → argumen query utuh `(@title:"hello world")=>[KNN $K @vec $blob AS score]`.
- **Kriteria selesai**:
  - [ ] `supportsVectorSearch` bernilai `true` untuk Redis.
  - [ ] Filter RediSearch dengan tanda kutip ganda berjalan mulus dari `VectorSearchPanel`.
  - [ ] Byte yang menghasilkan `NaN`/`Inf` tidak pernah salah didekode sebagai vektor.

### RD-17 — Key/value biner non-UTF8 rusak oleh konversi UTF-8 (`\ufffd`) dan `executeKeysListQuery` memanggil `GET` penuh pada value besar
- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**:
  - `internal/driver/redis/redis.go:599, 750-752, 787-790, 866, 1274`
- **Masalah**:
  1. Redis sering dipakai menyimpan nilai biner (Protobuf, MessagePack, gob, gzip, session terenkripsi). Saat Go mengirim `string` tidak valid UTF-8 melewati serialisasi JSON Wails ke frontend, `encoding/json` mengganti setiap byte non-UTF8 menjadi karakter pengganti Unicode `\ufffd` (`0xEF 0xBF 0xBD`). Jika user mengedit atau menyimpan ulang baris tersebut, data biner asli rusak permanen!
  2. Di `executeKeysListQuery` (`redis.go:751`), untuk menampilkan daftar `keys` (100 baris per halaman), driver memanggil **`pipe2.Get(ctx, k)` penuh** pada setiap key string! Jika ada 10 key cache halaman/file masing-masing berukuran 20 MB, sekadar membuka daftar `keys` menarik **200 MB** lewat jaringan dan membekukan UI!
- **Dampak**: Korupsi nilai biner saat diedit, serta lonjakan memori/bandwidth besar saat membuka daftar key pada database yang memuat nilai string berukuran megabyte.
- **Cara reproduksi**:
  1. Simpan `SET bin "\x80\x81\xfe\xff"` via `redis-cli`. Buka di DHub → tampil sebagai ``, dan jika di-submit ulang nilai di Redis berubah menjadi byte UTF-8 `ef bf bd ...`.
  2. Simpan 5 key masing-masing 25 MB, lalu buka `View Keys` → aplikasi lambat karena mengunduh seluruh 125 MB sekaligus.
- **Langkah perbaikan**:
  1. Di `executeKeysListQuery` (`:750-752`), ganti `pipe2.Get(ctx, k)` dengan kombinasi **`pipe2.StrLen(ctx, k)`** (untuk kolom `size` byte akurat dalam O(1)!) dan **`pipe2.GetRange(ctx, k, 0, 511)`** (hanya mengambil 512 byte pertama sebagai pratinjau kolom `value`; tambahkan `"…"` bila `strlen > 512`, dan kunci edit inline pada tampilan `keys` bila nilai terpotong — arahkan user membuka key secara langsung). Tambahkan juga ukuran elemen untuk `stream` (`XLen`) dan `ReJSON-RL` (`MEMORY USAGE` atau `JSON.STRLEN`/`OBJLEN`).
  2. Untuk nilai atau key yang `!utf8.ValidString(s)`: format sebagai representasi hex aman (mis. prefix `0x<hex>` atau `\x..` dengan penanda kolom `RawType: "binary"`), kunci edit teks biasa agar tidak menimpa dengan `\ufffd`, dan izinkan edit eksplisit dalam mode Hex/Base64.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestExecuteKeysListQueryUsesGetRangeAndStrLen`: mock server memeriksa bahwa `executeKeysListQuery` mengirim `STRLEN` + `GETRANGE k 0 511` (bukan `GET k`).
  - `TestNonUTF8ValueEncodedSafely`: nilai `"\x80\xff\x00"` diformat tanpa kehilangan byte saat diserialisasi ke `encoding/json`.
- **Kriteria selesai**:
  - [ ] Membuka `View Keys` tidak pernah memanggil `GET` penuh pada string besar.
  - [ ] Data biner non-UTF8 tidak pernah rusak diam-diam menjadi `\ufffd`.

### RD-18 — Dukungan koneksi Redis URI (`redis://`, `rediss://`, `unix://`), Redis Cluster, dan Redis Sentinel
- **Kategori / Prio / Effort**: FITUR / P2 / L
- **Lokasi**:
  - `internal/manager/session_manager.go:414-485` (`createDriver`, `case "redis"`)
  - `internal/driver/redis/redis.go:17-39` (`RedisDriver`)
  - `frontend/src/components/modals/ConnectionDialog.tsx:277-282, 392-419, 980-1037`
- **Masalah**:
  1. Saat ini `session_manager.go:422` selalu melakukan `net.JoinHostPort(host, strconv.Itoa(port))` dan `redis.NewClient(redisOpts)`. Jika user menempelkan connection string Cloud Redis (`rediss://default:pass@upstash.io:6379/0` atau `unix:///var/run/redis/redis.sock`), dial gagal karena dianggap nama host TCP literal! Padahal driver Postgres, MongoDB, ClickHouse, dan Oracle di DHub sudah mendukung URI di kolom Host, dan `go-redis/v9` menyediakan `redis.ParseURL` (`options.go:905`).
  2. Koneksi ke **Redis Cluster** gagal setiap kali key berada di hash slot node lain (`MOVED 3999 10.0.0.2:6379`) karena `redis.Client` standalone tidak mengikuti topology slot cluster!
  3. Koneksi ke **Redis Sentinel** (master-name + daftar alamat sentinel + sentinel password) belum didukung.
- **Dampak**: User tidak bisa memakai DHub untuk Redis Cluster multi-node, arsitektur HA Sentinel, Unix socket lokal, maupun copy-paste URL `rediss://` dari penyedia cloud.
- **Cara reproduksi**:
  1. Masukkan `redis://127.0.0.1:6379/0` pada kolom Host di ConnectionDialog untuk driver Redis → klik Test Connection → gagal `dial tcp: address redis://127.0.0.1:6379:6379: too many colons in address`.
- **Langkah perbaikan**:
  1. Ubah abstraksi klien internal `RedisDriver` dari `*redis.Client` menjadi `redis.UniversalClient` (`github.com/redis/go-redis/v9` menyediakan interface `UniversalClient` yang menyatukan `*redis.Client`, `*redis.ClusterClient`, dan `*redis.Client` failover Sentinel!).
     - Untuk mode standalone/sentinel: kelola `map[int]redis.UniversalClient` per DB (`RD-04`).
     - Untuk mode cluster (`*redis.ClusterClient`): hanya ada `db0`, `ForEachMaster` dipakai saat menjalankan `SCAN` (`ListObjects`, `executeKeysListQuery`, `BackupKeysPortable`) dan penjumlahan `DBSize` agar seluruh shard cluster terpindai, bukan hanya 1 shard acak!
  2. Di `session_manager.go` (`case "redis"`):
     - Bila `cfg.Host` diawali `redis://`, `rediss://`, atau `unix://`: parse dengan `goredis.ParseURL(rawHost)`, terapkan override `cfg.Username`/`cfg.Password`/`cfg.DatabaseName` bila tidak ada di URL, arahkan ke `127.0.0.1:<tun.LocalPort>` bila SSH aktif (sambil mempertahankan `TLSConfig.ServerName = origHostname`!), dan gabungkan opsi sertifikat TLS dari `cfg.SSLMode`/`SSLCAPath`/`SSLCertPath`/`SSLKeyPath`.
     - Baca `cfg.OptionsJSON` untuk mode topology:
       ```json
       {
         "mode": "standalone" | "cluster" | "sentinel",
         "addrs": ["node1:6379", "node2:6379"],
         "masterName": "mymaster",
         "sentinelUsername": "",
         "sentinelPassword": ""
       }
       ```
       Gunakan `goredis.NewUniversalClient(&goredis.UniversalOptions{...})`.
  3. Di `ConnectionDialog.tsx`: tambahkan pemilih Topology (`Standalone` / `Cluster` / `Sentinel` / `URI`), field `Master Name` + `Sentinel Password` ketika mode `Sentinel` dipilih, daftar seed nodes untuk `Cluster`/`Sentinel`, dan auto-parse saat user menempelkan `redis://` atau `rediss://`.
- **Test yang harus ditambah**:
  - `TestSessionManager_RedisURIAndTLS`: uji pembuatan driver dari `rediss://alice:secret@cache.example.com:6380/2` dengan SSH aktif → `Addr` mengarah ke port lokal tunnel, `TLSConfig.ServerName == "cache.example.com"`, `Username == "alice"`, `DB == 2`.
  - `TestRedisClusterForEachMasterScan`: uji `ListObjects` dan `SELECT COUNT(*) FROM keys` pada mode cluster mock 2-master → menggabungkan key dan `DBSize` dari kedua master.
- **Kriteria selesai**:
  - [ ] URL `redis://`, `rediss://`, dan `unix://` berfungsi langsung termasuk lewat SSH tunnel.
  - [ ] Mode Standalone, Cluster (multi-master `SCAN` & routing `MOVED`), dan Sentinel tersedia di ConnectionDialog dan berjalan penuh.

### RD-19 — Tree view namespace key berdasarkan delimiter (`:`) dan paginasi cursor `SCAN` ("Load More") di DatabaseExplorer
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/layout/DatabaseExplorer.tsx:3661-3664, 4565-4621`
  - `internal/driver/redis/redis.go:77-151` (`ListObjects`), `internal/services/schema_service.go`
- **Masalah**:
  1. `ListObjects` (`redis.go:88-99`) berhenti setelah mengumpulkan `1.000` key pertama dari `SCAN 0 MATCH * COUNT 250` tanpa memberi tahu UI bahwa key terpotong dan tanpa cara memuat batch berikutnya.
  2. Seluruh key ditampilkan sebagai daftar datar di bawah `db0`. Pada aplikasi nyata dengan konvensi penamaan `user:1001:profile`, `user:1001:cart`, `order:2026:99`, daftar datar 1.000 key sangat sulit dijelajahi dibandingkan tampilan pohon folder namespace (`user` → `1001` → `profile`, `cart`) seperti di RedisInsight dan AnotherRedisDesktopManager.
- **Dampak**: Sulit menavigasi database Redis berukuran menengah–besar dari panel kiri Explorer, dan key di luar 1.000 hasil pertama `SCAN` tidak terlihat di pohon.
- **Cara reproduksi**:
  1. Isi 2.500 key dengan prefix `app:users:1..1500` dan `app:orders:1..1000`.
  2. Buka `db0` di Explorer → tampil daftar datar maksimal 1.000 key tanpa pengelompokan folder `app` → `users` / `orders` dan 1.500 key sisanya tidak bisa dimuat.
- **Langkah perbaikan**:
  1. Di `DatabaseExplorer.tsx`: tambahkan toggle kecil pada baris database Redis (ikon Tree / Flat list + pilihan delimiter `:` default, `/`, `.`, `-`, tersimpan per koneksi di store lokal). Saat mode Tree aktif, kelompokkan `ObjectSummary[]` secara rekursif berdasarkan delimiter menjadi node folder virtual (`user (412)`) dengan aksi klik kanan folder **"Scan Prefix in Grid (`user:*`)"** dan **"Delete Keys by Prefix..."** (dengan konfirmasi ketat seperti `RedisFlushModal`, nonaktif saat Read-Only).
  2. Tambahkan endpoint paginasi key ringan di `SchemaService` (`ScanRedisKeys(connectionID, database, pattern string, cursor uint64, count int) (*RedisKeyScanPage, error)`) yang mengembalikan `{ keys: ObjectSummary[], nextCursor: uint64, totalDbSize: int64 }`, sehingga Explorer dapat menampilkan tombol **"Load More Keys (1.000 / 24.500)"** dan pencarian filter Explorer langsung meneruskan `MATCH *<filter>*` ke server Redis!
- **Test yang harus ditambah**:
  - Unit test pengelompokan tree frontend `buildRedisKeyTree(["user:1:a", "user:1:b", "cfg"], ":")` → menghasilkan folder `user` (count 2) → subfolder `1` (2 leaf) + leaf `cfg`.
  - Test backend `TestScanRedisKeysPagination`: iterasi cursor bertahap sampai `nextCursor == 0` mengembalikan seluruh key tanpa duplikasi di hasil akhir UI.
- **Kriteria selesai**:
  - [ ] Explorer mendukung toggle Tree View (berdasarkan delimiter `:`) dan Flat View.
  - [ ] Key lebih dari 1.000 dapat dimuat bertahap lewat tombol "Load More" dan dicari ke server.

### RD-20 — Viewer/editor native RedisJSON (`JSON.SET`/`JSON.DEL`) serta Redis Stream & Consumer Groups (`XADD`, `XDEL`, `XINFO GROUPS`)
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/driver/redis/redis.go:223-235, 563-590`
  - `frontend/src/components/modals/RedisAddKeyModal.tsx:25, 220-231`
  - Panel detail / tab khusus Stream & JSON di frontend
- **Masalah**:
  1. `RedisAddKeyModal` (`:25`) hanya mengizinkan pembuatan 5 tipe klasik (`string`, `hash`, `list`, `set`, `zset`); belum mendukung pembuatan key **JSON (`JSON.SET key $ ...`)** maupun **Stream (`XADD key * field val ...`)**.
  2. Paginasi Stream di `executeTableQuery` (`redis.go:569`: `conn.XRangeN(ctx, key, "-", "+", int64(offset+limit))`) menarik `offset + limit` pesan dari awal setiap pindah halaman (O(offset+limit)) dan tidak menyediakan informasi **Consumer Groups** (`XINFO GROUPS`, `XINFO CONSUMERS`, `XPENDING` PEL, `XACK`) yang krusial saat men-debug antrean event Stream.
  3. Dokumen `ReJSON-RL`/`json` hanya ditampilkan sebagai 1 sel string di tabel 2 kolom (`path | value`), tanpa editor pohon/dokumen JSON berformat dengan evaluasi JSONPath (mis. `$.users[0]`).
- **Dampak**: Pengguna Redis Stack / Redis 8 (yang menyertakan JSON & Stream secara bawaan) terpaksa mengetik perintah `JSON.SET`, `XADD`, dan `XINFO GROUPS` secara manual di console.
- **Cara reproduksi**:
  1. Klik **Add New Key** → dropdown Data Type tidak memiliki opsi `JSON` maupun `Stream`.
  2. Buka key Stream yang memiliki consumer group aktif → tidak ada tab/panel untuk melihat lag consumer group atau pesan `XPENDING`.
- **Langkah perbaikan**:
  1. Di `RedisAddKeyModal.tsx`: tambahkan tipe `'json'` (editor JSON dengan validasi `JSON.parse` + tombol Prettify → `JSON.SET <key> $ <payload>`) dan `'stream'` (input Stream Entry ID default `*` + pasangan `field`/`value` → `XADD <key> <id> ...`).
  2. Untuk key `ReJSON-RL`/`json`: integrasikan tampilan dokumen JSON (`supportsDocumentView` untuk key bertipe JSON atau editor JSON berformat di panel samping) + input bar JSONPath (`$` default) yang memanggil `JSON.GET <key> <path>` dan menyimpan via `JSON.SET <key> <path> <newJson>` (bergantung pada `RD-10`).
  3. Untuk key `stream`: tambahkan panel ringkas / tab sekunder **"Stream Info & Consumer Groups"** yang memanggil `XINFO STREAM <key> FULL COUNT 10` dan `XINFO GROUPS <key>`, menampilkan `length`, `first-entry`, `last-entry`, serta tabel group (`name`, `consumers`, `pending`, `last-delivered-id`, `lag`).
- **Test yang harus ditambah**:
  - `TestStreamAndJsonCreationAndInspection`: uji pembuatan key JSON & Stream serta parsing balasan `XINFO GROUPS` (baik format RESP2 array maupun RESP3 map!).
- **Kriteria selesai**:
  - [ ] `RedisAddKeyModal` mendukung pembuatan key `JSON` dan `Stream`.
  - [ ] Dokumen RedisJSON dapat dievaluasi per JSONPath dan disimpan via `JSON.SET`.
  - [ ] Informasi Consumer Groups (`name`, `pending`, `lag`) tampil saat membuka key Stream.

### RD-21 — Live Pub/Sub Monitor & Publisher (`SUBSCRIBE`, `PSUBSCRIBE`, `PUBLISH`) melalui koneksi khusus
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `internal/driver/redis/` (`pubsub.go` baru), `internal/services/query_service.go` (atau `redis_service.go`), `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Masalah**:
  Pub/Sub adalah salah satu penggunaan utama Redis, tetapi DHub belum memiliki antarmuka untuk mendengarkan channel (`SUBSCRIBE` / `PSUBSCRIBE` / `SSUBSCRIBE`) maupun mengirim pesan uji (`PUBLISH`). Jika user mencoba mengetik `SUBSCRIBE events:*` di Query Console, koneksi tidak dapat dikembalikan sebagai tabel biasa dan merusak pool (`RD-04`).
- **Dampak**: Developer tidak bisa memantau event real-time atau menguji pesan Pub/Sub dari dalam DHub.
- **Cara reproduksi**:
  1. Klik kanan koneksi Redis di Explorer → tidak ada menu **Pub/Sub Monitor**.
  2. Ketik `SUBSCRIBE mychan` di Query Console → tidak dapat men-stream pesan berikutnya.
- **Langkah perbaikan**:
  1. Di backend (`internal/driver/redis/pubsub.go`): manfaatkan `client.PSubscribe(ctx, patterns...)` milik `go-redis/v9` (yang menggunakan `pubSubPool` terpisah sehingga **tidak pernah mengganggu pool perintah utama**!). Jalankan goroutine pembaca `pubsub.Channel()` dengan `context.WithCancel`, emit setiap pesan ke Wails event `"redis:pubsub"` (`{ subscriptionId, channel, pattern, payload, timestamp }`), dan pastikan dibersihkan saat tab ditutup atau koneksi diputus (`Disconnect`).
  2. Izinkan `SUBSCRIBE`/`PSUBSCRIBE` pada koneksi Read-Only (karena murni pasif membaca), tetapi blokir tombol **`Publish`** (`PUBLISH` / `SPUBLISH`) bila `cfg.IsReadOnly == true`.
  3. Di frontend: tambahkan menu klik kanan koneksi **"Pub/Sub Monitor..."** yang membuka tab ringan berisi input pola channel (default `*`), tombol Subscribe/Pause/Clear, tabel live stream pesan (dengan filter & pratinjau JSON payload), dan panel kirim pesan `PUBLISH` (disembunyikan saat Read-Only).
- **Test yang harus ditambah**:
  - `TestRedisPubSubLifecycle`: mulai `PSubscribe("events:*")` ke server uji/mock, kirim `PUBLISH events:login "{}"`, verifikasi callback menerima pesan dan `Close()` menghentikan goroutine tanpa kebocoran.
- **Kriteria selesai**:
  - [ ] User dapat berlangganan pola channel secara live dan menghentikannya kapan saja tanpa bocor goroutine/koneksi.
  - [ ] `PUBLISH` diblokir pada koneksi Read-Only.

### RD-22 — Tab Slowlog (`SLOWLOG GET`) dan Memory / Big Keys Analyzer per prefix (`MEMORY USAGE`) di `RedisInfoModal`
- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/modals/RedisInfoModal.tsx:195-217`
  - `internal/driver/redis/redis.go`
- **Masalah**:
  `RedisInfoModal` baru menampilkan metrik angka dari `INFO`. Dua alat diagnostik paling dibutuhkan DBA/developer saat Redis melambat atau kehabisan RAM — yaitu **Slowlog** (`SLOWLOG GET`) dan **analisis pemakaian memori per prefix/big keys** (`SCAN` + `MEMORY USAGE`) — belum tersedia di UI.
- **Dampak**: Saat `used_memory_human` mendekati `maxmemory` atau latensi naik, user tidak tahu prefix key mana yang menghabiskan memori atau perintah mana yang lambat.
- **Cara reproduksi**:
  1. Buka **Server Info & Stats** pada koneksi Redis → hanya ada seksi mentah dari output `INFO`.
- **Langkah perbaikan**:
  1. Tambahkan tab **"Slowlog"** di sidebar kiri `RedisInfoModal.tsx`:
     - Panggil helper backend (atau parse `SLOWLOG GET 128` di driver) yang mengembalikan kolom `ID`, `Timestamp`, `Duration (µs / ms)`, `Command`, `Client Addr`, `Client Name`.
     - Tambahkan tombol `Reset Slowlog` (`SLOWLOG RESET`) hanya bila koneksi **tidak** Read-Only.
  2. Tambahkan tab **"Memory Analyzer"** di `RedisInfoModal.tsx`:
     - Tombol **"Scan Sample (5.000 keys)"** (dengan pembatalan `Cancel`): backend memindai non-blocking via `SCAN COUNT 250` pada DB terpilih dan mem-pipeline `MEMORY USAGE <key> SAMPLES 5` + `TYPE <key>` + `PTTL <key>`.
     - Tampilkan 2 ringkasan: (a) **Top 20 Biggest Keys** (nama key, tipe, ukuran byte/MB, TTL), dan (b) **Memory by Namespace Prefix** (mis. `session:*` → 68% / 420 MB, 1.800 sampel key) + rasio key tanpa TTL.
- **Test yang harus ditambah**:
  - `TestParseSlowlogEntries`: uji parsing struktur balasan `SLOWLOG GET` (Redis 4+ 6 elemen per entri) → menghasilkan timestamp, durasi mikrodetik, string perintah lengkap, alamat klien, dan nama klien.
  - `TestMemorySampleAggregation`: uji agregasi ukuran sampel per prefix `:` dan pengurutan Top N key terbesar.
- **Kriteria selesai**:
  - [ ] Tab Slowlog menampilkan daftar perintah lambat secara terstruktur.
  - [ ] Tab Memory Analyzer memindai sampel key tanpa memblokir server (aman di Read-Only) dan menampilkan Top Big Keys + distribusi memori per prefix.

### RD-23 — Implementasi `ServerInfoProvider`: deteksi Valkey, Dragonfly, KeyDB, Garnet, dan modul aktif (`MODULE LIST`)
- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:51-63` (`ServerVersion`)
  - `internal/services/schema_service.go:95-104` (`GetServerInfo`), `internal/manager/session_manager.go:171-185` (`TestConnectionInfo`)
  - `frontend/src/components/modals/RedisInfoModal.tsx:127-132`
- **Masalah**:
  1. `ServerVersion` (`redis.go:51-63`) dan `RedisInfoModal.tsx:127` hanya mencari baris `redis_version:`. Ekosistem Redis kini banyak memakai server kompatibel RESP seperti **Valkey 8+** (yang mengisi `server_name:valkey` & `valkey_version:8.0.1`), **Dragonfly** (`dragonfly_version:`), **KeyDB**, **Kvrocks**, dan **Microsoft Garnet**. Pada server yang tidak lagi menulis `redis_version:`, versi tampil kosong atau `"Unknown"`.
  2. `RedisDriver` belum mengimplementasikan `driver.ServerInfoProvider` (`ServerInfo(ctx) (*driver.ServerInfo, error)`), sehingga `SchemaService.GetServerInfo` selalu mengembalikan `nil` untuk Redis, dan modul yang terpasang (`MODULE LIST`: RediSearch `search`, RedisJSON `ReJSON`, TimeSeries `timeseries`, Bloom `bf`) tidak terdeteksi.
  3. Pada beberapa server kompatibel (Garnet, Twemproxy, Envoy Redis Proxy, Redis < 6.0), `go-redis/v9` yang mengirim `HELLO 3` + `CLIENT SETINFO` saat connect bisa memicu kegagalan handshake bila fallback ke RESP2 tidak mulus atau `CLIENT SETINFO` ditolak ketat oleh proxy.
- **Dampak**: Informasi versi/flavor server kosong pada Valkey/Dragonfly/Garnet, serta ketiadaan deteksi runtime modul RediSearch/RedisJSON.
- **Cara reproduksi**:
  1. Hubungkan DHub ke server mock yang mengembalikan `server_name:valkey\nvalkey_version:8.1.0` tanpa `redis_version:` → `ServerVersion` mengembalikan `""` dan `RedisInfoModal` menampilkan `vUnknown`.
- **Langkah perbaikan**:
  1. Implementasikan `(r *RedisDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error)` di `internal/driver/redis/redis.go`:
     - Parse `INFO server`: deteksi flavor & versi secara berurutan dari `valkey_version` (Flavor `"Valkey"`), `dragonfly_version` (`"Dragonfly"`), `keydb_version` (`"KeyDB"`), `garnet_version` (`"Garnet"`), lalu `redis_version` (`"Redis"`), serta catat `redis_mode` (`standalone` / `cluster` / `sentinel`).
     - Jalankan `MODULE LIST` best-effort (abaikan error bila diblokir ACL) untuk mengisi daftar modul aktif (`search`, `ReJSON`, `timeseries`, `bf`).
  2. Perbarui `ServerVersion` agar memanggil `ServerInfo` dan mengembalikan `"<Flavor> <Version>"` (mis. `"Valkey 8.0.2"` atau `"Redis 7.4.1"`), serta perbarui `RedisInfoModal.tsx:127` agar membaca `server['valkey_version'] || server['dragonfly_version'] || server['redis_version']`.
  3. Tambahkan opsi `"protocol": 2 | 3` dan `"disableIdentity": true | false` di `cfg.OptionsJSON` pada `session_manager.go` untuk kompatibilitas dengan proxy RESP2 ketat (Twemproxy/Predixy/Garnet lama).
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestServerInfoFlavorsAndModules`: uji parsing `INFO server` untuk Valkey 8.0, Dragonfly, dan Redis 7.4 + `MODULE LIST` berisi `search` dan `ReJSON`.
- **Kriteria selesai**:
  - [ ] `RedisDriver` mengimplementasikan `driver.ServerInfoProvider`.
  - [ ] Valkey, Dragonfly, KeyDB, dan Redis menampilkan nama flavor + versi dengan benar di Test Connection dan `RedisInfoModal`.

### RD-24 — Peningkatan ACL User Manager Redis 6+/7+ (`ACL GETUSER`, pola key `~`, channel `&`, kategori `+@`/`-@`, `ACL LOG`)
- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Lokasi**:
  - `frontend/src/components/users/UserManager.tsx:407-438, 677-697, 708-800`
- **Masalah**:
  Setelah bug `RD-02` dan `RD-11` diperbaiki, `UserManager` untuk Redis masih hanya memiliki 3 preset statis (`admin`, `readonly`, `readwrite` dengan `~*`) dan belum menampilkan detail izin per user saat diklik (`handleOpenPermissionModal` belum mendukung `ACL GETUSER <name>`), belum memungkinkan pembatasan prefix key (mis. `~app:*`), pola channel Pub/Sub (`&events:*`), pencabutan kategori berbahaya (`-@admin -@dangerous`), maupun melihat log penolakan akses (`ACL LOG 50`).
- **Dampak**: Admin harus tetap mengetik perintah `ACL SETUSER` kompleks secara manual untuk mengatur pembatasan key prefix multi-tenant.
- **Cara reproduksi**:
  1. Buka `UserManager` pada koneksi Redis → klik tombol Permissions/Grants pada salah satu user → tidak menampilkan rincian aturan dari `ACL GETUSER`.
- **Langkah perbaikan**:
  1. Di `handleOpenPermissionModal` (`UserManager.tsx`), tambahkan cabang `connection.driver === 'redis'` yang menjalankan `ACL GETUSER ${quoteRedisArg(u.username)}` dan merender `flags`, `keys` (`~...`), `channels` (`&...`), `commands`, dan `selectors` (Redis 7+).
  2. Di modal Create/Edit User Redis, tambahkan input opsional **Key Patterns** (default `~*`, contoh `~tenant1:* ~public:*`), **Pub/Sub Channels** (default `&*`), checkbox **Block `@dangerous` (`-@dangerous`: `FLUSHALL`, `KEYS`, `CONFIG`, `SHUTDOWN`)**, serta tab ringkas **ACL Security Log** (`ACL LOG 50`).
- **Test yang harus ditambah**:
  - Unit test pembentuk aturan `buildRedisAclSetUserCmd({ username: 'svc', password: 'p', keyPatterns: ['app:*'], channels: ['events:*'], preset: 'readwrite', blockDangerous: true })` → menghasilkan perintah terkuotasi dengan `~app:* &events:* +@read +@write -@dangerous`.
- **Kriteria selesai**:
  - [ ] Detail `ACL GETUSER` dan `ACL LOG` dapat dilihat dari `UserManager`.
  - [ ] Pembuatan user mendukung pola key `~`, channel `&`, dan `-@dangerous`.

### RD-25 — Inspector Lua Functions & Libraries Redis 7+ (`FUNCTION LIST WITHCODE`, `FUNCTION STATS`, `FUNCTION LOAD`)
- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Lokasi**:
  - `internal/driver/splitter.go:1707-1781` (`IsReadOnlySafeRedisQuery` — lihat plan_shared.md)
  - `internal/driver/redis/redis.go`, `frontend/src/components/layout/DatabaseExplorer.tsx`
- **Masalah**:
  Redis 7.0+ dan Valkey memperkenalkan **Redis Functions** (`FUNCTION LOAD`, `FUNCTION LIST`, `FCALL`, `FCALL_RO`) sebagai pengganti modern `SCRIPT LOAD`/`EVALSHA`. Saat ini:
  1. `IsReadOnlySafeRedisQuery` belum mengizinkan perintah baca `FUNCTION LIST`, `FUNCTION STATS`, `FUNCTION DUMP`, maupun `FCALL_RO` dan `EVAL_RO` / `EVALSHA_RO` serta `SORT_RO`!
  2. Belum ada tampilan di Explorer/Modal untuk melihat library Lua yang terdaftar di server beserta source code-nya (`FUNCTION LIST WITHCODE`).
- **Dampak**: User pada koneksi Read-Only bahkan tidak bisa menjalankan `FUNCTION LIST` atau `FCALL_RO` (yang dijamin read-only oleh engine Redis 7+), dan developer tidak dapat menginspeksi kode library Lua yang sedang berjalan di server.
- **Cara reproduksi**:
  1. Pada koneksi Redis Read-Only, jalankan `FUNCTION LIST` atau `SORT_RO mylist` atau `FCALL_RO myfunc 0` di Query Console → ditolak oleh validator read-only padahal semuanya 100% perintah read-only resmi Redis 7!
- **Langkah perbaikan**:
  1. Di `internal/driver/splitter.go` (koordinasi dengan plan_shared.md): tambahkan `SORT_RO`, `EVAL_RO`, `EVALSHA_RO`, `FCALL_RO` ke daftar command read-only, serta tambahkan `case "FUNCTION":` yang mengizinkan subcommand `LIST`, `STATS`, `DUMP`, `HELP` dan `case "SCRIPT":` yang mengizinkan `EXISTS`, `SHOW`, `HELP`.
  2. Tambahkan seksi/tab **"Functions (Lua)"** di `RedisInfoModal` (atau grup `Functions` di Explorer saat `FUNCTION LIST` mengembalikan library) untuk melihat nama library, engine (`LUA`), daftar fungsi + flags (`no-writes`, dll.), kode sumber (`WITHCODE`), serta tombol Load/Replace Library (`FUNCTION LOAD REPLACE`) untuk koneksi non-read-only.
- **Test yang harus ditambah**:
  - `TestReadOnlyAllowsRedis7ReadOnlyCommands`: pastikan `SORT_RO`, `EVAL_RO`, `EVALSHA_RO`, `FCALL_RO`, `FUNCTION LIST WITHCODE`, `FUNCTION STATS`, dan `SCRIPT EXISTS` lolos `IsReadOnlySafeRedisQuery`, sedangkan `FUNCTION LOAD`, `FUNCTION DELETE`, `FUNCTION FLUSH`, `FCALL`, `EVAL` tetap ditolak.
- **Kriteria selesai**:
  - [ ] Seluruh varian `*_RO` dan `FUNCTION LIST`/`STATS` diizinkan pada mode Read-Only.
  - [ ] Library Lua Redis 7+ beserta kode sumbernya dapat dilihat dari UI.

### RD-26 — Skor `ZSET` `+inf`/`-inf` gagal diserialisasi ke JSON Wails (`+Inf` error) dan tidak didukung di form UI
- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:218-221, 550-561, 1190-1196, 1234-1239`
  - `frontend/src/components/modals/RedisAddKeyModal.tsx:420-430`
- **Masalah**:
  Redis Sorted Set secara native mendukung skor `inf` (`+inf`) dan `-inf` (mis. `ZADD z inf "sentinel_max"`). Saat key tersebut dibuka di DataGrid, `conn.ZRangeWithScores` mengembalikan `item.Score = math.Inf(1)` atau `math.Inf(-1)` ke dalam `rows` (`[][]any`). Ketika Wails men-serialisasi `QueryResult` ke JSON menggunakan `encoding/json` standar Go, seluruh panggilan **gagal total** dengan error `json: unsupported value: +Inf`! Selain itu, di `RedisAddKeyModal.tsx:421`, `<input type="number">` memaksa `parseFloat(e.target.value) || 0`, sehingga user tidak bisa memasukkan skor `+inf`/`-inf`.
- **Dampak**: Satu saja anggota dengan skor `+inf` atau `-inf` di dalam ZSet membuat seluruh ZSet gagal dibuka di DataGrid!
- **Cara reproduksi**:
  1. Jalankan `ZADD myzset +inf "top" 10 "normal"` di Query Console.
  2. Klik key `myzset` di Explorer → gagal menampilkan isi ZSet karena error serialisasi JSON `+Inf`.
- **Langkah perbaikan**:
  1. Di `redis.go:558-560` (dan `formatRedisResult` `case float64:`), konversi nilai tak-hingga sebelum dimasukkan ke `rows`:
     ```go
     var scoreVal any = item.Score
     if math.IsInf(item.Score, 1) {
         scoreVal = "+inf"
     } else if math.IsInf(item.Score, -1) {
         scoreVal = "-inf"
     } else if math.IsNaN(item.Score) {
         scoreVal = "nan"
     }
     rows = append(rows, []any{item.Member, scoreVal})
     ```
  2. Di `ApplyChanges` (`:1191, 1234`), buat helper `parseZSetScore(raw any) (float64, error)` yang mengenali `"+inf"`, `"inf"`, `"-inf"` menjadi `math.Inf(1)` / `math.Inf(-1)` sebelum diteruskan ke `redis.Z{Score: score}` (di mana `go-redis` mendukung penuh `math.Inf`).
  3. Di `RedisAddKeyModal.tsx:420-430`, ubah state `score` menjadi `string` (validasi angka float **atau** `inf`/`+inf`/`-inf`) agar user dapat mengetik skor tak-hingga maupun desimal negatif tanpa ter-reset ke `0` saat mengetik tanda `-`.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestZSetInfScoresMarshalAndApply`: hasil `executeTableQuery` pada ZSet berisi `math.Inf(1)` dan `math.Inf(-1)` berhasil di-`json.Marshal`, dan `ApplyChanges` dengan `"score": "-inf"` meneruskan `math.Inf(-1)` ke `ZADD`.
- **Kriteria selesai**:
  - [ ] ZSet dengan skor `+inf` dan `-inf` tampil tanpa error JSON dan dapat diedit/ditambah.

### RD-27 — Perilaku SQL relasional yang menyesatkan pada Redis (`CompareTableData` `ORDER BY`/case-insensitive/ringkasan `keys`)
- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**:
  - Kode bersama: `internal/services/data_diff_service.go:175-185, 255-262` (`CompareTableData`) — lihat plan_shared.md.
  - `frontend/src/components/modals/DataDiffModal.tsx` (jika koneksi Redis muncul di pemilih Data Diff)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:5982-5997` (`Select Visible Schemas / Databases...`)
- **Masalah**:
  1. Di `CompareTableData` (`data_diff_service.go:177-185`), Redis tidak dimasukkan ke daftar non-SQL (`qdrant`/`elasticsearch`), sehingga service menyusun `SELECT * FROM db0.mykey ORDER BY key`! `selectStarRegex` di `redis.go:250` diam-diam mengabaikan klausa `ORDER BY ...` di belakangnya, lalu `data_diff_service.go:256` membandingkan nama kolom secara case-insensitive (`isCaseSensitive` bernilai `false` untuk `redis`, padahal field Hash/RediSearch di Redis case-sensitive!).
  2. Lebih berbahaya lagi: jika user membandingkan tabel virtual `"keys"` antar dua database Redis (`db0` vs `db1`) di Data Diff lalu menjalankan **Sync**, kolom `value` pada key Hash berisi teks ringkasan `"(5 fields)"` (`redis.go:794`). Sync perubahan tersebut akan membuat key **String** berisi teks literal `"(5 fields)"` di database tujuan — merusak tipe data!
  3. Di `DatabaseExplorer.tsx:5995`, label `"Select Visible Schemas / Databases..."` menyebut `"Schemas"` untuk Redis yang tidak memiliki konsep schema.
- **Dampak**: Sinkronisasi Data Diff antar `keys` Redis menghasilkan data korup berupa string `"(5 fields)"`, dan perbandingan field RediSearch/Hash salah menyamakan huruf besar-kecil.
- **Cara reproduksi**:
  1. Jalankan `CompareTableData` dengan `SrcTable: "keys"`, `DstTable: "keys"` di mana `db0` memiliki Hash `h1` (5 field) dan `db1` kosong.
  2. `SyncChanges` berisi `{Type: "insert", Changes: {"key": "h1", "type": "hash", "value": "(5 fields)"}}` → jika diterapkan ke `db1`, `h1` dibuat sebagai **String** bernilai `"(5 fields)"`!
- **Langkah perbaikan**:
  1. Di `data_diff_service.go` (koordinasi dengan plan_shared.md):
     - Tolak `CompareTableData` pada tabel virtual `"keys"` / `"*"` untuk driver `"redis"` dengan pesan jelas (atau nonaktifkan koneksi `redis` di `DataDiffModal` seperti `SchemaDiffModal.tsx:175` yang sudah memfilter `c.driver !== 'redis'`, kecuali untuk membandingkan isi 2 key spesifik dengan tipe yang sama!).
     - Bila perbandingan antar 2 key spesifik (mis. Hash `cfg` di `db0` vs `db1`) tetap diizinkan: masukkan `"redis"` ke cabang tanpa `ORDER BY` (`:177`), set `isCaseSensitive = true` untuk `"redis"`, kutip nama key dengan aman (`RD-08`), dan pastikan tipe kedua key (`TYPE`) sama sebelum membandingkan.
  2. Di `DatabaseExplorer.tsx:5995`, tampilkan label `"Select Visible Databases..."` (tanpa `"Schemas"`) ketika `driver === 'redis'`.
- **Test yang harus ditambah**:
  - Test `CompareTableData` menolak sinkronisasi tabel ringkasan `"keys"` pada driver `redis` agar tidak pernah menulis `"(5 fields)"` sebagai string.
- **Kriteria selesai**:
  - [ ] Data Diff tidak pernah menghasilkan mutasi palsu `SET k "(N fields)"` pada Redis.
  - [ ] Label UI Redis bebas dari istilah relasional `"Schemas"` yang tidak relevan.

### RD-28 — Hutang teknis: duplikasi parser argumen (`redis.go` vs `splitter.go`) dan duplikasi logika `GenerateDMLPreview` vs `ApplyChanges`
- **Kategori / Prio / Effort**: TEKNIS / P3 / S
- **Lokasi**:
  - `internal/driver/redis/redis.go:915-951` (`ParseRedisCommandArgs`) vs `internal/driver/splitter.go:1641-1680` (`parseRedisArgsForCheck`)
  - `internal/driver/redis/redis.go:960-1041` (`GenerateDMLPreview`) vs `:1108-1350` (`ApplyChanges`)
- **Masalah**:
  1. Ada dua implementasi tokenizer argumen Redis di repositori (`ParseRedisCommandArgs` di `redis.go` dan `parseRedisArgsForCheck` di `splitter.go`) yang sudah terbukti menyimpang perilakunya (satu menangani `hadQuote`, satunya membuang `""`). Setiap perbedaan antara parser validator keamanan dan parser eksekutor merupakan celah keamanan potensial (parser differential).
  2. `GenerateDMLPreview` dan `ApplyChanges` memiliki >250 baris percabangan `if/else` paralel yang mulai menyimpang: misalnya pada update String, `ApplyChanges` mempertahankan TTL dengan `redis.KeepTTL`, tetapi `GenerateDMLPreview` menampilkan `SET key "val"` tanpa `KEEPTTL` (yang di Redis nyata akan menghapus TTL!). Pada delete List, preview hanya menampilkan komentar SQL `-- remove list item...`.
- **Dampak**: Beban pemeliharaan ganda, preview perintah yang tidak sesuai dengan eksekusi sebenarnya, dan risiko bug regresi saat menambah dukungan tipe baru (`RD-10`, `RD-20`).
- **Cara reproduksi**:
  1. Panggil `GenerateDMLPreview("db0", "db0", "keys", [{Type: "update", PrimaryKey: {"key": "s"}, Changes: {"value": "new"}}])` → mengembalikan `SET s "new"` (tanpa `KEEPTTL`), berbeda dari `ApplyChanges` yang mengirim `SET s "new" KEEPTTL`.
- **Langkah perbaikan**:
  1. Satukan tokenizer ke satu fungsi ekspor `driver.ParseRedisArgs(cmdStr string) ([]string, error)` di `internal/driver/splitter.go` (lihat `RD-03` & plan_shared.md); hapus loop manual di `ParseRedisCommandArgs` dan `parseRedisArgsForCheck`.
  2. Ekstrak perencana mutasi tunggal `planRedisMutations(table string, kType string, changes []driver.RowChange) ([]redisPlannedCmd, error)` di `internal/driver/redis/redis.go` sehingga `GenerateDMLPreview` merender `[]redisPlannedCmd` ke teks CLI yang akurat (termasuk `KEEPTTL`, `PEXPIRE`, `XADD`, `XDEL`, `JSON.SET`, `EVAL` list delete) dan `ApplyChanges` mengeksekusi slice rencana yang sama persis.
- **Test yang harus ditambah** (`internal/driver/redis/redis_test.go`):
  - `TestDMLPreviewMatchesApplyChangesCommands`: untuk setiap jenis `RowChange` (String insert, String update `KEEPTTL`, TTL `PEXPIRE`, Hash `HSET`/`HDEL`, List `LSET`/`RPUSH`/delete, Set, ZSet, Stream, JSON), pastikan argumen perintah yang dikirim `ApplyChanges` ke mock server konsisten dengan teks hasil `GenerateDMLPreview`.
- **Kriteria selesai**:
  - [ ] Hanya ada satu implementasi parser argumen Redis di seluruh codebase.
  - [ ] `GenerateDMLPreview` menghasilkan perintah yang 100% mencerminkan eksekusi `ApplyChanges`.

### RD-29 — Cakupan test driver Redis sangat minim (6 unit test murni tanpa mock server RESP2/RESP3)
- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**:
  - `internal/driver/redis/redis_test.go` (167 baris)
  - `internal/driver/redis/redisearch_test.go` (56 baris)
- **Masalah**:
  Saat ini seluruh paket `internal/driver/redis` hanya memiliki 6 unit test kecil yang menguji fungsi string murni (`ParseRedisCommandArgs`, `splitRedisStatements`, `extractKeyName`, `GenerateDMLPreview`, `parseRedisTTL`, dan encoding float32 vector). Metode inti yang berbicara lewat jaringan — `Ping`, `ServerVersion`, `ListDatabases`, `ListObjects`, `GetTableStructure`, `Execute`, `executeKeysListQuery`, `formatRedisResult`, `ApplyChanges`, dan `listRediSearchIndices` — memiliki **0% cakupan eksekusi**!
- **Dampak**: Bug fatal pada jalur utama (seperti kegagalan `HGETALL` di RESP3 `RD-07`, Scan wildcard 0 baris `RD-09`, dan pencemaran pool `RD-04`) tidak terdeteksi oleh CI `go test`.
- **Cara reproduksi**:
  1. Jalankan `/home/tss/sdk/go1.25.0/bin/go test -cover ./internal/driver/redis/...` → cakupan baris di bawah ~15%.
- **Langkah perbaikan**:
  1. Tambahkan mock TCP server RESP2/RESP3 ringan (~120 baris Go murni menggunakan `net.Listen("tcp", "127.0.0.1:0")` di `internal/driver/redis/mock_resp_server_test.go`, tanpa menambah dependensi baru ke `go.mod`!) yang mampu mensimulasikan handshake `HELLO 3` / RESP2, state per-koneksi (`SELECT`, `MULTI`/`QUEUED`/`EXEC`, `AUTH`), serta balasan Map RESP3 (`%`), Array (`*`), Float (`,`), dan Error (`-`).
  2. Tulis suite test komprehensif untuk seluruh metode `DatabaseDriver` + `ServerInfoProvider` pada mode RESP2, RESP3, Cluster single-DB, dan Read-Only.
  3. Tambahkan juga integration test opsional yang berjalan otomatis bila variabel lingkungan `DHUB_TEST_REDIS_ADDR` diset (mis. ke container Redis Stack / Valkey lokal).
- **Test yang harus ditambah**:
  - Seluruh test dari `RD-01` s/d `RD-28` berjalan otomatis di atas mock server dalam `< 0.5s`, meningkatkan cakupan paket `internal/driver/redis` ke **>= 75%**.
- **Kriteria selesai**:
  - [ ] `go test -race -cover ./internal/driver/redis/...` lulus bersih dengan cakupan >= 75% tanpa memerlukan Docker.
  - [ ] Suite opsional `DHUB_TEST_REDIS_ADDR` tersedia untuk verifikasi terhadap container Redis Stack / Valkey nyata.

---

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| RD-18 | Koneksi URI (`redis://`, `rediss://`, `unix://`), Redis Cluster, dan Sentinel | Standar deployment produksi & cloud Redis (Upstash, ElastiCache, Memorystore, HA Sentinel); `go-redis/v9` sudah menyediakan `ParseURL` & `UniversalClient` |
| RD-19 | Tree view namespace key per delimiter (`:`) & paginasi cursor `SCAN` | Fitur inti semua klien GUI Redis (RedisInsight / AnotherRedisDesktopManager) untuk menjelajahi ribuan key ber-prefix tanpa batas keras 1.000 key |
| RD-20 | Viewer/editor native RedisJSON & Redis Stream + Consumer Groups | JSON dan Stream kini menjadi tipe data utama di Redis Stack / Redis 8 (event streaming, antrean pesan, dokumen JSON) |
| RD-21 | Live Pub/Sub Monitor & Publisher (`SUBSCRIBE` / `PSUBSCRIBE` / `PUBLISH`) | Memantau dan menguji pesan real-time tanpa memblokir atau merusak pool koneksi Query Console |
| RD-22 | Slowlog viewer & Memory / Big Keys Analyzer per prefix | Diagnostik esensial saat investigasi latensi tinggi (`SLOWLOG GET`) atau pembengkakan RAM (`MEMORY USAGE`) |
| RD-23 | `ServerInfoProvider` untuk Valkey, Dragonfly, KeyDB, Garnet & deteksi modul | Ekosistem Redis modern banyak beralih ke Valkey/Dragonfly dan bergantung pada deteksi modul (`search`, `ReJSON`) |
| RD-24 | Editor ACL lengkap Redis 6+/7+ (`ACL GETUSER`, `~key`, `&chan`, `ACL LOG`) | Mengelola pembatasan keyspace multi-tenant dan audit keamanan tanpa mengetik sintaks ACL mentah |
| RD-25 | Inspector Lua Functions & Libraries Redis 7+ (`FUNCTION LIST WITHCODE`) | Menginspeksi dan mengelola library server-side scripting modern pengganti `EVAL` |
| (dalam RD-06) | Backup & Restore portabel `.rdump` (`SCAN` + `DUMP` / `RESTORE`) | Satu-satunya cara backup/restore lintas platform yang bekerja di Cloud Redis (tanpa `SYNC`/`redis-cli`) dan dapat dipulihkan kembali dari UI |

---

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

- **RD-15 — Pre-fill perintah `KEYS *` pada setiap Query Console baru** (`DatabaseExplorer.tsx:3081`, `RightSidebar.tsx:98`, `ConsoleList.tsx:280`).
  - *Alasan*: `KEYS *` adalah anti-pattern nomor satu di Redis karena menahan single-threaded event loop secara O(N).
  - *Risiko bila dibiarkan*: Satu klik `Ctrl+Enter` tidak sengaja pada koneksi produksi dapat menyebabkan freeze server beberapa detik/menit dan memicu failover.
  - *Cara aman mengganti*: Ganti template default dengan `SCAN 0 MATCH * COUNT 100` dan perbarui contoh di `HelpModal.tsx`.
- **RD-27 — Perilaku SQL relasional semu pada Data Diff (`ORDER BY` & sinkronisasi tabel ringkasan `"keys"`) serta istilah `"Schemas"` di menu Redis** (`data_diff_service.go:177-185`, `DatabaseExplorer.tsx:5995`).
  - *Alasan*: Redis bukan RDBMS; klausa `ORDER BY` pada pseudo-SQL diabaikan diam-diam, dan tabel virtual `"keys"` hanya menyimpan teks ringkasan `"(5 fields)"` pada kolom `value` untuk tipe non-string.
  - *Risiko bila dibiarkan*: Menjalankan Sync Data Diff pada `"keys"` menimpa/membuat key tujuan sebagai String berisi teks literal `"(5 fields)"` (korupsi tipe & data).
  - *Cara aman menghapus*: Nonaktifkan sinkronisasi Data Diff pada tabel virtual `"keys"` (seperti `SchemaDiffModal` yang sudah mengecualikan `redis`), batasi perbandingan hanya antar dua key spesifik bertipe sama dengan perbandingan case-sensitive tanpa `ORDER BY`, dan ubah label `"Select Visible Schemas / Databases..."` menjadi `"Select Visible Databases..."` untuk Redis.
- **(Bagian dari RD-04) — Pemanggilan `conn.Select(ctx, 0)` tanpa syarat dan peminjaman `r.client.Conn()` bersama untuk perintah pembawa state sesi.**
  - *Alasan*: Merusak kompatibilitas Redis Cluster / Cloud single-DB dan membocorkan state `SELECT`/`MULTI`/`AUTH` ke koneksi pool lain.
  - *Cara aman mengganti*: Gunakan pool terpisah per indeks DB (`Options.DB = dbNum`) dan `EphemeralConn()` untuk batch perintah CLI yang mengubah state sesi.

---

## 5. Urutan pengerjaan

- **Fase 1 — P0 Keamanan, Isolasi Pool, & Integritas Data (wajib berurutan)**
  1. **RD-03 + RD-28 (bagian parser)**: Buat `driver.ParseRedisArgs` terpusat yang mendukung escape penuh (`\n`, `\t`, `\xHH`, `\uXXXX`), menjaga argumen kosong `""`, dan mendeteksi kutip tidak tertutup. File: `internal/driver/splitter.go`, `internal/driver/redis/redis.go`.
  2. **RD-01**: Perbaiki bypass `ValidateReadOnlyScript` & `IsReadOnlySafeRedisQuery` (`SELECT ... ;`, `HELLO`), tambahkan `readOnly` + `redis.Hook` di `RedisDriver`, teruskan `cfg.IsReadOnly` di `session_manager.go`. Bergantung pada langkah 1. Koordinasi `splitter.go` dengan plan_shared.md.
  3. **RD-04**: Refactor `RedisDriver` menjadi map pool per-DB (`clientForDB`) + `EphemeralConn()` untuk perintah stateful di `Execute` + blokir `MONITOR`/`SUBSCRIBE` di console. File: `internal/driver/redis/redis.go`.
  4. **RD-02 + RD-14**: Tambahkan `quoteRedisArg` di frontend, amankan `DEL`/`UNLINK`/`FT.DROPINDEX` di `DatabaseExplorer.tsx`, `ACL` di `UserManager.tsx`, `RENAMENX` di `RedisRenameKeyModal.tsx`, guard overwrite di `RedisAddKeyModal.tsx`, perbaiki reset state modal & parsing durasi `RedisTtlModal`, serta sembunyikan seluruh menu mutasi saat `isReadOnly`.
  5. **RD-05 + RD-28 (bagian DML)**: Perbaiki `ApplyChanges` & `GenerateDMLPreview` (`XDEL` untuk Stream, `JSON.DEL` untuk JSON, Lua atomik + urut menurun untuk hapus List, `TxPipelined` untuk rename Set/ZSet, `PTTL`/`PEXPIRE` & `KEEPTTL`). Bergantung pada langkah 3.
  6. **RD-06**: Implementasikan backup/restore portabel `.rdump` (`SCAN`+`DUMP`/`RESTORE`), perbaiki pemeriksaan error per-statement saat restore skrip `.redis`, lengkapi argumen `--user`/`--tls` pada opsi `redis-cli`, dan aktifkan menu Backup/Restore Redis di `DatabaseExplorer.tsx`. Bergantung pada langkah 3.

- **Fase 2 — P1 Perbaikan Fitur Inti & Kebenaran Tampilan**
  1. **RD-29 (fondasi mock server)** + **RD-07** (`formatRedisResult` RESP3 `map[any]any`, `float64`, `SCAN`) + **RD-08** (`extractKeyName` & parser pseudo-SQL untuk key bertitik/spasi) + **RD-09** (glob matcher di `executeKeysListQuery` & Scan bar `DataGrid.tsx`). Semua di `redis.go` — kerjakan satu pelaksana agar tidak konflik.
  2. **RD-12** (`ListDatabases` dinamis Cluster/Cloud/`CONFIG GET` + hapus hardcoded 16 DB di `App.tsx` & `DatabaseExplorer.tsx`) + **RD-13** (`resolveSSHRemoteTarget` port 6379, koordinasi dengan plan_shared.md).
  3. **RD-10** (`isColumnEditable` di `DataGrid.tsx`, tombol `onAddRow` di `GridToolbar.tsx`, mutasi `JSON.SET` & `XADD` di `ApplyChanges`), **RD-11** (`UserManager.tsx` parsing `r[1]` `ACL LIST`), **RD-15** (ganti starter `KEYS *` → `SCAN`), dan **RD-16** (`supportsVectorSearch: true`, kuotasi filter `VectorSearchPanel.tsx`, guard `NaN`/`Inf` di `redisearch.go`). Bisa paralel antara sisi frontend dan backend setelah langkah 1 selesai.

- **Fase 3 — P2 Fitur Klien Redis Modern**
  1. **RD-23** (`ServerInfoProvider` untuk Valkey/Dragonfly/modul) & **RD-17** (proteksi biner non-UTF8 + `STRLEN`/`GETRANGE` di daftar `keys`).
  2. **RD-18** (URI `redis://`/`rediss://`/`unix://`, Cluster `UniversalClient` + `ForEachMaster`, Sentinel di `session_manager.go` & `ConnectionDialog.tsx`). Bergantung pada RD-04 dan RD-12.
  3. **RD-19** (Tree view namespace `:` + `ScanRedisKeys` "Load More"), **RD-20** (UI RedisJSON & Stream Consumer Groups), **RD-21** (Live Pub/Sub Monitor), **RD-22** (Slowlog & Memory Analyzer di `RedisInfoModal.tsx`).

- **Fase 4 — P3 Penyempurnaan & Pembersihan**
  - **RD-26** (`ZSET` `+inf`/`-inf`), **RD-27** (guard `CompareTableData` & label UI, koordinasi dengan plan_shared.md), **RD-24** (ACL editor lanjutan), **RD-25** (Lua Functions inspector & whitelist `*_RO`), dan finalisasi cakupan **RD-29**.

File rawan konflik bila dikerjakan paralel:
- `internal/driver/redis/redis.go` → disentuh hampir semua item backend (`RD-01`, `RD-03`, `RD-04`, `RD-05`, `RD-07`, `RD-08`, `RD-09`, `RD-10`, `RD-12`, `RD-17`, `RD-18`, `RD-23`, `RD-26`, `RD-28`). Pecah menjadi file terpisah per tanggung jawab saat refactoring: `redis.go` (koneksi & pool), `commands.go` (parser & `Execute`/`formatRedisResult`), `dml.go` (`GenerateDMLPreview` & `ApplyChanges`), `backup.go` (`RD-06`), `pubsub.go` (`RD-21`).
- `internal/driver/splitter.go` & `internal/manager/session_manager.go` → juga disentuh oleh driver lain dan plan_shared.md (`RD-01`, `RD-03`, `RD-13`, `RD-18`, `RD-25`).
- `frontend/src/components/layout/DatabaseExplorer.tsx` (8.498 baris) → disentuh oleh `RD-02`, `RD-06`, `RD-12`, `RD-14`, `RD-15`, `RD-19`, `RD-21`, `RD-27`. Kerjakan perubahan di file ini secara berurutan.
- `frontend/src/components/grid/DataGrid.tsx` → disentuh oleh `RD-09`, `RD-10`, `RD-14`.

---

## 6. Catatan untuk pelaksana

- **Menjalankan test & vet**:
  ```bash
  cd /home/tss/project/dhub
  /home/tss/sdk/go1.25.0/bin/go test -race -v ./internal/driver/redis/... ./internal/driver/... ./internal/manager/...
  /home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/... ./internal/manager/... ./internal/services/...
  ```
- **Menyiapkan server lokal dengan Docker (untuk uji manual & integrasi)**:
  - Redis Stack (menyertakan RediSearch + RedisJSON + Stream):
    ```bash
    docker run -d --name dhub-redis-stack -p 6379:6379 redis/redis-stack-server:latest
    ```
  - Valkey 8 dengan password & ACL:
    ```bash
    docker run -d --name dhub-valkey -p 6380:6379 valkey/valkey:8-alpine valkey-server --requirepass secret --databases 8
    ```
  - Redis Cluster 3-master lokal (untuk menguji `RD-12` & `RD-18`):
    ```bash
    docker run -d --name dhub-redis-cluster -e IP=127.0.0.1 -p 7000-7005:7000-7005 grokzen/redis-cluster:latest
    ```
- **Jebakan umum pada `go-redis/v9` dan protokol Redis**:
  1. **Default RESP3 (`Protocol: 3`)**: Sejak `go-redis` v9 (`options.go:685`), koneksi ke Redis 6+ otomatis mengirim `HELLO 3`. Akibatnya `conn.Do(ctx, ...).Result()` mengembalikan `map[any]any` untuk map RESP3 (bukan `[]any` seperti di RESP2 / `go-redis` v8!). Selalu uji `formatRedisResult`, `FT.INFO`, `FT.SEARCH`, `XINFO`, dan `ACL GETUSER` terhadap **kedua** bentuk balasan (RESP2 slice berpasangan **dan** RESP3 `map[any]any`).
  2. **`Client.Conn()` vs `Client.EphemeralConn()`**: Jangan pernah memanggil `SELECT`, `MULTI`, `AUTH`, `HELLO`, atau `CLIENT TRACKING` di atas `client.Conn()` karena soketnya dikembalikan bulat-bulat ke pool bersama saat `Close()`. Gunakan pool tersendiri per `Options.DB` atau `client.EphemeralConn()` (`redis.go:2694`) yang otomatis membuang koneksi saat `Close()`.
  3. **Jangan kirim `SELECT 0`**: Pada Redis Cluster dan banyak layanan cloud serverless, perintah `SELECT` (bahkan `SELECT 0`!) langsung ditolak dengan error. Biarkan `Options.DB = 0` pada `go-redis` yang hanya mengirim `SELECT` apabila `DB > 0`.
  4. **Perilaku `SCAN` pada keyspace jarang**: Satu panggilan `SCAN cursor MATCH prefix:* COUNT 250` **boleh dan sering mengembalikan batch kosong `[]` dengan `cursor != 0`** ketika key yang cocok jarang! Loop `SCAN` **hanya** boleh berhenti ketika `cursor == 0` (atau batas waktu/jumlah maksimum tercapai), jangan pernah berhenti karena `len(batch) == 0`!
  5. **String biner di Go vs JSON**: Di Go, `string` boleh memuat byte arbitrer non-UTF8 (`\x00`..`\xff`), tetapi begitu melewati `encoding/json` (jembatan Wails Go ↔ TypeScript) atau dikonversi ke `[]rune`, byte non-UTF8 berubah menjadi `U+FFFD` (`0xEF 0xBF 0xBD`). Untuk operasi biner (`DUMP`/`RESTORE`, `\xHH` di parser argumen, vector float32 blob), selalu rakit menggunakan `[]byte` / `bytes.Buffer`, bukan `[]rune` atau `strings.Builder` berbasis rune!
  6. **Float spesial (`+Inf`, `-Inf`, `NaN`)**: Skor `ZSET` dan balasan `RespFloat` di Redis mendukung `inf`/`-inf`, sedangkan `encoding/json` standar Go menolak me-marshal `math.Inf` / `math.NaN` dengan error fatal. Selalu konversi `math.IsInf`/`math.IsNaN` sebelum menaruh `float64` ke dalam `QueryResult.Rows`.
