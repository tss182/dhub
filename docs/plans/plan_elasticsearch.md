# Rencana Perbaikan Driver Elasticsearch (incl. OpenSearch) — DHub

Tanggal review: 2026-11-27. Commit basis: f61b076.

## 0. Cakupan

| Area | File | Catatan |
| :--- | :--- | :--- |
| Backend driver | `internal/driver/elasticsearch/elasticsearch.go` (2124 baris) | klien HTTP REST murni (`net/http`), autentikasi Basic/ApiKey/Bearer, metadata `_cat`/`_mapping`/`_data_stream`, pseudo-SQL, ES\|QL (`/_query`), SQL (`/_sql` & `/_plugins/_sql`), Kibana REST DevTools, deep pagination PIT + `search_after`, `GenerateDMLPreview`, `ApplyChanges` (`_doc`/`_update`/`_bulk`) |
| Test driver | `internal/driver/elasticsearch/elasticsearch_test.go` (351 baris) | 3 fungsi unit test berbasis `httptest.NewServer` (tanpa cluster Elasticsearch/OpenSearch live) |
| Session manager | `internal/manager/session_manager.go:552-565` (`createDriver`, `case "elasticsearch", "es"`), `:708-746` (`resolveSSHRemoteTarget`), `:888-909` (`decodeElasticCloudID`), `:925-1056` (`resolveHTTPBaseURL`, `buildHTTPDriverTLSConfig`) | penyusunan `baseURL`, Cloud ID, TLS + SHA-256 CA fingerprint, override header `Host` untuk SSH tunnel |
| Kode bersama yang disentuh | `internal/driver/splitter.go:891-1097`, `:1132-1220`, `:1786-1821`; `internal/store/redact.go:36-50` | detail akar masalah di `plan_shared.md`, di sini dibahas dampak spesifik Elasticsearch/OpenSearch |
| Service | `internal/services/query_service.go` (`:72-104`, `:544-560`), `export_service.go` (`:294`, `:326`, `:362-368`, `:451-533`, `:646-692`, `:735-783`, `:1070-1144`, `:1314-1425`), `data_diff_service.go` (`:177-185`, `:255-281`), `schema_diff_service.go` (`:156-158`, `:188-190`, `:286-329`, `:1049-1105`), `schema_ddl_service.go` (`:235-241`), `schema_backup_service.go` (`:467-469`, `:1095-1097`), `backup_tools.go` (`:92-93`) | eksekusi query, ekspor/impor JSONL & ES Bulk, diff skema/data, blokir backup CLI SQL |
| Frontend | `frontend/src/utils/driverCapabilities.ts` (`:308-333`, `:365-378`), `utils/querySource.ts` (`:34-40`), `components/modals/ConnectionDialog.tsx` (`:297-304`, `:794-930`, `:1386-1432`), `ElasticsearchCreateIndexModal.tsx` (701 baris), `ElasticsearchIndexModal.tsx` (1026 baris), `ElasticsearchDocumentModal.tsx` (419 baris), `ElasticsearchBatchOpsModal.tsx` (473 baris), `ElasticsearchAggModal.tsx` (422 baris), `ElasticsearchInfoModal.tsx` (650 baris), `ElasticsearchReindexModal.tsx` (562 baris), `EmbeddingBackfillModal.tsx` (404 baris), `CopyAsModal.tsx` (`:29-37`), `components/grid/DataGrid.tsx` (`:368-371`, `:1389-1414`, `:3628-3670`), `gridFormatters.ts` (`:552-567`, `:865-901`), `CopyFormatSelector.tsx` (`:131-139`), `VectorSearchPanel.tsx` (`:952-1108`, `:1667-1691`, `:1963-2002`, `:2526-2655`), `components/editor/SqlWorksheet.tsx` (`:378-411`, `:538-605`, `:1752-1785`), `components/layout/DatabaseExplorer.tsx` (`:370-465`, `:1559-1570`, `:2351-2525`, `:3471-3560`, `:5948-6095`, `:7671-7908`), `App.tsx` (`:830-1005`, `:1654-1710`, `:2192-2260`, `:4040-4059`) | UI indeks, dokumen, pencarian BM25/kNN/Hybrid, bulk, cluster info |
| Library | Standar Go `net/http`, `crypto/tls`, `encoding/json` (tanpa SDK eksternal di `go.mod`); Go 1.26.0 | komunikasi langsung ke REST API Elasticsearch 7.x/8.x & OpenSearch 2.x |

Hasil test (dijalankan saat review, tanpa Docker):

- `go test -v ./internal/driver/elasticsearch/...` → **lulus** (3 test, 1 paket: `TestElasticsearchDriverLifecycleAndQueries`, `TestElasticsearchAdvancedQueriesAndBulk`, `TestElasticsearchDeepPaginationAndAuthModes`).
- `go vet ./internal/driver/elasticsearch/...` → **bersih** (exit 0).

Perilaku standar Go & REST API Elasticsearch/OpenSearch yang diverifikasi dan menjadi dasar temuan:

- `net/http.Client` dengan `CheckRedirect` mengembalikan `http.ErrUseLastResponse` (`elasticsearch.go:68-71`): respons HTTP `301`/`302`/`307`/`308` dikembalikan apa adanya dengan `err == nil` dan `StatusCode < 400`.
- `encoding/json.Decoder.UseNumber()` menjaga presisi `int64`/`uint64` sebagai `json.Number`, sedangkan `json.Unmarshal` ke `any` (`interface{}`) dan `JSON.parse` di JavaScript mengubah semua angka ke IEEE-754 `float64` (presisi bulat aman maksimum $2^{53}-1 = 9007199254740991$).
- Elasticsearch `POST /<index>/_update/<id>` dengan payload `{"doc": {"a.b": 1}}` memperlakukan `"a.b"` sebagai nama field literal bertitik di `_source`, **bukan** merge ke objek bersarang `{"a": {"b": 1}}`.
- Elasticsearch `POST /_bulk` mengembalikan status HTTP `200 OK` walaupun sebagian/seluruh item gagal (`"errors": true` di tingkat root JSON).
- Pada OpenSearch dan Elasticsearch 7.x, `DELETE /<alias>` me-resolve alias menjadi concrete indices dan **menghapus seluruh indeks target**; pada Elasticsearch 8.x `DELETE /<alias>` dan `DELETE /<data_stream>` ditolak dengan HTTP `400`.
- Data Stream dan Multi-Index Alias menolak operasi dokumen tunggal (`GET /<ds>/_doc/<id>`, `POST /<ds>/_update/<id>`, `DELETE /<ds>/_doc/<id>`); operasi wajib diarahkan ke concrete backing `_index` (mis. `.ds-logs-2026.11.27-000001`).

## 1. Ringkasan temuan

| ID | Judul | Kategori | Prio | Effort |
| :--- | :--- | :--- | :--- | :--- |
| ES-01 | Edit dokumen merusak field nested (`user.name`), menghapus vektor tersembunyi karena race condition, dan menimpa `_id` lama saat insert | BUG | P0 | M |
| ES-02 | Kehilangan presisi integer 64-bit (`long`/`unsigned_long` > $2^{53}-1$) saat edit di DataGrid, Edit Document JSON, Batch Ops, dan Export | BUG | P0 | M |
| ES-03 | Aksi "Delete Index" pada Alias & Data Stream menjalankan `DELETE /<nama>` yang menghapus indeks asli di OpenSearch/ES 7 atau gagal di ES 8 | BUG | P0 | S |
| ES-04 | Celah Read-Only pada `POST /_plugins/_sql` (`DELETE` OpenSearch), path `..` di reverse proxy, serta salah blokir ES\|QL (`DROP`/`RENAME`) & field ECS (`system.*`) | BUG | P0 | M |
| ES-05 | Error per-item pada `_bulk` (HTTP 200 `"errors": true`) dan error statement awal pada skrip multi-statement tertelan sebagai sukses | BUG | P0 | S |
| ES-06 | Redaksi rahasia `query_history` belum menyensor `api_key`, `secret_key`, `access_key`, dan token pada body REST Elasticsearch | BUG | P0 | S |
| ES-07 | `ExportToFile` & tombol "Load More" menduplikasi halaman pertama hingga 1 juta baris pada query REST dan berjalan kuadratik $O(N^2)$ di atas 10.000 baris | BUG | P1 | M |
| ES-08 | `Ping` dan `ServerVersion` menerima halaman HTML 200 atau redirect 3xx sebagai koneksi Elasticsearch yang valid | BUG | P1 | S |
| ES-09 | URL `http://` port 80 dipaksa ke `:9200`, Elastic Cloud ID gagal lewat SSH tunnel, dan perilaku `SSLMode: "disable"` pada `https://` membingungkan | BUG | P1 | M |
| ES-10 | Edit & hapus baris di `DataGrid` gagal pada Data Stream dan Multi-Index Alias karena `_index` konkret per dokumen dibuang | BUG | P1 | M |
| ES-11 | Filter `WHERE` pseudo-SQL salah menerjemahkan `=`/`!=` pada field `text`, gagal meng-unescape `''`, salah split `IN`, dan diam-diam mengabaikan `ORDER BY _id` | BUG | P1 | M |
| ES-12 | Pemisah statement di backend (`/* */`, kutip `'`) dan frontend (`Ctrl+Enter` pada ES\|QL `FROM`/`ROW` & `HEAD`) memotong atau menggabung perintah secara salah | BUG | P1 | M |
| ES-13 | Modal Create Index menghasilkan konfigurasi `knn_vector` OpenSearch yang gagal dibuat (tanpa `"index.knn": true`) dan membuka ID tab duplikat | BUG | P1 | S |
| ES-14 | Pencocokan kolom di `App.tsx` tidak case-sensitive, serta View JSON / Schema Diff kehilangan `settings` indeks dan subfield `.keyword` | BUG | P1 | S |
| ES-15 | Hasil `_msearch` belum dipecah menjadi multi-result tab dan input NDJSON multi-baris belum divalidasi sebelum dikirim | FITUR | P2 | M |
| ES-16 | Manajemen Snapshot & Restore penuh (buat, daftar per repo, progres, restore, hapus) belum tersedia di `ElasticsearchInfoModal` | FITUR | P2 | M |
| ES-17 | `VectorSearchPanel` belum mendukung Hybrid RRF (`retriever` ES 8.8+), `sparse_vector`/`rank_features`, dan auto-deteksi kNN OpenSearch | FITUR | P2 | M |
| ES-18 | Penjelajah ILM / ISM Policy, Component Templates, dan aksi Rollover Data Stream belum ada | FITUR | P2 | M |
| ES-19 | Fitur Batch Backfill Embeddings (`EmbeddingBackfillModal`) belum dibuka untuk indeks Elasticsearch | FITUR | P2 | M |
| ES-20 | Ganti blokir keras `EXPLAIN` di `query_service.go` dengan translasi ke `/_sql/translate` (ES) dan `/_plugins/_sql/_explain` (OpenSearch) di dalam driver | FITUR | P2 | S |
| ES-21 | Format `PG COPY FROM STDIN` bocor ke menu Copy Elasticsearch dan `DataDiffService` membandingkan kolom semu `_score` tanpa urutan deterministik | HAPUS | P2 | S |
| ES-22 | `ElasticsearchIndexModal` mengizinkan aksi destruktif langsung pada nama Alias/Data Stream dan belum menyertakan similarity `max_inner_product` | HAPUS | P2 | S |
| ES-23 | Cache `keywordSubfieldMap` tidak pernah di-invalidasi setelah perubahan mapping dan `SetHostHeader` diakses tanpa mutex | BUG | P2 | S |
| ES-24 | Pembacaan body HTTP tanpa batas (`io.ReadAll`) di `doRequest` berisiko memicu OOM pada query dokumen ber-vektor besar | TEKNIS | P3 | S |
| ES-25 | `ElasticsearchDriver` belum mengimplementasikan `ServerInfoProvider` untuk adaptasi kapabilitas otomatis ES 7 / ES 8 / OpenSearch di UI | FITUR | P3 | M |
| ES-26 | Belum ada integration test terhadap container Elasticsearch 8 & OpenSearch 2 live serta unit test regresi kasus korupsi data | TEKNIS | P3 | M |

Jumlah: P0 = 6, P1 = 8, P2 = 9, P3 = 3 (Total = 26 temuan).

---

## 2. Detail temuan

