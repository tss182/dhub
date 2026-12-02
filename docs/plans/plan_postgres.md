# Rencana Perbaikan Driver PostgreSQL (incl. pgvector) — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/postgres/postgres.go` (1328 baris) | pool per database, Execute, metadata, DDL, ApplyChanges, COPY |
| Backend pgvector | `internal/driver/postgres/pgvector.go` (454 baris) | status ekstensi, overview indeks, vector search read-only |
| Test | `internal/driver/postgres/postgres_test.go`, `pgvector_test.go` | hanya unit test murni (tanpa DB) |
| Session manager | `internal/manager/session_manager.go:311-403` (`createDriver`, `case "postgres"`) | penyusunan URL koneksi, sslmode, read-only |
| Service | `internal/services/query_service.go` (cabang `postgres`: 166-171, 196-206, 213-231, 562-607), `export_service.go` (380-415, 977-1050), `schema_service.go` (305-360) | |
| Kode bersama yang disentuh | `internal/driver/executor.go`, `internal/driver/tab_session.go`, `internal/driver/splitter.go` | detail di plan_shared.md, di sini hanya dampak khusus PG |
| Frontend | `frontend/src/components/modals/CreateTableModal.tsx`, `PgVectorIndexModal.tsx`, `components/grid/VectorSearchPanel.tsx`, `components/users/UserManager.tsx`, `components/layout/DatabaseExplorer.tsx`, `utils/pgvector.ts`, `utils/driverCapabilities.ts`, `App.tsx` | |
| Library | `github.com/jackc/pgx/v5 v5.13.0` (go.mod baris 10), Go 1.26.0 | perilaku diverifikasi dari module cache |

Hasil test (dijalankan saat review, tanpa docker):

- `go test ./internal/driver/postgres/...` → **lulus** (17 test, 1 paket). Tidak ada integration test yang butuh DB live di paket ini.
- `go vet ./internal/driver/postgres/...` → **bersih** (exit 0).

Perilaku pgx yang diverifikasi dari source library dan dipakai sebagai dasar temuan:

- `stdlib/sql.go:828-833`: kolom `float4` dikembalikan sebagai `float64(float32)`.
- `stdlib/sql.go:903-908` (default case): `numeric`, `uuid`, `interval`, `time`, `timetz`, array, enum, `vector` dikembalikan sebagai `string`. Jadi presisi `numeric` aman.
- `pgconn/pgconn.go:1914-1927` (`ResultReader.Close`): sisa baris hasil query **dibaca sampai habis** saat rows ditutup.
- `pgconn/config.go:499-501`: handler pembatalan context default adalah `DeadlineContextWatcherHandler`. Artinya context yang dibatalkan **memutus koneksi**, tidak mengirim CancelRequest.
- `stdlib/sql.go:566-575` (`ResetSession`): koneksi dengan transaksi terbuka dibuang saat dikembalikan ke pool. Ini sudah benar, jadi pool tidak "teracuni" oleh transaksi gantung.
- `extended_query_builder.go:139-145`: argumen `string` selalu dikirim dalam format teks, jadi edit grid (nilai string) untuk `bytea`, `timestamptz`, `uuid`, `numeric` di-parse server dengan benar.
- `values.go:27-60` (`encodeCopyValue`): COPY FROM memakai format biner. Untuk OID yang tidak terdaftar (mis. `vector`), string dikirim mentah sebagai biner.

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| PG-01 | Designer ALTER TABLE salah membaca tipe PG (timestamptz → timestamp, varchar → char(1), double precision, array) | BUG | P0 | M |
| PG-02 | Designer ALTER TABLE menghapus DEFAULT `nextval()` kolom serial | BUG | P0 | S |
| PG-03 | Transaksi manual: `COMMIT`/`ROLLBACK`/`BEGIN` yang diketik user tidak terdeteksi, status `IsAborted` tidak akurat | BUG | P1 | M |
| PG-04 | Pool maksimal 4 koneksi + koneksi tab yang di-pin → explorer/query macet | BUG | P1 | S |
| PG-05 | Cancel query di dalam transaksi manual memutus koneksi (`TrackExecution` kosong) | BUG | P1 | M |
| PG-06 | `DROP DATABASE`: pool target tidak ditutup karena nama di-uppercase | BUG | P1 | S |
| PG-07 | `SET search_path TO "<schema>", public` membuang schema lain (mis. `extensions` di Supabase) | BUG | P1 | S |
| PG-08 | Halaman pertama tanpa LIMIT di server: seluruh tabel ditransfer (akar di kode bersama) | BUG | P1 | S |
| PG-09 | Nilai `real`/`float4` tampil salah (0.1 → 0.10000000149011612) | BUG | P1 | S |
| PG-10 | Identifier PG di SQL frontend tidak di-escape (`"` di nama DB/schema/kolom) | BUG | P1 | M |
| PG-11 | Import PG (ON CONFLICT / OVERRIDING) mengeksekusi SQL literal dari `formatSQLVal` | BUG | P1 | M |
| PG-12 | Build indeks HNSW/IVFFlat dibunuh timeout 5 menit; progres build tidak dipantau | BUG | P1 | M |
| PG-13 | Password role dikirim sebagai SQL teks biasa (`PASSWORD '...'`) | BUG | P1 | M |
| PG-14 | Edit permission role: REVOKE lalu GRANT tidak atomik | BUG | P2 | S |
| PG-15 | Export COPY native mengabaikan schema (search_path) | BUG | P2 | S |
| PG-16 | Import COPY native gagal untuk tipe ekstensi (`vector`, PostGIS, hstore) — perlu verifikasi | BUG | P2 | M |
| PG-17 | DDL hasil generate tidak lengkap/salah (PARTITION BY, DEFERRABLE, EXCLUDE, nama PK, kolom virtual PG18) | BUG | P2 | M |
| PG-18 | `ListObjects` menelan semua error; join `pg_description` tanpa `classoid` | BUG | P2 | S |
| PG-19 | Tree explorer dibanjiri fungsi/tipe milik ekstensi dan partisi anak | FITUR | P2 | M |
| PG-20 | Deteksi kolom pgvector gagal bila tipe ter-qualify schema (`extensions.vector`) | BUG | P2 | S |
| PG-21 | Hybrid search: `fts_hits` LIMIT tanpa ORDER BY; two-stage selalu cosine | BUG | P2 | S |
| PG-22 | Benchmark recall menjalankan 4 query paralel (timing bias, pool habis) | BUG | P2 | S |
| PG-23 | Default `sslmode=disable` | HAPUS | P2 | S |
| PG-24 | Pesan `RAISE NOTICE` / server notice tidak ditampilkan | FITUR | P2 | M |
| PG-25 | Manajemen role membership dan `ALTER DEFAULT PRIVILEGES` belum ada | FITUR | P2 | L |
| PG-26 | State sesi tab (SET ROLE, search_path, temp table) bocor ke pool (akar di kode bersama) | BUG | P2 | S |
| PG-27 | Kode mati: `PostgresDriver.BeginTx`, cabang `time`/`timetz` PG di `normalizeScannedValue` | HAPUS | P3 | S |
| PG-28 | Designer: nama tipe custom di-uppercase, pencocokan kolom case-insensitive | BUG | P3 | S |
| PG-29 | Tidak ada integration test driver PG (tipe data, ApplyChanges, cancel, tx) | TEKNIS | P3 | M |
| PG-30 | `timestamptz` ditampilkan dalam zona waktu OS, tanggal BC — perlu verifikasi | BUG | P3 | S |
| PG-31 | pgvector: install tanpa pilihan schema; status menelan error | FITUR | P3 | S |
| PG-32 | `ApplyChanges` batch INSERT bisa melewati batas 65535 parameter | BUG | P3 | S |
| PG-33 | `dbFor` bisa menutup pool yang baru saja diberikan ke goroutine lain | BUG | P3 | S |

Jumlah: P0 = 2, P1 = 11, P2 = 13, P3 = 7.

## 2. Detail temuan