### ES-01 — Edit dokumen merusak field nested (`user.name`), menghapus vektor tersembunyi karena race condition, dan menimpa `_id` lama saat insert

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:1969-1971`, `:1990-2000`, `:2072-2074`, `:2097-2105` (`ApplyChanges`)
  - `internal/driver/elasticsearch/elasticsearch.go:1897-1899`, `:1924-1930` (`GenerateDMLPreview`)
  - `frontend/src/components/modals/ElasticsearchDocumentModal.tsx:73-122`, `:210-220` (`useEffect`, `handleSave`)
  - `frontend/src/components/grid/DataGrid.tsx:3628-3670` (`onRemoveESFieldFromDoc`)
  - `frontend/src/components/grid/gridFormatters.ts:552-567`, `:885-895` (`buildUpdateSql`, `formatSelectedCells`)
- **Masalah**:
  1. **Field bertingkat ditulis sebagai key literal bertitik**: `GetTableStructure` (`elasticsearch.go:410-427`) meratakan mapping objek bertingkat menjadi nama kolom bertitik seperti `user.name`, dan `lookupNestedField` (`elasticsearch.go:830-851`) membaca `hit.Source["user"]["name"]`. Namun saat kolom bertitik diedit atau diinsert lewat `DataGrid` (terjadi saat toggle `Exclude Vectors` aktif di `App.tsx:1654`, pada indeks kosong, atau pada `SELECT _id, user.name FROM idx`), `ApplyChanges` menulis `doc["user.name"] = val` mentah:
     ```go
     for k, v := range c.Changes {
         if k != "_id" && k != "_score" {
             doc[k] = parseESFieldValue(v)
         }
     }
     // Mengirim {"doc": {"user.name": "Bob"}} -> membuat key top-level baru "user.name", BUKAN mengubah {"user": {"name": "Bob"}}!
     ```
     Begitu pula `onRemoveESFieldFromDoc` (`DataGrid.tsx:3649`) menjalankan Painless `ctx._source.remove(params.f)` yang gagal menghapus field bersarang `user.name` namun tetap menampilkan notifikasi berhasil.
  2. **Race condition & kehilangan field tersembunyi di `ElasticsearchDocumentModal`**: Saat `mode === 'edit'` (`baris 78-119`), `sourceJson` langsung diisi dari `initialRow` milik grid (yang tidak memuat kolom `dense_vector` bila `Exclude Vectors` aktif atau kolom yang disembunyikan proyeksi `SELECT`). Pengambilan `_source` utuh lewat `GET /<index>/_doc/<id>` berjalan di latar belakang tanpa menonaktifkan tombol **Save Document** dan menelan semua error (`.catch(() => {})`). Jika user klik Save sebelum `GET` selesai atau ketika `GET` gagal, `PUT /<index>/_doc/<id>` menimpa seluruh dokumen dan **menghapus permanen** embedding/field lain. Selain itu `seqNo` dan `primaryTerm` sudah diambil (`baris 109-113`) tetapi tidak dikirim sebagai `?if_seq_no=...&if_primary_term=...` saat simpan.
  3. **Insert dengan `_id` menimpa dokumen lama tanpa peringatan**: Pada `ApplyChanges` (`baris 1977`, `2080`) dan `ElasticsearchDocumentModal.tsx:217-218` (`mode === 'insert'` atau `'clone'`), dokumen baru dengan `_id` eksplisit dikirim menggunakan aksi bulk `"index"` / `PUT /<index>/_doc/<id>` alih-alih `"create"` / `PUT /<index>/_create/<id>`, sehingga dokumen lama yang memiliki `_id` sama tertimpa diam-diam tanpa error `409 Conflict`.
- **Dampak**: Struktur `_source` terpecah menjadi dua field (`user.name` dan `user: {name}`), embedding vektor pada dokumen hilang terhapus saat edit JSON, atau dokumen produksi tertimpa saat menambah baris baru dengan `_id` yang kebetulan sudah ada.
- **Cara reproduksi**:
  1. Buat indeks `users` dengan dokumen `POST /users/_doc/1` berisi `{"user":{"name":"Alice","role":"admin"},"embedding":[0.1,0.2,0.3]}` (mapping `embedding`: `dense_vector(3)`).
  2. Buka indeks `users` di tab tabel, aktifkan **Exclude Vectors** di Search Studio (`App.tsx:1654`), lalu ubah sel `user.name` menjadi `"Bob"` dan simpan. Periksa `GET /users/_doc/1`: `_source` kini berisi `{"user":{"name":"Alice","role":"admin"},"user.name":"Bob","embedding":[0.1,0.2,0.3]}`.
  3. Pada tab yang sama (dengan jaringan lambat atau saat `GET /_doc/1` belum kembali), klik kanan baris → **Edit Document JSON** → langsung klik **Save Document**: field `embedding` hilang dari `_source`.
- **Langkah perbaikan**:
  1. Di `internal/driver/elasticsearch/elasticsearch.go`, tambahkan helper `setNestedESField(dst map[string]any, dottedKey string, val any)`:
     ```go
     func setNestedESField(dst map[string]any, key string, val any) {
         if !strings.Contains(key, ".") {
             dst[key] = val
             return
         }
         parts := strings.Split(key, ".")
         cur := dst
         for i := 0; i < len(parts)-1; i++ {
             next, ok := cur[parts[i]].(map[string]any)
             if !ok {
                 next = make(map[string]any)
                 cur[parts[i]] = next
             }
             cur = next
         }
         cur[parts[len(parts)-1]] = val
     }
     ```
     Gunakan `setNestedESField` di `ApplyChanges` (baik cabang `_bulk` maupun single-row) dan di `GenerateDMLPreview` ketika indeks tidak memetakan key bertitik literal (cek dari cache struktur atau default nested).
  2. Untuk operasi `insert` dengan `docID != ""` di `ApplyChanges` dan `GenerateDMLPreview`, gunakan aksi bulk `{"create": {"_id": docID}}` dan endpoint `PUT /%s/_create/%s?refresh=wait_for` agar Elasticsearch mengembalikan HTTP `409` bila `_id` sudah ada.
  3. Di `DataGrid.tsx:3647-3653` (`onRemoveESFieldFromDoc`) dan `ElasticsearchBatchOpsModal.tsx:90-112`, dukung path bertitik pada Painless script dengan memisahkan segmen path (`params.path = colName.split('.')`), menelusuri map induk, dan memanggil `.remove(lastKey)`.
  4. Di `ElasticsearchDocumentModal.tsx`:
     - Tambahkan state `isLoadingDoc` saat `mode === 'edit' || mode === 'clone'`. Jangan izinkan tombol **Save Document** diklik selama `isLoadingDoc === true`.
     - Jika `GET /<index>/_doc/<id>` gagal atau mengembalikan error, tampilkan pesan error yang jelas di banner modal (jangan ditelan `.catch(() => {})`) dan blokir tombol simpan otomatis sampai user mengonfirmasi edit manual.
     - Saat `mode === 'edit'` dan `docMeta?.seqNo !== undefined && docMeta?.primaryTerm !== undefined`, tambahkan `if_seq_no=${docMeta.seqNo}&if_primary_term=${docMeta.primaryTerm}` ke query string `PUT /<index>/_doc/<id>`.
     - Saat `mode === 'insert'` atau `mode === 'clone'` dengan `idTrim !== ''`, gunakan endpoint `PUT /${idxEsc}/_create/${encodeURIComponent(idTrim)}?${qs}`.
  5. Di `gridFormatters.ts:565` dan `:894`, bangun objek bersarang untuk `colName` bertitik dengan helper `setNestedField`.
- **Test yang harus ditambah**:
  - Go (`elasticsearch_test.go`): `TestApplyChanges_NestedFieldsAndCreateConflict` — verifikasi `update` pada `"user.name"` mengirim `{"doc":{"user":{"name":"Bob"}}}` dan `insert` dengan `_id` mengirim `PUT /idx/_create/1` (single) serta `{"create":{"_id":"1"}}` (`_bulk`).
  - Vitest: unit test helper `setNestedField` di `gridFormatters.test.ts` untuk `buildUpdateSql` dengan `colName = "user.name"`.
- **Kriteria selesai**:
  - [ ] Edit sel `user.name` di `DataGrid` memperbarui `_source.user.name` tanpa menciptakan key top-level `"user.name"`.
  - [ ] Membuka `ElasticsearchDocumentModal` mode `edit` menampilkan indikator loading hingga `_source` utuh termuat dan mengirim `if_seq_no` + `if_primary_term`.
  - [ ] Insert dokumen baru dengan `_id` yang sudah ada gagal dengan pesan konflik versi (`409`), tidak menimpa dokumen lama.

### ES-02 — Kehilangan presisi integer 64-bit (`long`/`unsigned_long` > $2^{53}-1$) saat edit di DataGrid, Edit Document JSON, Batch Ops, dan Export

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `frontend/src/components/grid/DataGrid.tsx:1396-1408` (`handleFinishEdit`)
  - `frontend/src/components/modals/ElasticsearchDocumentModal.tsx:104-108`, `:194`, `:218-219`
  - `frontend/src/components/modals/ElasticsearchBatchOpsModal.tsx:66-73` (`parseTypedScalar`)
  - `internal/driver/elasticsearch/elasticsearch.go:1852-1864` (`parseESFieldValue`)
  - `internal/services/export_service.go:662`, `:743`, `:782`, `:1314-1328` (`ExportToFile`, `parseJSONIfPossible`)
- **Masalah**:
  Backend `formatESCellValue` (`elasticsearch.go:648-660`) telah mengonversi integer di luar rentang aman JS (`±9007199254740991`) ke `string`. Akan tetapi presisi tersebut tetap hancur di empat jalur tulis/ekspor:
  1. `DataGrid.tsx:1406-1407`:
     ```ts
     if (isNumCol && t !== '' && Number.isFinite(Number(t))) {
       finalVal = Number(t); // Number("9007199254740993") === 9007199254740992!
     }
     ```
     Tidak ada pengecekan `Number.isSafeInteger` untuk bilangan bulat panjang. Hal yang sama terjadi di `ElasticsearchBatchOpsModal.tsx:72`.
  2. `ElasticsearchDocumentModal.tsx:104-108` & `:194`: respons `GET /<index>/_doc/<id>` di-parse memakai `JSON.parse(raw)` lalu diformat ulang memakai `JSON.stringify(parsed._source, null, 2)`. Begitu modal dibuka dan disimpan, setiap field `long` / `unsigned_long` > $2^{53}-1$ di dalam dokumen otomatis membulat ke kelipatan genap IEEE-754 walaupun user hanya mengubah field teks lain.
  3. `elasticsearch.go:1852-1864` (`parseESFieldValue`): bila frontend menjaga `"9007199254740993"` sebagai `string`, `parseESFieldValue` mengirimkannya ke Elasticsearch sebagai string JSON `"9007199254740993"` alih-alih token angka `json.Number("9007199254740993")`. Indeks dengan `coerce: false` akan menolak dengan `mapper_parsing_exception`, dan indeks dengan dynamic mapping akan memetakannya sebagai `text`, bukan `long`.
  4. `export_service.go:1323` (`parseJSONIfPossible` — akar di kode bersama, lihat `plan_shared.md`): memakai `json.Unmarshal([]byte(trimmed), &parsed)` tanpa `UseNumber()`, sehingga angka 64-bit di dalam objek/array bersarang kehilangan presisi saat diekspor ke `.json`, `.jsonl`, atau `es_bulk`.
- **Dampak**: Snowflake ID, ID transaksi finansial, dan timestamp nanodetik berubah nilai secara diam-diam saat dokumen diedit atau diekspor.
- **Cara reproduksi**:
  1. Simpan dokumen `POST /orders/_doc/1` berisi `{"snowflake_id": 9007199254740993, "note": "a"}`.
  2. Buka `Edit Document JSON` di `DataGrid`, ubah `"note"` menjadi `"b"`, klik **Save Document**.
  3. Jalankan `GET /orders/_doc/1`: nilai `snowflake_id` berubah menjadi `9007199254740992`.
- **Langkah perbaikan**:
  1. Di `DataGrid.tsx:1406-1408` dan `ElasticsearchBatchOpsModal.tsx:72`, jangan konversi string integer `^-?\d+$` ke `Number(t)` bila `!Number.isSafeInteger(Number(t))`; pertahankan sebagai `string` digit murni.
  2. Di `elasticsearch.go`, ambil atau cache tipe kolom dari mapping (`GetTableStructure`) atau periksa di `parseESFieldValueWithType(v any, colType string)`: bila `colType` adalah `long` / `unsigned_long` (atau bila nilai bertipe `json.Number`) dan string cocok `^-?\d+$` (dalam rentang `int64`/`uint64`), kembalikan `json.Number(trimmed)` sehingga `json.Marshal` menulis literal angka JSON tanpa tanda kutip! Jangan pula mem-parse string berawalan `[` atau `{` sebagai JSON bila `colType` di mapping eksplisit `text` atau `keyword`.
  3. Di `ElasticsearchDocumentModal.tsx`:
     - Saat mengekstrak sub-objek `._source` dari string JSON respons `GET /<index>/_doc/<id>`, gunakan ekstraktor token JSON lossless (scanner kurung/string yang memotong substring mentah blok `"_source": { ... }` tanpa melewati `JSON.parse` → `JSON.stringify` untuk angka besar), dan saat menyimpan (`handleSave`), validasi sintaks JSON lalu kirim teks `sourceJson.trim()` langsung di body HTTP `PUT /.../doc` (bukan `JSON.stringify(JSON.parse(sourceJson))`!).
  4. Di `export_service.go:1314-1328` (lihat `plan_shared.md`), ganti `json.Unmarshal` di `parseJSONIfPossible` dengan `json.NewDecoder` + `dec.UseNumber()`, serta konversi kembali string integer > $2^{53}-1$ ke `json.Number` untuk kolom bertipe `long`/`unsigned_long` (`chunkColTypes[i]`).
- **Test yang harus ditambah**:
  - Go (`elasticsearch_test.go`): `TestApplyChanges_PreservesInt64Precision` — kirim `RowChange` update dengan `"views": "9007199254740993"` pada kolom bertipe `long`, pastikan body HTTP mentah yang diterima server mengandung `"views":9007199254740993` (tanpa kutip dan tepat digit terakhir `3`).
  - Go (`export_service_test.go` / lihat `plan_shared.md`): ekspor `jsonl` dan `es_bulk` dengan objek bersarang `{"id":9007199254740993}` menghasilkan digit utuh `9007199254740993`.
- **Kriteria selesai**:
  - [ ] Edit sel `long` bernilai `9007199254740993` di `DataGrid` maupun edit field lain di `ElasticsearchDocumentModal` tidak mengubah digit terakhir.
  - [ ] Ekspor `JSON`, `JSONL`, dan `ES Bulk NDJSON` mempertahankan presisi penuh integer 64-bit baik di top-level maupun nested object.

### ES-03 — Aksi "Delete Index" pada Alias & Data Stream menjalankan `DELETE /<nama>` yang menghapus indeks asli di OpenSearch/ES 7 atau gagal di ES 8

- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:338-392` (`ListObjects`)
  - `frontend/src/components/layout/DatabaseExplorer.tsx:2351-2383`, `:2445-2489`, `:7859-7908` (`handleDeleteTable`, `handleTruncateTable`, context menu)
  - `frontend/src/App.tsx:924-968` (`handleDropTableFromTab`)
- **Masalah**:
  `ListObjects` mengembalikan 3 jenis entitas berbeda di dalam satu daftar:
  - Indeks reguler (`Type: "table"`, `Comment: "green (open)"`)
  - Alias (`Type: "view"`, `Comment: "Alias -> idx1, idx2"`)
  - Data Stream (`Type: "table"`, `Comment: "Data stream (GREEN)"`)
  Namun di `DatabaseExplorer.tsx:2381` dan `App.tsx:966`:
  ```ts
  } else if (conn.driver === 'elasticsearch') {
    sql = `DELETE /${encodeURIComponent(obj.name)}`;
  }
  ```
  - Jika `obj` adalah **Alias** (`obj.type === 'view'`), menu konteks tetap bertuliskan **Delete Index...** dan menjalankan `DELETE /<alias>`. Pada OpenSearch dan Elasticsearch 7.x, perintah ini **menghapus seluruh concrete backing indices beserta datanya**! Pada Elasticsearch 8.x, perintah ini ditolak dengan HTTP `400`.
  - Jika `obj` adalah **Data Stream** (`obj.comment?.startsWith('Data stream')`), `DELETE /<data_stream>` ditolak oleh Elasticsearch 8.x karena wajib memakai `DELETE /_data_stream/<nama>`.
- **Dampak**: Penghapusan alias dari sidebar pada cluster OpenSearch / ES 7 menghapus seluruh data indeks asli secara permanen; pada ES 8 alias dan data stream tidak bisa dihapus dari UI.
- **Cara reproduksi**:
  1. Buat indeks `logs_v1`, tambahkan alias `logs_live` ke `logs_v1`.
  2. Klik kanan `logs_live` di sidebar `DatabaseExplorer` → klik **Delete Index...** → konfirmasi.
  3. Di OpenSearch / ES 7: indeks `logs_v1` ikut terhapus! Di ES 8: muncul error `The provided expression [logs_live] matches an alias`.
- **Langkah perbaikan**:
  1. Bedakan jenis objek Elasticsearch secara eksplisit:
     - Alias: `isESAlias = isElasticsearch && obj.type === 'view'`
     - Data Stream: `isESDataStream = isElasticsearch && /^data stream\b/i.test(obj.comment || '')`
  2. Di `DatabaseExplorer.tsx` (`handleDeleteTable` & context menu baris `7903`) serta `App.tsx` (`handleDropTableFromTab`):
     - Untuk `isESAlias`: tampilkan judul/menu **"Remove Alias..."**, pesan konfirmasi `"Remove alias \"<name>\"? Underlying target indices and their documents will NOT be deleted."`, dan jalankan `DELETE /_all/_alias/${encodeURIComponent(name)}`.
     - Untuk `isESDataStream`: tampilkan judul/menu **"Delete Data Stream..."**, pesan konfirmasi bahwa seluruh backing indices `.ds-*` akan terhapus permanen, dan jalankan `DELETE /_data_stream/${encodeURIComponent(name)}`.
     - Untuk indeks biasa: tetap `DELETE /${encodeURIComponent(name)}`.
  3. Perbaiki juga penutupan tab di `DatabaseExplorer.tsx:2409` agar memakai helper `buildTableTabId(conn.id, db, schema, obj.name, conn.driver)` alih-alih string hardcoded `schema || 'public'`.
- **Test yang harus ditambah**:
  - Unit test fungsi pembangun perintah hapus objek Elasticsearch (`buildESDropCommand(obj)`):
    - `{name: 'logs_v1', type: 'table', comment: 'green (open)'}` → `'DELETE /logs_v1'`
    - `{name: 'logs_live', type: 'view', comment: 'Alias -> logs_v1'}` → `'DELETE /_all/_alias/logs_live'`
    - `{name: 'logs-nginx', type: 'table', comment: 'Data stream (GREEN)'}` → `'DELETE /_data_stream/logs-nginx'`
- **Kriteria selesai**:
  - [ ] Menghapus alias dari sidebar hanya melepas alias (`DELETE /_all/_alias/<nama>`) tanpa menyentuh indeks asli di ES 7, ES 8, maupun OpenSearch.
  - [ ] Menghapus data stream memanggil `DELETE /_data_stream/<nama>`.

### ES-04 — Celah Read-Only pada `POST /_plugins/_sql` (`DELETE` OpenSearch), path `..` di reverse proxy, serta salah blokir ES|QL (`DROP`/`RENAME`) & field ECS (`system.*`)

- **Kategori / Prio / Effort**: BUG / P0 / M
- **Lokasi**:
  - `internal/driver/splitter.go:917-1010` (`isReadOnlyHTTPCommand`)
  - `internal/driver/splitter.go:1021-1097` (`IsReadOnlySafeQueryForDialect`)
  - `internal/driver/elasticsearch/elasticsearch.go:92-126`, `:1772-1780` (`doRequest`, `executeSingle`)
- **Masalah** (akar validasi query ada di `splitter.go` — koordinasikan dengan `plan_shared.md`):
  1. **Bypass Read-Only lewat `POST /_plugins/_sql` di OpenSearch (`P0`)**: `isReadOnlyHTTPCommand` (`splitter.go:973`) mengembalikan `true` tanpa syarat untuk `POST /_plugins/_sql`. Berbeda dari Elasticsearch `/_sql`, plugin SQL OpenSearch mengizinkan `{"query": "DELETE FROM my_index WHERE ..."}` secara default! Akibatnya user pada koneksi Read-Only dapat menghapus data melalui endpoint tersebut.
  2. **Path traversal ke luar subpath reverse proxy (`P0`)**: Pada koneksi non-read-only, `executeSingle` (`elasticsearch.go:1772-1780`) dan `doRequest` (`elasticsearch.go:92-123`) langsung menyambung `e.baseURL + path` tanpa memeriksa `..` atau `\` (`hasUnsafeHTTPPathSegments`). Bila `e.baseURL` dikonfigurasi dengan subpath reverse proxy seperti `https://gateway.internal/es`, perintah `DELETE /../other-api/users` meresolve ke `https://gateway.internal/other-api/users` sambil mengirim header `Authorization` / `ApiKey` milik koneksi Elasticsearch.
  3. **Salah blokir (false positive) pada koneksi Read-Only (`P1`, satu fungsi di `splitter.go`)**:
     - Query ES|QL (`FROM logs | ...`) melewati daftar blokir kata SQL relasional (`splitter.go:1074-1091`). Di ES|QL, `DROP` (`FROM logs | DROP raw_msg`) dan `RENAME` (`FROM logs | RENAME a AS b`) adalah operator proyeksi kolom yang **100% read-only**, namun diblokir!
     - Nama field standar Elastic Common Schema (ECS) seperti `system.cpu.user.pct`, `cluster.name`, `host.load`, atau `set` pada query pseudo-SQL maupun ES|QL diblokir karena titik memisahkan token `SYSTEM`, `CLUSTER`, `LOAD`, `SET` yang dianggap kata kunci berbahaya SQL.
     - Ekspresi indeks date math seperti `POST /<logs-{now/d}>/_search` ditolak di `isReadOnlyHTTPCommand` (`baris 987-999`) karena karakter `/` di dalam `{now/d}` menambah jumlah elemen `strings.Split(lowerPath, "/")` menjadi 3 segmen. Endpoint baca `POST /_search/scroll`, `POST /_knn_search`, `POST /<index>/_knn_search`, dan `POST /_render/template` juga masih ditolak.
- **Dampak**: Data produksi di OpenSearch dapat dihapus dari koneksi Read-Only; sementara query baca harian pada indeks Filebeat/ECS (`system.*`), ES|QL (`| DROP`, `| RENAME`), dan date math (`<logs-{now/d}>`) justru gagal dijalankan.
- **Cara reproduksi**:
  1. Aktifkan `Read-Only Connection` pada koneksi OpenSearch, jalankan `POST /_plugins/_sql\n{"query":"DELETE FROM logs WHERE id = 1"}` → lolos validasi Read-Only!
  2. Pada koneksi Elasticsearch Read-Only, jalankan `FROM logs | KEEP system.cpu.total.pct | DROP message | LIMIT 10` atau `POST /<logs-{now/d}>/_search\n{}` → ditolak `execution blocked: connection is configured as read-only`.
- **Langkah perbaikan**:
  1. Di `elasticsearch.go:92` (`doRequest`), validasi `path` dengan menolak path yang mengandung segmen traversal `.` atau `..` (baik mentah maupun setelah `url.PathUnescape`), karakter `\`, atau skema `://` sehingga request tidak pernah bisa keluar dari `e.baseURL`.
  2. Di `splitter.go` (`isReadOnlyHTTPCommand`, lihat `plan_shared.md`):
     - Untuk `POST /_sql`, `POST /_plugins/_sql`, dan `POST /_query`: parse body JSON `{"query": "..."}` dan pastikan isi field `"query"` juga lulus pemeriksaan read-only (`IsReadOnlySafeQueryForDialect(bodyQuery, "elasticsearch")`)! Tolak bila JSON body tidak valid atau tidak memiliki `"query"` yang aman.
     - Sebelum `strings.Split(..., "/")` pada path Elasticsearch, normalisasi ekspresi date math `<...>` (mis. ganti `/` di dalam kurung sudut `<...{...}...>` atau `%3c...%3e` menjadi placeholder aman saat menghitung segmen), dan tambahkan `_knn_search`, `POST /_search/scroll`, serta `POST /_render/template` ke daftar endpoint baca yang diizinkan.
  3. Di `splitter.go` (`IsReadOnlySafeQueryForDialect`, lihat `plan_shared.md`):
     - Pisahkan validator khusus ES|QL (`isReadOnlySafeESQL(clean)`): izinkan pipeline yang diawali `FROM`, `ROW`, atau `SHOW INFO` karena ES|QL secara bahasa tidak memiliki perintah DML/DDL tulis (kecuali bila ke depan ada perintah tulis; tetap tolak bila ada `;` diikuti statement lain). Dengan demikian `| DROP col`, `| RENAME a AS b`, dan field `system.cpu.*` diizinkan.
     - Untuk `SELECT ...` dialek `elasticsearch`/`es`, jangan memblokir identifier bertitik seperti `system.process` atau `cluster.name`; hanya tolak keyword awal non-baca (`DELETE`, `TRUNCATE`, `INSERT`, `UPDATE`, `DROP`, `ALTER`, `CREATE`).
- **Test yang harus ditambah** (`internal/driver/splitter_test.go` & `elasticsearch_test.go`):
  - `POST /_plugins/_sql\n{"query":"DELETE FROM logs WHERE status='old'"}` → **diblokir** pada mode Read-Only.
  - `POST /_plugins/_sql\n{"query":"SELECT status FROM logs LIMIT 5"}` → **diizinkan** pada mode Read-Only.
  - `FROM metrics-* | KEEP system.cpu.total.pct, cluster.name | DROP host.id | RENAME cluster.name AS cname | LIMIT 10` → **diizinkan**.
  - `POST /<logs-{now/d}>/_search\n{"query":{"match_all":{}}}` → **diizinkan**.
  - `doRequest` dengan path `/../admin` atau `/%2e%2e/admin` → mengembalikan error sebelum request dikirim.
- **Kriteria selesai**:
  - [ ] Semua kasus test Read-Only baru dan lama di `go test ./internal/driver/...` lulus.
  - [ ] Tidak ada request HTTP yang dapat keluar dari subpath `baseURL` melalui `..` atau `%2e%2e`.

### ES-05 — Error per-item pada `_bulk` (HTTP 200 `"errors": true`) dan error statement awal pada skrip multi-statement tertelan sebagai sukses

- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:1328-1367`, `:1808-1813` (`parseESBulkResponseToQueryResult`, `executeSingle`)
  - `internal/driver/elasticsearch/elasticsearch.go:2029-2057` (`ApplyChanges`)
  - `internal/driver/elasticsearch/elasticsearch.go:1485-1536` (`Execute`)
  - `internal/services/export_service.go:1058-1064` (`ImportFileToTable`)
- **Masalah**:
  1. **Worksheet / REST `_bulk` mengabaikan `"errors": true`**: `parseESBulkResponseToQueryResult` (`baris 1331`) mendekode `Errors bool`, tetapi tidak mengisi `res.Error` ketika `bulkResp.Errors == true`. Akibatnya `ExecuteQuery` (`query_service.go:249-255`) menampilkan notifikasi sukses hijau dan mencatat status `"success"` walaupun 100% dokumen di dalam `_bulk` ditolak mapping! Selain itu di baris `1809`, `strings.HasSuffix(cleanPathLower, "/_bulk")` gagal bila ada trailing slash `POST /my_index/_bulk/`.
  2. **`ApplyChanges` berpotensi mengembalikan sukses palsu pada respons `_bulk`**: Di baris `2039`, `if json.Unmarshal(respBytes, &bulkResp) == nil && bulkResp.Errors` langsung lompat ke `return expectedOps, nil` apabila struktur `error` berbeda (mis. string) sehingga `Unmarshal` gagal, atau bila `opRes.Status >= 400` tanpa objek `opRes.Error`.
  3. **Skrip multi-statement menelan error statement sebelumnya**: Di `Execute` (`baris 1515`), variabel `lastErr` di-reset menjadi `""` setiap kali statement sesudahnya berhasil. Jika statement ke-1 gagal dan statement ke-2 (`GET /...`) berhasil, `out.Error` kosong.
  4. **Hitungan impor parsial hilang saat error `_bulk`**: Di `export_service.go:1058-1062`, saat `drv.ApplyChanges` mengembalikan `succeeded > 0` beserta `err != nil`, `totalImported` tidak menambahkan `affected` sebelum melaporkan error, padahal Elasticsearch tidak memiliki rollback transaksi pada `_bulk`.
- **Dampak**: User atau proses impor mengira seluruh dokumen berhasil disimpan padahal sebagian gagal karena konflik tipe data/mapping, atau mengira 0 baris terimpor padahal ratusan dokumen sudah masuk ke indeks.
- **Cara reproduksi**:
  1. Buat indeks `strict_idx` dengan mapping `{"dynamic":"strict","properties":{"age":{"type":"integer"}}}`.
  2. Di worksheet, jalankan:
     ```http
     POST /strict_idx/_bulk
     {"index":{"_id":"1"}}
     {"age":"bukan_angka"}
     ```
  3. Server membalas HTTP 200 dengan `"errors": true` dan status item `400`, tetapi bar status DHub menampilkan `"Fetched 1 rows"` hijau tanpa status error.
- **Langkah perbaikan**:
  1. Di `parseESBulkResponseToQueryResult` (`elasticsearch.go:1328-1367`): hitung `failCount` dan simpan pesan error item gagal pertama (`firstErr`). Jika `bulkResp.Errors || failCount > 0`, isi `res.Error = fmt.Sprintf("bulk completed with %d failed item(s) (%d succeeded): %s", failCount, okCount, firstErr)` sambil tetap mengembalikan tabel rincian per-item di `res.Rows` agar user bisa melihat baris mana yang gagal! Di baris `1809`, gunakan `strings.TrimRight(cleanPathLower, "/")` sebelum mengecek `/_bulk` (termasuk `cleanPathTrimmed == "/_bulk"`).
  2. Di `ApplyChanges` (`elasticsearch.go:2029-2057`): ubah tipe `Error` pada struct `bulkResp` menjadi `json.RawMessage`. Jika `err := json.Unmarshal(respBytes, &bulkResp); err != nil`, kembalikan error decode alih-alih sukses palsu. Jika `bulkResp.Errors` bernilai `true`, hitung kegagalan dari `len(opRes.Error) > 0 || opRes.Status >= 400`, ekstrak pesan alasan baik dari objek `{"type","reason"}` maupun string mentah, dan selalu kembalikan `succeeded, fmt.Errorf(...)`.
  3. Di `Execute` (`elasticsearch.go:1487-1525`): ganti `lastErr` menjadi `firstErr` (jangan di-reset ke `""` pada baris `1515`!), sehingga bila ada satu saja statement gagal dalam batch, `out.Error` tetap terisi.
  4. Di `export_service.go:1058-1062` (lihat `plan_shared.md`): tambahkan `totalImported += affected` sebelum memeriksa `if err != nil` supaya progres mencerminkan jumlah dokumen yang benar-benar sudah tersimpan.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestBulkHttp200WithItemErrors`: uji baik lewat `Execute("POST /idx/_bulk\n...")` maupun `ApplyChanges` ketika server mengembalikan HTTP 200 `{"took":3,"errors":true,"items":[{"index":{"_id":"1","status":400,"error":{"type":"mapper_parsing_exception","reason":"failed to parse"}}}]}` → pastikan `res.Error != ""` pada `Execute` dan `err != nil` pada `ApplyChanges`.
  - `TestExecuteMultiStatementPreservesFirstError`: statement ke-1 HTTP 400 + statement ke-2 HTTP 200 → `res.Error` tetap berisi pesan error statement ke-1.
- **Kriteria selesai**:
  - [ ] Kegagalan parsial/penuh pada `_bulk` menampilkan error yang jelas di UI sekaligus tabel status per item.
  - [ ] Error pada statement awal dalam worksheet multi-statement tidak tertimpa oleh statement berikutnya.

### ES-06 — Redaksi rahasia `query_history` belum menyensor `api_key`, `secret_key`, `access_key`, dan token pada body REST Elasticsearch

- **Kategori / Prio / Effort**: BUG / P0 / S
- **Lokasi**: `internal/store/redact.go:36-37`, `:46-50` (`secretPatterns`, `RedactSQLSecrets`)
- **Masalah** (akar di kode bersama — lihat `plan_shared.md`):
  Saat ini `redact.go` hanya memiliki satu pola JSON untuk Elasticsearch: `("password"\s*:\s*)"..."`. Perintah administrasi umum Elasticsearch/OpenSearch di worksheet seperti registrasi repositori snapshot S3/GCS (`PUT /_snapshot/my_s3_repo` dengan `"access_key"`, `"secret_key"`, `"session_token"`), pembuatan token/OAuth (`POST /_security/oauth2/token` dengan `"client_secret"`, `"refresh_token"`), serta manajemen LDAP/API key (`"bind_password"`, `"api_key"`, `" shared_secret"`) tersimpan utuh dalam teks biasa di tabel SQLite `query_history`. Selain itu penggantian `${1}'***'` menghasilkan kutip tunggal yang tidak valid untuk JSON (`"password": '***'`).
- **Dampak**: Kredensial cloud storage S3 dan secret API cluster bocor ke file SQLite lokal `query_history`.
- **Cara reproduksi**: Jalankan `PUT /_snapshot/backup_s3\n{"type":"s3","settings":{"bucket":"b","secret_key":"SUPER_SECRET_AWS"}}`, lalu periksa isi `query_history`: `SUPER_SECRET_AWS` tercatat mentah.
- **Langkah perbaikan** (di `internal/store/redact.go`, koordinasikan dengan `plan_shared.md`):
  1. Perluas pola JSON secret untuk menyensor key sensitif Elasticsearch/NoSQL (`password`, `bind_password`, `secret_key`, `access_key`, `session_token`, `client_secret`, `refresh_token`, `api_key`, `token`, `passphrase`) menjadi `"***"`:
     ```go
     var jsonSecretPattern = regexp.MustCompile(`(?i)("(?:password|bind_password|secret_key|access_key|session_token|client_secret|refresh_token|api_key|passphrase)"\s*:\s*)"(?:[^"\\]|\\.)*"`)
     ```
  2. Di `RedactSQLSecrets`, jalankan `jsonSecretPattern.ReplaceAllString(sql, `${1}"***"`)` secara terpisah agar menghasilkan JSON valid `"***"`.
- **Test yang harus ditambah** (`internal/store/redact_test.go`):
  - Input `PUT /_snapshot/s3 { "access_key": "AKIA123", "secret_key": "aws-sec" }` → tidak mengandung `AKIA123` maupun `aws-sec`, dan tetap berupa JSON valid.
- **Kriteria selesai**:
  - [ ] `go test ./internal/store/...` lulus dengan kasus uji seluruh field rahasia Elasticsearch.

### ES-07 — `ExportToFile` & tombol "Load More" menduplikasi halaman pertama hingga 1 juta baris pada query REST dan berjalan kuadratik $O(N^2)$ di atas 10.000 baris

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:1370-1467` (`executeDeepSearch`)
  - `internal/driver/elasticsearch/elasticsearch.go:1771-1831` (`executeSingle`, cabang HTTP REST)
  - `internal/services/export_service.go:451-533`, `:883-890` (`ExportToFile`)
  - `frontend/src/App.tsx:2221-2260` (`handleQueryLoadMore`)
- **Masalah**:
  1. **Duplikasi tak berujung (hingga 1.000.000 baris) saat ekspor query REST & klik "Load More"**:
     Pada `executeSingle` cabang HTTP REST (`baris 1772-1825`), `req.Offset` dan `req.Limit` tidak diterapkan ke body JSON `_search`, lalu `hitsToQueryResult` dipanggil dengan `offset = 0, limit = 0` (`baris 1824`). Bila indeks memiliki 5.000 dokumen dan user menjalankan `POST /logs/_search\n{"size":1000}`, `res.HasMore` bernilai `true` (`0 + 1000 < 5000`).
     - Saat user mengeklik **Export** dari hasil query tersebut (`ExportToFile`, `chunkSize = 1000`), `explicitLimit` bernilai `false` (tidak ada keyword SQL `LIMIT`), `rowCount >= limit` (`1000 >= 1000`) bernilai `true`, sehingga loop mengulang eksekusi query yang persis sama **1.000 kali** dan menulis **1.000.000 baris duplikat**!
     - Saat user mengeklik **Load More** di grid hasil worksheet (`App.tsx:2221-2246`), `offset = 1000` dikirim tetapi diabaikan oleh cabang REST, sehingga 1.000 baris pertama digandakan lagi ke bawah tabel!
  2. **Kompleksitas $O(N^2)$ & inkonsistensi urutan pada ekspor tabel > 10.000 dokumen**:
     `ElasticsearchDriver` belum mengimplementasikan interface `driver.RowStreamer` (`StreamQuery`). Akibatnya ekspor tabel memakai loop `Offset` per 1.000 baris:
     - Untuk `offset < 10000`, request memakai `POST /<index>/_search` tanpa `sort` dan tanpa PIT.
     - Mulai `offset >= 10000`, `executeDeepSearch` (`baris 1370`) membuat PIT **baru** pada setiap chunk dan menelusuri ulang dari dokumen ke-0 hingga `offset` dalam langkah 1.000 dokumen! Untuk 100.000 baris, driver melakukan ~5.000 HTTP round-trip berurutan dan urutan berubah di titik `offset = 10000` (berisiko duplikasi/kehilangan baris).
     - Selain itu pada OpenSearch, endpoint `POST /<index>/_pit` (`baris 1373`) selalu gagal 404 karena OpenSearch menggunakan `POST /<index>/_search/point_in_time?keep_alive=1m` dan `DELETE /_search/point_in_time`.