### PG-01 — Designer ALTER TABLE salah membaca tipe PG

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/modals/CreateTableModal.tsx:518-530` (`parseColumnType`)
  - `frontend/src/components/modals/CreateTableModal.tsx:2069-2080` (pemetaan kolom asli saat mode edit)
  - `frontend/src/components/modals/CreateTableModal.tsx:951-957` (`generateAlterSql`, cabang `isPostgres`, diff tipe)
- **Masalah**: `ColumnMeta.dataType` dari backend adalah hasil `format_type()` (`postgres.go:597`), contohnya `timestamp with time zone`, `character varying`, `double precision`, `character varying(255)[]`. `parseColumnType` memotong pada spasi pertama bila tidak ada kurung:
  ```ts
  const parts = clean.split(/\s+/);
  return { baseType: parts[0].toUpperCase(), lengthOrValues: '' };
  ```
  Hasilnya `timestamp with time zone` → `TIMESTAMP`, `character varying` → `CHARACTER`, `double precision` → `DOUBLE`, `time with time zone` → `TIME`. Untuk `timestamp(3) with time zone`, potongan kurung menghasilkan `TIMESTAMP` + `3`. Untuk `character varying(255)[]`, akhiran `[]` hilang. Lalu di baris 954-957 kondisi diff selalu benar, sehingga setiap kali tabel disimpan (walaupun user hanya menambah komentar) dibuat:
  ```sql
  ALTER TABLE "public"."t" ALTER COLUMN "created_at" TYPE TIMESTAMP;   -- timestamptz → timestamp
  ALTER TABLE "public"."t" ALTER COLUMN "name" TYPE CHARACTER;         -- varchar → char(1)
  ALTER TABLE "public"."t" ALTER COLUMN "score" TYPE DOUBLE;           -- error: type "double" does not exist
  ```
- **Dampak**: kolom `timestamptz` diam-diam dikonversi ke `timestamp` (info zona waktu hilang, nilai digeser oleh TimeZone sesi). Kolom `varchar` tanpa panjang jadi `char(1)` atau ALTER gagal. Tabel yang punya kolom `double precision` atau array tidak bisa diedit sama sekali. Semua ALTER juga mengambil lock `ACCESS EXCLUSIVE`.
- **Cara reproduksi**:
  1. `CREATE TABLE t (id serial primary key, created_at timestamptz default now(), name varchar, score double precision);`
  2. Buka tabel di designer (Edit Table), tambahkan kolom baru `note text`, lihat SQL preview.
  3. Preview berisi `ALTER COLUMN "created_at" TYPE TIMESTAMP`, `"name" TYPE CHARACTER`, `"score" TYPE DOUBLE`.
- **Langkah perbaikan**:
  1. Di `CreateTableModal.tsx`, buat fungsi baru `parsePgColumnType(typeStr: string): { baseType: string; lengthOrValues: string; arraySuffix: string }` khusus PostgreSQL. Aturan:
     - Ambil akhiran array: `const m = s.match(/((?:\[\])+)$/)`, simpan di `arraySuffix`, buang dari string.
     - Cocokkan regex `^(.+?)\s*\(([^)]*)\)\s*(.*)$`. Bila cocok: `baseType = (grup1 + (grup3 ? ' ' + grup3 : '')).toUpperCase()`, `lengthOrValues = grup2`. Contoh `timestamp(3) with time zone` → `TIMESTAMP WITH TIME ZONE` + `3`.
     - Bila tidak cocok: `baseType = s.toUpperCase()` (seluruh string, jangan dipotong spasi).
  2. Simpan `arraySuffix` di `ColumnDefinition` (tambah field opsional `arraySuffix?: string`).
  3. Buat helper `buildPgFullType(col)` yang menyusun tipe yang benar: tipe dengan modifier di tengah (`TIMESTAMP`, `TIME` + `WITH/WITHOUT TIME ZONE`) harus disusun `TIMESTAMP(3) WITH TIME ZONE`, bukan `TIMESTAMP WITH TIME ZONE(3)`. Contoh:
     ```ts
     function buildPgFullType(base: string, len: string, arr = ''): string {
       const b = base.trim().toUpperCase();
       const m = b.match(/^(TIMESTAMP|TIME)\s+(WITH|WITHOUT)\s+TIME\s+ZONE$/);
       if (m && len) return `${m[1]}(${len}) ${m[2]} TIME ZONE${arr}`;
       if (/^INTERVAL\b/.test(b) && len) return `${b}(${len})${arr}`;
       return len ? `${b}(${len})${arr}` : `${b}${arr}`;
     }
     ```
  4. Di mapping baris 2069-2080, pakai `parsePgColumnType` bila `driver === 'postgres'`.
  5. Di diff baris 951-957 (dan di CREATE baris ~1567-1570), bandingkan **tipe yang dinormalisasi**: `normalizePgType(origMatch.dataType) !== normalizePgType(buildPgFullType(...))`. `normalizePgType` = lowercase, rapikan spasi, dan petakan alias: `timestamptz`↔`timestamp with time zone`, `timestamp`↔`timestamp without time zone`, `varchar`↔`character varying`, `int`/`int4`↔`integer`, `int8`↔`bigint`, `int2`↔`smallint`, `float8`↔`double precision`, `float4`↔`real`, `bool`↔`boolean`, `timetz`↔`time with time zone`, `time`↔`time without time zone`.
  6. Saat tipe benar-benar berubah, tambahkan `USING "<kolom>"::<tipe baru>` agar konversi text→int dan sejenisnya tidak gagal: ``ALTER COLUMN "x" TYPE ${newType} USING "x"::${newType}``.
- **Test yang harus ditambah** (Vitest, file baru `frontend/src/components/modals/__tests__/pgAlter.test.ts`; ekspor `parsePgColumnType`, `buildPgFullType`, `generateAlterSql` bila belum diekspor):
  - `parsePgColumnType('timestamp with time zone')` → `{baseType:'TIMESTAMP WITH TIME ZONE', lengthOrValues:'', arraySuffix:''}`.
  - `parsePgColumnType('timestamp(3) with time zone')` → `TIMESTAMP WITH TIME ZONE`, `3`.
  - `parsePgColumnType('character varying(255)[]')` → `CHARACTER VARYING`, `255`, `[]`.
  - `parsePgColumnType('double precision')` → `DOUBLE PRECISION`.
  - `generateAlterSql` dengan kolom asli `{name:'created_at', dataType:'timestamp with time zone'}` dan kolom baru hasil mapping tanpa perubahan → output `-- No changes detected...`.
- **Kriteria selesai**:
  - [ ] Membuka dan menyimpan tabel tanpa perubahan menghasilkan "No changes detected" untuk tabel berisi `timestamptz`, `timetz`, `varchar`, `double precision`, `numeric(10,2)`, `text[]`, `varchar(20)[]`, `vector(3)`.
  - [ ] Mengubah `integer` ke `bigint` menghasilkan satu `ALTER COLUMN ... TYPE BIGINT USING ...`.
  - [ ] Test Vitest di atas lulus.

### PG-02 — Designer ALTER TABLE menghapus DEFAULT `nextval()` kolom serial

- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**: `frontend/src/components/modals/CreateTableModal.tsx:962-971` (`generateAlterSql`, cabang `isPostgres`); sumber data `internal/driver/postgres/postgres.go:628-640` (`GetTableStructure`).
- **Masalah**: Untuk kolom `serial`, backend mengisi `DefaultValue = "nextval('t_id_seq'::regclass)"`, `DefaultKind = "DEFAULT"`, `IsAutoIncr = true` (postgres.go:634-639). Di designer, `isAutoIncrement` jadi `true`, lalu:
  ```ts
  const newDef = !isGenerated && !col.isAutoIncrement ? col.defaultValue.trim() : '';   // '' untuk serial
  if (origMatch.defaultKind !== 'IDENTITY_ALWAYS' && ... ) {
    if (origDef !== newDef) { if (!newDef) statements.push(`... DROP DEFAULT;`) ...
  ```
  `origDef` berisi `nextval(...)`, `newDef` kosong, sehingga `DROP DEFAULT` selalu dibuat.
- **Dampak**: setiap edit tabel yang punya PK `serial`/`bigserial` menghapus default sequence. INSERT berikutnya tanpa `id` gagal dengan `null value in column "id" violates not-null constraint`. Aplikasi produksi yang memakai tabel itu langsung rusak.
- **Cara reproduksi**: `CREATE TABLE s (id serial primary key, a text);` → Edit Table → tambah kolom `b text` → preview memuat `ALTER TABLE "public"."s" ALTER COLUMN "id" DROP DEFAULT;`.
- **Langkah perbaikan**:
  1. Di `generateAlterSql` cabang `isPostgres`, lewati diff default bila kolom asli auto-increment berbasis sequence dan user tidak mematikan auto-increment:
     ```ts
     const origIsSeq = /^nextval\(/i.test(origDef);
     if (origIsSeq && col.isAutoIncrement) {
       // tidak menyentuh default
     } else if (origMatch.defaultKind !== 'IDENTITY_ALWAYS' && ...) { ...kode lama... }
     ```
  2. Bila user mematikan auto-increment pada kolom serial (`origIsSeq && !col.isAutoIncrement`), baru buat `DROP DEFAULT` (perilaku yang memang diminta).
  3. Bila user menyalakan auto-increment pada kolom biasa yang sudah ada, buat `ALTER TABLE ... ALTER COLUMN "x" ADD GENERATED BY DEFAULT AS IDENTITY;` (saat ini tidak ditangani sama sekali di cabang edit).
- **Test yang harus ditambah**: di `pgAlter.test.ts`: kolom asli `{name:'id', dataType:'integer', defaultValue:"nextval('s_id_seq'::regclass)", defaultKind:'DEFAULT', isAutoIncrement:true}` dan kolom baru sama + `isAutoIncrement:true` → output tidak mengandung `DROP DEFAULT`. Kasus kedua: kolom baru `isAutoIncrement:false` → output mengandung `ALTER COLUMN "id" DROP DEFAULT;`.
- **Kriteria selesai**:
  - [ ] Edit tabel serial tanpa menyentuh kolom `id` tidak menghasilkan `DROP DEFAULT`.
  - [ ] Test lulus.

### PG-03 — Transaksi manual: COMMIT/ROLLBACK/BEGIN di SQL tidak terdeteksi

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/services/query_service.go:149-157` (guard hanya `if isMySQLFamily`), `query_service.go:196-206` (`IsAborted = true` untuk setiap error PG), `query_service.go:369-388` (`CommitTransaction`), `query_service.go:390-408` (`RollbackTransaction`).
- **Masalah**:
  1. Saat transaksi manual aktif, user PG bisa mengetik `COMMIT;` atau `ROLLBACK;` di editor. Statement itu dijalankan lewat `activeTxSession.Tx.ExecContext`. Server menutup transaksi, tetapi `TxSession` tetap dianggap terbuka. Statement berikutnya berjalan dalam mode autocommit, sementara UI masih menampilkan "transaksi aktif". Tombol Rollback lalu memanggil `Tx.Rollback()` yang hanya memberi WARNING "there is no transaction in progress" dan mengembalikan sukses. User mengira perubahan dibatalkan padahal sudah ter-commit.
  2. Setelah error, `IsAborted = true`. Bila user lalu mengetik `ROLLBACK TO SAVEPOINT sp;` di SQL, transaksi sudah sehat lagi, tetapi `IsAborted` tetap `true` sehingga Commit ditolak.
- **Dampak**: perubahan data ter-commit tanpa disadari, atau transaksi sehat tidak bisa di-commit.
- **Cara reproduksi**: Begin transaction (tombol) → jalankan `UPDATE t SET a=1 WHERE id=1; COMMIT; UPDATE t SET a=2 WHERE id=2;` → klik Rollback → baris id=2 tetap berubah.
- **Langkah perbaikan** (pakai status transaksi asli dari protokol PG, bukan tebakan parsing):
  1. Kode bersama `internal/driver/tab_session.go`: tambahkan method `func (m *TabSessionManager) WithRawConn(tabID string, fn func(driverConn any) error) error` yang mengambil `e.conn` milik tab dan memanggil `e.conn.Raw(fn)`. (Perubahan kecil di kode bersama; koordinasikan dengan plan_shared.md.)
  2. Di `postgres.go`, tambahkan:
     ```go
     // TabTxStatus mengembalikan 'I' (idle), 'T' (dalam transaksi), 'E' (transaksi gagal).
     func (p *PostgresDriver) TabTxStatus(tabID string) (byte, error) {
         var st byte
         err := p.tabSessionMgr().WithRawConn(tabID, func(dc any) error {
             c, ok := dc.(*stdlib.Conn)
             if !ok { return fmt.Errorf("unexpected driver conn %T", dc) }
             st = c.Conn().PgConn().TxStatus()
             return nil
         })
         return st, err
     }
     ```
  3. Di `query_service.go`, setelah `ExecuteStatementsWithDialect` pada cabang tx (baris 172), bila `drvDialect == "postgres"` dan driver mengimplementasikan `interface{ TabTxStatus(string) (byte, error) }`:
     - `'I'` → transaksi sudah ditutup oleh SQL user: hapus `q.activeTx[req.TabID]`, panggil `TabDriver.TxEnded`, set `res.TxClosed = true` (frontend sudah menangani `txClosed`, App.tsx:2072-2078).
     - `'E'` → `IsAborted = true`.
     - `'T'` → `IsAborted = false`.
     Ganti logika baris 204-206 dengan hasil ini.
  4. Perlu verifikasi: apakah `sql.Conn.Raw` bisa dipanggil saat `sql.Tx` dari conn yang sama masih terbuka. Cara cek: test integrasi di langkah test di bawah. Bila tidak bisa, alternatifnya ambil status lewat `SELECT 1` tidak memungkinkan; pakai alternatif menyimpan `*stdlib.Conn` saat `BeginTxForTab` (ambil via `conn.Raw` **sebelum** `BeginTx`) dan baca `TxStatus()` langsung (pgconn aman dibaca dari goroutine yang sama setelah eksekusi selesai).
- **Test yang harus ditambah** (integration, file baru `internal/services/query_service_pg_integration_test.go`, skip bila env `DHUB_PG_DSN` kosong):
  - `TestPGManualTx_UserCommitClosesSession`: Begin → ExecuteQuery `"INSERT INTO t VALUES (1); COMMIT;"` → expected `res.TxClosed == true` dan `GetTransactionStatus(tab).IsOpen == false`.
  - `TestPGManualTx_RollbackToSavepointClearsAborted`: Begin → `SAVEPOINT a; SELECT 1/0;` (error) → `ROLLBACK TO SAVEPOINT a;` → `CommitTransaction` sukses.
- **Kriteria selesai**:
  - [ ] Kedua test lulus terhadap PG 16/17/18.
  - [ ] UI menampilkan peringatan "A statement implicitly committed..." setelah `COMMIT` manual.

### PG-04 — Pool maksimal 4 koneksi + koneksi tab yang di-pin

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:55-65` (`openPool`: `SetMaxOpenConns(4)`), `internal/driver/tab_session.go:47-79` (`Acquire` mem-pin satu `*sql.Conn` per tab sampai tab ditutup), `postgres.go:1048-1066` (`CancelExecution` memakai pool yang sama).
- **Masalah**: setiap worksheet yang pernah menjalankan query mem-pin satu koneksi dari pool database tersebut (`App.tsx:2057` mengirim `tabId`). Dengan 4 worksheet terbuka pada database yang sama, pool penuh. Semua operasi lain pada database itu (explorer `GetObjects`, `GetTableStructure`, `ApplyChanges`, buka tabel, worksheet ke-5) menunggu sampai timeout. `CancelExecution` juga butuh koneksi dari pool yang sama sehingga gagal setelah 5 detik.
- **Dampak**: aplikasi terlihat hang tanpa pesan jelas setelah user membuka beberapa tab.
- **Cara reproduksi**: buka 4 worksheet ke database yang sama, jalankan `SELECT 1` di masing-masing, lalu klik refresh di explorer atau buka worksheet ke-5 dan jalankan query → menunggu lama/timeout.
- **Langkah perbaikan**:
  1. Pisahkan pool untuk sesi tab dari pool metadata. Di `PostgresDriver`, tambahkan field `tabPools map[string]*sql.DB` dengan `SetMaxOpenConns(0)` (tanpa batas; jumlah dibatasi oleh jumlah tab) dan `SetMaxIdleConns(0)`. Ubah `tabSessionMgr()` agar memakai `p.tabPoolFor` (fungsi baru, salinan `dbFor` yang membaca/menulis `tabPools`).
  2. Pool metadata (`dbFor`) tetap kecil (naikkan ke 6 boleh), tetapi sekarang tidak pernah di-pin.
  3. `Close()` dan `CloseDatabasePool()` juga harus menutup `tabPools`.
  4. Untuk `CancelExecution`, jangan memakai pool: buka koneksi singkat `pgx.Connect(cctx, connStrFor(entry.db))`, jalankan `SELECT pg_cancel_backend($1)`, lalu `Close`. `connStrFor` = logika URL di `dbFor` (ekstrak ke fungsi bersama).
- **Test yang harus ditambah**:
  - Unit (tanpa DB, karena `sql.Open` lazy): `TestTabSessionsUseSeparatePool` — setelah `drv.tabSessionMgr()` dibuat, `drv.tabPoolFor("appdb") != drv.db`.
  - Integration: `TestPGPinnedTabsDoNotStarveMetadata` — Acquire 6 tab berbeda, lalu `ListSchemas` dengan context 3 detik harus sukses.
- **Kriteria selesai**:
  - [ ] Dengan 6 worksheet aktif, explorer tetap responsif.
  - [ ] Cancel bekerja walaupun banyak tab terbuka.

### PG-05 — Cancel query di dalam transaksi manual memutus koneksi

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/driver/postgres/postgres.go:1044-1046` (`TrackExecution` mengembalikan `func() {}`), `query_service.go:160-165` (memanggil `TrackExecution` pada cabang tx), `query_service.go:274-295` (`CancelQuery`: bila server tidak menangani, `op.cancel()`).
- **Masalah**: pada transaksi manual, query dijalankan lewat `activeTxSession.Tx`, bukan `Execute`, sehingga pid backend tidak pernah didaftarkan ke `activeExecs`. `CancelExecution` mengembalikan `false`, lalu service membatalkan context. Karena pgx memakai `DeadlineContextWatcherHandler` (pgconn/config.go:499-501), koneksi diputus dan transaksi hilang. UI masih menganggap transaksi terbuka; statement berikutnya gagal "conn closed".
- **Dampak**: user kehilangan seluruh pekerjaan transaksi hanya karena menekan Cancel pada satu query lambat.
- **Cara reproduksi**: Begin → `UPDATE t SET a=1;` → jalankan `SELECT pg_sleep(30);` → Cancel → jalankan `SELECT 1;` → error koneksi; perubahan UPDATE hilang.
- **Langkah perbaikan**:
  1. Tambahkan field `tabPIDs map[string]pgExecEntry` (dilindungi `execMu`) di `PostgresDriver`.
  2. Di `BeginTxForTab` (postgres.go:1032): sebelum memanggil manager, `conn, release, _, err := p.tabSessionMgr().Acquire(ctx, tabID, database)`; `SELECT pg_backend_pid()` → simpan `tabPIDs[tabID]`; `release()`; lalu panggil `BeginTxForTab` manager seperti sekarang. Di `Execute` cabang TabID (postgres.go:978-984), isi `tabPIDs[req.TabID]` juga (sekali per koneksi; reset bila `sessionReset`).
  3. Implementasikan:
     ```go
     func (p *PostgresDriver) TrackExecution(executionID, tabID string) func() {
         p.execMu.Lock()
         entry, ok := p.tabPIDs[tabID]
         if ok && executionID != "" {
             if p.activeExecs == nil { p.activeExecs = map[string]pgExecEntry{} }
             p.activeExecs[executionID] = entry
         }
         p.execMu.Unlock()
         return func() { p.execMu.Lock(); delete(p.activeExecs, executionID); p.execMu.Unlock() }
     }
     ```
  4. `CloseSession` dan `TxEnded` tidak menghapus pid (koneksi masih sama), tetapi `CloseSession` harus `delete(p.tabPIDs, tabID)`.
  5. Setelah `pg_cancel_backend` berhasil, transaksi PG masuk status aborted (`E`). PG-03 akan menandai `IsAborted` dengan benar; user bisa `ROLLBACK TO SAVEPOINT` atau Rollback.
- **Test yang harus ditambah**: integration `TestPGCancelInsideManualTxKeepsConnection` — Begin, jalankan `pg_sleep(10)` di goroutine, panggil `CancelQuery` setelah 500 ms, expected error SQLSTATE `57014`, lalu `RollbackTransaction` sukses dan `ExecuteQuery("SELECT 1")` pada tab yang sama sukses tanpa `SessionReset`.
- **Kriteria selesai**:
  - [ ] `CancelExecution` mengembalikan `true` untuk query dalam transaksi manual.
  - [ ] Koneksi tab tidak diganti setelah cancel.

### PG-06 — DROP DATABASE: pool target tidak ditutup

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/services/query_service.go:213-231` (cabang `drvDialect == "postgres"` sebelum `drv.Execute`), `internal/driver/postgres/postgres.go:243-260` (`CloseDatabasePool`).
- **Masalah**: nama target diambil dari `cleanUpper := strings.ToUpper(...)`, jadi `DROP DATABASE "mydb";` menghasilkan target `MYDB`. Map `p.pools` memakai nama asli (`mydb`), sehingga pool tidak ditutup. Sintaks `DROP DATABASE mydb WITH (FORCE)` menghasilkan token terakhir `(FORCE)` yang tidak cocok dengan `"FORCE)"`, sehingga target menjadi `(FORCE)`. Koneksi tab yang di-pin ke database itu juga tidak ditutup.
- **Dampak**: setelah user membuka database `mydb` di explorer, Drop Database gagal dengan `database "mydb" is being accessed by other users` sampai koneksi idle kedaluwarsa (2 menit, postgres.go:62).
- **Cara reproduksi**: buka tree database `mydb` → klik kanan Drop Database (DatabaseExplorer.tsx:2267 mengirim `DROP DATABASE "mydb";`) → error.
- **Langkah perbaikan**:
  1. Pindahkan parsing ke driver: tambahkan `func ParseDropDatabaseTarget(sql string) (string, bool)` di `postgres.go`. Gunakan teks asli (bukan uppercase). Aturan: lewati komentar awal (`driver.StripLeadingComments`), cocokkan regex case-insensitive `^\s*DROP\s+DATABASE\s+(?:IF\s+EXISTS\s+)?("(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)`. Bila identifier ber-quote, buang quote dan ganti `""` → `"`. Bila tidak ber-quote, `strings.ToLower` (PG melipat identifier tanpa quote ke huruf kecil).
  2. Tambahkan method `PrepareDropDatabase(sql string)` di `PostgresDriver` yang memanggil parser, lalu `CloseDatabasePool(target)` dan menutup sesi tab yang `e.db == target` (butuh method kecil di `TabSessionManager`: `CloseSessionsForDatabase(db string)`; kode bersama).
  3. Di `query_service.go:213-231`, ganti seluruh blok dengan `if pd, ok := drv.(interface{ PrepareDropDatabase(string) }); ok { pd.PrepareDropDatabase(req.SQL) }`.
- **Test yang harus ditambah**: `TestParseDropDatabaseTarget` (unit, `postgres_test.go`):
  - `DROP DATABASE "mydb";` → `mydb`
  - `drop database MyDb` → `mydb`
  - `DROP DATABASE IF EXISTS "My""Db" WITH (FORCE);` → `My"Db`
  - `-- c\nDROP DATABASE x (FORCE)` → `x`
  - `DROP TABLE x` → `ok=false`
- **Kriteria selesai**:
  - [ ] Drop database yang baru saja dibuka di explorer berhasil.
  - [ ] Test lulus.

### PG-07 — `SET search_path` membuang schema lain

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:996-1005` (`Execute`), `postgres.go:1079-1086` (`StreamQuery`), `pgvector.go:432-436` (`ExecutePgVectorSearch`), `internal/services/query_service.go:166-171` (cabang transaksi manual).
- **Masalah**: semua tempat memakai `SET search_path TO "<schema>", public`. Nilai search_path bawaan role/database (mis. `"$user", public, extensions` di Supabase, atau opsi koneksi `searchPath` dari `OptionsJSON`, session_manager.go:390-392) hilang. Di Supabase, pgvector dipasang di schema `extensions`, jadi tipe `vector` dan operator `<=>` tidak ditemukan.
- **Dampak**: query `'[1,2,3]'::vector`, vector search panel, dan fungsi dari ekstensi di schema lain gagal dengan `type "vector" does not exist` / `operator does not exist`.
- **Cara reproduksi**: `CREATE SCHEMA extensions; CREATE EXTENSION vector SCHEMA extensions; ALTER DATABASE db SET search_path = "$user", public, extensions;` → reconnect → di worksheet dengan schema `public` jalankan `SELECT '[1,2]'::vector;` → error.
- **Langkah perbaikan**:
  1. Saat koneksi pertama kali dipakai, simpan search_path bawaan. Cara sederhana dan tanpa state: gunakan nilai default sesi dari `pg_settings.reset_val`:
     ```go
     const setSchemaSQL = `SELECT set_config('search_path',
         quote_ident($1) || COALESCE(NULLIF(', ' || (SELECT reset_val FROM pg_settings WHERE name = 'search_path'), ', '), ''),
         $2)`
     ```
     `$2` = `false` untuk `Execute`/`StreamQuery`, `true` (lokal transaksi) untuk tx dan vector search.
  2. Buat helper di `postgres.go`: `func setSchemaSearchPath(ctx context.Context, q driver.QueryExecer, schema string, local bool) error` yang memakai query di atas dengan parameter (tidak perlu `quoteIdent` manual).
  3. Ganti keempat lokasi agar memakai helper. Untuk `query_service.go:166-171`, ekspor helper sebagai `postgres.SetLocalSchemaSearchPath(ctx, tx, schema)`.
  4. Catatan: `RESET search_path` di `Execute`/`StreamQuery` tetap benar.
- **Test yang harus ditambah**: integration `TestPGSearchPathKeepsRoleDefault` — `ALTER ROLE current_user SET search_path = "$user", public, ext_s` (gunakan DB test sekali pakai), reconnect, `Execute` dengan `Schema:"app"` dan SQL `SHOW search_path` → expected `"app", "$user", public, ext_s` (atau setara).
- **Kriteria selesai**:
  - [ ] Pada setup seperti Supabase, `SELECT '[1,2]'::vector` berhasil di worksheet dan vector search panel.

### PG-08 — Halaman pertama tanpa LIMIT di server

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: `internal/driver/executor.go:31` (`wrapSelectForPaging`: `if offset <= 0 && dialect != "clickhouse" { return "", false }`), `executor.go:494-497` (`scanRowsResultSet` berhenti di limit+1 lalu `rows.Close`).
- **Masalah**: membuka tabel PG (App.tsx `loadTableData` mengirim `SELECT * FROM "s"."t";` dengan offset 0) tidak diberi LIMIT. Loop berhenti setelah limit+1 baris, tetapi `ResultReader.Close` pgx (pgconn.go:1914-1927) membaca seluruh sisa hasil. Server tetap menghitung dan mengirim semua baris.
- **Dampak**: membuka tabel 50 juta baris butuh menit, membebani jaringan/SSH, dan bisa kena timeout 5 menit. Akar masalah di kode bersama, lihat plan_shared.md.
- **Langkah perbaikan (ringkas)**: izinkan `postgres` memakai wrapper saat offset 0 (`LIMIT limit+1`), seperti ClickHouse. Fallback yang sudah ada untuk error "specified more than once" tetap dipakai.
- **Test yang harus ditambah**: `TestWrapSelectForPaging_PostgresFirstPage`: `wrapSelectForPaging("SELECT * FROM t", 100, 0, "postgres")` → `SELECT * FROM (SELECT * FROM t) AS dhub_page LIMIT 101 OFFSET 0`, `ok=true`.
- **Kriteria selesai**: [ ] `pg_stat_statements`/log server menunjukkan query dengan LIMIT saat membuka tabel.

### PG-09 — Nilai `real`/`float4` tampil salah

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**: pgx `stdlib/sql.go:828-833` mengembalikan `float64(float32)`; normalisasi di `internal/driver/executor.go:132-252` (`normalizeScannedValue`) tidak menangani kasus ini.
- **Masalah**: `SELECT 0.1::real` tampil `0.10000000149011612` di grid, export CSV/JSON, dan clipboard.
- **Dampak**: data tampil berbeda dari psql (`0.1`). User mengira data korup.
- **Cara reproduksi**: `SELECT 0.1::real AS r, 3.14::float4;`.
- **Langkah perbaikan**: di `normalizeScannedValue`, sebelum blok int64 (baris ~222), tambahkan cabang khusus PG. File ini kode bersama; perubahan kecil dan hanya untuk dialect postgres, koordinasikan dengan plan_shared.md:
  ```go
  if dialect == "postgres" && strings.EqualFold(dataType, "FLOAT4") {
      if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
          if g, err := strconv.ParseFloat(strconv.FormatFloat(f, 'g', -1, 32), 64); err == nil {
              return g
          }
      }
  }
  ```
  Nilai NaN/Infinity untuk `float4`/`float8` juga tidak bisa di-encode `encoding/json` (Wails akan gagal serialisasi). Kembalikan string `"NaN"`, `"Infinity"`, `"-Infinity"` untuk kedua tipe.
- **Test yang harus ditambah**: `TestNormalizeScannedValue_PGFloat4` di `internal/driver/executor_test.go`: input `float64(float32(0.1))`, `"FLOAT4"`, `"postgres"` → `0.1`. Input `math.NaN()`, `"FLOAT8"` → `"NaN"`.
- **Kriteria selesai**: [ ] grid menampilkan `0.1`; [ ] `SELECT 'NaN'::float8` tidak membuat hasil query gagal.

### PG-10 — Identifier PG di SQL frontend tidak di-escape

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi** (semua memakai `"${name}"` tanpa menggandakan `"`):
  - `frontend/src/components/layout/DatabaseExplorer.tsx:1835` (`CREATE DATABASE "${dbName}" ENCODING '${charset}'`), `:2195` (rename), `:2267` (`DROP DATABASE "${dbName}"`).
  - `frontend/src/components/users/UserManager.tsx:579`, `:880-884` (`"${targetSchema}"`).
  - `frontend/src/components/modals/CreateTableModal.tsx:555-561` (`generateTriggerDDL`), `:622-626`, `:921`, `:934`, `:952`, `:975-985`, `:1556-1610` (nama tabel/kolom/constraint/index/schema).
- **Masalah**: nama dari server (daftar database, schema) atau dari input user yang mengandung `"` menghasilkan SQL rusak atau SQL tambahan. Contoh: database bernama `x"; DROP DATABASE "prod` (bisa dibuat user lain di server bersama) → klik Drop pada database itu menjalankan `DROP DATABASE "x"; DROP DATABASE "prod";`. Charset `ENCODING '${...}'` juga tidak di-escape.
- **Dampak**: injeksi SQL lewat nama objek; minimal, objek dengan nama berisi `"` tidak bisa dikelola.
- **Langkah perbaikan**:
  1. Pakai helper yang sudah ada `quoteSqlIdentifier(driver, name)` di `frontend/src/utils/sqlIdentifier.ts` (dipakai App.tsx), atau buat `qPg = (s: string) => '"' + s.replace(/"/g, '""') + '"'` di `utils/sqlIdentifier.ts` dan ekspor.
  2. Ganti setiap `"${x}"` pada lokasi di atas dengan `${qPg(x)}`. Untuk literal string (charset, komentar) pakai `'${s.replace(/'/g, "''")}'`.
  3. Tambahkan aturan lint sederhana (opsional): grep di CI untuk pola `` `"${`` di file yang punya cabang postgres.
- **Test yang harus ditambah**: Vitest `sqlIdentifier.test.ts`: `qPg('a"b')` → `"a""b"`. Test `generateTriggerDDL({driver:'postgres', targetSchema:'s"x', tableName:'t', trigger:{name:'tr', ...}})` → mengandung `"s""x"."t"`.
- **Kriteria selesai**: [ ] grep `` `"\${`` pada cabang postgres di ketiga file tidak menemukan sisa; [ ] test lulus.

### PG-11 — Import PG mengeksekusi SQL literal dari `formatSQLVal`

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `internal/services/export_service.go:1015-1050` (cabang `isPgDrv && (OnConflict == "do_nothing" || OverridingSystemValue)`), `internal/driver/postgres/postgres.go:1108-1153` (`GenerateDMLPreview`), `postgres.go:1302-1328` (`formatSQLVal`).
- **Masalah**: fungsi preview dipakai untuk eksekusi nyata. Nilai string dari file CSV di-escape hanya dengan menggandakan `'`. Ini aman hanya bila `standard_conforming_strings = on`. Bila server/role/database men-set `off`, backslash menjadi escape dan nilai seperti `\'; DROP TABLE x; --` keluar dari literal. Selain itu `float64` NaN/Inf menjadi `NaN` tanpa quote (error kolom tidak ada), dan `OVERRIDING SYSTEM VALUE` disisipkan dengan `strings.Replace(clean, ") VALUES (", ...)` (rapuh). Setiap baris dieksekusi sebagai statement autocommit terpisah lewat `drv.Execute`.
- **Dampak**: kemungkinan injeksi SQL dari isi file import (pada konfigurasi server non-default), import parsial saat error.
- **Langkah perbaikan**:
  1. Tambahkan method baru di `postgres.go`: `func (p *PostgresDriver) InsertRows(ctx, database, schema, table string, changes []driver.RowChange, opts InsertOptions) (int64, error)` dengan `type InsertOptions struct { OnConflictDoNothing, OverridingSystemValue bool }`. Isi: salin logika batch INSERT parameterized dari `ApplyChanges` (postgres.go:1172-1236), lalu sisipkan `OVERRIDING SYSTEM VALUE` sebelum `VALUES` dan `ON CONFLICT DO NOTHING` di akhir saat menyusun `stmt`. Jalankan dalam satu transaksi per batch.
  2. Di `export_service.go:1015-1050`, ganti blok `GenerateDMLPreview` + `drv.Execute` dengan panggilan `pgDrv.InsertRows(...)`.
  3. Di `formatSQLVal` (tetap dipakai untuk preview), untuk string yang mengandung `\` pakai sintaks `E'...'` dengan `\` digandakan, supaya preview aman disalin pada kedua mode. Untuk float NaN/Inf kembalikan `'NaN'`, `'Infinity'`, `'-Infinity'` (ber-quote).
- **Test yang harus ditambah**:
  - Unit `TestFormatSQLVal_BackslashAndNaN`: `formatSQLVal("a\\b'c")` → `E'a\\\\b''c'`; `formatSQLVal(math.NaN())` → `'NaN'`.
  - Integration `TestPGInsertRows_OnConflictAndOverriding`: tabel `id int generated always as identity primary key, v text`; dua baris dengan `id=1` duplikat dan `OverridingSystemValue+OnConflictDoNothing` → affected 1, tidak error.
- **Kriteria selesai**: [ ] tidak ada lagi jalur eksekusi data yang memakai `GenerateDMLPreview`; [ ] test lulus.

### PG-12 — Build indeks vektor dibunuh timeout 5 menit

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `frontend/src/components/modals/PgVectorIndexModal.tsx:232-258` (`execSql` memakai `QueryService.ExecuteQuery`), `PgVectorIndexModal.tsx:165-172` (polling hanya bila `overview.inProgress` sudah berisi saat dimuat), `internal/services/query_service.go:124` (`context.WithTimeout(..., 5*time.Minute)`).
- **Masalah**: `CREATE INDEX CONCURRENTLY ... USING hnsw` pada jutaan baris biasa berjalan > 5 menit. Context habis → pgx memutus koneksi → UI menampilkan error, sementara indeks bisa tertinggal `INVALID` atau build masih jalan di server. Polling progres (`pg_stat_progress_create_index`) tidak aktif selama modal sendiri yang menjalankan build, karena `overview` hanya dimuat ulang setelah `execSql` selesai.
- **Dampak**: fitur utama pgvector (membangun indeks) tidak bisa dipakai di tabel besar; tersisa indeks INVALID.
- **Langkah perbaikan**:
  1. Tambahkan field `TimeoutSeconds int` (0 = default) di `driver.QueryRequest` (kode bersama, koordinasikan dengan plan_shared.md) dan pakai di `query_service.go:124`: bila `req.TimeoutSeconds < 0` → tanpa timeout (`context.WithCancel`), bila > 0 → timeout itu.
  2. Di `PgVectorIndexModal.tsx` `execSql`, kirim `timeoutSeconds: -1` untuk CREATE INDEX/REINDEX, dan kirim `executionId` yang disimpan di state supaya tombol "Cancel build" bisa memanggil `QueryService.CancelQuery(executionId)`.
  3. Mulai polling `loadAll(true)` setiap 2 detik selama `busyAction` berisi label build (ubah dependency `useEffect` baris 165-172 agar juga aktif saat `busyAction !== null`).
  4. Tambahkan opsi `maintenance_work_mem` dan `max_parallel_maintenance_workers` di form; prepend `SET maintenance_work_mem = '<n>'; SET max_parallel_maintenance_workers = <n>;` ke SQL (keduanya berjalan di koneksi yang sama karena `Execute` memakai satu `sql.Conn`), lalu `RESET` keduanya di akhir script.
- **Test yang harus ditambah**: Vitest untuk builder SQL (`generatedSql`) dengan memory 2GB → output diawali `SET maintenance_work_mem = '2GB';` dan diakhiri `RESET maintenance_work_mem;`. Manual: build HNSW 1 juta baris `vector(768)` selesai tanpa error dan progres terlihat.
- **Kriteria selesai**: [ ] build > 5 menit selesai; [ ] progres tampil selama build; [ ] Cancel menghentikan build dan UI menyarankan DROP indeks INVALID.

### PG-13 — Password role dikirim sebagai SQL teks biasa

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**: `frontend/src/components/users/UserManager.tsx:567` (`CREATE ROLE ... PASSWORD '...'`), `UserManager.tsx:977` (`ALTER ROLE ... WITH PASSWORD '...'`).
- **Masalah**: password plaintext masuk ke teks SQL. Server mencatatnya di log bila `log_statement = 'ddl'/'all'` atau saat statement error (`log_min_error_statement`), dan terlihat di `pg_stat_activity`. Dokumentasi PostgreSQL menyarankan mengenkripsi password di klien (seperti `\password` di psql). Tambahan: pada koneksi read-only, jalur "execution blocked" di `query_service.go:77-86` menyimpan SQL ke riwayat lokal tanpa memeriksa `SkipHistory` (akar di kode bersama, lihat plan_shared.md).
- **Dampak**: kebocoran kredensial ke log server dan riwayat lokal.
- **Langkah perbaikan**:
  1. Tambahkan service backend `UserService.SetPostgresRolePassword(connectionID, database, role, password string) error` (atau di `SchemaService`) yang memeriksa read-only, lalu memakai `pgconn` untuk mengenkripsi password di klien: ambil `SHOW password_encryption`; bila `scram-sha-256`, hitung verifier SCRAM (implementasi: salt 16 byte acak, iterasi 4096, PBKDF2-SHA256, format `SCRAM-SHA-256$4096:<salt b64>$<StoredKey b64>:<ServerKey b64>`; gunakan `golang.org/x/crypto/pbkdf2`). Lalu jalankan `ALTER ROLE <quoteIdent(role)> PASSWORD '<verifier>'`. Verifier aman dicatat di log.
  2. `CREATE ROLE` di frontend: buat role tanpa password, lalu panggil service di atas.
  3. Frontend `UserManager.tsx:975-977`: ganti dengan pemanggilan service baru.
- **Test yang harus ditambah**: unit `TestScramVerifierFormat` (salt tetap) → string cocok regex `^SCRAM-SHA-256\$4096:[A-Za-z0-9+/=]+\$[A-Za-z0-9+/=]+:[A-Za-z0-9+/=]+$`. Integration: set password lewat service, lalu `pgx.Connect` dengan password itu sukses.
- **Kriteria selesai**: [ ] tidak ada password plaintext di SQL yang dikirim; [ ] login dengan password baru berhasil.

### PG-14 — Edit permission role: REVOKE lalu GRANT tidak atomik

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/users/UserManager.tsx:866-897`.
- **Masalah**: script `ALTER ROLE ...; REVOKE ALL ...; GRANT ...;` dijalankan statement per statement dalam autocommit. Bila GRANT gagal, privilege lama sudah dicabut. Selain itu GRANT hanya untuk tabel yang ada sekarang (tidak ada `ALTER DEFAULT PRIVILEGES`, lihat PG-25).
- **Langkah perbaikan**: bungkus script dengan `BEGIN;` dan `COMMIT;`. `Execute` menjalankan seluruh script di satu koneksi (postgres.go:985-993), dan bila gagal di tengah, pgx membuang koneksi dengan transaksi terbuka (stdlib `ResetSession`), sehingga perubahan otomatis batal. Tampilkan error ke user.
- **Test yang harus ditambah**: Vitest untuk builder SQL (ekstrak ke fungsi `buildPgPermissionSql`) → output diawali `BEGIN;` dan diakhiri `COMMIT;`.
- **Kriteria selesai**: [ ] GRANT dengan privilege tidak valid tidak mengubah privilege lama.

### PG-15 — Export COPY native mengabaikan schema

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:143-167` (`CopyToWriter`), pemanggil `internal/services/export_service.go:380-398`.
- **Masalah**: `StreamQuery` menyetel `search_path` dari `req.Schema`, tetapi `CopyToWriter` tidak. Export query user dengan nama tabel tanpa schema di schema non-public berhasil di jalur biasa tetapi gagal `relation does not exist` di jalur COPY.
- **Langkah perbaikan**:
  1. Ubah signature menjadi `CopyToWriter(ctx, database, schema, copySQL string, w io.Writer)`.
  2. Setelah `db.Conn(ctx)`, bila `schema != "" && schema != "main"`, panggil helper PG-07 (`setSchemaSearchPath(ctx, conn, schema, false)`) dan `defer conn.ExecContext(context.Background(), "RESET search_path")`.
  3. Update pemanggil di `export_service.go:398` dengan `req.Schema`.
- **Test yang harus ditambah**: integration `TestPGCopyToWriterUsesSchema`: schema `s1`, tabel `s1.t(a int)` berisi 2 baris, `CopyToWriter(ctx, "", "s1", "COPY (SELECT * FROM t) TO STDOUT WITH (FORMAT csv)", &buf)` → 2 baris, tanpa error.
- **Kriteria selesai**: [ ] test lulus.

### PG-16 — Import COPY native untuk tipe ekstensi (perlu verifikasi)

- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**: `internal/driver/postgres/postgres.go:170-199` (`CopyFromRows` → `pgx.Conn.CopyFrom`), pgx `values.go:27-60`.
- **Masalah**: `CopyFrom` memakai format biner. Untuk OID yang tidak dikenal pgx (`vector`, `halfvec`, `geometry`, `hstore`, `ltree`), pgx memakai codec untuk `string` (text) dan mengirim byte teks sebagai data biner. Server lalu membaca `"[1,2,3]"` sebagai format biner `vector_recv` → error (atau nilai salah). **Perlu verifikasi**: import CSV berisi kolom `vector(3)` dengan opsi "Use native COPY".
- **Langkah perbaikan** (bila terverifikasi):
  1. Sebelum COPY, ambil tipe kolom target: `SELECT a.attname, t.typname, t.typtype, n.nspname FROM pg_attribute a JOIN pg_type t ... WHERE attrelid = $1::regclass`.
  2. Bila ada kolom yang OID-nya tidak terdaftar di `conn.TypeMap()` (`TypeForOID` false) dan bukan enum/domain berbasis text, pakai COPY teks: `PgConn().CopyFrom(ctx, reader, "COPY <ident> (<cols>) FROM STDIN WITH (FORMAT csv)")` dengan `reader` dari `encoding/csv` yang menulis baris (nil → kolom kosong tanpa quote, pakai opsi `NULL ''`, string kosong ditulis `""`).
  3. Alternatif lebih ringan: daftarkan tipe dengan `conn.LoadType(ctx, "vector")` (hanya bila codec tersedia; pgvector-go menyediakan `pgxvec.RegisterTypes`). Pilih langkah 2 karena tidak menambah dependensi.
- **Test yang harus ditambah**: integration `TestPGCopyFromRows_Vector` (skip bila ekstensi `vector` tidak tersedia): tabel `(id int, e vector(3))`, rows `[[1,"[1,2,3]"]]` → affected 1, `SELECT e::text` = `[1,2,3]`.
- **Kriteria selesai**: [ ] import native COPY untuk tabel pgvector berhasil.

### PG-17 — DDL hasil generate tidak lengkap/salah

- **Kategori / Prio / Effort**: BUG / P2 / M
- **Lokasi**: `internal/driver/postgres/postgres.go:846-972` (`generatePostgresDDL`), `postgres.go:628-640` (`GetTableStructure`, penentuan `DefaultKind`), `postgres.go:808-819` (partition key diambil tetapi tidak dipakai).
- **Masalah**:
  1. `structure.PartitionKey` diisi (baris 818) tetapi `generatePostgresDDL` tidak menulis `PARTITION BY ...`. Partisi anak tidak mendapat `PARTITION OF parent FOR VALUES ...`.
  2. Nama PK di-hardcode `table+"_pkey"` (baris 879), padahal nama constraint asli bisa berbeda.
  3. FK `DEFERRABLE INITIALLY DEFERRED`, `MATCH FULL`, `NOT VALID` hilang. UNIQUE constraint dan EXCLUDE constraint ditulis ulang sebagai `CREATE [UNIQUE] INDEX` biasa (EXCLUDE hilang total).
  4. PG 18 punya kolom generated virtual (`attgenerated = 'v'`). Baris 633 hanya menangani `"s"`, sehingga kolom virtual dianggap `DEFAULT <expr>`.
  5. `UNLOGGED`, `COLLATE` kolom, dan trigger tidak ada di DDL tabel.
- **Dampak**: DDL yang disalin/di-export membuat tabel yang berbeda dari aslinya.
- **Langkah perbaikan**:
  1. Cara paling andal: ambil definisi constraint langsung dari server. Ganti pembentukan PK/FK/CHECK manual dengan satu query:
     ```sql
     SELECT conname, pg_get_constraintdef(oid, true), contype
     FROM pg_constraint WHERE conrelid = $1::regclass AND contype IN ('p','u','f','c','x')
     ORDER BY contype, conname;
     ```
     dan tulis `CONSTRAINT <quoteIdent(conname)> <def>`. Simpan di field baru `TableStructure.ConstraintDefs []string` (atau field PG-only; perlu koordinasi tipe di `internal/driver/driver.go`, kode bersama).
  2. Lewati indeks yang dimiliki constraint (`pg_index.indexrelid` ada di `pg_constraint.conindid`) saat menulis `CREATE INDEX`.
  3. Tambahkan `PARTITION BY <PartitionKey>` setelah `)` bila `PartitionKey != ""`. Untuk partisi (`relispartition`), tulis `CREATE TABLE x PARTITION OF parent <pg_get_expr(relpartbound, oid)>;`.
  4. Di baris 633: `if attGenerated == "s" { "GENERATED_STORED" } else if attGenerated == "v" { "GENERATED_VIRTUAL" }`, dan DDL menulis `GENERATED ALWAYS AS (expr) VIRTUAL`. Frontend `CreateTableModal`/grid harus memperlakukan `GENERATED_VIRTUAL` sama dengan STORED (tidak boleh diisi saat INSERT).
  5. Tulis `CREATE UNLOGGED TABLE` bila `relpersistence = 'u'`.
- **Test yang harus ditambah** (unit, `postgres_test.go`): `TestGeneratePostgresDDL_PartitionAndVirtual`: struktur dengan `PartitionKey:"RANGE (created_at)"` dan kolom `DefaultKind:"GENERATED_VIRTUAL"` → DDL mengandung `) PARTITION BY RANGE (created_at);` dan `GENERATED ALWAYS AS (...) VIRTUAL`. Integration: buat tabel dengan EXCLUDE dan FK DEFERRABLE, jalankan DDL hasil generate di schema lain, bandingkan `pg_get_constraintdef` → identik.
- **Kriteria selesai**: [ ] DDL dapat dieksekusi ulang dan menghasilkan constraint yang identik.

### PG-18 — `ListObjects` menelan semua error

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:334-549` (`ListObjects`); juga `ListDatabases` (290-306), `ListSchemas` (308-332), bagian-bagian `GetTableStructure` (552-843) dan `GetTableVectorOverview` (`pgvector.go:308-410`).
- **Masalah**:
  1. Fungsi selalu `return objects, nil`. Bila koneksi putus atau context timeout, semua query gagal dan explorer menampilkan schema kosong tanpa pesan.
  2. `rows.Err()` tidak pernah diperiksa; error `Scan` di-skip diam-diam.
  3. Join `pg_description d ON d.objoid = c.oid` (baris 359, 414, 471, 496, 526) tidak membatasi `d.classoid`. OID hanya unik per katalog, sehingga komentar dari katalog lain bisa ikut dan menggandakan baris.
- **Langkah perbaikan**:
  1. Query pertama (tabel/view) wajib: bila query utama dan fallback sama-sama gagal, kembalikan error. Query tambahan (sequence, routine, trigger, extension, type) boleh gagal karena izin; kumpulkan error, dan bila **semua** gagal, kembalikan error gabungan (`errors.Join`).
  2. Setelah setiap loop `rows.Next()`, cek `if err := rows.Err(); err != nil { ... }`.
  3. Ganti join komentar dengan fungsi bawaan: `obj_description(c.oid, 'pg_class')`, `obj_description(p.oid, 'pg_proc')`, `obj_description(t.oid, 'pg_trigger')`, `obj_description(e.oid, 'pg_extension')`, `obj_description(t.oid, 'pg_type')`.
- **Test yang harus ditambah**: unit dengan `sqlmock` tidak tersedia; buat integration `TestPGListObjects_ErrorWhenCtxCancelled`: context yang sudah dibatalkan → `err != nil`.
- **Kriteria selesai**: [ ] explorer menampilkan error saat koneksi putus; [ ] tidak ada baris ganda.

### PG-19 — Tree explorer dibanjiri objek ekstensi dan partisi anak

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/driver/postgres/postgres.go:437-465` (routine), `:519-547` (type), `:343-366` (class query tanpa filter `relispartition`).
- **Masalah**: setelah `CREATE EXTENSION vector` (atau PostGIS) di `public`, tree memuat ratusan fungsi `vector_*`, `halfvec_*`, `st_*`. Partisi anak tampil sebagai tabel biasa sejajar dengan induknya. DBeaver/DataGrip menyembunyikan objek milik ekstensi dan mengelompokkan partisi.
- **Langkah perbaikan**:
  1. Routine dan type: tambahkan `AND NOT EXISTS (SELECT 1 FROM pg_depend dep WHERE dep.objid = p.oid AND dep.classid = 'pg_proc'::regclass AND dep.deptype = 'e')` (untuk type: `classid = 'pg_type'::regclass`). Tambahkan juga `prokind` `'a'` → `AGGREGATE`, `'w'` → `WINDOW` di kolom kind.
  2. Class query: tambahkan kolom `c.relispartition` dan `parent` (`SELECT inhparent::regclass::text FROM pg_inherits WHERE inhrelid = c.oid`). Isi `ObjectSummary.ParentTable` untuk partisi (field sudah ada, dipakai trigger) dan `Type: "partition"`. Frontend `DatabaseExplorer.tsx` menampilkan partisi sebagai anak tabel induk.
  3. Tambahkan setting "Show extension objects" (default off) bila user tetap ingin melihat.
- **Test yang harus ditambah**: integration `TestPGListObjects_HidesExtensionFunctions` (skip bila `vector` tidak ada): setelah `CREATE EXTENSION vector`, tidak ada routine bernama `vector_in`.
- **Kriteria selesai**: [ ] schema public dengan pgvector hanya menampilkan objek buatan user.

### PG-20 — Deteksi kolom pgvector gagal bila tipe ter-qualify schema

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/postgres/pgvector.go:139` (`rePgVecColType` hanya menerima prefix `pg_catalog.` / `public.`), `pgvector.go:341-363` (memakai `format_type`), `frontend/src/utils/pgvector.ts:28-50` (`detectPgVectorColumnKind`).
- **Masalah**: bila ekstensi berada di schema lain yang tidak ada di search_path koneksi saat itu, `format_type` mengembalikan `extensions.vector(1536)` dan regex tidak cocok. Modal indeks lalu menampilkan "tidak ada kolom vektor".
- **Langkah perbaikan**:
  1. Jangan parsing teks. Ubah query kolom di `GetTableVectorOverview` menjadi:
     ```sql
     SELECT a.attname, format_type(a.atttypid, a.atttypmod), t.typname,
            CASE WHEN a.atttypmod > 0 THEN a.atttypmod ELSE NULL END
     FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid ...
     ```
     Kind = `t.typname` bila `vector|halfvec|sparsevec`; `bit`/`varbit` → `bit`. Dims: untuk `vector/halfvec/sparsevec` = `atttypmod`; untuk `bit` = `atttypmod` (dims bit memakai typmod langsung).
  2. Di regex frontend, izinkan prefix schema apa pun: `/^(?:[a-z_][a-z0-9_]*\.)?vector(...)/`.
- **Test yang harus ditambah**: unit `TestParsePgVectorColType_SchemaQualified`: `parsePgVectorColType("extensions.vector(3)")` → `vector, 3, true` (bila regex tetap dipakai sebagai fallback). Vitest `detectPgVectorColumnKind('extensions.halfvec(768)')` → `{kind:'halfvec', dims:768}`.
- **Kriteria selesai**: [ ] kolom terdeteksi di setup Supabase.

### PG-21 — Hybrid search dan two-stage search salah

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/grid/VectorSearchPanel.tsx:1162-1167` (two_stage), `:1170-1182` (hybrid), `:473` (daftar bahasa).
- **Masalah**:
  1. CTE `fts_hits` memakai `ROW_NUMBER() OVER (ORDER BY ts_rank_cd(...) DESC)` lalu `LIMIT` **tanpa ORDER BY**. PG mengambil sembarang N baris yang cocok, bukan N dengan rank tertinggi. Hasil RRF jadi acak untuk kata kunci umum.
  2. Two-stage selalu memakai `<=>` (cosine) untuk re-rank dan skor, walaupun user memilih L2/IP. Literal di-cast `::vector`, sehingga kolom `halfvec` gagal (`operator does not exist: halfvec <=> vector`).
  3. Bahasa `indonesian` di-hardcode. Perlu verifikasi apakah tersedia di versi server tertua yang didukung (`SELECT cfgname FROM pg_ts_config`).
- **Langkah perbaikan**:
  1. Tambahkan `ORDER BY rnk` sebelum `LIMIT ${candidateLimit}` di `fts_hits`.
  2. Two-stage: pakai `${op}` dan `${literalExpr}` (sudah dihitung di atas) untuk re-rank; skor pakai rumus yang sama dengan mode biasa (`scoreExpr`).
  3. Ambil daftar bahasa dari `SELECT cfgname FROM pg_ts_config ORDER BY 1` saat panel dibuka.
- **Test yang harus ditambah**: ekstrak `buildSearchQuery` ke modul murni dan Vitest: mode hybrid → SQL mengandung `ORDER BY rnk\n  LIMIT`; two_stage + metric `l2` → mengandung `<->` dan tidak mengandung `<=>`.
- **Kriteria selesai**: [ ] test lulus.

### PG-22 — Benchmark recall menjalankan 4 query paralel

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `frontend/src/components/grid/VectorSearchPanel.tsx:1382-1419` (`Promise.all` empat `ExecutePgVectorSearch`).
- **Masalah**: query ANN dan exact (seq scan) berjalan bersamaan, saling berebut CPU/IO, sehingga "Execution Time" tidak representatif. Empat transaksi paralel juga menghabiskan pool PG (max 4, PG-04). Pemanggilan ini juga tidak bisa dibatalkan karena `ExecutePgVectorSearch` di service (`query_service.go:572-607`) tidak mendaftar ke `runningOps`.
- **Langkah perbaikan**:
  1. Jalankan berurutan: `annExplain` → `annRows` → `exactExplain` → `exactRows` (pakai `await` satu per satu).
  2. Di `query_service.go` `ExecutePgVectorSearch`, daftarkan `ctx`/`cancel` ke `q.runningOps[req.ExecutionID]` seperti `ExecuteQuery` (baris 124-133), supaya bisa dibatalkan.
- **Test yang harus ditambah**: manual; unit Go `TestExecutePgVectorSearchRegistersOp` dengan driver palsu tidak praktis — cukup cek kode review.
- **Kriteria selesai**: [ ] benchmark berurutan; [ ] tombol cancel menghentikan benchmark.

### PG-23 — Default `sslmode=disable`

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**: `internal/manager/session_manager.go:312-316`.
- **Masalah**: bila user tidak memilih SSL mode, koneksi dipaksa tanpa TLS. Server cloud yang mewajibkan SSL gagal terhubung, dan data dikirim tanpa enkripsi ke server remote. psql/libpq dan pgx memakai default `prefer`.
- **Langkah perbaikan**: ganti default menjadi `prefer`. Untuk host `localhost`/`127.0.0.1`/socket dan koneksi lewat SSH tunnel (`cfg.SSHEnabled`), boleh tetap `disable` agar tidak ada percobaan TLS yang sia-sia. Tampilkan default ini di `ConnectionDialog.tsx`.
- **Test yang harus ditambah**: unit di `internal/manager` (`TestCreateDriverPostgresDefaultSSLMode`): cfg host `db.example.com`, SSLMode kosong → URL mengandung `sslmode=prefer`; host `127.0.0.1` → `sslmode=disable`. (Butuh ekstrak penyusunan URL ke fungsi `buildPostgresURL(cfg, host, port) (string, error)`.)
- **Kriteria selesai**: [ ] test lulus.

### PG-24 — Pesan `RAISE NOTICE` tidak ditampilkan

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/driver/postgres/postgres.go:55-65` (`openPool` memakai `sql.Open("pgx", connStr)` tanpa `OnNotice`); `driver.StatementResult.Warnings` sudah ada (`internal/driver/driver.go:178`).
- **Masalah**: output `RAISE NOTICE`/`WARNING` dari `DO` block, fungsi, dan `VACUUM VERBOSE` hilang. DBeaver/DataGrip menampilkannya di tab Output.
- **Langkah perbaikan**:
  1. Buka pool dengan `pgx.ParseConfig(connStr)` + `cfg.OnNotice = func(c *pgconn.PgConn, n *pgconn.Notice) { noticeSink.add(c.PID(), n) }` lalu `stdlib.OpenDB(*cfg)`.
  2. `noticeSink`: map `pid → []string` (mutex), dibatasi 200 pesan per pid.
  3. Di `Execute`, setelah eksekusi, ambil dan kosongkan notice untuk pid koneksi itu (pid sudah diambil di baris 1010; ambil selalu, bukan hanya bila `ExecutionID` ada) dan masukkan ke `res.Results[len-1].Warnings` dengan format `NOTICE: <message>`.
  4. Frontend sudah menampilkan `warnings` untuk MySQL; pastikan komponen yang sama dipakai untuk PG.
- **Test yang harus ditambah**: integration `TestPGExecuteCollectsNotices`: SQL `DO $$ BEGIN RAISE NOTICE 'hello'; END $$;` → `Warnings` berisi `NOTICE: hello`.
- **Kriteria selesai**: [ ] test lulus; [ ] notice tampil di UI.

### PG-25 — Manajemen role membership dan default privileges

- **Kategori / Prio / Effort**: FITUR / P2 / L
- **Lokasi**: `frontend/src/components/users/UserManager.tsx` (tidak ada `pg_auth_members`, tidak ada `ALTER DEFAULT PRIVILEGES`).
- **Masalah**: user tidak bisa melihat/mengatur keanggotaan role (`GRANT role TO user`), `INHERIT`, `VALID UNTIL`, `CONNECTION LIMIT`, dan default privileges untuk tabel baru. Grant yang dibuat hanya berlaku untuk tabel yang sudah ada.
- **Langkah perbaikan**:
  1. Tambahkan tab "Member Of" yang membaca `SELECT r.rolname FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid WHERE m.member = (SELECT oid FROM pg_roles WHERE rolname = $1)`; aksi `GRANT <role> TO <user>` / `REVOKE`.
  2. Checkbox "Apply to future tables" yang menambah `ALTER DEFAULT PRIVILEGES IN SCHEMA <s> GRANT <privs> ON TABLES TO <user>;`.
  3. Field `VALID UNTIL` dan `CONNECTION LIMIT` di form create/edit.
  4. Semua identifier lewat `qPg` (PG-10); script dibungkus BEGIN/COMMIT (PG-14).
- **Kriteria selesai**: [ ] keanggotaan role tampil dan bisa diubah; [ ] tabel baru otomatis mendapat grant bila dicentang.

### PG-26 — State sesi tab bocor ke pool

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/tab_session.go:52-56` dan `:111-128` (`e.conn.Close()` mengembalikan koneksi ke pool, tidak menutup koneksi fisik).
- **Masalah**: dampak khusus PG: `SET ROLE`, `SET session_replication_role = replica` (mematikan trigger dan FK), `SET search_path`, temp table, dan advisory lock dari worksheet ikut terbawa ke koneksi pool yang dipakai `ApplyChanges`/metadata setelah tab ditutup atau database tab diganti. Akar masalah di kode bersama, lihat plan_shared.md. Saran PG: sebelum melepas koneksi tab, jalankan `DISCARD ALL`, atau buang koneksi fisik dengan `conn.Raw(func(any) error { return driver.ErrBadConn })`.
- **Kriteria selesai**: [ ] setelah tab yang menjalankan `SET ROLE x` ditutup, `SELECT current_user` di explorer mengembalikan user koneksi.

### PG-27 — Kode mati

- **Kategori / Prio / Effort**: HAPUS / P3 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:1091-1097` (`BeginTx`; `query_service.go:329-333` selalu memilih `TabSessionDriver` lebih dulu untuk PG, dan tidak ada pemanggil lain), `internal/driver/executor.go:175-190` (cabang `timetz`/`time` untuk postgres: pgx mengembalikan `string` untuk OID ini, jadi tidak pernah `time.Time`; akar di kode bersama, lihat plan_shared.md).
- **Langkah perbaikan**: hapus `BeginTx` dari `PostgresDriver` dan hapus assertion terkait bila ada. Pastikan `go build ./...` dan `go test ./...` lulus.
- **Kriteria selesai**: [ ] build dan test lulus tanpa method tersebut.

### PG-28 — Designer: nama tipe custom di-uppercase, kolom dicocokkan case-insensitive

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `CreateTableModal.tsx:932` dan `:1560` (`col.dataType.toUpperCase()`), `:917-919` dan `:926-928` (pencocokan `toLowerCase()`).
- **Masalah**: tipe enum ber-quote seperti `"OrderStatus"` menjadi `"ORDERSTATUS"` (tipe tidak ditemukan). Kolom `"Name"` dan `"name"` (dua kolom berbeda di PG) dianggap sama.
- **Langkah perbaikan**: untuk PG, jangan uppercase string yang mengandung `"`; uppercase hanya kata kunci tipe bawaan. Pencocokan kolom pakai `o.name === col.originalName` saja (case-sensitive) bila `driver === 'postgres'`.
- **Test yang harus ditambah**: Vitest: tipe `"OrderStatus"` tetap `"OrderStatus"` di output CREATE.
- **Kriteria selesai**: [ ] test lulus.

### PG-29 — Tidak ada integration test driver PG

- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**: `internal/driver/postgres/*_test.go` hanya berisi unit test DDL/parser.
- **Masalah**: tidak ada test untuk konversi tipe (`numeric`, `int8` > 2^53, `bytea`, `jsonb`, `uuid`, `interval`, array, `timestamptz`, `real`), `ApplyChanges` (UPDATE dengan PK `bytea`/`timestamptz`), cancel, transaksi, COPY.
- **Langkah perbaikan**:
  1. Buat `internal/driver/postgres/integration_test.go` dengan build tag `//go:build integration` dan `t.Skip` bila `DHUB_PG_DSN` kosong.
  2. Helper `newTestDriver(t)` membuat schema acak `t_<random>` dan menghapusnya di `t.Cleanup`.
  3. Test tabel kebenaran tipe: `SELECT 12345678901234567890::numeric, 9007199254740993::int8, '\xdead'::bytea, '{"a":1}'::jsonb, gen_random_uuid(), '1 day'::interval, ARRAY[1,2], 0.1::real` → expected masing-masing `"12345678901234567890"`, `"9007199254740993"`, `"\\xdead"`, `"{\"a\": 1}"`, string UUID, `"1 day"`, `"{1,2}"`, `0.1`.
  4. Test `ApplyChanges` round-trip: baca baris, ubah satu kolom, kirim balik nilai PK persis seperti yang dikembalikan `Execute` → affected 1.
- **Kriteria selesai**: [ ] `DHUB_PG_DSN=... go test -tags integration ./internal/driver/postgres/...` lulus di PG 14, 16, 18.

### PG-30 — Tampilan `timestamptz` dan tanggal BC (perlu verifikasi)

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/executor.go:168-180` (format `timestamptz` memakai lokasi `time.Time` dari pgx, yaitu zona waktu OS).
- **Masalah**: nilai `timestamptz` ditampilkan dengan offset zona waktu komputer user, bukan `TimeZone` sesi server (psql/DBeaver memakai TimeZone sesi). Tahun ≤ 0 (BC) diformat Go sebagai `-0044-...`, bukan `0045-... BC`, sehingga edit balik salah. **Perlu verifikasi** dengan `SELECT '0045-03-15 BC'::date, now();` di server ber-TimeZone `UTC` dari komputer ber-zona `Asia/Jakarta`.
- **Langkah perbaikan**: konversi ke lokasi dari `ServerInfo.TimeZone` (sudah diambil di postgres.go:224) bila tersedia; untuk tahun ≤ 0 format manual `fmt.Sprintf("%04d-%02d-%02d ... BC", 1-year, ...)`.
- **Kriteria selesai**: [ ] tampilan sama dengan psql untuk kedua kasus.

### PG-31 — pgvector: install tanpa pilihan schema; status menelan error

- **Kategori / Prio / Effort**: FITUR / P3 / S
- **Lokasi**: `internal/driver/postgres/pgvector.go:289-306` (`InstallOrUpgradePgVector`), `pgvector.go:255-287` (`GetPgVectorStatus`).
- **Masalah**: `CREATE EXTENSION IF NOT EXISTS vector` selalu ke schema pertama di search_path. Supabase dan banyak tim memakai schema `extensions`. `GetPgVectorStatus` menganggap semua error sebagai "belum terpasang" (mis. error izin), sehingga UI menawarkan install yang pasti gagal.
- **Langkah perbaikan**: tambah parameter `schema string`; bila tidak kosong, `CREATE EXTENSION IF NOT EXISTS vector SCHEMA ` + `quoteIdent(schema)`. Di `GetPgVectorStatus`, bedakan `sql.ErrNoRows` (tidak terpasang) dari error lain (kembalikan error).
- **Kriteria selesai**: [ ] install ke schema `extensions` berhasil; [ ] error izin tampil sebagai error.

### PG-32 — Batch INSERT bisa melewati 65535 parameter

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:1170-1236` (`ApplyChanges`, `insertBatchSize = 100`).
- **Masalah**: 100 baris × 700 kolom = 70000 parameter, melebihi batas protokol PG (65535) → error `extended protocol limited to 65535 parameters`.
- **Langkah perbaikan**: hitung batas dinamis: `maxRows := max(1, min(100, 65535/len(cols)))` dan pakai di kondisi loop batch.
- **Test yang harus ditambah**: unit untuk fungsi kecil baru `pgInsertBatchRows(cols int) int`: `cols=1` → 100, `cols=700` → 93, `cols=70000` → 1.
- **Kriteria selesai**: [ ] test lulus.

### PG-33 — `dbFor` bisa menutup pool yang sedang diberikan ke goroutine lain

- **Kategori / Prio / Effort**: BUG / P3 / S
- **Lokasi**: `internal/driver/postgres/postgres.go:117-131` (`dbFor`, eviksi LRU memeriksa `Stats().InUse`).
- **Masalah**: goroutine A mendapat pool `db1` dari `dbFor` tetapi belum mengambil koneksi (`InUse == 0`). Goroutine B membuka database ke-9 dan menutup `db1`. A mendapat `sql: database is closed`. Terjadi bila user menjelajah > 8 database secara bersamaan.
- **Langkah perbaikan**: jangan `Close()` langsung; pindahkan pool yang dievict ke daftar `retired` dan tutup dengan `time.AfterFunc(30*time.Second, ...)`, atau tambahkan reference counter `acquire/release` di sekitar penggunaan pool.
- **Kriteria selesai**: [ ] test race `go test -race` dengan 20 goroutine yang memanggil `dbFor` untuk 12 nama database dan `PingContext` tidak menghasilkan error "database is closed" (gunakan DSN yang valid di integration test).

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| PG-19 | Sembunyikan objek ekstensi, pohon partisi | DBeaver/DataGrip melakukan ini; tanpa itu tree tidak bisa dipakai setelah pgvector/PostGIS terpasang |
| PG-24 | Tampilkan `RAISE NOTICE`/WARNING | Dibutuhkan untuk debugging PL/pgSQL dan `VACUUM VERBOSE` |
| PG-25 | Role membership, default privileges, VALID UNTIL | Manajemen akses PG yang wajar diharapkan |
| PG-31 | Pilih schema saat install pgvector | Pola umum di Supabase |
| PG-12 (bagian) | Atur `maintenance_work_mem` / workers saat build indeks | Build HNSW besar butuh memori; modal sudah menghitung estimasi tetapi tidak bisa menerapkannya |

Fitur tambahan yang wajar (belum dibuat ID karena butuh desain produk, bisa dijadikan ID baru bila disetujui):
- Kelola nilai ENUM (`ALTER TYPE ... ADD VALUE / RENAME VALUE`) dari tree "type".
- Panel `pg_stat_statements` (top query) di Activity Monitor bila ekstensi ada.
- Opsi koneksi `target_session_attrs` / multi-host dan dukungan `service`/`.pgpass`.
- Pilihan `DROP DATABASE ... WITH (FORCE)` (PG 13+) di dialog Drop Database.

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

| ID | Apa | Alasan dan risiko | Cara aman |
| :--- | :--- | :--- | :--- |
| PG-23 | Default `sslmode=disable` | Data dan query terkirim tanpa TLS ke server remote; gagal di server yang mewajibkan SSL | Ganti default ke `prefer`, kecuali localhost/SSH tunnel |
| PG-27 | `PostgresDriver.BeginTx` | Tidak pernah dipanggil untuk PG; membingungkan karena ada dua jalur transaksi | Hapus method; jalankan build/test |
| PG-27 | Cabang `time`/`timetz` PG di `normalizeScannedValue` | Tidak bisa tercapai (pgx mengembalikan string) | Hapus di plan_shared.md |
| PG-05 | `TrackExecution` yang mengembalikan `func() {}` | Menyesatkan: interface `QueryCanceller` terlihat didukung padahal tidak untuk transaksi manual | Ganti dengan implementasi nyata (PG-05) |
| PG-06 | Parsing `DROP DATABASE` dengan `strings.ToUpper` di `query_service.go` | Logika khusus PG di service umum dan salah | Pindahkan ke driver (PG-06) |
| PG-11 | Pemakaian `GenerateDMLPreview` untuk eksekusi import | Fungsi preview tidak dirancang untuk eksekusi; rawan injeksi | Ganti dengan `InsertRows` parameterized (PG-11) |
| PG-22 | `Promise.all` di benchmark recall | Angka benchmark menyesatkan | Jalankan berurutan |

## 5. Urutan pengerjaan

**Fase 1 — P0 kehilangan/korupsi data (frontend designer)**
- PG-01, PG-02. Keduanya di `CreateTableModal.tsx` fungsi `generateAlterSql`; kerjakan oleh satu orang secara berurutan (PG-02 dulu karena kecil). PG-28 bisa ikut di fase ini karena menyentuh baris yang sama.

**Fase 2 — P1 inti koneksi dan transaksi (backend)**
- PG-04 → PG-05 → PG-03 (urut: PG-05 butuh struktur pool/tab dari PG-04; PG-03 memakai akses raw conn tab yang sama).
- PG-07 (helper `setSchemaSearchPath`) sebelum PG-15 (memakai helper yang sama).
- PG-06 (butuh `CloseSessionsForDatabase` di `tab_session.go`).
- File rawan konflik: `internal/driver/postgres/postgres.go` (PG-04, PG-05, PG-06, PG-07, PG-15), `internal/driver/tab_session.go` (PG-03, PG-06, PG-26; juga plan_shared.md), `internal/services/query_service.go` (PG-03, PG-06, PG-07, PG-22).

**Fase 3 — P1 lainnya**
- PG-08 dan PG-09 (koordinasi dengan pemilik `executor.go` di plan_shared.md).
- PG-10 (frontend, tiga file; bisa paralel dengan fase 2).
- PG-11 (butuh `InsertRows` baru di `postgres.go`; kerjakan setelah PG-04/05 untuk mengurangi konflik).
- PG-12 (butuh field `TimeoutSeconds` di `driver.QueryRequest`, koordinasi plan_shared.md).
- PG-13 (service baru + `UserManager.tsx`; kerjakan setelah PG-10 karena file sama).

**Fase 4 — P2**
- PG-14 (setelah PG-13, file sama), PG-15, PG-16, PG-17, PG-18, PG-19 (PG-18 dan PG-19 menyentuh `ListObjects`; kerjakan berurutan), PG-20, PG-21 dan PG-22 (file `VectorSearchPanel.tsx` sama), PG-23, PG-24, PG-25, PG-26.

**Fase 5 — P3**
- PG-27, PG-29 (sebaiknya dimulai lebih awal sebagai fondasi test untuk fase 2), PG-30, PG-31, PG-32, PG-33.

## 6. Catatan untuk pelaksana

**Menjalankan test**
- Unit: `go test ./internal/driver/postgres/...` dan `go vet ./internal/driver/postgres/...` (keduanya lulus di commit f61b076).
- Integration (setelah PG-29): `DHUB_PG_DSN='postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable' go test -tags integration ./internal/driver/postgres/... ./internal/services/...`.
- Frontend: `cd frontend && npx vitest run` (bila Vitest belum terpasang, tambahkan sebagai devDependency; konfirmasi dulu dengan maintainer).

**Database lokal**
- `docker-compose.yml` di root repo sudah berisi service `postgres:17` (tanpa pgvector). Alternatif cepat dengan pgvector:
  `docker run -d --name dhub-pg -e POSTGRES_PASSWORD=postgres -p 5432:5432 pgvector/pgvector:pg17`
- Untuk meniru Supabase (PG-07, PG-20, PG-31): `CREATE SCHEMA extensions; CREATE EXTENSION vector SCHEMA extensions; ALTER DATABASE postgres SET search_path = "$user", public, extensions;` lalu reconnect.
- Uji juga PG 13 (minimum untuk `DROP DATABASE ... WITH (FORCE)`), dan PG 18 (kolom generated virtual, PG-17).

**Jebakan umum**
- Membatalkan context di pgx **memutus koneksi** (`DeadlineContextWatcherHandler`). Untuk pembatalan yang menjaga sesi, pakai `pg_cancel_backend(pid)` dari koneksi lain.
- `sql.Conn.Close()` mengembalikan koneksi ke pool, tidak menutupnya. Untuk membuang koneksi fisik: `conn.Raw(func(any) error { return driver.ErrBadConn })`.
- pgx membuang koneksi dengan transaksi terbuka saat dikembalikan ke pool (`stdlib.ResetSession`). Jadi `BEGIN; ...; COMMIT;` dalam satu `Execute` aman: bila gagal di tengah, transaksi otomatis batal.
- `rows.Close()` di pgx membaca sisa hasil sampai habis. Menghentikan loop lebih awal tidak menghemat transfer; batasi dengan `LIMIT` di SQL.
- Identifier PG tanpa quote dilipat ke huruf kecil; dengan quote bersifat case-sensitive. Jangan pernah `ToUpper` nama objek.
- Hal yang sudah benar dan jangan dirusak: `numeric` dikembalikan sebagai string (tanpa kehilangan presisi), `int8` di atas 2^53 diubah ke string (`executor.go:222-250`), `bytea` diformat `\x...` dan round-trip edit berhasil karena argumen string dikirim dalam format teks, GUC vector search dibatasi allowlist dan memakai `set_config(..., true)` di transaksi read-only, koneksi read-only memakai `default_transaction_read_only=on` di sisi server (`session_manager.go:377-379`).