- **Dampak**: File hasil ekspor korup berisi ratusan ribu dokumen kembar atau ekspor indeks menengah (50k–200k dokumen) macet hingga timeout 15 menit.
- **Cara reproduksi**:
  1. Isi indeks `logs` dengan 1.500 dokumen.
  2. Jalankan `POST /logs/_search\n{"size": 1000, "query": {"match_all": {}}}` di worksheet, lalu klik **Export** → `JSONL`: file berisi 1.000.000 baris duplikat!
  3. Atau klik tombol **Load More** di bawah hasil worksheet: baris ke-1001..2000 identik dengan baris ke-1..1000.
- **Langkah perbaikan**:
  1. Implementasikan `StreamQuery(ctx context.Context, req driver.QueryRequest, onRow func([]driver.ColumnMeta, []any) error) error` (`driver.RowStreamer`) pada `ElasticsearchDriver`:
     - Untuk query `SELECT ... FROM <index>` dan `GET/POST /<index>/_search`: buka **satu** Point-in-Time (`POST /<index>/_pit?keep_alive=2m` pada Elasticsearch, atau fallback `POST /<index>/_search/point_in_time?keep_alive=2m` pada OpenSearch, atau fallback `_search?scroll=2m` bila PIT tidak didukung mis. ES < 7.10), tutup di `defer`.
     - Iterasi halaman demi halaman (ukuran batch `1000`) menggunakan `search_after` + sort deterministik (`_shard_doc: asc` untuk PIT ES, `_doc: asc` untuk OpenSearch/scroll) dalam $O(N)$ satu lintasan konsisten! Hormati `size` eksplisit bila user menulis `"size"` di body JSON `_search` atau `LIMIT` di SQL.
     - Untuk query non-search (mis. `_cat`, ES|QL, agregasi), jalankan sekali lewat `Execute` dan teruskan barisnya ke `onRow` tanpa loop ulang.
  2. Di `executeSingle` cabang HTTP REST `_search` (`elasticsearch.go:1815-1825`):
     - Jika `req.Offset > 0` (dipanggil dari tombol **Load More**), terapkan paginasi ke JSON body (`from = req.Offset`, `size = req.Limit` bila `from + size <= 10000`, atau teruskan ke `executeDeepSearch` bila `> 10000`)!
     - Jika JSON body user sudah menetapkan `"size"` eksplisit dan `req.Offset == 0`, setel `HasMore = false` (sama seperti perilaku `LIMIT` eksplisit di SQL) agar tombol **Load More** tidak muncul melampaui `"size"` yang diminta user.
  3. Di `executeDeepSearch` (`elasticsearch.go:1372-1388`), dukung endpoint PIT OpenSearch (`/_search/point_in_time` dengan respons `pit_id`) ketika `e.isOpenSearch()` bernilai `true`, dan dukung pembacaan `baseBody["sort"]` baik bertipe `[]map[string]any` maupun `[]any`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestStreamQuery_PITSearchAfterLinear`: indeks tiruan 3.500 dokumen, panggil `StreamQuery` → tepat 4 request `_search` (bukan kuadratik), 1 kali buat PIT, 1 kali hapus PIT, dan 3.500 dokumen unik berurutan diterima `onRow`.
  - `TestExecuteRestSearch_ExplicitSizeNoInfiniteLoadMore`: `POST /logs/_search\n{"size":10}` dengan `total: 500` → `HasMore == false`; sedangkan dengan `req.Offset = 10, req.Limit = 10` → request mengirim `"from": 10`.
- **Kriteria selesai**:
  - [ ] Ekspor indeks 50.000 dokumen berjalan linear melalui `StreamQuery` dengan konsistensi snapshot PIT di Elasticsearch maupun OpenSearch.
  - [ ] Ekspor hasil query REST `POST /<index>/_search` tidak pernah menduplikasi baris.

### ES-08 — `Ping` dan `ServerVersion` menerima halaman HTML 200 atau redirect 3xx sebagai koneksi Elasticsearch yang valid

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:68-71`, `:180-225`, `:227-260` (`NewElasticsearchDriver`, `doRequest`, `Ping`, `ServerVersion`)
- **Masalah**:
  1. `doRequest` hanya mengembalikan error bila `resp.StatusCode >= 400` (`baris 181`). Karena `CheckRedirect` mengembalikan `http.ErrUseLastResponse`, status redirect `301`/`302`/`307`/`308` lolos sebagai sukses (`err == nil`).
  2. Di `ServerVersion` (`baris 244-246`):
     ```go
     if err := json.Unmarshal(raw, &root); err != nil {
         return "", nil
     }
     ```
     Bila server target mengembalikan HTML `200 OK` (mis. salah port ke frontend web `:3000` atau halaman login SSO reverse proxy) atau JSON milik layanan lain tanpa struktur Elasticsearch, `ServerVersion` mengembalikan `"", nil` sehingga `Ping` menyatakan koneksi berhasil!
- **Dampak**: Tombol **Test Connection** menampilkan sukses palsu pada alamat/port yang salah, lalu seluruh operasi explorer gagal belakangan dengan error decode JSON yang membingungkan.
- **Cara reproduksi**: Arahkan koneksi Elasticsearch ke server HTTP biasa yang mengembalikan `<html>hello</html>` (status 200) atau redirect `301` ke HTTPS, lalu klik **Test Connection** → muncul pesan sukses.
- **Langkah perbaikan**:
  1. Di `doRequest` (`baris 180`), tangani status `300 <= resp.StatusCode && resp.StatusCode < 400` sebagai error eksplisit: ambil header `Location` dan kembalikan `fmt.Errorf("elasticsearch HTTP %d redirect to %q (update connection URL directly; redirects are not followed to protect credentials)", resp.StatusCode, resp.Header.Get("Location"))`.
  2. Di `ServerVersion` (`baris 238-260`), unmarshal juga `ClusterName string` (`json:"cluster_name"`) dan `Tagline string` (`json:"tagline"`):
     - Bila `json.Unmarshal` gagal, kembalikan `"", fmt.Errorf("invalid Elasticsearch response from GET /: not valid JSON (%w)", err)`.
     - Bila `root.Version.Number == "" && root.ClusterName == ""`, kembalikan `"", fmt.Errorf("endpoint did not return an Elasticsearch or OpenSearch cluster banner")`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestPing_RejectsHTMLAndRedirectAndNonESJSON`: uji 3 respons mock (`200 <html>`, `301 Location: https://...`, `200 {"hello":"world"}`) → ketiganya harus membuat `drv.Ping(ctx)` mengembalikan `err != nil`.
- **Kriteria selesai**:
  - [ ] `Ping` hanya sukses bila `GET /` mengembalikan JSON cluster Elasticsearch/OpenSearch yang valid.
  - [ ] Respons redirect 3xx menampilkan alamat tujuan `Location` secara jelas kepada user.

### ES-09 — URL `http://` port 80 dipaksa ke `:9200`, Elastic Cloud ID gagal lewat SSH tunnel, dan perilaku `SSLMode: "disable"` pada `https://` membingungkan

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/manager/session_manager.go:708-746` (`resolveSSHRemoteTarget`)
  - `internal/manager/session_manager.go:925-968` (`resolveHTTPBaseURL`)
  - `internal/manager/session_manager.go:970-1056` (`buildHTTPDriverTLSConfig`)
  - `frontend/src/components/modals/ConnectionDialog.tsx:798-812`
  - `internal/driver/elasticsearch/elasticsearch.go:170-173` (`doRequest`)
- **Masalah** (fungsi HTTP bersama di `session_manager.go` — koordinasikan dengan `plan_shared.md`):
  1. **Port 80/443 pada URL penuh tertimpa `:9200`**: Di `ConnectionDialog.tsx:804-806`, saat user mengetik URL `http://es.corp.internal` (tanpa `:port`, artinya port standar HTTP `80`), UI justru mengisi state `port = 9200` (`defaultPort`), bukan `80`! Kemudian `resolveHTTPBaseURL` (`session_manager.go:947-949`) melihat `u.Port() == ""` dan `port == 9200`, lalu menulis ulang URL menjadi `http://es.corp.internal:9200`! Hal serupa terjadi bila `cfg.Host` berupa `https://es.corp.internal` tetapi `cfg.Port` masih bernilai default `9200` (mis. dari hasil edit/impor konfigurasi).
  2. **Elastic Cloud ID gagal pada SSH Tunnel**: `resolveSSHRemoteTarget` (`session_manager.go:708-746`) tidak memanggil `decodeElasticCloudID(rawHost)`, sehingga saat `SSHEnabled == true`, tunnel SSH mencoba melakukan dial ke string mentah `deployment:dXMtZWFzdC...` sebagai nama host dan langsung gagal.
  3. **`SSLMode: "disable"` pada `https://` tetap memverifikasi CA ketat & error HTTP-ke-HTTPS mentah**:
     - Bila `baseURL` diawali `https://` dan `SSLMode == "disable"`, `buildHTTPDriverTLSConfig` (`baris 971-974`) tetap membuat `&tls.Config{}` dengan `InsecureSkipVerify: false` (setara `verify-full`), padahal UI menampilkan SSL = `disable`. Selain itu pada cabang `pinnedCAHex != ""` (`baris 1001-1032`), `x509.VerifyOptions` belum menyertakan `DNSName` ketika `SSLMode == "verify-full"`.
     - Pada Elasticsearch 8.x & OpenSearch 2.x, HTTPS di port `9200` aktif secara bawaan. Saat user baru menghubungkan `localhost:9200` dengan default `sslMode = 'disable'`, request HTTP ke port HTTPS menghasilkan error jaringan mentah (`EOF` atau `malformed HTTP response "\x15\x03..."`) tanpa saran mengaktifkan SSL (`require` atau CA fingerprint).
- **Dampak**: User gagal terhubung ke Elasticsearch di balik ingress HTTP port 80, gagal memakai Cloud ID lewat bastion SSH, dan bingung menghadapi error TLS pada instalasi lokal ES 8.
- **Cara reproduksi**:
  1. Di `ConnectionDialog`, pilih Elasticsearch, ketik `http://es.example.com` di kolom Host → kolom Port berubah otomatis ke `9200` dan koneksi menembak `:9200`, bukan `:80`.
  2. Masukkan Elastic Cloud ID dengan tab SSH Tunnel aktif → gagal `ssh tunnel failed: dial tcp: lookup my-cluster:dXMt...: no such host`.
- **Langkah perbaikan**:
  1. Di `ConnectionDialog.tsx:804-806`, ubah cabang `else if (parsed.protocol === 'http:')` menjadi `setPort(80);` (sama seperti `https:` yang menyetel `setPort(443)`).
  2. Di `resolveHTTPBaseURL` (`session_manager.go:947-950`, lihat `plan_shared.md`): ketika `rawHost` sudah berupa URL lengkap (`http://...` atau `https://...`) dan `u.Port() == ""`, **jangan** menempelkan `port` ke `u.Host` karena URL tanpa port secara standar RFC 3986 sudah berarti port `80` (`http`) atau `443` (`https`).
  3. Di `resolveSSHRemoteTarget` (`session_manager.go:710`, lihat `plan_shared.md`): panggil `if decodedURL, ok := decodeElasticCloudID(rawHost); ok { rawHost = decodedURL }` sebelum blok `strings.HasPrefix(rawHost, "https://")`.
  4. Di `buildHTTPDriverTLSConfig` (`session_manager.go:1001-1033`): bila `strings.EqualFold(cfg.SSLMode, "verify-full")` dan `cs.ServerName != ""`, isi `DNSName: cs.ServerName` pada `x509.VerifyOptions`.
  5. Di `elasticsearch.go:170-173` (`doRequest`): deteksi error koneksi plain-HTTP ke server HTTPS (`strings.Contains(err.Error(), "malformed HTTP response") || (strings.HasPrefix(e.baseURL, "http://") && errors.Is(err, io.EOF))`) dan tambahkan petunjuk jelas: `"(hint: Elasticsearch 8+ enables HTTPS by default on port 9200; enable SSL/TLS in the SSL tab or use https://)"`.
- **Test yang harus ditambah** (`internal/manager/session_manager_test.go` & `elasticsearch_test.go`):
  - `resolveHTTPBaseURL` dengan `Host: "http://es.internal", Port: 9200` → `"http://es.internal"` (tanpa `:9200`).
  - `resolveHTTPBaseURL` dengan `Host: "https://es.internal", Port: 9200` → `"https://es.internal"` (tanpa `:9200`).
  - `resolveSSHRemoteTarget` dengan Elastic Cloud ID valid → mengembalikan `<uuid>.<domain>` dan port `443`.
- **Kriteria selesai**:
  - [ ] URL `http://` tanpa port tetap terhubung ke port 80 dan `https://` tanpa port ke port 443.
  - [ ] Elastic Cloud ID dapat digunakan bersama SSH Tunnel.
  - [ ] Pesan error saat salah memilih HTTP terhadap port HTTPS ES 8 memberikan petunjuk konfigurasi SSL.

### ES-10 — Edit & hapus baris di `DataGrid` gagal pada Data Stream dan Multi-Index Alias karena `_index` konkret per dokumen dibuang

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:565-575`, `:697-828` (`esSearchResponse`, `hitsToQueryResult`)
  - `internal/driver/elasticsearch/elasticsearch.go:1884-2124` (`GenerateDMLPreview`, `ApplyChanges`)
  - `frontend/src/components/modals/ElasticsearchDocumentModal.tsx:74-99`, `:210-220`
  - `frontend/src/components/grid/DataGrid.tsx:3628-3665`
- **Masalah**:
  Ketika user membuka Data Stream (mis. `logs-app`) atau Alias yang mengarah ke beberapa indeks (mis. `logs_all` → `logs-001`, `logs-002`), setiap hit di respons `_search` memiliki `"_index": ".ds-logs-app-2026.11.27-000001"` dan `"_id": "abc"`. Saat ini `esSearchResponse` tidak mendekode `_index`, dan `hitsToQueryResult` hanya menetapkan `PrimaryKeys: []string{"_id"}` serta `SourceTable: indexName`. Saat user mengubah atau menghapus baris di `DataGrid`, `ApplyChanges` menembak `POST /logs-app/_update/abc` atau `DELETE /logs-app/_doc/abc` yang langsung gagal HTTP `400` di Elasticsearch karena operasi tulis per-`_id` tidak bisa dijalankan pada nama Data Stream maupun multi-index alias!
- **Dampak**: Dokumen pada Data Stream (standar logging/metrics Elasticsearch 8) dan alias multi-indeks tidak bisa diedit maupun dihapus dari `DataGrid` atau `ElasticsearchDocumentModal`.
- **Cara reproduksi**:
  1. Buat data stream `logs-test` dan masukkan 1 dokumen `POST /logs-test/_doc\n{"@timestamp":"2026-11-27T00:00:00Z","msg":"hi"}`.
  2. Buka `logs-test` di `DatabaseExplorer`, ubah `msg` menjadi `"hello"` atau hapus baris → gagal HTTP 400 `illegal_argument_exception`.
- **Langkah perbaikan**:
  1. Tambahkan `Index string` (`json:"_index"`) pada struct hit di `esSearchResponse` (`elasticsearch.go:568-572`).
  2. Di `hitsToQueryResult`: periksa apakah ada hit yang `hit.Index != "" && hit.Index != indexName`. Bila ya (artinya target adalah Data Stream, alias, atau pola wildcard `logs-*`):
     - Sertakan kolom metadata `_index` (`DataType: "keyword", RawType: "string", IsPrimaryKey: true, IsNullable: false`) bersama `_id`, dan tetapkan `PrimaryKeys: []string{"_index", "_id"}`, serta aktifkan `IsEditable: true` bahkan untuk pencarian multi-indeks!
  3. Di `ApplyChanges` dan `GenerateDMLPreview`: untuk setiap `RowChange` (`update` dan `delete`), periksa `targetIdx := cleanIDValue(c.PrimaryKey["_index"])`; bila tidak kosong, validasi dengan `validateESPathSegment(targetIdx, "index")` dan gunakan `targetIdx` sebagai target indeks operasi `_update`/`_doc` (serta sertakan `"_index": targetIdx` pada metadata baris `_bulk`)! Untuk `insert` ke Data Stream, gunakan `POST /<data_stream>/_doc` (tanpa `_id`, atau aksi `"create"` di `_bulk` karena Data Stream hanya mengizinkan `op_type=create`).
  4. Di `DataGrid.tsx` (`isColumnEditable`, `onRemoveESFieldFromDoc`) dan `ElasticsearchDocumentModal.tsx`: tandai kolom `_index` sebagai read-only saat update, dan bila baris memiliki nilai kolom `_index`, gunakan concrete `_index` tersebut untuk `GET /<concrete_index>/_doc/<id>` dan `PUT`/`POST /<concrete_index>/_update/<id>`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestDataStreamSearchAndApplyChangesUsesBackingIndex`: mock `POST /logs-ds/_search` mengembalikan `"_index": ".ds-logs-ds-000001", "_id": "doc-9"`, pastikan `res.PrimaryKeys` memuat `"_index"` & `"_id"`, lalu `ApplyChanges` update/delete menargetkan `/.ds-logs-ds-000001/` (bukan `/logs-ds/`).
- **Kriteria selesai**:
  - [ ] Edit sel, hapus baris, dan Edit Document JSON berfungsi mulus pada Data Stream maupun Multi-Index Alias.

### ES-11 — Filter `WHERE` pseudo-SQL salah menerjemahkan `=`/`!=` pada field `text`, gagal meng-unescape `''`, salah split `IN`, dan diam-diam mengabaikan `ORDER BY _id`

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:873-892` (`parseScalarLiteral`)
  - `internal/driver/elasticsearch/elasticsearch.go:944-1154` (`parseSimpleWhereToESQuery`)
  - `internal/driver/elasticsearch/elasticsearch.go:1657-1731` (`executeSingle`, cabang `SELECT`)
- **Masalah**:
  1. **Filter `=` dan `!=` memakai `match` ber-operator `OR`**: Di baris `1120-1127`, `key = val` diterjemahkan ke `{"match": {key: val}}`. Pada field `text` (mis. `email = 'alice@corp.com'` atau `status = 'in progress'`), analyzer memecah nilai menjadi token terpisah dengan operator default `OR`, sehingga `alice@corp.com` mencocokkan `bob@corp.com`, dan `!=` membuang semua dokumen yang mengandung salah satu token!
  2. **String ber-escape `''` tidak di-unescape**: `parseScalarLiteral` (`baris 875-878`) hanya memotong `rawVal[1:len(rawVal)-1]`. Nilai `name = 'O''Reilly'` (termasuk yang dihasilkan otomatis oleh tombol Filter di `ElasticsearchAggModal.tsx:394`) dikirim ke Elasticsearch dengan dua tanda kutip tunggal `O''Reilly` sehingga tidak cocok dengan `"O'Reilly"`.
  3. **Klausa `IN (...)` dipecah naif dengan `strings.Split(..., ",")`** (`baris 1066`): nilai string yang mengandung koma seperti `tag IN ('a,b', 'c')` terpotong di tengah kutip.
  4. **`ORDER BY _id` diabaikan diam-diam** (`baris 1700-1703`): komentar kode menulis `skip _id sort if unmapped`, sehingga saat user mengeklik header kolom `_id` di `DataGrid`, query dijalankan tanpa `sort` sama sekali sementara UI menampilkan indikator terurut! (Pada Elasticsearch, pengurutan atau paginasi stabil dapat memakai `_doc` atau bila field `_id` tidak bisa di-sort, kembalikan pesan yang jelas / gunakan script sort `doc['_id']` bila didukung, bukan diam-diam diabaikan).
  5. **`LIMIT` eksplisit di SQL tetap menyetel `HasMore = true`**: Di baris `1661-1664`, `SELECT * FROM articles LIMIT 5` tetap mengembalikan `HasMore = true` bila `totalHits > 5`.
- **Dampak**: Filter bar di `DataGrid` mengembalikan baris yang salah (terlalu banyak pada `=`, terlalu sedikit pada `!=`), gagal memfilter teks ber-apostrof, dan klik sort pada `_id` tidak mengurutkan data.
- **Cara reproduksi**:
  1. Indeks memiliki dokumen `{"email": "alice@corp.com"}` dan `{"email": "bob@corp.com"}` (mapping default `text` + `.keyword`).
  2. Ketik `email = 'alice@corp.com'` di filter bar `DataGrid` → kedua dokumen muncul! Ketik `email != 'alice@corp.com'` → 0 dokumen muncul!
- **Langkah perbaikan**:
  1. Ubah `parseSimpleWhereToESQuery` menjadi method `(e *ElasticsearchDriver) buildWhereESQuery(ctx context.Context, indexName, where string) map[string]any` (atau teruskan peta `kwMap := e.getKeywordSubfields(ctx, indexName)`):
     - Untuk `=` dan `!=`: bila `kwMap[key]` bernilai `true` atau `strings.HasSuffix(key, ".keyword")`, gunakan `{"term": {targetKey: val}}` untuk pencocokan eksak! Bila nilai bertipe `bool` atau numerik, gunakan `{"term": {key: val}}`. Bila field `text` murni tanpa `.keyword`, gunakan `{"match_phrase": {key: val}}` (bukan `match` ber-operator `OR`).
     - Untuk `IN (...)`: pecah elemen daftar menggunakan scanner yang menghormati tanda kutip `'` dan `"`; bila `kwMap[key]` ada, gunakan query tunggal efisien `{"terms": {targetKey: vals}}`.
  2. Di `parseScalarLiteral`: unescape `''` → `'` untuk string ber-kutip tunggal dan `\"` / `""` → `"` serta `\\` → `\` untuk string ber-kutip ganda.
  3. Di `executeSingle` cabang `SELECT` (`baris 1661-1730`): bila `match[5] != ""` (ada `LIMIT` eksplisit di SQL user) dan `req.Offset == 0`, paksa `res.HasMore = false`. Untuk `ORDER BY _id`, pada OpenSearch / ES yang menolak sort langsung `_id`, gunakan `map[string]any{"_script": map[string]any{"type": "string", "script": "params._source != null ? '' : ''"}}` tidak cocok — gunakan `doc['_id']` tidak aktif di ES 8; solusi standar Elasticsearch 8 untuk sort berdasarkan `_id` atau menolak dengan jelas: cek apakah `SELECT ... ORDER BY _id` gagal, atau bila tidak didukung kembalikan error informatif `"Elasticsearch disables sorting on _id by default; sort on a keyword/date field instead"` alih-alih diam-diam mengembalikan data acak yang tampak terurut!
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestWhereTranslation_ExactKeywordAndEscapedQuotes`: uji `email = 'alice@corp.com'` pada field dengan `.keyword` → menghasilkan `{"term":{"email.keyword":"alice@corp.com"}}`; uji `name = 'O''Reilly'` → nilai literal `"O'Reilly"`; uji `tag IN ('x,y', 'z')` → 2 elemen `["x,y", "z"]`.
- **Kriteria selesai**:
  - [ ] Filter `=`, `!=`, dan `IN` pada field `text`+`.keyword` menghasilkan pencocokan eksak, bukan pencocokan token `OR`.
  - [ ] Teks dengan apostrof (`O''Reilly`) dan koma di dalam `IN` terfilter dengan benar.

### ES-12 — Pemisah statement di backend (`/* */`, kutip `'`) dan frontend (`Ctrl+Enter` pada ES|QL `FROM`/`ROW` & `HEAD`) memotong atau menggabung perintah secara salah

- **Kategori / Prio / Effort**: BUG / P1 / M
- **Lokasi**:
  - `internal/driver/splitter.go:1132-1220` (`SplitHTTPOrSQLStatements`)
  - `frontend/src/components/editor/SqlWorksheet.tsx:409-411`, `:538-605` (`TOP_LEVEL_STMT_START_RE`, `findActiveSqlStatement`)
- **Masalah**:
  1. **Backend `SplitHTTPOrSQLStatements` (`splitter.go`, lihat `plan_shared.md`)**:
     - Tidak menangani komentar blok `/* ... */`: komentar `/* catatan */` setelah JSON body REST ikut ditempel ke body JSON sehingga Elasticsearch mengembalikan error parsing JSON, dan karakter `{` di dalam `/* ... */` membuat `braceDepth > 0` selamanya.
     - Saat `curIsREST == true` (`baris 1189`), karakter kutip tunggal `'` men-toggle `inSingle = !inSingle`. Padahal baik URL HTTP maupun body JSON hanya mengenal kutip ganda `"..."`. Satu karakter `'` di query string URL (mis. `GET /idx/_search?q=title:don't`) membuat `inSingle` tetap `true` hingga akhir baris dan menggabungkan semua perintah berikutnya menjadi satu!
  2. **Frontend `SqlWorksheet.tsx` (`Ctrl+Enter` / Run Current Statement)**:
     - `TOP_LEVEL_STMT_START_RE` (`baris 409-410`) tidak menyertakan `HEAD`, `FROM`, dan `ROW`. Akibatnya menekan `Ctrl+Enter` pada query ES|QL (`FROM logs | ...`) atau `HEAD /my_index` yang berada di bawah perintah lain justru mengeksekusi gabungan kedua perintah tersebut.
     - `findActiveSqlStatement` (`baris 548-565`) hanya memisahkan statement non-titik-koma pada baris kosong (`\n\n`). Di Kibana DevTools, user lazim menulis beberapa baris perintah satu baris tanpa baris kosong (`GET /idx1/_count\nGET /idx2/_count`); menekan `Ctrl+Enter` menjalankan semuanya sekaligus.
- **Dampak**: Eksekusi per-perintah (`Ctrl+Enter`) di worksheet Elasticsearch gagal pada ES|QL, `HEAD`, komentar `/* */`, dan URL yang mengandung apostrof.
- **Cara reproduksi**:
  1. Tulis di worksheet Elasticsearch:
     ```
     GET /_cat/indices?format=json

     FROM logs | LIMIT 5
     ```
  2. Letakkan kursor di baris `FROM logs | LIMIT 5`, tekan `Ctrl+Enter` → kedua baris digabung dan dikirim bersamaan.
- **Langkah perbaikan**:
  1. Di `splitter.go:1132-1220` (`SplitHTTPOrSQLStatements` — lihat `plan_shared.md`):
     - Tambahkan pelacakan `inBlockComment` untuk `/* ... */` (jangan masukkan komentar blok di luar kurung JSON ke body REST, dan abaikan `{ } [ ] " '` di dalam `/* ... */`).
     - Saat `curIsREST == true`, jangan men-toggle `inSingle` pada karakter `'` (JSON hanya memakai `"`).
  2. Di `SqlWorksheet.tsx`:
     - Tambahkan `HEAD`, `FROM`, dan `ROW` ke `TOP_LEVEL_STMT_START_RE` (`baris 410`).
     - Untuk koneksi `elasticsearch` / `qdrant`, di `findActiveSqlStatement` pisahkan juga saat baris baru pada kedalaman kurung `{}`/`[]` == 0 dimulai dengan method HTTP (`^(?:GET|POST|PUT|DELETE|PATCH|HEAD)\s+\/i`) walaupun tidak dipisahkan baris kosong.
- **Test yang harus ditambah**:
  - Go (`splitter_test.go`): `TestSplitHTTPOrSQLStatements_BlockCommentsAndUrlApostrophe` — uji `GET /idx/_search?q=don't\nGET /_cluster/health` dan `POST /idx/_search\n{"query":{"match_all":{}}}\n/* comment */\nFROM idx | LIMIT 5` → terpecah tepat menjadi 2 statement bersih.
  - Vitest (`SqlWorksheet.test.ts`): uji `findActiveSqlStatement` dengan kursor pada `FROM logs | LIMIT 5` dan pada baris kedua `GET /b` dari `GET /a\nGET /b`.
- **Kriteria selesai**:
  - [ ] `Ctrl+Enter` mengeksekusi tepat satu perintah aktif untuk REST, SQL, maupun ES|QL.
  - [ ] Komentar `/* ... */` dan tanda `'` di URL tidak merusak pemisahan perintah REST.

### ES-13 — Modal Create Index menghasilkan konfigurasi `knn_vector` OpenSearch yang gagal dibuat (tanpa `"index.knn": true`) dan membuka ID tab duplikat

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/components/modals/ElasticsearchCreateIndexModal.tsx:171-248`, `:330-339`, `:524-620`
  - `frontend/src/components/modals/ElasticsearchIndexModal.tsx:263-267`
- **Masalah**:
  1. Di OpenSearch, indeks yang memiliki field bertipe `knn_vector` **wajib** mengaktifkan `"knn": true` pada `settings` (`{"settings": {"index": {"knn": true}}` atau `"settings": {"knn": true}`). Saat ini `ElasticsearchCreateIndexModal.tsx:225-228` hanya membuat `{"type": "knn_vector", "dimension": 1536}` tanpa menyetel `settings.knn = true` dan tanpa opsi `method` (`name: "hnsw"`, `space_type: "l2" | "cosinesimil" | "innerproduct"`, `engine: "lucene" | "faiss"`, `parameters: {m, ef_construction}`). Akibatnya klik **Create Index** pada OpenSearch langsung ditolak server dengan HTTP 400!
  2. Setelah indeks berhasil dibuat (`baris 330-339`), tab tabel dibuka dengan `id: "table-" + connection.id + "-default-" + cleanName`, sedangkan `buildTableTabId` (`driverCapabilities.ts:365-378`) membentuk `"table-" + connection.id + "-default-default-" + cleanName` karena `schema === 'default'`. Ketika user mengeklik indeks yang sama di sidebar, terbuka tab kedua yang duplikat.
- **Dampak**: User OpenSearch tidak dapat membuat indeks vektor melalui UI, dan user Elasticsearch mengalami duplikasi tab setiap habis membuat indeks baru.
- **Cara reproduksi**: Hubungkan ke OpenSearch 2.x → klik **New Index...** → tambah field `embedding` bertipe `knn_vector` → klik **Create Index** → gagal HTTP 400 `Cannot create knn_vector field without setting index.knn to true`.
- **Langkah perbaikan**:
  1. Di `ElasticsearchCreateIndexModal.tsx`:
     - Jika `fields.some((f) => f.type === 'knn_vector' && f.name.trim() !== '')`, otomatis tambahkan `settings['index.knn'] = true` di `commandPreview` (`baris 171-193`).
     - Tampilkan panel pengaturan vektor untuk `f.type === 'knn_vector'` (pilihan `space_type`: `cosinesimil`, `l2`, `innerproduct`; engine: `lucene`, `faiss`; `m` & `ef_construction`) dan susun objek `method: { name: 'hnsw', space_type, engine, parameters: { ef_construction, m } }`.
     - Pada `baris 330-339`, gunakan `buildTableTabId(connection.id, 'default', 'default', cleanName, connection.driver)` untuk `id` tab.
  2. Di `ElasticsearchIndexModal.tsx:263-267`, tampilkan juga pilihan `space_type` saat menambahkan field `knn_vector` baru.
- **Test yang harus ditambah**:
  - Vitest: render / panggil fungsi pembuat payload `ElasticsearchCreateIndexModal` dengan 1 field `knn_vector` (`dims=768`, `space_type='cosinesimil'`) → pastikan JSON hasil mengandung `"index.knn": true` di `settings` dan `"method"` di properti `knn_vector`.
- **Kriteria selesai**:
  - [ ] Pembuatan indeks `knn_vector` di OpenSearch 2.x berhasil langsung dari modal UI.
  - [ ] Mengklik indeks yang baru dibuat di sidebar memfokuskan tab yang sudah terbuka, bukan membuka tab duplikat.

### ES-14 — Pencocokan kolom di `App.tsx` tidak case-sensitive, serta View JSON / Schema Diff kehilangan `settings` indeks dan subfield `.keyword`

- **Kategori / Prio / Effort**: BUG / P1 / S
- **Lokasi**:
  - `frontend/src/App.tsx:1698-1706` (`loadTableData`)
  - `internal/driver/elasticsearch/elasticsearch.go:498-544` (`GetTableStructure`)
  - `internal/services/schema_diff_service.go:188-190`, `:286-329`, `:1049-1105` (`buildElasticsearchIndexMigration`, `buildESFieldMappingFromDataType`)
  - `internal/services/schema_ddl_service.go:235-241`
- **Masalah**:
  1. Di `App.tsx:1699`: `structureColumns.find((sc) => sc.name.toLowerCase() === c.name.toLowerCase())` mencocokkan nama field secara case-insensitive. Pada Elasticsearch, field `_source` dan mapping bersifat **case-sensitive** (`Title` dan `title` dapat memiliki tipe berbeda, mis. `keyword` vs `text`), sehingga tipe/komentar kolom tertukar dan menggagalkan konversi tipe saat edit di `DataGrid`.
  2. `GetTableStructure` (`elasticsearch.go:499`) hanya memanggil `GET /<table>/_mapping` tanpa `GET /<table>/_settings`. Akibatnya `structure.DDL` tidak pernah berisi `settings` (padahal `buildElasticsearchIndexMigration` di `schema_diff_service.go:1058` mencoba membaca `idxObj["settings"]` yang selalu kosong!). Custom analyzer, `number_of_shards`, dan `index.knn` hilang saat menyalin skema atau menjalankan Schema Diff.
  3. Di `schema_diff_service.go:300` & `:1074`, `buildESFieldMappingFromDataType(sc.DataType)` memeriksa `strings.Contains(dt, "+keyword")`, padahal `GetTableStructure` (`elasticsearch.go:466`) menaruh informasi `.keyword` di `sc.Comment = "multi-field: .keyword"`, sementara `sc.DataType` hanya berisi `"text"`. Akibatnya field `text` hasil migrasi kehilangan subfield `.keyword`. Selain itu bila sumber Schema Diff adalah tabel SQL (`st.DDL` berisi `CREATE TABLE ...`), `buildElasticsearchIndexMigration` menghasilkan teks tidak valid `PUT /idx\nCREATE TABLE ...`.
- **Dampak**: Kolom beda kapitalisasi salah tipe di grid; ekspor definisi indeks dan Schema Diff menghasilkan mapping tidak lengkap atau perintah REST yang rusak.
- **Cara reproduksi**:
  1. Buat indeks dengan custom analyzer di `settings.analysis` dan field `title` (`text` + `.keyword`).
  2. Jalankan **Schema Diff** ke cluster Elasticsearch kosong → preview migrasi kehilangan `settings.analysis` dan subfield `title.keyword`.
- **Langkah perbaikan**:
  1. Di `App.tsx:1699`, gunakan pencocokan eksak `sc.name === c.name` ketika `effectiveDriver === 'elasticsearch' || effectiveDriver === 'es' || effectiveDriver === 'mongodb' || effectiveDriver === 'qdrant' || effectiveDriver === 'postgres'`.
  2. Di `GetTableStructure` (`elasticsearch.go:498-544`), ambil juga `GET /<escaped_table>/_settings` (best-effort; abaikan setting internal read-only buatan cluster seperti `uuid`, `creation_date`, `version`, `provided_name`) dan gabungkan `settings` + `mappings` ke dalam JSON `structure.DDL`.
  3. Di `schema_diff_service.go`:
     - Ubah `buildESFieldMappingFromColumn(sc driver.ColumnMeta)` agar memeriksa `strings.Contains(sc.Comment, ".keyword") || strings.Contains(sc.DataType, "+keyword")`, serta membangun objek bersarang (`setNestedESProperty`) untuk kolom bertitik seperti `user.name`.
     - Pada `missing_in_target` (`baris 188-190`), jika `srcDriverType` bukan Elasticsearch (`st.DDL` bukan JSON mapping ES), bangun body `PUT /<tblName>` dari daftar `st.Columns` menggunakan `buildESFieldMappingFromColumn`, jangan menyalin teks SQL `CREATE TABLE`!
     - Di `schema_ddl_service.go:235-241`, lewati atau tulis `POST /_aliases` untuk objek bertipe `"view"` (Alias) agar tidak diekspor sebagai `PUT /<alias>`.
- **Test yang harus ditambah**:
  - Go (`elasticsearch_test.go`): `TestGetTableStructure_IncludesCleanSettingsAndMappings` — pastikan `st.DDL` memuat `settings.number_of_shards` & `settings.analysis` tetapi membuang `uuid` dan `creation_date`.
  - Go (`schema_diff_service_test.go`): migrasi indeks dengan kolom `DataType: "text", Comment: "multi-field: .keyword"` menghasilkan `"fields": {"keyword": ...}`, dan migrasi dari sumber PostgreSQL ke target Elasticsearch menghasilkan JSON `PUT /tbl` yang valid.
- **Kriteria selesai**:
  - [ ] View Index JSON (`DDL`) memuat `settings` bersih dan `mappings`.
  - [ ] Schema Diff antar-Elasticsearch maupun SQL-ke-Elasticsearch menghasilkan perintah `PUT /<index>` yang valid dan dapat langsung dijalankan.

### ES-15 — Hasil `_msearch` belum dipecah menjadi multi-result tab dan input NDJSON multi-baris belum divalidasi sebelum dikirim

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `internal/driver/elasticsearch/elasticsearch.go:96-120` (`doRequest`), `:1808-1846` (`executeSingle`)
- **Masalah**:
  1. Saat menjalankan `POST /_msearch` atau `POST /<index>/_msearch`, Elasticsearch mengembalikan `{"took": 5, "responses": [ { "hits": ... }, { "hits": ... } ]}`. Karena `executeSingle` belum memiliki parser untuk `"responses"`, seluruh hasil ditampilkan sebagai 1 baris × 1 kolom string JSON mentah, padahal `driver.QueryResult` sudah memiliki `Results []driver.StatementResult` yang dirender UI sebagai tab hasil terpisah (`Result 1`, `Result 2`, dst.).
  2. Jika user menulis objek JSON yang di-indentasi ke beberapa baris di bawah `POST /_bulk` atau `POST /_msearch` lalu langsung menekan Run tanpa memformat terlebih dahulu, Elasticsearch menolak dengan `parse_exception` yang kurang jelas karena NDJSON mewajibkan 1 objek JSON kompak per baris.
- **Dampak**: Pengalaman penggunaan `_msearch` dan `_bulk` di worksheet kalah jauh dibandingkan Kibana Dev Tools.
- **Langkah perbaikan**:
  1. Di `doRequest` (`baris 96-120`), ketika `ndjson == true` dan body bertipe `string`/`[]byte`, tambahkan normalisasi ringan `compactNDJSONObjects(raw)`: scan urutan objek JSON `{...}` bertingkat penuh di luar string dan tulis masing-masing objek dalam satu baris kompak diakhiri `\n`. Dengan ini, baik NDJSON standar 1-baris maupun JSON yang tidak sengaja ter-pretty-print oleh user tetap valid!
  2. Di `executeSingle` (`baris 1814`), jika `strings.HasSuffix(strings.TrimRight(cleanPathLower, "/"), "/_msearch") || strings.TrimRight(cleanPathLower, "/") == "/_msearch"`, unmarshal `responses []json.RawMessage`: konversi tiap elemen memakai `hitsToQueryResult` / `parseESAggregationsToQueryResult` (atau catat `error` pada item yang gagal) ke dalam `QueryResult.Results`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestExecuteMSearch_ReturnsMultipleStatementResults`: `POST /articles/_msearch` dengan 2 sub-query mengembalikan `len(res.Results) == 2` masing-masing berupa tabel dokumen.
  - `TestCompactNDJSONObjects`: input `_bulk` dengan payload dokumen multi-baris dikompakkan menjadi baris NDJSON valid diakhiri `\n`.
- **Kriteria selesai**:
  - [ ] Hasil `_msearch` muncul sebagai multi-tab tabel di panel hasil worksheet.
  - [ ] Body `_bulk` dan `_msearch` selalu terkirim sebagai NDJSON 1-baris-per-objek yang valid.

### ES-16 — Manajemen Snapshot & Restore penuh (buat, daftar per repo, progres, restore, hapus) belum tersedia di `ElasticsearchInfoModal`

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/modals/ElasticsearchInfoModal.tsx:565-597`
  - `frontend/src/utils/driverCapabilities.ts:332`
- **Masalah**:
  `driverCapabilities.ts:332` memberi label backup Elasticsearch sebagai `'Snapshot'`, dan `schema_backup_service.go:468` mengarahkan user memakai Snapshot API (`/_snapshot`). Namun tab **Snapshots** di `ElasticsearchInfoModal` saat ini hanya menampilkan tabel statis berisi nama repository dan tipenya (`GET /_snapshot`), tanpa kemampuan melihat daftar snapshot di dalam repository, membuat snapshot baru, memantau status `IN_PROGRESS`/`SUCCESS`, menghapus snapshot lama, atau me-restore indeks tertentu.
- **Dampak**: User tetap harus menulis perintah REST manual yang panjang untuk melakukan backup dan restore snapshot cluster.
- **Langkah perbaikan**:
  1. Di tab `snapshots` pada `ElasticsearchInfoModal.tsx`:
     - Tambahkan pemilih repository aktif (memuat daftar snapshot via `GET /_snapshot/${encodeURIComponent(repo)}/_all`).
     - Tampilkan tabel snapshot: nama, state (`SUCCESS`, `IN_PROGRESS`, `PARTIAL`, `FAILED`), waktu mulai/durasi, versi, dan daftar `indices`.
     - Bila `!isReadOnly`, sediakan tombol **Create Snapshot** (`PUT /_snapshot/<repo>/<snap>?wait_for_completion=false` dengan opsi memilih semua indeks atau pola indeks tertentu), tombol **Restore** (`POST /_snapshot/<repo>/<snap>/_restore` dengan opsi `indices`, `rename_pattern`, `rename_replacement` agar bisa restore ke nama indeks baru tanpa menimpa produksi), serta tombol **Delete Snapshot** (`DELETE /_snapshot/<repo>/<snap>`).
- **Test yang harus ditambah**:
  - Vitest: uji fungsi pembangun perintah REST Create Snapshot & Restore Snapshot (termasuk `rename_pattern` / `rename_replacement` dan encoding nama repository/snapshot).
- **Kriteria selesai**:
  - [ ] User dapat melihat daftar snapshot per repository, memicu pembuatan snapshot baru, menghapus snapshot, dan me-restore indeks (dengan rename opsional) dari UI `ElasticsearchInfoModal`.

### ES-17 — `VectorSearchPanel` belum mendukung Hybrid RRF (`retriever` ES 8.8+), `sparse_vector`/`rank_features`, dan auto-deteksi kNN OpenSearch

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**: `frontend/src/components/grid/VectorSearchPanel.tsx:952-1108`, `:1667-1691`, `:1963-2002`
- **Masalah**:
  1. Mode `Hybrid (BM25 + kNN)` saat ini hanya memakai penggabungan skor linear (`query` + `knn` dengan `boost`). Di Elasticsearch 8.8+, praktik standar hybrid search adalah **Reciprocal Rank Fusion (RRF)** menggunakan klausa top-level `retriever: { rrf: { retrievers: [...], rank_window_size, rank_constant } }` karena skor BM25 (tak terbatas) dan skor cosine `[0..1]` berbeda skala.
  2. `ElasticsearchCreateIndexModal` mengizinkan pembuatan field `sparse_vector` dan `rank_features` (untuk model learned sparse seperti ELSER / SPLADE), namun `VectorSearchPanel` belum memiliki mode query `sparse_vector` / `rank_feature`.
  3. Checkbox `OpenSearch kNN` (`baris 1966`) masih harus dicentang manual oleh user; bila lupa dicentang pada koneksi OpenSearch, pencarian kNN gagal karena OpenSearch tidak menerima klausa top-level `"knn": {"field": ...}` ala Elasticsearch!
- **Dampak**: Pencarian kNN di OpenSearch gagal secara default sebelum checkbox ditemukan user, dan evaluasi hybrid RRF modern belum bisa dilakukan dari Search Studio.
- **Langkah perbaikan**:
  1. Deteksi otomatis distribusi OpenSearch: panggil `SchemaService.GetServerInfo(connectionId)` (lihat `ES-25`) atau periksa apakah `activeVectorCol` berasal dari mapping `knn_vector` / server info ber-flavor `opensearch`, lalu nyalakan `esOpenSearchKnn` secara otomatis sebagai default!
  2. Pada mode `Hybrid` di Elasticsearch, tambahkan pilihan metode fusi: `Linear Boost (query + knn)` vs `RRF Retriever (ES 8.8+)` dengan input `rank_window_size` (default `Math.max(k * 2, 50)`) dan `rank_constant` (default `60`).
  3. Tambahkan mode `Sparse / ELSER` bila indeks memiliki kolom bertipe `sparse_vector` atau `rank_features` (membangun query `sparse_vector: { field, query_vector: { token: weight } }`).
- **Test yang harus ditambah**:
  - Vitest: uji pembangkitan query JSON di `VectorSearchPanel` untuk mode `RRF Retriever`, `OpenSearch kNN`, dan `Sparse`.
- **Kriteria selesai**:
  - [ ] Koneksi OpenSearch otomatis memakai sintaks `query.knn.<field>` tanpa perlu mencentang manual.
  - [ ] Mode Hybrid RRF menghasilkan payload `retriever.rrf` yang valid.

### ES-18 — Penjelajah ILM / ISM Policy, Component Templates, dan aksi Rollover Data Stream belum ada

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/modals/ElasticsearchInfoModal.tsx:35`, `:507-563`
  - `frontend/src/components/modals/ElasticsearchIndexModal.tsx:405-433`, `:813-885`
- **Masalah**:
  Sebagian besar workload Elasticsearch/OpenSearch mengelola siklus hidup data time-series menggunakan **ILM** (`/_ilm/policy`, `GET /<index>/_ilm/explain`) atau OpenSearch **ISM** (`/_plugins/_ism/policies`, `GET /_plugins/_ism/explain/<index>`), **Component Templates** (`GET /_component_template`), serta operasi **Rollover** (`POST /<alias_or_datastream>/_rollover`). Saat ini `ElasticsearchInfoModal` hanya menampilkan `_index_template` dan `_ingest/pipeline`, sedangkan `ElasticsearchIndexModal` belum menampilkan fase ILM/ISM indeks saat ini (`hot`/`warm`/`cold`/`delete` atau pesan error ILM yang macet).
- **Dampak**: Sulit mendiagnosis mengapa indeks/data stream tidak melakukan rollover atau tertahan di fase ILM error.
- **Langkah perbaikan**:
  1. Di `ElasticsearchIndexModal.tsx` (tab `maintenance` atau `settings`): muat status ILM indeks via `GET /${esc}/_ilm/explain` (atau `GET /_plugins/_ism/explain/${esc}` pada OpenSearch) dan tampilkan badge policy, fase aktif (`phase`, `action`, `step`), serta pesan `step_info` bila ada error. Tambahkan tombol **Rollover** (`POST /${esc}/_rollover`) khusus ketika objek adalah Data Stream atau Alias dengan `is_write_index`.
  2. Di `ElasticsearchInfoModal.tsx`: tambahkan bagian **Component Templates** (`GET /_component_template`) di tab `Templates & Pipelines` serta tab/seksi **Lifecycle Policies (ILM / ISM)** (`GET /_ilm/policy` / `GET /_plugins/_ism/policies`) untuk melihat definisi JSON policy.
- **Test yang harus ditambah**:
  - Vitest: parsing respons `_ilm/explain` dan `_component_template` pada state kosong maupun berisi policy aktif.
- **Kriteria selesai**:
  - [ ] Fase dan policy ILM/ISM tampil di modal indeks dan daftar policy/component template tampil di modal info cluster.

### ES-19 — Fitur Batch Backfill Embeddings (`EmbeddingBackfillModal`) belum dibuka untuk indeks Elasticsearch

- **Kategori / Prio / Effort**: FITUR / P2 / M
- **Lokasi**:
  - `frontend/src/components/grid/VectorSearchPanel.tsx:2526-2537`
  - `frontend/src/components/modals/EmbeddingBackfillModal.tsx:120-263`
- **Masalah**:
  `VectorSearchPanel.tsx:2526` hanya merender tombol **Batch Backfill Null Embeddings...** bila `driver === 'postgres'`, dan `EmbeddingBackfillModal.tsx` menyusun SQL PostgreSQL hardcoded (`COALESCE(col::text, '')` dan `UPDATE ... SET vec = '...'::vector`). Padahal user Elasticsearch sangat membutuhkan pengisian vektor massal untuk dokumen lama yang belum memiliki field `dense_vector` / `knn_vector`.
- **Dampak**: User Elasticsearch hanya bisa meng-embed dokumen satu per satu lewat `ElasticsearchDocumentModal`.
- **Langkah perbaikan**:
  1. Di `VectorSearchPanel.tsx:2526`, izinkan tombol tampil ketika `(driver === 'postgres' || driver === 'elasticsearch') && vectorColumns.length > 0 && connectionId`.
  2. Di `EmbeddingBackfillModal.tsx`, tambahkan prop `driver?: string`:
     - Untuk `driver === 'elasticsearch'`: deteksi kolom vektor menggunakan `isVectorColumn(c.dataType, c.rawType)` (mencakup `dense_vector` dan `knn_vector`).
     - Ambil batch dokumen yang belum memiliki field target menggunakan `POST /${encodeURIComponent(tableName)}/_search` dengan `query: { bool: { must_not: [{ exists: { field: effectiveTarget } }] } }` (ditambah filter tambahan bila diisi user) dan `_source: selectedSourceCols`.
     - Hitung embedding per dokumen, lalu kirim update sekaligus dalam satu request NDJSON `POST /${encodeURIComponent(tableName)}/_bulk?refresh=true` menggunakan pasangan baris `{"update":{"_index": hitIndex, "_id": docId}}` dan `{"doc":{[effectiveTarget]: vec}}`.
- **Test yang harus ditambah**:
  - Vitest: uji pembentukan payload `_search` (`must_not exists`) dan payload `_bulk` update pada `EmbeddingBackfillModal` saat `driver === 'elasticsearch'`.
- **Kriteria selesai**:
  - [ ] Batch backfill embedding berjalan pada indeks Elasticsearch/OpenSearch menggunakan `_bulk` update tanpa menghapus field lain di `_source`.

### ES-20 — Ganti blokir keras `EXPLAIN` di `query_service.go` dengan translasi ke `/_sql/translate` (ES) dan `/_plugins/_sql/_explain` (OpenSearch) di dalam driver

- **Kategori / Prio / Effort**: FITUR / P2 / S
- **Lokasi**:
  - `internal/services/query_service.go:93-103` (`ExecuteQuery`)
  - `internal/driver/elasticsearch/elasticsearch.go:1550` (`executeSingle`)
- **Masalah**:
  `query_service.go:93-103` memiliki cabang khusus yang memblokir semua query berawalan `EXPLAIN` untuk Elasticsearch dengan error hardcoded. Selain mengotori layer service umum dengan aturan sintaks driver tertentu, blokir ini mencegah fitur berguna: Elasticsearch secara native menyediakan `POST /_sql/translate` untuk menerjemahkan query `SELECT ...` menjadi Query DSL JSON, dan OpenSearch menyediakan `POST /_plugins/_sql/_explain`! Bahkan `splitter.go:972, 974` sudah mengizinkan kedua endpoint tersebut di mode Read-Only.
- **Dampak**: User tidak dapat mengetik `EXPLAIN SELECT ...` untuk melihat hasil terjemahan Query DSL dari SQL mereka, dan logika dialek tercecer di `query_service.go`.
- **Langkah perbaikan**:
  1. Hapus cabang `drvLower == "elasticsearch" || drvLower == "es"` dari blokir `EXPLAIN` di `internal/services/query_service.go:93-103` (koordinasikan dengan `plan_shared.md`).
  2. Di `ElasticsearchDriver.executeSingle` (`elasticsearch.go`, sebelum cabang `SELECT`):
     - Deteksi `EXPLAIN SELECT ...` (case-insensitive): ekstrak bagian `SELECT ...` setelah kata `EXPLAIN`.
     - Bila `e.isOpenSearch()`, kirim `POST /_plugins/_sql/_explain` dengan `{"query": innerSQL}`; bila Elasticsearch, kirim `POST /_sql/translate` dengan `{"query": innerSQL}` (dengan fallback ke `/_plugins/_sql/_explain` bila 404/400).
     - Kembalikan JSON Query DSL yang terformat rapi sebagai `QueryResult` 1 kolom (`query_dsl`, `RawType: "json"`).
     - Bila user mengetik `EXPLAIN` diikuti non-`SELECT` yang tidak didukung, kembalikan pesan petunjuk `GET /<index>/_validate/query?explain=true` langsung dari dalam `executeSingle`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestExecute_ExplainSelectTranslatesToDSL`: `EXPLAIN SELECT status FROM logs WHERE views > 10` memanggil `POST /_sql/translate` pada ES dan `POST /_plugins/_sql/_explain` pada OpenSearch, lalu mengembalikan JSON DSL.
- **Kriteria selesai**:
  - [ ] `query_service.go` bersih dari pengecekan `EXPLAIN` khusus Elasticsearch.
  - [ ] `EXPLAIN SELECT ...` mengembalikan terjemahan Query DSL di worksheet.

### ES-21 — Format `PG COPY FROM STDIN` bocor ke menu Copy Elasticsearch dan `DataDiffService` membandingkan kolom semu `_score` tanpa urutan deterministik

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**:
  - `frontend/src/components/grid/CopyFormatSelector.tsx:131-139`
  - `frontend/src/components/modals/CopyAsModal.tsx:29-37`
  - `internal/services/data_diff_service.go:175-185`, `:269-281`
- **Masalah**:
  1. **Opsi PostgreSQL `PG COPY FROM STDIN` tampil pada Elasticsearch**: Di `CopyFormatSelector.tsx:135` dan `CopyAsModal.tsx:33`:
     ```ts
     : isElasticsearch
     ? !opt.id.startsWith('sql_') && opt.id !== 'qdrant_upsert' && !opt.id.startsWith('mongo_')
     ```
     Karena `id` untuk PG COPY adalah `'pg_copy'` (bukan `'sql_...'`), format `PG COPY FROM STDIN` tetap muncul di dropdown toolbar maupun modal **Copy As** pada koneksi Elasticsearch (serta Qdrant dan MongoDB — lihat `plan_shared.md`).
  2. **Kolom semu `_score` & sampling acak di `DataDiffService`**:
     - `data_diff_service.go:177-179` membangun `SELECT * FROM <idx>` tanpa urutan deterministik. Pada indeks multi-shard yang melebihi `limit`, `DataDiffService` mengambil subset dokumen yang tidak sejajar antara indeks sumber dan target.
     - Hasil `SELECT * FROM <idx>` menyertakan kolom metadata `_score` (`1.0`). Saat membandingkan tabel relasional/MongoDB dengan indeks Elasticsearch, `_score` masuk ke `commonCols` (`baris 269-281`) sehingga **setiap** dokumen yang identik dilaporkan `"modified"` pada kolom `_score`!
- **Dampak**: Menu salin menampilkan format internal PostgreSQL yang tidak relevan bagi pengguna Elasticsearch, dan hasil fitur Data Diff penuh dengan perbedaan palsu pada `_score`.
- **Langkah perbaikan**:
  1. Di `CopyFormatSelector.tsx:131-139` dan `CopyAsModal.tsx:29-37` (lihat `plan_shared.md`), tambahkan `&& opt.id !== 'pg_copy'` pada cabang `isQdrant`, `isElasticsearch`, dan `isMongo` (dan sebaiknya pada driver non-PostgreSQL).
  2. Di `data_diff_service.go` (lihat `plan_shared.md`):
     - Kecualikan kolom metadata pencarian `_score` (ketika `srcDriverType` atau `dstDriverType` adalah `elasticsearch`/`es`) saat membentuk `srcCols` dan `dstCols`.
     - Untuk `elasticsearch`/`es` pada `buildSelectSQL`, tambahkan `ORDER BY _doc ASC` (dan dukung `_doc` di `executeSingle` cabang `SELECT` `ORDER BY`, karena `resolveSortField` di `elasticsearch.go:547` sudah mengenali `_doc`!).
- **Test yang harus ditambah**:
  - Go (`data_diff_service_test.go`): bandingkan baris sumber `{_id: "1", title: "A"}` dengan baris target ES `{_id: "1", _score: 1.0, title: "A"}` → status `Identical == 1, Modified == 0`.
- **Kriteria selesai**:
  - [ ] `PG COPY FROM STDIN` tidak muncul lagi di dropdown Copy Format dan Copy As Modal saat membuka indeks Elasticsearch.
  - [ ] Data Diff tidak pernah menandai `_score` sebagai perbedaan data.

### ES-22 — `ElasticsearchIndexModal` mengizinkan aksi destruktif langsung pada nama Alias/Data Stream dan belum menyertakan similarity `max_inner_product`

- **Kategori / Prio / Effort**: HAPUS / P2 / S
- **Lokasi**:
  - `frontend/src/components/modals/ElasticsearchIndexModal.tsx:166-228`, `:499-510`, `:813-885`
- **Masalah**:
  1. Ketika user membuka **Manage Index** (`ElasticsearchIndexModal`) dari sebuah objek Alias (yang mungkin menunjuk ke 5 indeks produksi sekaligus) atau Data Stream:
     - Baris `180` & `185` mengambil `Object.values(mapRes)[0]` secara diam-diam (hanya menampilkan mapping/setting indeks pertama, seolah-olah alias adalah indeks tunggal).
     - Tombol **Close Index (`_close`)**, **Force Merge**, dan **Save Dynamic Settings** menembak langsung `POST /<alias>/_close` atau `PUT /<alias>/_settings` yang akan menutup atau mengubah **seluruh** indeks di balik alias secara serentak!
  2. Dropdown similarity saat menambah field `dense_vector` di `ElasticsearchIndexModal.tsx:504-508` hanya memuat `cosine`, `dot_product`, dan `l2_norm` — belum menyertakan `<option value="max_inner_product">max_inner_product</option>` yang sudah ada di `ElasticsearchCreateIndexModal.tsx:579`.
- **Dampak**: User dapat tidak sengaja menutup (`_close`) banyak indeks produksi sekaligus saat mengira sedang mengelola satu objek, dan tidak bisa menambahkan field `dense_vector` ber-similarity `max_inner_product` pada indeks yang sudah ada.
- **Langkah perbaikan**:
  1. Di `loadAll` pada `ElasticsearchIndexModal.tsx`: periksa jumlah key konkret pada `mapRes` (`const concreteIndices = mapRes ? Object.keys(mapRes) : []`). Jika `concreteIndices.length > 1` atau `concreteIndices[0] !== indexName`:
     - Tampilkan banner informasi di bagian atas modal: `"Viewing alias / data stream \"${indexName}\" backed by ${concreteIndices.length} concrete index(es): ${concreteIndices.join(', ')}"`.
     - Sembunyikan/nonaktifkan tombol berbahaya `_close` dan `_open` pada multi-index alias / data stream (atau wajibkan memilih concrete index target terlebih dahulu).
  2. Tambahkan `<option value="max_inner_product">max_inner_product</option>` pada dropdown similarity di `ElasticsearchIndexModal.tsx:504-508`.
- **Test yang harus ditambah**:
  - Vitest: uji deteksi `concreteIndices` di `ElasticsearchIndexModal` saat nama objek berbeda dari key respons `_mapping`.
- **Kriteria selesai**:
  - [ ] Membuka `ElasticsearchIndexModal` pada alias multi-indeks / data stream menampilkan daftar concrete indices secara transparan dan mencegah `_close` massal tanpa sengaja.
  - [ ] Opsi `max_inner_product` tersedia di kedua modal pembuatan dan penyuntingan indeks.

### ES-23 — Cache `keywordSubfieldMap` tidak pernah di-invalidasi setelah perubahan mapping dan `SetHostHeader` diakses tanpa mutex

- **Kategori / Prio / Effort**: BUG / P2 / S
- **Lokasi**: `internal/driver/elasticsearch/elasticsearch.go:29`, `:35`, `:39-41`, `:127-129`, `:532-534`, `:546-563`
- **Masalah**:
  1. `e.keywordSubfieldMap[indexName]` diisi saat `GetTableStructure` dipanggil (`baris 532-534`), tetapi di `resolveSortField` (`baris 550-558`) map tersebut hanya dimuat ulang bila key `indexName` belum pernah ada (`!ok`). Jika user menambahkan field `text` + `.keyword` baru melalui `PUT /<index>/_mapping` (mis. lewat `ElasticsearchIndexModal`) atau menghapus lalu membuat ulang indeks dengan nama sama, `resolveSortField` tetap memakai cache lama sehingga `ORDER BY field_baru` tidak memakai `.keyword` dan gagal dengan HTTP 400 `Text fields are not optimised for operations...`.
  2. `SetHostHeader` (`baris 39-41`) menulis `e.hostHeader` dan `doRequest` (`baris 127-129`) membacanya tanpa mengunci `e.mu`.
- **Dampak**: Pengurutan kolom baru gagal sampai user memutus dan menyambung ulang koneksi; potensi kondisi race pada `go test -race`.
- **Langkah perbaikan**:
  1. Lindungi penulisan dan pembacaan `e.hostHeader` menggunakan `e.mu.Lock()` / `e.mu.Unlock()`.
  2. Di akhir `doRequest` (setelah status `< 400`), jika `method == http.MethodPut || method == http.MethodPost || method == http.MethodDelete` dan path bukan operasi baca (`!isNDJSONPath` atau mutasi mapping/indeks seperti `_mapping`, `DELETE /<idx>`, `PUT /<idx>`), bersihkan cache `e.keywordSubfieldMap` (`clear(e.keywordSubfieldMap)` di bawah `e.mu.Lock()`).
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - `TestKeywordSubfieldCacheInvalidatedOnPutMapping`: panggil `SELECT * FROM idx ORDER BY new_col` sebelum dan sesudah `PUT /idx/_mapping` yang menambahkan `new_col.keyword` → query kedua otomatis mengurutkan `new_col.keyword`, dan `go test -race ./internal/driver/elasticsearch/...` bersih.
- **Kriteria selesai**:
  - [ ] Perubahan mapping langsung tercermin pada resolusi `.keyword` untuk `ORDER BY` dan `WHERE` (`ES-11`) tanpa reconnect.
  - [ ] `go test -race ./internal/driver/elasticsearch/...` lulus bersih.

### ES-24 — Pembacaan body HTTP tanpa batas (`io.ReadAll`) di `doRequest` berisiko memicu OOM pada query dokumen ber-vektor besar

- **Kategori / Prio / Effort**: TEKNIS / P3 / S
- **Lokasi**: `internal/driver/elasticsearch/elasticsearch.go:176` (`doRequest`)
- **Masalah**:
  `respBytes, err := io.ReadAll(resp.Body)` membaca seluruh respons tanpa batas ukuran. Jika user menjalankan `POST /embeddings/_search\n{"size": 10000}` pada indeks dengan vektor 3072 dimensi (`float64` teks JSON ~40 KB per dokumen → ~400 MB per respons), alokasi berlipat pada `respBytes` + `decodeJSONUseNumber` + `json.MarshalIndent` dapat menghabiskan beberapa GB RAM dan mematikan aplikasi desktop.
- **Dampak**: Aplikasi membeku atau crash OOM saat menjalankan query dengan payload sangat besar.
- **Langkah perbaikan**:
  1. Definisikan konstanta `const maxESResponseBytes = 64 << 20` (64 MiB).
  2. Di `doRequest`, baca menggunakan `io.ReadAll(io.LimitReader(resp.Body, maxESResponseBytes+1))`. Bila `len(respBytes) > maxESResponseBytes`, kembalikan error yang jelas: `fmt.Errorf("elasticsearch response exceeded %d MiB safety limit; reduce 'size', exclude vector fields via _source, or use Export to stream results", maxESResponseBytes>>20)`.
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - Uji unit dengan konstanta batas yang dapat dikonfigurasi pada struct (`maxRespBytes int64`, default 64 MiB): server tiruan mengirim 2 MiB saat `drv.maxRespBytes = 1 << 20` → mengembalikan error batas memori dengan bersih tanpa mengalokasikan seluruh stream.
- **Kriteria selesai**:
  - [ ] Respons raksasa dihentikan tepat pada batas memori dengan pesan panduan yang jelas.

### ES-25 — `ElasticsearchDriver` belum mengimplementasikan `ServerInfoProvider` untuk adaptasi kapabilitas otomatis ES 7 / ES 8 / OpenSearch di UI

- **Kategori / Prio / Effort**: FITUR / P3 / M
- **Lokasi**:
  - `internal/driver/elasticsearch/elasticsearch.go:233-266` (`ServerVersion`)
  - `internal/services/schema_service.go:95-104` (`GetServerInfo`)
- **Masalah**:
  `SchemaService.GetServerInfo` memeriksa interface `driver.ServerInfoProvider` (`ServerInfo(ctx) (*driver.ServerInfo, error)`), namun `ElasticsearchDriver` baru mengimplementasikan `ServerVersion(ctx) (string, error)` yang hanya dipakai saat `TestConnectionInfo`. Akibatnya frontend tidak memperoleh metadata `Flavor` (`"elasticsearch"` vs `"opensearch"`) dan nomor versi mayor/minor saat sesi aktif dibuka.
- **Dampak**: UI belum bisa menyembunyikan snippet ES|QL otomatis pada OpenSearch / ES < 8.11, belum memilih tipe default `knn_vector` pada `ElasticsearchCreateIndexModal` untuk OpenSearch, dan mengharuskan toggle manual di `VectorSearchPanel` (`ES-17`).
- **Langkah perbaikan**:
  1. Implementasikan `func (e *ElasticsearchDriver) ServerInfo(ctx context.Context) (*driver.ServerInfo, error)` pada `ElasticsearchDriver` (gunakan cache `e.distro` dan `e.version` bila sudah terisi, atau panggil `e.ServerVersion(ctx)`). Isi `Flavor: "OpenSearch"` bila `e.distro == "opensearch"`, selain itu `"Elasticsearch"`, beserta `Version: ver`.
  2. Manfaatkan hasil `SchemaService.GetServerInfo` di `VectorSearchPanel.tsx` (`ES-17`) dan `ElasticsearchCreateIndexModal.tsx` (`ES-13` — pilih default `knn_vector` bila flavor `OpenSearch`).
- **Test yang harus ditambah** (`elasticsearch_test.go`):
  - Pastikan `var _ driver.ServerInfoProvider = (*ElasticsearchDriver)(nil)` terkompilasi dan `ServerInfo` mengembalikan `Flavor: "OpenSearch", Version: "2.11.0"` pada mock OpenSearch serta `Flavor: "Elasticsearch", Version: "8.15.0"` pada mock ES.
- **Kriteria selesai**:
  - [ ] `SchemaService.GetServerInfo` mengembalikan flavor dan versi akurat untuk Elasticsearch maupun OpenSearch.

### ES-26 — Belum ada integration test terhadap container Elasticsearch 8 & OpenSearch 2 live serta unit test regresi kasus korupsi data

- **Kategori / Prio / Effort**: TEKNIS / P3 / M
- **Lokasi**: `internal/driver/elasticsearch/elasticsearch_test.go` (351 baris)
- **Masalah**:
  Seluruh pengujian yang ada saat ini hanya memakai `httptest.NewServer` statis. Perilaku spesifik engine sesungguhnya — seperti penolakan `DELETE` terhadap alias/data stream, kewajiban concrete `_index` saat `_update` pada data stream, perilaku merge nested object di `_update`, error parsial `_bulk`, kNN vector + RRF, serta perbedaan endpoint PIT dan SQL antara Elasticsearch 8 dan OpenSearch 2 — belum terverifikasi otomatis terhadap server asli.
- **Langkah perbaikan**:
  1. Buat `internal/driver/elasticsearch/integration_test.go` dengan build tag `//go:build integration` yang melakukan `t.Skip` bila variabel lingkungan `DHUB_ES_URL` (dan opsional `DHUB_OPENSEARCH_URL`) kosong.
  2. Buat indeks acak `dhub_test_<timestamp>` dan hapus di `t.Cleanup`.
  3. Uji skenario end-to-end:
     - Pembuatan indeks dengan `text`+`.keyword`, `long`, nested `user.name`, dan `dense_vector(3)`.
     - Round-trip `ApplyChanges` (`insert` dengan `_create` + deteksi konflik `409`, partial `update` pada `user.name` tanpa merusak `user.role`, nilai `long` `9007199254740993`, dan `delete`).
     - Data stream round-trip (`_data_stream` → search → `ApplyChanges` update/delete memakai backing `_index`).
     - `StreamQuery` pada 12.000 dokumen melewati batas `max_result_window` (10.000) dengan jumlah dokumen unik tepat 12.000.
     - Bila `DHUB_OPENSEARCH_URL` disetel: verifikasi `ServerInfo` mendeteksi `OpenSearch`, `/_plugins/_sql`, dan PIT `/_search/point_in_time`.
- **Test yang harus ditambah**: file `internal/driver/elasticsearch/integration_test.go` di atas.
- **Kriteria selesai**:
  - [ ] `DHUB_ES_URL=http://127.0.0.1:9200 go test -tags integration -race ./internal/driver/elasticsearch/...` lulus terhadap Elasticsearch 8.x.
  - [ ] `DHUB_OPENSEARCH_URL=http://127.0.0.1:9201 go test -tags integration -race ./internal/driver/elasticsearch/...` lulus terhadap OpenSearch 2.x.

---

## 3. Fitur yang belum ada

| ID | Fitur | Alasan |
| :--- | :--- | :--- |
| ES-15 | Hasil multi-tab untuk `_msearch` & normalisasi otomatis NDJSON | Fitur inti Kibana Dev Tools untuk membandingkan beberapa query sekaligus dan menjalankan `_bulk` tanpa pusing format baris |
| ES-16 | UI Snapshot & Restore lengkap (daftar per repo, buat, hapus, restore + rename) | `driverCapabilities.ts` sudah melabeli backup sebagai `Snapshot`, tetapi saat ini UI hanya menampilkan daftar nama repo tanpa aksi |
| ES-17 | Hybrid RRF (`retriever` ES 8.8+), `sparse_vector`, dan auto-deteksi kNN OpenSearch | Standar pencarian hybrid modern di Elasticsearch 8 dan mencegah error default kNN pada OpenSearch |
| ES-18 | Viewer ILM / ISM Policy, Component Templates, dan tombol Rollover | Esensial untuk mengoperasikan indeks log/metrik time-series dan data stream |
| ES-19 | Batch Embedding Backfill (`EmbeddingBackfillModal`) untuk Elasticsearch | Mengisi embedding ribuan dokumen lama via `_bulk` tanpa skrip eksternal (saat ini baru tersedia untuk PostgreSQL) |
| ES-20 | Translasi `EXPLAIN SELECT ...` ke `/_sql/translate` & `/_plugins/_sql/_explain` | Membantu pengguna memahami Query DSL hasil terjemahan SQL di Elasticsearch/OpenSearch |
| ES-25 | Implementasi `ServerInfoProvider` (versi & flavor Elasticsearch vs OpenSearch) | Fondasi agar seluruh komponen UI menyesuaikan sintaks otomatis sesuai engine |

Fitur tambahan opsional (belum diberi ID karena membutuhkan keputusan desain UI lebih lanjut):
- Manajemen pengguna & role native Elasticsearch Security (`GET/PUT /_security/user`, `/_security/role`, `/_security/api_key`) di dalam `UserManager.tsx` (saat ini disembunyikan untuk Elasticsearch di `DatabaseExplorer.tsx:5950`).
- Simulasi Ingest Pipeline (`POST /_ingest/pipeline/<id>/_simulate` dengan dokumen contoh) di tab `Templates & Pipelines` pada `ElasticsearchInfoModal`.

---

## 4. Fitur yang sebaiknya tidak ada (HAPUS)

| ID | Apa | Alasan dan risiko | Cara aman |
| :--- | :--- | :--- | :--- |
| ES-03 | Aksi "Delete Index" (`DELETE /<nama>`) pada objek Alias & Data Stream | Pada OpenSearch/ES 7 menghapus seluruh concrete indices asli beserta datanya; pada ES 8 gagal HTTP 400 | Ganti menjadi **Remove Alias** (`DELETE /_all/_alias/<nama>`) untuk alias dan **Delete Data Stream** (`DELETE /_data_stream/<nama>`) untuk data stream |
| ES-20 | Blokir keras `EXPLAIN` khusus Elasticsearch di `query_service.go:93-103` | Mencampur aturan sintaks driver ke dalam service umum dan memblokir fitur translasi SQL-ke-DSL yang didukung server | Hapus cabang Elasticsearch di `query_service.go`, tangani `EXPLAIN SELECT` di dalam `ElasticsearchDriver.executeSingle` |
| ES-21 | Opsi `PG COPY FROM STDIN` (`pg_copy`) di Copy Format & Copy As Modal pada Elasticsearch | Sintaks internal PostgreSQL yang sama sekali tidak bisa dipakai di Elasticsearch | Tambahkan filter `opt.id !== 'pg_copy'` pada `CopyFormatSelector.tsx` dan `CopyAsModal.tsx` |
| ES-21 | Penyertaan kolom semu `_score` dalam perbandingan `DataDiffService` | `_score` adalah skor relevansi pencarian, bukan field dokumen; membuat semua baris tampak berbeda | Kecualikan `_score` dari kolom diff untuk koneksi Elasticsearch |
| ES-22 | Tombol `_close` / `_open` langsung pada nama multi-index Alias atau Data Stream di `ElasticsearchIndexModal` | Menutup seluruh indeks produksi di balik alias dalam satu klik tanpa disadari user | Tampilkan daftar concrete indices dan nonaktifkan `_close`/`_open` langsung pada multi-index alias / data stream |
| ES-11 | Pengabaian diam-diam `ORDER BY _id` (`continue`) di `executeSingle` | Menipu user: panah sort kolom `_id` di UI aktif padahal hasil sama sekali tidak diurutkan | Kembalikan pesan error eksplisit atau dukung pengurutan `_doc` yang transparan |

---

## 5. Urutan pengerjaan

**Fase 1 — P0 Keamanan & Pencegahan Kehilangan/Korupsi Data**
- **ES-04** (validasi path `doRequest` di `elasticsearch.go` + pengerasan `isReadOnlyHTTPCommand` & pemisahan validator ES|QL di `splitter.go`; koordinasikan dengan `plan_shared.md`).
- **ES-06** (redaksi secret JSON Elasticsearch di `internal/store/redact.go`; koordinasikan dengan `plan_shared.md`).
- **ES-03** (perbaikan perintah hapus Alias vs Data Stream vs Index di `DatabaseExplorer.tsx` dan `App.tsx` — cepat, S, mencegah hapus indeks tak sengaja).
- **ES-05** (penanganan error per-item `_bulk` dan pelestarian `firstErr` multi-statement di `elasticsearch.go` + `export_service.go`).
- **ES-01** dan **ES-02** (kerjakan berurutan oleh satu pelaksana karena keduanya menyentuh `ApplyChanges`/`parseESFieldValue` di `elasticsearch.go`, `DataGrid.tsx`, dan `ElasticsearchDocumentModal.tsx`).

**Fase 2 — P1 Keandalan Koneksi, Paginasi/Ekspor, Data Stream, & Query**
- **ES-08** → **ES-09** (validasi `Ping`/`ServerVersion`, redirect 3xx, port 80/443 di `resolveHTTPBaseURL`, dan Cloud ID di `resolveSSHRemoteTarget`).
- **ES-23** (invalidasi cache `keywordSubfieldMap` & mutex `hostHeader`) **sebelum** **ES-11** (karena `ES-11` memakai `keywordSubfieldMap` yang akurat untuk translasi `WHERE` `=`/`!=`/`IN`).
- **ES-10** (dukungan `_index` konkret pada `hitsToQueryResult` dan `ApplyChanges` untuk Data Stream & Multi-Index Alias; kerjakan setelah `ES-01`).
- **ES-07** (implementasi `StreamQuery` berbasis PIT/`search_after` dan perbaikan `Load More` pada REST `_search`; kerjakan setelah `ES-10` karena keduanya memodifikasi alur pencarian di `elasticsearch.go`).
- **ES-12** (perbaikan `SplitHTTPOrSQLStatements` di `splitter.go` dan `findActiveSqlStatement` di `SqlWorksheet.tsx`).
- **ES-13** dan **ES-14** (perbaikan `knn_vector` OpenSearch di `ElasticsearchCreateIndexModal.tsx`, pencocokan kolom case-sensitive di `App.tsx`, serta penyertaan `_settings` & `.keyword` di `GetTableStructure` / `schema_diff_service.go`).

**Fase 3 — P2 Pembersihan (`HAPUS`) & Kelengkapan Fitur Klien Elasticsearch**
- **ES-20**, **ES-21**, **ES-22** (pembersihan `EXPLAIN` di `query_service.go`, penghapusan `pg_copy` dari menu salin, perbaikan `_score` di `DataDiffService`, dan pengamanan alias di `ElasticsearchIndexModal`).
- **ES-25** (`ServerInfoProvider` — majukan sebelum `ES-17` karena dibutuhkan untuk auto-deteksi OpenSearch di UI).
- **ES-15** (`_msearch` multi-result & kompaksi NDJSON), **ES-16** (Snapshot & Restore UI di `ElasticsearchInfoModal`), **ES-17** (Hybrid RRF + Sparse + auto OpenSearch kNN di `VectorSearchPanel`), **ES-18** (ILM/ISM & Rollover), **ES-19** (Batch Backfill Embeddings untuk Elasticsearch).

**Fase 4 — P3 Ketahanan Memori & Pengujian Integrasi**
- **ES-24** (`io.LimitReader` di `doRequest`).
- **ES-26** (integration test terhadap container Elasticsearch 8 & OpenSearch 2; dapat dimulai lebih awal di Fase 1/2 sebagai jaring pengaman regresi).

**File rawan konflik bila dikerjakan paralel**:
- `internal/driver/elasticsearch/elasticsearch.go`: disentuh oleh `ES-01`, `ES-02`, `ES-04`, `ES-05`, `ES-07`, `ES-08`, `ES-09`, `ES-10`, `ES-11`, `ES-14`, `ES-15`, `ES-20`, `ES-23`, `ES-24`, `ES-25` → sangat disarankan dikerjakan berurutan per fase atau dipisah ke file internal paket `elasticsearch` (mis. `bulk.go`, `stream.go`, `where.go`).
- `internal/driver/splitter.go` & `internal/manager/session_manager.go` & `internal/services/export_service.go`: koordinasikan erat dengan pelaksana `plan_shared.md`.
- `frontend/src/components/grid/VectorSearchPanel.tsx`: disentuh oleh `ES-17` dan `ES-19` (juga rencana `postgres` dan `qdrant`).

---

## 6. Catatan untuk pelaksana

**Menjalankan test**
- Unit test driver & splitter:
  ```bash
  /home/tss/sdk/go1.25.0/bin/go test -v -race ./internal/driver/elasticsearch/... ./internal/driver/... ./internal/manager/...
  /home/tss/sdk/go1.25.0/bin/go vet ./internal/driver/elasticsearch/... ./internal/driver/... ./internal/manager/...
  ```
- Integration test (setelah `ES-26` ditambahkan):
  ```bash
  DHUB_ES_URL='http://127.0.0.1:9200' \
  DHUB_OPENSEARCH_URL='http://127.0.0.1:9201' \
  /home/tss/sdk/go1.25.0/bin/go test -tags integration -v -race ./internal/driver/elasticsearch/...
  ```
- Frontend typecheck & test:
  ```bash
  cd frontend && npx tsc --noEmit && npx vitest run
  ```

**Menyiapkan database lokal (Docker)**
- **Elasticsearch 8.15 (single-node tanpa TLS untuk test cepat HTTP)**:
  ```bash
  docker run -d --name dhub-es8 \
    -p 9200:9200 \
    -e "discovery.type=single-node" \
    -e "xpack.security.enabled=false" \
    -e "ES_JAVA_OPTS=-Xms512m -Xmx512m" \
    docker.elastic.co/elasticsearch/elasticsearch:8.15.0
  ```
- **Elasticsearch 8.15 dengan Security + HTTPS Self-Signed CA (untuk menguji Basic Auth, ApiKey, dan SHA-256 CA Fingerprint pada `ES-08`/`ES-09`)**:
  ```bash
  docker run -d --name dhub-es8-tls \
    -p 9202:9200 \
    -e "discovery.type=single-node" \
    -e "ELASTIC_PASSWORD=changeme" \
    -e "ES_JAVA_OPTS=-Xms512m -Xmx512m" \
    docker.elastic.co/elasticsearch/elasticsearch:8.15.0
  # Ambil SHA-256 fingerprint CA untuk diuji di kolom SSL CA Fingerprint:
  docker exec dhub-es8-tls openssl x509 -fingerprint -sha256 -noout -in config/certs/http_ca.crt
  ```
- **OpenSearch 2.17 (untuk menguji kompatibilitas `/_plugins/_sql`, `knn_vector`, dan PIT `/_search/point_in_time`)**:
  ```bash
  docker run -d --name dhub-os2 \
    -p 9201:9200 \
    -e "discovery.type=single-node" \
    -e "DISABLE_SECURITY_PLUGIN=true" \
    -e "OPENSEARCH_JAVA_OPTS=-Xms512m -Xmx512m" \
    opensearchproject/opensearch:2.17.1
  ```

**Jebakan umum**
- **NDJSON wajib diakhiri newline (`\n`) dan tanpa baris kosong**: Endpoint `/_bulk` dan `/_msearch` akan menolak request bila karakter terakhir bukan `\n` atau bila ada baris kosong di tengah payload, serta wajib menggunakan header `Content-Type: application/x-ndjson`.
- **HTTP 200 tidak berarti `_bulk` sukses**: Selalu periksa `"errors": true` di tingkat atas JSON respons `_bulk` dan iterasi `items[*].<action>.error` / `status >= 400`.
- **`url.PathEscape` vs ekspresi Date Math**: `url.PathEscape("<logs-{now/d}>")` bekerja benar untuk satu segmen target indeks, tetapi jangan pernah melakukan `url.PathEscape` pada keseluruhan path REST mentah dari worksheet (karena akan mengubah `/` pemisah endpoint menjadi `%2F`). Sebaliknya, selalu gunakan `url.PathEscape` untuk parameter `table`/`index` dan `docID` yang disusun secara programatik, serta tolak `.` / `..` dengan `validateESPathSegment`.
- **Perbedaan Elasticsearch 8 vs OpenSearch 2**:
  - Tipe vektor: Elasticsearch memakai `dense_vector` (`dims`, `similarity`), sedangkan OpenSearch memakai `knn_vector` (`dimension`, `method.space_type`) dan mewajibkan `"index.knn": true` di `settings`.
  - Endpoint SQL: Elasticsearch memakai `POST /_sql` & `POST /_sql/translate`; OpenSearch memakai `POST /_plugins/_sql` & `POST /_plugins/_sql/_explain` (serta mengizinkan `DELETE FROM` di `/_plugins/_sql`!).
  - Endpoint PIT: Elasticsearch memakai `POST /<index>/_pit` (`{"id": "..."}`) + sort `_shard_doc`; OpenSearch memakai `POST /<index>/_search/point_in_time` (`{"pit_id": "..."}`) + sort `_doc`.
  - ES|QL (`POST /_query`): hanya tersedia di Elasticsearch 8.11+, tidak tersedia di OpenSearch.
- **Hal yang sudah benar dan jangan dirusak**:
  - `CheckRedirect` yang mengembalikan `http.ErrUseLastResponse` (`elasticsearch.go:68-71`) mencegah kebocoran header `Authorization` / `ApiKey` lintas origin atau downgrade HTTPS → HTTP.
  - Verifikasi rantai sertifikat penuh terhadap SHA-256 CA fingerprint di `buildHTTPDriverTLSConfig` (`session_manager.go:1001-1033`) sudah memvalidasi leaf terhadap CA yang di-pin, bukan sekadar mencocokkan hash mentah tanpa verifikasi tanda tangan.
  - Penggunaan `decodeJSONUseNumber` + konversi angka di luar `±9007199254740991` menjadi string pada `formatESCellValue` (`elasticsearch.go:648-660`) menjaga presisi integer 64-bit saat pembacaan hasil query ke frontend.
  - Dukungan mode autentikasi `__apikey__` (otomatis meng-encode `id:api_key` ke Base64 bila mengandung `:`), `__bearer__`, dan Basic Auth di `doRequest` (`elasticsearch.go:137-168`), serta override `req.Host` saat melewati SSH local port forward (`SetHostHeader`).
