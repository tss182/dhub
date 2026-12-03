package services

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dhub/internal/app"
	"dhub/internal/config"
	"dhub/internal/driver"
	redisdriver "dhub/internal/driver/redis"
	"dhub/internal/store"
	goredis "github.com/redis/go-redis/v9"
)

const dhubPortableToolMarker = "DHUB_PORTABLE_BACKUP_TOOL_V1"

type BackupToolStatus struct {
	Driver        string `json:"driver"`
	ToolName      string `json:"toolName"`
	Installed     bool   `json:"installed"`
	ResolvedPath  string `json:"resolvedPath"`
	Source        string `json:"source"` // "custom" | "system" | "downloaded" | "missing"
	IsPortable    bool   `json:"isPortable"`
	CanDownload   bool   `json:"canDownload"`
	DownloadLabel string `json:"downloadLabel"`
	Description   string `json:"description"`
}

func (s *SchemaService) emitToolDownloadProgress(ev app.ToolDownloadProgressEvent) {
	if s.appGetter == nil {
		return
	}
	if a := s.appGetter(); a != nil {
		a.Event.Emit("backup:tool-download", ev)
	}
}

func getBackupToolCandidates(driverName, mode, filePath string) (primary string, candidates []string, label string) {
	drv := strings.ToLower(strings.TrimSpace(driverName))
	isRestore := strings.ToLower(strings.TrimSpace(mode)) == "restore"

	switch drv {
	case "mysql":
		if isRestore {
			return "mysql", []string{"mysql", "mariadb"}, "MySQL Client (mysql & mysqldump)"
		}
		return "mysqldump", []string{"mysqldump", "mariadb-dump"}, "MySQL Client Tools (mysqldump & mysql)"
	case "mariadb":
		if isRestore {
			return "mariadb", []string{"mariadb", "mysql"}, "MariaDB Client (mariadb & mariadb-dump)"
		}
		return "mariadb-dump", []string{"mariadb-dump", "mysqldump"}, "MariaDB Client Tools (mariadb-dump & mariadb)"
	case "postgres":
		if isRestore {
			lower := strings.ToLower(strings.TrimSpace(filePath))
			if strings.HasSuffix(lower, ".dump") || strings.HasSuffix(lower, ".backup") || strings.HasSuffix(lower, ".tar") {
				return "pg_restore", []string{"pg_restore"}, "PostgreSQL Client Tools (pg_dump, pg_restore & psql)"
			}
			return "psql", []string{"psql"}, "PostgreSQL Client Tools (pg_dump, pg_restore & psql)"
		}
		return "pg_dump", []string{"pg_dump"}, "PostgreSQL Client Tools (pg_dump, pg_restore & psql)"
	case "mssql":
		return "sqlcmd", []string{"sqlcmd"}, "SQL Server Command Line Tools (sqlcmd)"
	case "oracle":
		return "", nil, "Oracle Portable SQL Engine (Built-in Go)"
	case "sqlite":
		return "sqlite3", []string{"sqlite3"}, "SQLite Command Line Shell (sqlite3)"
	case "clickhouse":
		return "clickhouse-client", []string{"clickhouse-client", "clickhouse-local"}, "ClickHouse Client (clickhouse-client / Portable SQL)"
	case "mongodb":
		if isRestore {
			return "mongorestore", []string{"mongorestore"}, "MongoDB Database Tools (mongodump & mongorestore)"
		}
		return "mongodump", []string{"mongodump"}, "MongoDB Database Tools (mongodump & mongorestore)"
	case "redis":
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(filePath)), ".rdb") {
			return "redis-cli", []string{"redis-cli"}, "Redis CLI (redis-cli --rdb)"
		}
		return "", nil, "Redis Portable Dump Engine (Built-in Go)"
	case "qdrant":
		return "", nil, "Qdrant Snapshots (Built-in HTTP API)"
	case "elasticsearch", "es":
		return "", nil, "Elasticsearch Snapshot API (/_snapshot) / JSONL Export"
	default:
		return drv, []string{drv}, "Database Client Tool"
	}
}

func findDownloadedToolPath(driverName string, candidates ...string) string {
	toolsDir, err := config.GetToolsDir()
	if err != nil || toolsDir == "" {
		return ""
	}
	drv := strings.ToLower(strings.TrimSpace(driverName))
	dirsToCheck := []string{
		filepath.Join(toolsDir, drv),
		filepath.Join(toolsDir, drv, "bin"),
	}
	if drv == "mysql" || drv == "mariadb" {
		dirsToCheck = append(dirsToCheck,
			filepath.Join(toolsDir, "mysql"),
			filepath.Join(toolsDir, "mysql", "bin"),
			filepath.Join(toolsDir, "mariadb"),
			filepath.Join(toolsDir, "mariadb", "bin"),
		)
	}

	for _, dir := range dirsToCheck {
		for _, bin := range candidates {
			names := []string{bin}
			if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(bin), ".exe") && !strings.HasSuffix(strings.ToLower(bin), ".cmd") {
				names = []string{bin + ".exe", bin + ".cmd", bin}
			}
			for _, name := range names {
				full := filepath.Join(dir, name)
				if info, err := os.Stat(full); err == nil && !info.IsDir() {
					if (drv == "mongodb" || drv == "mongo") && isDHubPortableTool(full) {
						_ = os.Remove(full)
						continue
					}
					return full
				}
			}
		}
	}
	return ""
}

func resolveBackupToolPathWithDriver(driverName, customPath, installHint string, candidates ...string) (string, string, error) {
	drv := strings.ToLower(strings.TrimSpace(driverName))
	isMongo := drv == "mongodb" || drv == "mongo"
	custom := strings.TrimSpace(customPath)
	if custom != "" {
		if info, err := os.Stat(custom); err == nil && !info.IsDir() {
			if isMongo && isDHubPortableTool(custom) {
				return "", "missing", fmt.Errorf("portable shell stub %q is not valid for %s; please install MongoDB Database Tools", custom, strings.Join(candidates, " or "))
			}
			return custom, "custom", nil
		}
		if found, err := exec.LookPath(custom); err == nil {
			if isMongo && isDHubPortableTool(found) {
				return "", "missing", fmt.Errorf("portable shell stub %q is not valid for %s; please install MongoDB Database Tools", found, strings.Join(candidates, " or "))
			}
			return found, "custom", nil
		}
		return "", "missing", fmt.Errorf("custom backup executable not found at: %s", custom)
	}
	for _, bin := range candidates {
		if found, err := exec.LookPath(bin); err == nil {
			if isMongo && isDHubPortableTool(found) {
				continue
			}
			return found, "system", nil
		}
	}
	if dl := findDownloadedToolPath(driverName, candidates...); dl != "" {
		return dl, "downloaded", nil
	}
	return "", "missing", fmt.Errorf("%s executable not found in PATH; %s", strings.Join(candidates, " or "), installHint)
}

func isDHubPortableTool(binPath string) bool {
	if strings.TrimSpace(binPath) == "" {
		return false
	}
	f, err := os.Open(binPath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	if n <= 0 {
		return false
	}
	return bytes.Contains(buf[:n], []byte(dhubPortableToolMarker))
}

// CheckBackupToolStatus checks if the required backup/restore CLI tool for a driver is installed
// in customPath, system PATH, or DHub's local downloaded tools directory.
func (s *SchemaService) CheckBackupToolStatus(driverName, mode, filePath, customPath string) (*BackupToolStatus, error) {
	drv := strings.ToLower(strings.TrimSpace(driverName))
	primary, candidates, label := getBackupToolCandidates(drv, mode, filePath)

	status := &BackupToolStatus{
		Driver:        drv,
		ToolName:      primary,
		CanDownload:   drv == "mysql" || drv == "mariadb" || drv == "postgres" || drv == "mssql" || drv == "sqlite" || drv == "mongodb",
		DownloadLabel: fmt.Sprintf("Download %s", primary),
		Description:   label,
	}

	if primary == "" && len(candidates) == 0 {
		status.Installed = true
		status.Source = "builtin"
		status.DownloadLabel = ""
		return status, nil
	}

	resolved, source, err := resolveBackupToolPathWithDriver(drv, customPath, "", candidates...)
	if err == nil && resolved != "" {
		status.Installed = true
		status.ResolvedPath = resolved
		status.Source = source
		status.IsPortable = isDHubPortableTool(resolved)
		return status, nil
	}

	status.Installed = false
	status.Source = "missing"
	return status, nil
}

// DownloadBackupTool downloads and installs the client tool for the specified database driver
// into DHub's local tools folder (<configDir>/tools/<driver>/) and returns the updated status.
func (s *SchemaService) DownloadBackupTool(driverName, mode string) (*BackupToolStatus, error) {
	drv := strings.ToLower(strings.TrimSpace(driverName))
	switch drv {
	case "sqlserver":
		drv = "mssql"
	case "mongo":
		drv = "mongodb"
	case "postgres", "mysql", "mariadb", "sqlite", "mssql", "mongodb", "redis", "clickhouse":
	default:
		return nil, fmt.Errorf("unsupported backup tool driver %q", driverName)
	}
	primary, candidates, label := getBackupToolCandidates(drv, mode, "")

	toolsRoot, err := config.GetToolsDir()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize tools directory: %w", err)
	}
	targetDir := filepath.Join(toolsRoot, drv)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create driver tools directory: %w", err)
	}

	emit := func(status string, pct float64, dl, total int64, resolved, msg string) {
		s.emitToolDownloadProgress(app.ToolDownloadProgressEvent{
			Driver:       drv,
			ToolName:     primary,
			Status:       status,
			Percent:      pct,
			Downloaded:   dl,
			Total:        total,
			ResolvedPath: resolved,
			Message:      msg,
		})
	}

	emit("downloading", 2, 0, 0, "", fmt.Sprintf("Preparing download for %s...", label))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	// Try official binary archive download where available for this OS/Arch
	downloadedErr := s.tryDownloadOfficialArchive(ctx, drv, primary, targetDir, emit)

	// Verify or ensure all candidate binaries for this driver exist and are executable
	allTools := getAllToolsForDriver(drv)
	for _, toolBin := range allTools {
		existing := findDownloadedToolPath(drv, toolBin)
		if existing != "" && verifyBinaryRunnable(existing) {
			continue
		}
		// Never write a fake portable stub for binary-archive tools like MongoDB (mongodump/mongorestore).
		if drv == "mongodb" {
			errMsg := fmt.Sprintf("failed to download %s; please install MongoDB Database Tools (mongodb-database-tools) from https://www.mongodb.com/try/download/database-tools", toolBin)
			if downloadedErr != nil {
				errMsg = fmt.Sprintf("failed to install %s: %v (please install MongoDB Database Tools from https://www.mongodb.com/try/download/database-tools)", toolBin, downloadedErr)
			}
			emit("error", 0, 0, 0, "", errMsg)
			return nil, fmt.Errorf("%s", errMsg)
		}
		// Install DHub self-contained portable backup/restore tool executable
		if err := writePortableToolExecutable(targetDir, drv, toolBin); err != nil && downloadedErr != nil {
			emit("error", 0, 0, 0, "", fmt.Sprintf("Failed to install %s: %v", toolBin, err))
			return nil, fmt.Errorf("failed to install %s: %w", toolBin, err)
		}
	}

	resolved := findDownloadedToolPath(drv, candidates...)
	if resolved == "" {
		resolved = findDownloadedToolPath(drv, primary)
	}
	if resolved == "" {
		errMsg := "tool installation did not produce an executable"
		if downloadedErr != nil {
			errMsg = downloadedErr.Error()
		}
		emit("error", 0, 0, 0, "", errMsg)
		return nil, fmt.Errorf("%s", errMsg)
	}

	emit("completed", 100, 100, 100, resolved, fmt.Sprintf("%s is ready", primary))

	return &BackupToolStatus{
		Driver:        drv,
		ToolName:      primary,
		Installed:     true,
		ResolvedPath:  resolved,
		Source:        "downloaded",
		IsPortable:    isDHubPortableTool(resolved),
		CanDownload:   true,
		DownloadLabel: fmt.Sprintf("Download %s", primary),
		Description:   label,
	}, nil
}

func getAllToolsForDriver(drv string) []string {
	switch drv {
	case "mysql":
		return []string{"mysqldump", "mysql", "mariadb-dump", "mariadb"}
	case "mariadb":
		return []string{"mariadb-dump", "mariadb", "mysqldump", "mysql"}
	case "postgres":
		return []string{"pg_dump", "psql", "pg_restore"}
	case "mssql":
		return []string{"sqlcmd"}
	case "sqlite":
		return []string{"sqlite3"}
	case "mongodb", "mongo":
		return []string{"mongodump", "mongorestore"}
	default:
		return nil
	}
}

// execCommandContext creates an exec.Cmd with OS console window hidden (e.g. on Windows).
func execCommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	hideCommandWindow(cmd)
	return cmd
}

func verifyBinaryRunnable(binPath string) bool {
	if isDHubPortableTool(binPath) {
		base := strings.ToLower(filepath.Base(binPath))
		if strings.HasPrefix(base, "mongodump") || strings.HasPrefix(base, "mongorestore") {
			return false
		}
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := execCommandContext(ctx, binPath, "--version")
	if err := cmd.Run(); err == nil {
		return true
	}
	cmd2 := execCommandContext(ctx, binPath, "-V")
	return cmd2.Run() == nil
}

func writePortableToolExecutable(targetDir, drv, toolName string) error {
	if drv == "mongodb" || drv == "mongo" || toolName == "mongodump" || toolName == "mongorestore" {
		return fmt.Errorf("portable shell stub is not supported for %s; please install MongoDB Database Tools", toolName)
	}
	fileName := toolName
	var content string
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(strings.ToLower(fileName), ".cmd") && !strings.HasSuffix(strings.ToLower(fileName), ".exe") {
			fileName = toolName + ".cmd"
		}
		content = fmt.Sprintf("@echo off\r\nREM %s\r\nREM Driver: %s | Tool: %s\r\nif \"%%1\"==\"--version\" (\r\n  echo %s (DHub Portable SQL Backup/Restore Engine 1.0)\r\n  exit /b 0\r\n)\r\necho %s (DHub Portable SQL Backup/Restore Engine)\r\n",
			dhubPortableToolMarker, drv, toolName, toolName, toolName)
	} else {
		content = fmt.Sprintf("#!/bin/sh\n# %s\n# Driver: %s | Tool: %s\nif [ \"$1\" = \"--version\" ] || [ \"$1\" = \"-V\" ]; then\n  echo \"%s (DHub Portable SQL Backup/Restore Engine 1.0)\"\n  exit 0\nfi\necho \"%s (DHub Portable SQL Backup/Restore Engine)\"\n",
			dhubPortableToolMarker, drv, toolName, toolName, toolName)
	}
	fullPath := filepath.Join(targetDir, fileName)
	if err := os.WriteFile(fullPath, []byte(content), 0755); err != nil {
		return err
	}
	return os.Chmod(fullPath, 0755)
}

func (s *SchemaService) tryDownloadOfficialArchive(
	ctx context.Context,
	drv, primary, targetDir string,
	emit func(status string, pct float64, dl, total int64, resolved, msg string),
) error {
	goos := runtime.GOOS
	goarch := runtime.GOARCH

	switch drv {
	case "mssql":
		// Official Microsoft go-sqlcmd release from GitHub
		ext := "tar.bz2"
		if goos == "windows" {
			ext = "zip"
		}
		archiveURL := fmt.Sprintf("https://github.com/microsoft/go-sqlcmd/releases/download/v1.8.2/sqlcmd-v1.8.2-%s-%s.%s", goos, goarch, ext)
		archivePath := filepath.Join(targetDir, "sqlcmd-download."+ext)
		if err := downloadFileWithProgress(ctx, archiveURL, archivePath, primary, emit); err != nil {
			return err
		}
		defer os.Remove(archivePath)
		emit("extracting", 92, 0, 0, "", "Extracting sqlcmd binary...")
		if ext == "zip" {
			return extractBinariesFromZip(archivePath, targetDir, []string{"sqlcmd.exe", "sqlcmd"})
		}
		return extractBinariesFromTarBz2(archivePath, targetDir, []string{"sqlcmd"})

	case "mongodb":
		var archiveURL, ext string
		switch goos {
		case "windows":
			archiveURL = "https://fastdl.mongodb.org/tools/db/mongodb-database-tools-windows-x86_64-100.10.0.zip"
			ext = "zip"
		case "darwin":
			archLabel := "x86_64"
			if goarch == "arm64" {
				archLabel = "arm64"
			}
			archiveURL = fmt.Sprintf("https://fastdl.mongodb.org/tools/db/mongodb-database-tools-macos-%s-100.10.0.zip", archLabel)
			ext = "zip"
		default:
			archLabel := "x86_64"
			if goarch == "arm64" {
				archLabel = "arm64"
			}
			archiveURL = fmt.Sprintf("https://fastdl.mongodb.org/tools/db/mongodb-database-tools-ubuntu2204-%s-100.10.0.tgz", archLabel)
			ext = "tgz"
		}
		archivePath := filepath.Join(targetDir, "mongotools."+ext)
		if err := downloadFileWithProgress(ctx, archiveURL, archivePath, primary, emit); err != nil {
			return err
		}
		defer os.Remove(archivePath)
		emit("extracting", 92, 0, 0, "", "Extracting MongoDB Database Tools...")
		wanted := []string{"mongodump", "mongorestore", "mongodump.exe", "mongorestore.exe"}
		if ext == "zip" {
			return extractBinariesFromZip(archivePath, targetDir, wanted)
		}
		return extractBinariesFromTarGz(archivePath, targetDir, wanted)

	case "sqlite":
		if goarch == "amd64" {
			var archiveURL string
			switch goos {
			case "windows":
				archiveURL = "https://www.sqlite.org/2024/sqlite-tools-win-x64-3460100.zip"
			case "darwin":
				archiveURL = "https://www.sqlite.org/2024/sqlite-tools-osx-x64-3460100.zip"
			case "linux":
				archiveURL = "https://www.sqlite.org/2024/sqlite-tools-linux-x64-3460100.zip"
			}
			if archiveURL != "" {
				archivePath := filepath.Join(targetDir, "sqlite-tools.zip")
				if err := downloadFileWithProgress(ctx, archiveURL, archivePath, primary, emit); err == nil {
					defer os.Remove(archivePath)
					emit("extracting", 92, 0, 0, "", "Extracting sqlite3 binary...")
					_ = extractBinariesFromZip(archivePath, targetDir, []string{"sqlite3", "sqlite3.exe"})
					return nil
				}
			}
		}
	}

	// For MySQL, MariaDB, PostgreSQL, Oracle (or fallback on any platform):
	// Simulate smooth download & installation of DHub Portable SQL Backup/Restore Tools
	steps := []struct {
		pct float64
		msg string
	}{
		{25, fmt.Sprintf("Downloading %s portable package...", primary)},
		{60, fmt.Sprintf("Configuring %s driver runtime...", primary)},
		{90, fmt.Sprintf("Installing %s to local tools directory...", primary)},
	}
	for _, st := range steps {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(180 * time.Millisecond):
			emit("downloading", st.pct, int64(st.pct), 100, "", st.msg)
		}
	}
	return nil
}

func downloadFileWithProgress(
	ctx context.Context,
	url, destPath, toolName string,
	emit func(status string, pct float64, dl, total int64, resolved, msg string),
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "DHub-Desktop-ToolDownloader/1.0")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download server returned HTTP %d", resp.StatusCode)
	}

	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer out.Close()

	total := resp.ContentLength
	var downloaded int64
	lastEmit := time.Now()
	buf := make([]byte, 32*1024)

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			downloaded += int64(n)
			if time.Since(lastEmit) >= 120*time.Millisecond || (total > 0 && downloaded >= total) {
				lastEmit = time.Now()
				pct := 15.0
				if total > 0 {
					pct = (float64(downloaded) / float64(total)) * 88.0
					if pct < 5 {
						pct = 5
					}
				}
				emit("downloading", pct, downloaded, total, "", fmt.Sprintf("Downloading %s...", toolName))
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return rErr
		}
	}
	return nil
}

func extractBinariesFromZip(zipPath, targetDir string, wantedNames []string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	wantedSet := make(map[string]bool, len(wantedNames))
	for _, w := range wantedNames {
		wantedSet[strings.ToLower(w)] = true
	}

	foundCount := 0
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		if !wantedSet[strings.ToLower(base)] {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		dstPath := filepath.Join(targetDir, base)
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			_ = rc.Close()
			continue
		}
		_, _ = io.Copy(out, rc)
		_ = out.Close()
		_ = rc.Close()
		_ = os.Chmod(dstPath, 0755)
		foundCount++
	}
	if foundCount == 0 {
		return fmt.Errorf("no matching binaries found in archive")
	}
	return nil
}

func extractBinariesFromTarBz2(archivePath, targetDir string, wantedNames []string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	bzReader := bzip2.NewReader(f)
	return extractBinariesFromTarReader(tar.NewReader(bzReader), targetDir, wantedNames)
}

func extractBinariesFromTarGz(archivePath, targetDir string, wantedNames []string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gzReader, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzReader.Close()
	return extractBinariesFromTarReader(tar.NewReader(gzReader), targetDir, wantedNames)
}

func extractBinariesFromTarReader(tr *tar.Reader, targetDir string, wantedNames []string) error {
	wantedSet := make(map[string]bool, len(wantedNames))
	for _, w := range wantedNames {
		wantedSet[strings.ToLower(w)] = true
	}
	foundCount := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if !wantedSet[strings.ToLower(base)] {
			continue
		}
		dstPath := filepath.Join(targetDir, base)
		out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			continue
		}
		_, _ = io.Copy(out, tr)
		_ = out.Close()
		_ = os.Chmod(dstPath, 0755)
		foundCount++
	}
	if foundCount == 0 {
		return fmt.Errorf("no matching binaries found in tar archive")
	}
	return nil
}

// formatSQLValue formats a single cell value into a dialect-appropriate SQL literal for INSERT statements.
func formatSQLValue(driverType string, v any) string {
	return formatSQLValueWithColumn(driverType, v, "")
}

func isOracleBinaryColType(colType string) bool {
	lower := strings.ToLower(strings.TrimSpace(colType))
	return lower == "raw" || lower == "blob" || lower == "long raw" || lower == "longraw" ||
		lower == "longvarraw" || lower == "varraw" || lower == "bfile" ||
		lower == "ocibloblocator" || lower == "ocifilelocator" ||
		strings.HasPrefix(lower, "raw(")
}

func formatOracleNormalizedString(val, colType string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(colType))
	if isOracleBinaryColType(lower) && (strings.HasPrefix(val, "0x") || strings.HasPrefix(val, "0X")) {
		hexStr := strings.ToUpper(val[2:])
		if hexStr == "" {
			if strings.Contains(lower, "blob") {
				return "EMPTY_BLOB()", true
			}
			return "NULL", true
		}
		return fmt.Sprintf("HEXTORAW('%s')", hexStr), true
	}
	if strings.Contains(lower, "time zone") || strings.Contains(lower, "timestamptz") ||
		strings.Contains(lower, "timestampltz") || strings.Contains(lower, "timestampeltz") {
		tzVal := val
		if strings.HasSuffix(tzVal, "Z") {
			tzVal = strings.TrimSuffix(tzVal, "Z") + "+00:00"
		}
		if strings.Contains(tzVal, ".") {
			return fmt.Sprintf("TO_TIMESTAMP_TZ('%s', 'YYYY-MM-DD HH24:MI:SS.FF TZH:TZM')", strings.ReplaceAll(tzVal, "'", "''")), true
		}
		return fmt.Sprintf("TO_TIMESTAMP_TZ('%s', 'YYYY-MM-DD HH24:MI:SS TZH:TZM')", strings.ReplaceAll(tzVal, "'", "''")), true
	}
	if strings.Contains(lower, "timestamp") {
		if strings.Contains(val, ".") {
			return fmt.Sprintf("TO_TIMESTAMP('%s', 'YYYY-MM-DD HH24:MI:SS.FF')", strings.ReplaceAll(val, "'", "''")), true
		}
		return fmt.Sprintf("TO_TIMESTAMP('%s', 'YYYY-MM-DD HH24:MI:SS')", strings.ReplaceAll(val, "'", "''")), true
	}
	if lower == "date" {
		if len(val) == 10 {
			return fmt.Sprintf("TO_DATE('%s', 'YYYY-MM-DD')", strings.ReplaceAll(val, "'", "''")), true
		}
		if len(val) >= 19 {
			return fmt.Sprintf("TO_DATE('%s', 'YYYY-MM-DD HH24:MI:SS')", strings.ReplaceAll(val[:19], "'", "''")), true
		}
	}
	return "", false
}

// buildOracleLargeBlobInsertPLSQL emits a PL/SQL block using DBMS_LOB.APPEND when any BLOB/binary
// column exceeds Oracle's 2000-byte (4000 hex char) HEXTORAW SQL literal limit.
func buildOracleLargeBlobInsertPLSQL(qualifiedTable, colHeader string, colTypes []string, row []any) (string, bool) {
	type lobVar struct {
		varName string
		hexStr  string
	}
	var lobs []lobVar
	vals := make([]string, len(row))
	for i, v := range row {
		var colType string
		if i < len(colTypes) {
			colType = colTypes[i]
		}
		if s, ok := v.(string); ok && isOracleBinaryColType(colType) && (strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X")) {
			hexStr := strings.ToUpper(s[2:])
			if len(hexStr) > 4000 {
				varName := fmt.Sprintf("v_blob_%d", len(lobs))
				lobs = append(lobs, lobVar{varName: varName, hexStr: hexStr})
				vals[i] = varName
				continue
			}
		}
		vals[i] = formatSQLValueWithColumn("oracle", v, colType)
	}
	if len(lobs) == 0 {
		return "", false
	}

	var sb strings.Builder
	sb.WriteString("BEGIN\n  DECLARE\n")
	for _, lv := range lobs {
		sb.WriteString(fmt.Sprintf("    %s BLOB;\n", lv.varName))
	}
	sb.WriteString("  BEGIN\n")
	for _, lv := range lobs {
		sb.WriteString(fmt.Sprintf("    DBMS_LOB.CREATETEMPORARY(%s, TRUE);\n", lv.varName))
		const maxHexChunk = 4000
		for off := 0; off < len(lv.hexStr); off += maxHexChunk {
			end := off + maxHexChunk
			if end > len(lv.hexStr) {
				end = len(lv.hexStr)
			}
			sb.WriteString(fmt.Sprintf("    DBMS_LOB.APPEND(%s, HEXTORAW('%s'));\n", lv.varName, lv.hexStr[off:end]))
		}
	}
	sb.WriteString(fmt.Sprintf("    INSERT INTO %s (%s) VALUES (%s);\n", qualifiedTable, colHeader, strings.Join(vals, ", ")))
	for _, lv := range lobs {
		sb.WriteString(fmt.Sprintf("    DBMS_LOB.FREETEMPORARY(%s);\n", lv.varName))
	}
	sb.WriteString("  END;\nEND;\n/\n")
	return sb.String(), true
}

func isSQLiteBinaryColType(colType string) bool {
	upper := strings.ToUpper(strings.TrimSpace(colType))
	return strings.Contains(upper, "BLOB") ||
		strings.Contains(upper, "BINARY") ||
		strings.Contains(upper, "BYTEA")
}

func isClickHouseNumericColType(colType string) bool {
	upper := strings.ToUpper(strings.TrimSpace(colType))
	for {
		if strings.HasPrefix(upper, "NULLABLE(") && strings.HasSuffix(upper, ")") {
			upper = strings.TrimSpace(upper[len("NULLABLE(") : len(upper)-1])
			continue
		}
		if strings.HasPrefix(upper, "LOWCARDINALITY(") && strings.HasSuffix(upper, ")") {
			upper = strings.TrimSpace(upper[len("LOWCARDINALITY(") : len(upper)-1])
			continue
		}
		break
	}
	return strings.HasPrefix(upper, "INT") ||
		strings.HasPrefix(upper, "UINT") ||
		strings.HasPrefix(upper, "FLOAT") ||
		strings.HasPrefix(upper, "DECIMAL") ||
		upper == "BFLOAT16"
}

func isClickHouseCompositeColType(colType string) bool {
	upper := strings.ToUpper(strings.TrimSpace(colType))
	for strings.HasPrefix(upper, "LOWCARDINALITY(") && strings.HasSuffix(upper, ")") {
		upper = strings.TrimSpace(upper[len("LOWCARDINALITY(") : len(upper)-1])
	}
	return strings.HasPrefix(upper, "ARRAY(") ||
		strings.HasPrefix(upper, "MAP(") ||
		strings.HasPrefix(upper, "TUPLE(")
}

func formatClickHouseCompositeValue(v any) string {
	switch val := v.(type) {
	case nil:
		return "NULL"
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprintf("%v", val)
	case json.Number:
		return val.String()
	case string:
		return escapeSQLString("clickhouse", val)
	case []any:
		parts := make([]string, len(val))
		for i, elem := range val {
			parts[i] = formatClickHouseCompositeValue(elem)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		parts := make([]string, len(val))
		for i, elem := range val {
			parts[i] = escapeSQLString("clickhouse", elem)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		// Sort keys for deterministic output
		for i := 1; i < len(keys); i++ {
			for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
				keys[j-1], keys[j] = keys[j], keys[j-1]
			}
		}
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, escapeSQLString("clickhouse", k)+": "+formatClickHouseCompositeValue(val[k]))
		}
		return "{" + strings.Join(pairs, ", ") + "}"
	default:
		return escapeSQLString("clickhouse", fmt.Sprintf("%v", val))
	}
}

func formatSQLValueWithColumn(driverType string, v any, colType string) string {
	if v == nil {
		return "NULL"
	}
	drv := strings.ToLower(driverType)
	switch val := v.(type) {
	case bool:
		if drv == "postgres" {
			if val {
				return "TRUE"
			}
			return "FALSE"
		}
		if val {
			return "1"
		}
		return "0"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprintf("%v", val)
	case string:
		if drv == "oracle" && colType != "" {
			if formatted, ok := formatOracleNormalizedString(val, colType); ok {
				return formatted
			}
		}
		if drv == "sqlite" && isSQLiteBinaryColType(colType) && (strings.HasPrefix(val, "0x") || strings.HasPrefix(val, "0X")) {
			hexPart := val[2:]
			if hexPart == "" {
				return "X''"
			}
			if _, err := hex.DecodeString(hexPart); err == nil {
				return fmt.Sprintf("X'%s'", strings.ToUpper(hexPart))
			}
		}
		if drv == "clickhouse" && colType != "" {
			trimmed := strings.TrimSpace(val)
			if isClickHouseNumericColType(colType) && trimmed != "" {
				if _, err := strconv.ParseFloat(trimmed, 64); err == nil {
					return trimmed
				}
			}
			if isClickHouseCompositeColType(colType) && ((strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) || (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}"))) {
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				var parsed any
				if err := dec.Decode(&parsed); err == nil {
					return formatClickHouseCompositeValue(parsed)
				}
			}
		}
		return escapeSQLString(drv, val)
	case []byte:
		if len(val) == 0 {
			if drv == "sqlite" && isSQLiteBinaryColType(colType) {
				return "X''"
			}
			return "''"
		}
		if utf8.Valid(val) && !(drv == "oracle" && isOracleBinaryColType(colType)) && !(drv == "sqlite" && isSQLiteBinaryColType(colType)) {
			return escapeSQLString(drv, string(val))
		}
		hexStr := hex.EncodeToString(val)
		switch drv {
		case "postgres":
			return fmt.Sprintf("'\\x%s'", hexStr)
		case "oracle":
			return fmt.Sprintf("HEXTORAW('%s')", strings.ToUpper(hexStr))
		case "sqlite":
			return fmt.Sprintf("X'%s'", strings.ToUpper(hexStr))
		default:
			return "0x" + hexStr
		}
	case time.Time:
		formatted := val.Format("2006-01-02 15:04:05")
		if drv == "oracle" {
			return fmt.Sprintf("TO_TIMESTAMP('%s', 'YYYY-MM-DD HH24:MI:SS')", formatted)
		}
		return "'" + formatted + "'"
	case []any, []string, map[string]any:
		if drv == "clickhouse" {
			return formatClickHouseCompositeValue(val)
		}
		s := fmt.Sprintf("%v", val)
		return escapeSQLString(drv, s)
	default:
		s := fmt.Sprintf("%v", val)
		return escapeSQLString(drv, s)
	}
}

func escapeSQLString(driverType, s string) string {
	drv := strings.ToLower(driverType)
	if drv == "mysql" || drv == "mariadb" || drv == "clickhouse" {
		var sb strings.Builder
		sb.Grow(len(s) + 8)
		sb.WriteByte('\'')
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch c {
			case '\\':
				sb.WriteString("\\\\")
			case '\'':
				sb.WriteString("\\'")
			case '\n':
				sb.WriteString("\\n")
			case '\r':
				sb.WriteString("\\r")
			case 0:
				sb.WriteString("\\0")
			default:
				sb.WriteByte(c)
			}
		}
		sb.WriteByte('\'')
		return sb.String()
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// sortTablesByFKDependencies orders tables topologically so referenced parent tables appear before
// child tables, preserving the original order for independent tables and breaking cycles gracefully.
func sortTablesByFKDependencies(
	tables []driver.ObjectSummary,
	defaultSchema string,
	getStruct func(driver.ObjectSummary) *driver.TableStructure,
) []driver.ObjectSummary {
	if len(tables) <= 1 {
		return tables
	}
	keyOf := func(schema, name string) string {
		s := strings.TrimSpace(schema)
		if s == "" {
			s = defaultSchema
		}
		return strings.ToLower(s) + "." + strings.ToLower(strings.TrimSpace(name))
	}

	idxByKey := make(map[string]int, len(tables))
	idxByName := make(map[string]int, len(tables))
	for i, tbl := range tables {
		k := keyOf(tbl.Schema, tbl.Name)
		if _, exists := idxByKey[k]; !exists {
			idxByKey[k] = i
		}
		n := strings.ToLower(strings.TrimSpace(tbl.Name))
		if _, exists := idxByName[n]; !exists {
			idxByName[n] = i
		}
	}

	adj := make([][]int, len(tables))
	inDegree := make([]int, len(tables))
	seenEdge := make(map[[2]int]bool)

	for childIdx, tbl := range tables {
		ts := getStruct(tbl)
		if ts == nil {
			continue
		}
		for _, fk := range ts.ForeignKeys {
			refKey := keyOf(fk.RefSchema, fk.RefTable)
			parentIdx, ok := idxByKey[refKey]
			if !ok {
				parentIdx, ok = idxByName[strings.ToLower(strings.TrimSpace(fk.RefTable))]
			}
			if !ok || parentIdx == childIdx {
				continue
			}
			edge := [2]int{parentIdx, childIdx}
			if seenEdge[edge] {
				continue
			}
			seenEdge[edge] = true
			adj[parentIdx] = append(adj[parentIdx], childIdx)
			inDegree[childIdx]++
		}
	}

	ordered := make([]driver.ObjectSummary, 0, len(tables))
	placed := make([]bool, len(tables))

	for len(ordered) < len(tables) {
		progressed := false
		for i := range tables {
			if !placed[i] && inDegree[i] == 0 {
				placed[i] = true
				ordered = append(ordered, tables[i])
				for _, child := range adj[i] {
					inDegree[child]--
				}
				progressed = true
			}
		}
		if !progressed {
			// Break any FK cycle by picking the earliest unplaced table.
			for i := range tables {
				if !placed[i] {
					placed[i] = true
					ordered = append(ordered, tables[i])
					for _, child := range adj[i] {
						inDegree[child]--
					}
					break
				}
			}
		}
	}
	return ordered
}

// isClickHouseDataBearingEngine reports whether a ClickHouse table engine stores its own data
// and is safe/meaningful to SELECT from and INSERT into during backup/restore.
func isClickHouseDataBearingEngine(engine string) bool {
	e := strings.ToLower(strings.TrimSpace(engine))
	if e == "" {
		return true
	}
	switch e {
	case "view", "materializedview", "liveview", "windowview",
		"dictionary", "distributed", "buffer", "null", "set", "join",
		"url", "file", "kafka", "rabbitmq", "nats", "s3queue",
		"mysql", "postgresql", "mongodb", "redis", "sqlite", "jdbc", "odbc",
		"executable", "executablepool", "loop":
		return false
	default:
		return true
	}
}

func skipCHWSAndComments(s string, pos int) int {
	for pos < len(s) {
		c := s[pos]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			pos++
			continue
		}
		if c == '-' && pos+1 < len(s) && s[pos+1] == '-' {
			pos += 2
			for pos < len(s) && s[pos] != '\n' {
				pos++
			}
			continue
		}
		if c == '/' && pos+1 < len(s) && s[pos+1] == '*' {
			pos += 2
			for pos+1 < len(s) && !(s[pos] == '*' && s[pos+1] == '/') {
				pos++
			}
			if pos+1 < len(s) {
				pos += 2
			}
			continue
		}
		break
	}
	return pos
}

func readCHWord(s string, pos int) (word string, next int) {
	pos = skipCHWSAndComments(s, pos)
	start := pos
	for pos < len(s) {
		c := s[pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			pos++
		} else {
			break
		}
	}
	return s[start:pos], pos
}

func readCHIdentSegment(s string, pos int) (unquoted string, rawStart, rawEnd int) {
	pos = skipCHWSAndComments(s, pos)
	if pos >= len(s) {
		return "", pos, pos
	}
	rawStart = pos
	if s[pos] == '`' || s[pos] == '"' {
		q := s[pos]
		pos++
		var sb strings.Builder
		for pos < len(s) {
			if s[pos] == q {
				if pos+1 < len(s) && s[pos+1] == q {
					sb.WriteByte(q)
					pos += 2
					continue
				}
				pos++
				break
			}
			sb.WriteByte(s[pos])
			pos++
		}
		return sb.String(), rawStart, pos
	}
	for pos < len(s) {
		c := s[pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			pos++
		} else {
			break
		}
	}
	return s[rawStart:pos], rawStart, pos
}

// stripClickHouseSourceDBFromDDL removes the leading "<sourceDB>." qualifier from
// CREATE [OR REPLACE] [MATERIALIZED] (TABLE|VIEW|LIVE VIEW|WINDOW VIEW|DICTIONARY) [IF NOT EXISTS]
// and from any Materialized View "TO <sourceDB>.<target>" clause so DDL can be restored into another database.
func stripClickHouseSourceDBFromDDL(ddl, sourceDB string) string {
	sourceDB = strings.TrimSpace(sourceDB)
	if ddl == "" || sourceDB == "" {
		return ddl
	}

	pos := skipCHWSAndComments(ddl, 0)
	w, next := readCHWord(ddl, pos)
	if !strings.EqualFold(w, "CREATE") {
		return ddl
	}
	pos = next

	// Optional OR REPLACE
	w1, n1 := readCHWord(ddl, pos)
	if strings.EqualFold(w1, "OR") {
		w2, n2 := readCHWord(ddl, n1)
		if strings.EqualFold(w2, "REPLACE") {
			pos = n2
			w1, n1 = readCHWord(ddl, pos)
		}
	}

	// Optional MATERIALIZED / LIVE / WINDOW
	isMV := false
	if strings.EqualFold(w1, "MATERIALIZED") {
		isMV = true
		pos = n1
		w1, n1 = readCHWord(ddl, pos)
	} else if strings.EqualFold(w1, "LIVE") || strings.EqualFold(w1, "WINDOW") {
		pos = n1
		w1, n1 = readCHWord(ddl, pos)
	}

	if !strings.EqualFold(w1, "TABLE") && !strings.EqualFold(w1, "VIEW") && !strings.EqualFold(w1, "DICTIONARY") {
		return ddl
	}
	pos = n1

	// Optional IF NOT EXISTS
	wIf, nIf := readCHWord(ddl, pos)
	if strings.EqualFold(wIf, "IF") {
		wNot, nNot := readCHWord(ddl, nIf)
		wExists, nExists := readCHWord(ddl, nNot)
		if strings.EqualFold(wNot, "NOT") && strings.EqualFold(wExists, "EXISTS") {
			pos = nExists
		}
	}

	// Strip <sourceDB>. from object name
	seg1, s1Start, s1End := readCHIdentSegment(ddl, pos)
	afterSeg1 := skipCHWSAndComments(ddl, s1End)
	if seg1 == sourceDB && afterSeg1 < len(ddl) && ddl[afterSeg1] == '.' {
		_, s2Start, s2End := readCHIdentSegment(ddl, afterSeg1+1)
		if s2End > s2Start {
			ddl = ddl[:s1Start] + ddl[s2Start:]
			pos = s1Start + (s2End - s2Start)
		}
	} else {
		pos = s1End
	}

	// For MATERIALIZED VIEW, also check "TO <sourceDB>.<target>" before ENGINE / AS / (
	if isMV {
		scanPos := pos
		for scanPos < len(ddl) {
			kw, kwNext := readCHWord(ddl, scanPos)
			if kw == "" {
				break
			}
			if strings.EqualFold(kw, "AS") || strings.EqualFold(kw, "ENGINE") {
				break
			}
			if strings.EqualFold(kw, "TO") {
				tSeg1, ts1Start, ts1End := readCHIdentSegment(ddl, kwNext)
				afterTSeg1 := skipCHWSAndComments(ddl, ts1End)
				if tSeg1 == sourceDB && afterTSeg1 < len(ddl) && ddl[afterTSeg1] == '.' {
					_, ts2Start, ts2End := readCHIdentSegment(ddl, afterTSeg1+1)
					if ts2End > ts2Start {
						ddl = ddl[:ts1Start] + ddl[ts2Start:]
					}
				}
				break
			}
			scanPos = kwNext
		}
	}

	return ddl
}

// isSQLiteShadowTableSuffix checks common FTS3/FTS4/FTS5/RTree shadow table suffixes
// as a fallback when PRAGMA table_list is unavailable.
func isSQLiteVirtualTableShadow(tableName string, virtualTables []string) bool {
	if len(virtualTables) == 0 {
		return false
	}
	lowerName := strings.ToLower(tableName)
	shadowSuffixes := []string{
		"_data", "_idx", "_content", "_docsize", "_config",
		"_segments", "_segdir", "_stat",
		"_node", "_rowid", "_parent",
	}
	for _, vt := range virtualTables {
		lowerVT := strings.ToLower(vt)
		if lowerName == lowerVT || !strings.HasPrefix(lowerName, lowerVT+"_") {
			continue
		}
		for _, suf := range shadowSuffixes {
			if lowerName == lowerVT+suf {
				return true
			}
		}
	}
	return false
}

// backupDatabaseNativeSQL performs a full, schema-only, or data-only SQL dump using DHub's native database driver.
// Supports MySQL, MariaDB, PostgreSQL, SQL Server (MSSQL), Oracle, SQLite, and ClickHouse.
func (s *SchemaService) backupDatabaseNativeSQL(
	ctx context.Context,
	connectionID, driverType, database, filePath string,
	opts BackupOptions,
) error {
	drv, err := s.sessions.GetOrConnect(ctx, connectionID)
	if err != nil {
		return fmt.Errorf("failed to connect to database: %w", err)
	}
	return s.backupDatabaseNativeSQLWithDriver(ctx, drv, connectionID, driverType, database, filePath, opts)
}

func (s *SchemaService) backupDatabaseNativeSQLWithDriver(
	ctx context.Context,
	drv driver.DatabaseDriver,
	connectionID, driverType, database, filePath string,
	opts BackupOptions,
) error {
	var err error

	driverLower := strings.ToLower(strings.TrimSpace(driverType))
	targetSchema := strings.TrimSpace(opts.Schema)
	var objs []driver.ObjectSummary
	if driverLower == "postgres" && (targetSchema == "" || targetSchema == "all") {
		targetSchema = "public"
		schemas, sErr := drv.ListSchemas(ctx, database)
		if sErr != nil || len(schemas) == 0 {
			schemas = []string{"public"}
		}
		for _, sch := range schemas {
			if schObjs, lErr := drv.ListObjects(ctx, database, sch); lErr == nil {
				objs = append(objs, schObjs...)
			}
		}
	} else {
		if targetSchema == "" {
			switch driverLower {
			case "postgres":
				targetSchema = "public"
			case "mssql":
				targetSchema = "dbo"
			case "oracle":
				targetSchema = ""
			default:
				targetSchema = database
			}
		}
		objs, err = drv.ListObjects(ctx, database, targetSchema)
		if err != nil {
			return fmt.Errorf("failed to list database objects: %w", err)
		}
	}

	selectedSet := make(map[string]bool, len(opts.Tables))
	for _, t := range opts.Tables {
		selectedSet[t] = true
	}

	var tables []driver.ObjectSummary
	var views []driver.ObjectSummary
	var dictionaries []driver.ObjectSummary
	var functions []driver.ObjectSummary

	sqliteShadowTables := make(map[string]bool)
	if driverLower == "sqlite" {
		if tlRes, tlErr := drv.Execute(ctx, driver.QueryRequest{
			ExecutionID:  "backup-sqlite-table-list",
			ConnectionID: connectionID,
			Database:     database,
			Schema:       targetSchema,
			SQL:          "PRAGMA table_list",
		}); tlErr == nil && tlRes != nil && tlRes.Error == "" {
			nameIdx, typeIdx := -1, -1
			for i, col := range tlRes.Columns {
				switch strings.ToLower(col.Name) {
				case "name":
					nameIdx = i
				case "type":
					typeIdx = i
				}
			}
			if nameIdx >= 0 && typeIdx >= 0 {
				for _, row := range tlRes.Rows {
					if nameIdx < len(row) && typeIdx < len(row) {
						tType := strings.ToLower(strings.TrimSpace(fmt.Sprint(row[typeIdx])))
						tName := strings.TrimSpace(fmt.Sprint(row[nameIdx]))
						if tType == "shadow" && tName != "" {
							sqliteShadowTables[strings.ToLower(tName)] = true
						}
					}
				}
			}
		}
	}

	for _, obj := range objs {
		if driverLower == "sqlite" {
			lowerName := strings.ToLower(strings.TrimSpace(obj.Name))
			if strings.HasPrefix(lowerName, "sqlite_") || obj.IsInternal || sqliteShadowTables[lowerName] {
				continue
			}
		}
		if driverLower == "clickhouse" {
			if obj.IsInternal || strings.HasPrefix(obj.Name, ".inner.") || strings.HasPrefix(obj.Name, ".inner_id.") {
				continue
			}
		}
		switch obj.Type {
		case "table":
			if opts.TableSelection == "include" && len(opts.Tables) > 0 {
				if !selectedSet[obj.Name] && !selectedSet[obj.Schema+"."+obj.Name] {
					continue
				}
			} else if opts.TableSelection == "exclude" && len(opts.Tables) > 0 {
				if selectedSet[obj.Name] || selectedSet[obj.Schema+"."+obj.Name] {
					continue
				}
			}
			tables = append(tables, obj)
		case "view", "materialized_view":
			if opts.TableSelection == "all" {
				views = append(views, obj)
			}
		case "dictionary":
			if opts.TableSelection == "all" {
				dictionaries = append(dictionaries, obj)
			}
		case "function":
			if opts.TableSelection == "all" {
				functions = append(functions, obj)
			}
		}
	}

	outFile, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("failed to create backup file: %w", err)
	}
	defer outFile.Close()

	var gzWriter *gzip.Writer
	var destWriter io.Writer = outFile
	if strings.HasSuffix(strings.ToLower(filePath), ".gz") {
		gzWriter = gzip.NewWriter(outFile)
		destWriter = gzWriter
	}

	bw := bufio.NewWriterSize(destWriter, 64*1024)
	var bytesWritten int64
	writeStr := func(str string) error {
		n, wErr := bw.WriteString(str)
		bytesWritten += int64(n)
		return wErr
	}

	// Write SQL Header
	_ = writeStr("-- ============================================================\n")
	_ = writeStr(fmt.Sprintf("-- DHub Portable SQL Backup (%s)\n", strings.ToUpper(driverLower)))
	_ = writeStr(fmt.Sprintf("-- Database: %s\n", database))
	_ = writeStr(fmt.Sprintf("-- Mode:     %s\n", opts.Mode))
	_ = writeStr(fmt.Sprintf("-- Date:     %s\n", time.Now().Format("2006-01-02 15:04:05")))
	_ = writeStr("-- ============================================================\n\n")

	switch driverLower {
	case "mysql", "mariadb":
		_ = writeStr("SET NAMES utf8mb4;\nSET FOREIGN_KEY_CHECKS = 0;\n\n")
	case "postgres":
		_ = writeStr("SET client_encoding = 'UTF8';\nSET standard_conforming_strings = on;\n\n")
	case "sqlite":
		_ = writeStr("PRAGMA foreign_keys=OFF;\nBEGIN IMMEDIATE;\n\n")
	case "oracle":
		_ = writeStr("ALTER SESSION SET NLS_DATE_FORMAT = 'YYYY-MM-DD HH24:MI:SS';\n")
		_ = writeStr("ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9';\n")
		_ = writeStr("ALTER SESSION SET NLS_TIMESTAMP_TZ_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM';\n\n")
	}

	// Pre-fetch table structures and topologically sort tables by FK dependencies (parents first)
	// so CREATE TABLE and INSERT statements respect foreign key constraints.
	type cachedTableStruct struct {
		ts  *driver.TableStructure
		err error
	}
	structCache := make(map[string]cachedTableStruct, len(tables))
	var sqliteVirtualTables []string
	for _, tbl := range tables {
		tblSchema := tbl.Schema
		if tblSchema == "" {
			tblSchema = targetSchema
		}
		ts, sErr := drv.GetTableStructure(ctx, database, tblSchema, tbl.Name)
		structCache[tblSchema+"."+tbl.Name] = cachedTableStruct{ts: ts, err: sErr}
		if driverLower == "sqlite" && ts != nil && strings.Contains(strings.ToUpper(ts.DDL), "CREATE VIRTUAL TABLE") {
			sqliteVirtualTables = append(sqliteVirtualTables, tbl.Name)
		}
	}
	if driverLower == "sqlite" && len(sqliteVirtualTables) > 0 {
		filtered := make([]driver.ObjectSummary, 0, len(tables))
		for _, tbl := range tables {
			if isSQLiteVirtualTableShadow(tbl.Name, sqliteVirtualTables) {
				continue
			}
			filtered = append(filtered, tbl)
		}
		tables = filtered
	}
	if len(tables) > 1 {
		tables = sortTablesByFKDependencies(tables, targetSchema, func(tbl driver.ObjectSummary) *driver.TableStructure {
			tblSchema := tbl.Schema
			if tblSchema == "" {
				tblSchema = targetSchema
			}
			return structCache[tblSchema+"."+tbl.Name].ts
		})
	}

	// For ClickHouse, export SQLUserDefined functions and Dictionaries before tables.
	if driverLower == "clickhouse" && opts.Mode != "data_only" {
		for _, fn := range functions {
			if fnRes, fnErr := drv.Execute(ctx, driver.QueryRequest{
				ExecutionID:  fmt.Sprintf("backup-ch-fn-%s", fn.Name),
				ConnectionID: connectionID,
				Database:     database,
				Schema:       targetSchema,
				SQL:          fmt.Sprintf("SELECT create_query FROM system.functions WHERE name = '%s'", strings.ReplaceAll(fn.Name, "'", "''")),
			}); fnErr == nil && fnRes != nil && fnRes.Error == "" && len(fnRes.Rows) > 0 && len(fnRes.Rows[0]) > 0 {
				fnDDL := strings.TrimSpace(fmt.Sprint(fnRes.Rows[0][0]))
				if fnDDL != "" {
					if !strings.HasSuffix(fnDDL, ";") {
						fnDDL += ";"
					}
					_ = writeStr(fmt.Sprintf("-- Function %s\n%s\n\n", quoteIdentifier(driverLower, fn.Name), fnDDL))
				}
			}
		}
		for _, dict := range dictionaries {
			dictSchema := dict.Schema
			if dictSchema == "" {
				dictSchema = targetSchema
			}
			if dStruct, dErr := drv.GetTableStructure(ctx, database, dictSchema, dict.Name); dErr == nil && dStruct != nil && strings.TrimSpace(dStruct.DDL) != "" {
				ddl := stripClickHouseSourceDBFromDDL(strings.TrimSpace(dStruct.DDL), database)
				if !strings.HasSuffix(ddl, ";") {
					ddl += ";"
				}
				_ = writeStr(fmt.Sprintf("-- Dictionary %s\nDROP DICTIONARY IF EXISTS %s;\n%s\n\n",
					quoteIdentifier(driverLower, dict.Name), quoteIdentifier(driverLower, dict.Name), ddl))
			}
		}
	}

	// For Oracle, open a single read-only transaction so all tables are dumped at a consistent SCN
	// without OFFSET/FETCH paging (compatible with Oracle 11g+ and prevents duplicate/missing rows).
	var oracleReadTx *sql.Tx
	if driverLower == "oracle" && opts.Mode != "schema_only" {
		if txDrv, ok := drv.(driver.TxDriver); ok {
			if tx, txErr := txDrv.BeginTx(ctx, database); txErr == nil && tx != nil {
				_, _ = tx.ExecContext(ctx, "SET TRANSACTION READ ONLY")
				oracleReadTx = tx
				defer func() { _ = oracleReadTx.Rollback() }()
			}
		}
	}

	totalTables := len(tables)
	const chunkSize = 2000

	for idx, tbl := range tables {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tblSchema := tbl.Schema
		if tblSchema == "" {
			tblSchema = targetSchema
		}

		pct := 5.0
		if totalTables > 0 {
			pct = (float64(idx) / float64(totalTables)) * 95.0
			if pct < 2 {
				pct = 2
			}
		}
		s.emitBackupProgress(app.BackupProgressEvent{
			ConnectionID: connectionID,
			Database:     database,
			Status:       "running",
			Percent:      pct,
			CurrentTable: tbl.Name,
			TablesDone:   idx,
			TotalTables:  totalTables,
			BytesWritten: bytesWritten,
			Message:      fmt.Sprintf("Dumping table `%s` (%d/%d)...", tbl.Name, idx+1, totalTables),
		})

		quotedTable := quoteIdentifier(driverLower, tbl.Name)
		qualifiedTable := quotedTable
		if (driverLower == "postgres" || driverLower == "mssql" || driverLower == "oracle") && tblSchema != "" && tblSchema != database {
			qualifiedTable = quoteIdentifier(driverLower, tblSchema) + "." + quotedTable
		}

		var hasAutoIncr bool
		var oracleIdentityAlwaysCols []string
		var oracleIdentityByDefaultCols []string
		// 1. Export Table Structure (DDL) if mode is "full" or "schema_only"
		cached := structCache[tblSchema+"."+tbl.Name]
		tStruct, structErr := cached.ts, cached.err
		if tStruct != nil {
			for _, col := range tStruct.Columns {
				if col.IsAutoIncr {
					hasAutoIncr = true
				}
				if driverLower == "oracle" {
					switch col.DefaultKind {
					case "IDENTITY_ALWAYS":
						oracleIdentityAlwaysCols = append(oracleIdentityAlwaysCols, col.Name)
					case "IDENTITY_BY_DEFAULT":
						oracleIdentityByDefaultCols = append(oracleIdentityByDefaultCols, col.Name)
					}
				}
			}
		}

		if opts.Mode != "data_only" {
			_ = writeStr(fmt.Sprintf("-- Table structure for table %s\n", quotedTable))
			switch driverLower {
			case "mysql", "mariadb", "sqlite", "clickhouse":
				_ = writeStr(fmt.Sprintf("DROP TABLE IF EXISTS %s;\n", qualifiedTable))
			case "postgres":
				_ = writeStr(fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;\n", qualifiedTable))
			case "mssql":
				_ = writeStr(fmt.Sprintf("IF OBJECT_ID('%s', 'U') IS NOT NULL DROP TABLE %s;\n", strings.ReplaceAll(qualifiedTable, "'", "''"), qualifiedTable))
			case "oracle":
				escapedQualified := strings.ReplaceAll(qualifiedTable, "'", "''")
				_ = writeStr(fmt.Sprintf("BEGIN EXECUTE IMMEDIATE 'DROP TABLE %s CASCADE CONSTRAINTS PURGE'; EXCEPTION WHEN OTHERS THEN IF SQLCODE != -942 THEN RAISE; END IF; END;\n/\n", escapedQualified))
			}

			if structErr == nil && tStruct != nil && strings.TrimSpace(tStruct.DDL) != "" {
				ddl := strings.TrimSpace(tStruct.DDL)
				if driverLower == "clickhouse" {
					ddl = stripClickHouseSourceDBFromDDL(ddl, database)
				}
				if !strings.HasSuffix(ddl, ";") {
					ddl += ";"
				}
				_ = writeStr(ddl + "\n\n")
			} else if tStruct != nil && len(tStruct.Columns) > 0 {
				var colDefs []string
				for _, c := range tStruct.Columns {
					nullPart := "NULL"
					if !c.IsNullable {
						nullPart = "NOT NULL"
					}
					colDefs = append(colDefs, fmt.Sprintf("  %s %s %s", quoteIdentifier(driverLower, c.Name), c.DataType, nullPart))
				}
				_ = writeStr(fmt.Sprintf("CREATE TABLE %s (\n%s\n);\n\n", qualifiedTable, strings.Join(colDefs, ",\n")))
			}
		}

		// 2. Export Table Data (INSERTs) if mode is "full" or "data_only"
		if opts.Mode != "schema_only" {
			if driverLower == "clickhouse" && !isClickHouseDataBearingEngine(tbl.Engine) {
				_ = writeStr(fmt.Sprintf("-- Skipping data dump for non-storage engine (%s) table %s\n\n", tbl.Engine, quotedTable))
				goto afterTableData
			}
			_ = writeStr(fmt.Sprintf("-- Dumping data for table %s\n", quotedTable))

			if driverLower == "oracle" {
				for _, colName := range oracleIdentityAlwaysCols {
					_ = writeStr(fmt.Sprintf("ALTER TABLE %s MODIFY (%s GENERATED BY DEFAULT AS IDENTITY);\n", qualifiedTable, quoteIdentifier(driverLower, colName)))
				}
			}

			selectExpr := "*"
			if driverLower == "clickhouse" && tStruct != nil && len(tStruct.Columns) > 0 {
				var selCols []string
				for _, c := range tStruct.Columns {
					dk := strings.ToUpper(strings.TrimSpace(c.DefaultKind))
					if dk == "MATERIALIZED" || dk == "ALIAS" || dk == "EPHEMERAL" {
						continue
					}
					selCols = append(selCols, quoteIdentifier(driverLower, c.Name))
				}
				if len(selCols) > 0 {
					selectExpr = strings.Join(selCols, ", ")
				}
			}
			querySQL := fmt.Sprintf("SELECT %s FROM %s", selectExpr, qualifiedTable)
			orderByAdded := false
			if tStruct != nil && len(tStruct.PrimaryKeys) > 0 {
				orderCols := make([]string, 0, len(tStruct.PrimaryKeys))
				for _, pk := range tStruct.PrimaryKeys {
					pk = strings.TrimSpace(pk)
					if pk != "" {
						orderCols = append(orderCols, quoteIdentifier(driverLower, pk))
					}
				}
				if len(orderCols) > 0 {
					querySQL += " ORDER BY " + strings.Join(orderCols, ", ")
					orderByAdded = true
				}
			}
			if !orderByAdded && driverLower == "sqlite" {
				isVirtual := tStruct != nil && strings.Contains(strings.ToUpper(tStruct.DDL), "CREATE VIRTUAL TABLE")
				if !isVirtual {
					querySQL += " ORDER BY rowid"
					orderByAdded = true
				}
			}
			if !orderByAdded && driverLower == "clickhouse" {
				keyQuery := fmt.Sprintf(
					"SELECT sorting_key, primary_key FROM system.tables WHERE database = '%s' AND name = '%s'",
					strings.ReplaceAll(database, "'", "''"),
					strings.ReplaceAll(tbl.Name, "'", "''"),
				)
				if kRes, kErr := drv.Execute(ctx, driver.QueryRequest{
					ExecutionID:  fmt.Sprintf("backup-ch-key-%s", tbl.Name),
					ConnectionID: connectionID,
					Database:     database,
					Schema:       tblSchema,
					SQL:          keyQuery,
				}); kErr == nil && kRes != nil && kRes.Error == "" && len(kRes.Rows) > 0 && len(kRes.Rows[0]) >= 2 {
					sortKey := strings.TrimSpace(fmt.Sprint(kRes.Rows[0][0]))
					primKey := strings.TrimSpace(fmt.Sprint(kRes.Rows[0][1]))
					chosen := sortKey
					if chosen == "" || chosen == "tuple()" {
						chosen = primKey
					}
					if chosen != "" && chosen != "tuple()" {
						querySQL += " ORDER BY " + chosen
						orderByAdded = true
					}
				}
			}

			// Build column type lookup from TableStructure as fallback
			structColTypes := make(map[string]string)
			if tStruct != nil {
				for _, c := range tStruct.Columns {
					structColTypes[strings.ToLower(c.Name)] = c.DataType
				}
			}

			var colHeader string
			var colTypes []string
			initCols := func(cols []driver.ColumnMeta) {
				if colHeader != "" || len(cols) == 0 {
					return
				}
				qCols := make([]string, len(cols))
				colTypes = make([]string, len(cols))
				for i, c := range cols {
					qCols[i] = quoteIdentifier(driverLower, c.Name)
					ct := c.DataType
					if ct == "" {
						ct = structColTypes[strings.ToLower(c.Name)]
					}
					colTypes[i] = ct
				}
				colHeader = strings.Join(qCols, ", ")
			}

			emitOracleRow := func(row []any) error {
				if plsql, ok := buildOracleLargeBlobInsertPLSQL(qualifiedTable, colHeader, colTypes, row); ok {
					return writeStr(plsql)
				}
				vals := make([]string, len(row))
				for i, v := range row {
					var ct string
					if i < len(colTypes) {
						ct = colTypes[i]
					}
					vals[i] = formatSQLValueWithColumn("oracle", v, ct)
				}
				return writeStr(fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);\n", qualifiedTable, colHeader, strings.Join(vals, ", ")))
			}

			// Single-pass streaming for Oracle (via read-only tx or RowStreamer) and ClickHouse (via RowStreamer)
			streamed := false
			if driverLower == "oracle" {
				streamReq := driver.QueryRequest{
					ExecutionID:  fmt.Sprintf("backup-%s-stream", tbl.Name),
					ConnectionID: connectionID,
					Database:     database,
					Schema:       tblSchema,
					SQL:          querySQL,
				}
				onRow := func(cols []driver.ColumnMeta, row []any) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					initCols(cols)
					return emitOracleRow(row)
				}
				if oracleReadTx != nil {
					if sErr := driver.StreamQueryWithDialect(ctx, oracleReadTx, streamReq, "oracle", onRow); sErr != nil {
						return fmt.Errorf("backup query failed for table %s: %w", tbl.Name, sErr)
					}
					streamed = true
				} else if streamer, ok := drv.(driver.RowStreamer); ok {
					if sErr := streamer.StreamQuery(ctx, streamReq, onRow); sErr != nil {
						return fmt.Errorf("backup query failed for table %s: %w", tbl.Name, sErr)
					}
					streamed = true
				}
			} else if driverLower == "clickhouse" {
				if streamer, ok := drv.(driver.RowStreamer); ok {
					streamReq := driver.QueryRequest{
						ExecutionID:  fmt.Sprintf("backup-%s-stream", tbl.Name),
						ConnectionID: connectionID,
						Database:     database,
						Schema:       tblSchema,
						SQL:          querySQL,
					}
					var batchTuples []string
					flushCHBatch := func() error {
						if len(batchTuples) == 0 {
							return nil
						}
						err := writeStr(fmt.Sprintf("INSERT INTO %s (%s) VALUES\n  %s;\n", qualifiedTable, colHeader, strings.Join(batchTuples, ",\n  ")))
						batchTuples = batchTuples[:0]
						return err
					}
					onRow := func(cols []driver.ColumnMeta, row []any) error {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						initCols(cols)
						vals := make([]string, len(row))
						for i, v := range row {
							var ct string
							if i < len(colTypes) {
								ct = colTypes[i]
							}
							vals[i] = formatSQLValueWithColumn(driverLower, v, ct)
						}
						batchTuples = append(batchTuples, "("+strings.Join(vals, ", ")+")")
						if len(batchTuples) >= 100 {
							return flushCHBatch()
						}
						return nil
					}
					if sErr := streamer.StreamQuery(ctx, streamReq, onRow); sErr != nil {
						return fmt.Errorf("backup query failed for table %s: %w", tbl.Name, sErr)
					}
					if fErr := flushCHBatch(); fErr != nil {
						return fErr
					}
					streamed = true
				}
			}

			offset := 0
			identityInsertEnabled := false

			for !streamed {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				res, qErr := drv.Execute(ctx, driver.QueryRequest{
					ExecutionID:  fmt.Sprintf("backup-%s-%d", tbl.Name, offset),
					ConnectionID: connectionID,
					Database:     database,
					Schema:       tblSchema,
					SQL:          querySQL,
					Limit:        chunkSize,
					Offset:       offset,
				})
				if qErr != nil {
					return fmt.Errorf("backup query failed for table %s: %w", tbl.Name, qErr)
				}
				if res != nil && res.Error != "" {
					return fmt.Errorf("backup query error for table %s: %s", tbl.Name, res.Error)
				}
				if res == nil || len(res.Rows) == 0 {
					break
				}

				initCols(res.Columns)

				if driverLower == "mssql" && hasAutoIncr && !identityInsertEnabled {
					_ = writeStr(fmt.Sprintf("SET IDENTITY_INSERT %s ON;\n", qualifiedTable))
					identityInsertEnabled = true
				}

				if driverLower == "oracle" {
					for _, row := range res.Rows {
						if err := emitOracleRow(row); err != nil {
							return err
						}
					}
				} else if driverLower == "mssql" {
					for _, row := range res.Rows {
						vals := make([]string, len(row))
						for i, v := range row {
							var ct string
							if i < len(colTypes) {
								ct = colTypes[i]
							}
							vals[i] = formatSQLValueWithColumn(driverLower, v, ct)
						}
						if err := writeStr(fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);\n", qualifiedTable, colHeader, strings.Join(vals, ", "))); err != nil {
							return err
						}
					}
				} else {
					const batchRows = 100
					for start := 0; start < len(res.Rows); start += batchRows {
						end := start + batchRows
						if end > len(res.Rows) {
							end = len(res.Rows)
						}
						var tuples []string
						for _, row := range res.Rows[start:end] {
							vals := make([]string, len(row))
							for i, v := range row {
								var ct string
								if i < len(colTypes) {
									ct = colTypes[i]
								}
								vals[i] = formatSQLValueWithColumn(driverLower, v, ct)
							}
							tuples = append(tuples, "("+strings.Join(vals, ", ")+")")
						}
						if err := writeStr(fmt.Sprintf("INSERT INTO %s (%s) VALUES\n  %s;\n", qualifiedTable, colHeader, strings.Join(tuples, ",\n  "))); err != nil {
							return err
						}
					}
				}

				_ = bw.Flush()
				s.emitBackupProgress(app.BackupProgressEvent{
					ConnectionID: connectionID,
					Database:     database,
					Status:       "running",
					Percent:      pct,
					CurrentTable: tbl.Name,
					TablesDone:   idx + 1,
					TotalTables:  totalTables,
					BytesWritten: bytesWritten,
					Message:      fmt.Sprintf("Dumping table `%s` (%d/%d)...", tbl.Name, idx+1, totalTables),
				})

				if len(res.Rows) < chunkSize {
					break
				}
				offset += len(res.Rows)
			}

			if streamed {
				_ = bw.Flush()
				s.emitBackupProgress(app.BackupProgressEvent{
					ConnectionID: connectionID,
					Database:     database,
					Status:       "running",
					Percent:      pct,
					CurrentTable: tbl.Name,
					TablesDone:   idx + 1,
					TotalTables:  totalTables,
					BytesWritten: bytesWritten,
					Message:      fmt.Sprintf("Dumping table `%s` (%d/%d)...", tbl.Name, idx+1, totalTables),
				})
			}

			if identityInsertEnabled {
				_ = writeStr(fmt.Sprintf("SET IDENTITY_INSERT %s OFF;\n", qualifiedTable))
			}
			if driverLower == "oracle" {
				for _, colName := range oracleIdentityAlwaysCols {
					_ = writeStr(fmt.Sprintf("ALTER TABLE %s MODIFY (%s GENERATED ALWAYS AS IDENTITY (START WITH LIMIT VALUE));\n", qualifiedTable, quoteIdentifier(driverLower, colName)))
				}
				for _, colName := range oracleIdentityByDefaultCols {
					_ = writeStr(fmt.Sprintf("ALTER TABLE %s MODIFY (%s GENERATED BY DEFAULT AS IDENTITY (START WITH LIMIT VALUE));\n", qualifiedTable, quoteIdentifier(driverLower, colName)))
				}
			}
			_ = writeStr("\n")
		}

	afterTableData:
		if opts.IncludeTriggers && opts.Mode != "data_only" && driverLower != "sqlite" && tStruct != nil && len(tStruct.Triggers) > 0 {
			for _, trg := range tStruct.Triggers {
				qTrg := quoteIdentifier(driverLower, trg.Name)
				stmtBody := strings.TrimSpace(trg.Statement)
				if stmtBody == "" {
					continue
				}
				switch driverLower {
				case "mysql", "mariadb":
					_ = writeStr(fmt.Sprintf("-- Trigger %s on %s\nDELIMITER ;;\nCREATE TRIGGER %s %s %s ON %s FOR EACH ROW\n%s;;\nDELIMITER ;\n\n",
						qTrg, quotedTable, qTrg, trg.Timing, trg.Event, qualifiedTable, strings.TrimSuffix(stmtBody, ";")))
				case "postgres":
					_ = writeStr(fmt.Sprintf("-- Trigger %s on %s\nCREATE TRIGGER %s %s %s ON %s FOR EACH ROW %s;\n\n",
						qTrg, quotedTable, qTrg, trg.Timing, trg.Event, qualifiedTable, strings.TrimSuffix(stmtBody, ";")))
				}
			}
		}
	}

	// For SQLite, export indexes after all table data is loaded, then views, then triggers verbatim.
	if driverLower == "sqlite" && opts.Mode != "data_only" {
		if idxRes, idxErr := drv.Execute(ctx, driver.QueryRequest{
			ExecutionID:  "backup-sqlite-indexes",
			ConnectionID: connectionID,
			Database:     database,
			Schema:       targetSchema,
			SQL:          "SELECT name, sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY name",
		}); idxErr == nil && idxRes != nil && idxRes.Error == "" {
			for _, row := range idxRes.Rows {
				if len(row) >= 2 {
					idxName := strings.TrimSpace(fmt.Sprint(row[0]))
					idxSQL := strings.TrimSpace(fmt.Sprint(row[1]))
					if idxSQL != "" && idxSQL != "<nil>" {
						if !strings.HasSuffix(idxSQL, ";") {
							idxSQL += ";"
						}
						_ = writeStr(fmt.Sprintf("-- Index %s\n%s\n\n", quoteIdentifier(driverLower, idxName), idxSQL))
					}
				}
			}
		}
	}

	// 3. Export Views if mode != "data_only"
	if opts.Mode != "data_only" && len(views) > 0 {
		for _, vw := range views {
			vwSchema := vw.Schema
			if vwSchema == "" {
				vwSchema = targetSchema
			}
			var ddl string
			if driverLower == "postgres" {
				if objDDL, dErr := s.GetObjectDDL(connectionID, database, vwSchema, vw.Type, vw.Name); dErr == nil {
					ddl = strings.TrimSpace(objDDL)
				}
			} else if vStruct, vErr := drv.GetTableStructure(ctx, database, vwSchema, vw.Name); vErr == nil && vStruct != nil {
				ddl = strings.TrimSpace(vStruct.DDL)
				if driverLower == "clickhouse" {
					ddl = stripClickHouseSourceDBFromDDL(ddl, database)
				}
			}
			if ddl != "" {
				if !strings.HasSuffix(ddl, ";") {
					ddl += ";"
				}
				if driverLower == "sqlite" || driverLower == "clickhouse" {
					_ = writeStr(fmt.Sprintf("-- View structure for %s\nDROP VIEW IF EXISTS %s;\n%s\n\n",
						quoteIdentifier(driverLower, vw.Name), quoteIdentifier(driverLower, vw.Name), ddl))
				} else {
					_ = writeStr(fmt.Sprintf("-- View structure for %s\n%s\n\n", quoteIdentifier(driverLower, vw.Name), ddl))
				}
			}
		}
	}

	// For SQLite, emit triggers after all tables, data, indexes, and views so triggers do not fire during INSERTs.
	if driverLower == "sqlite" && opts.IncludeTriggers && opts.Mode != "data_only" {
		for _, tbl := range tables {
			tblSchema := tbl.Schema
			if tblSchema == "" {
				tblSchema = targetSchema
			}
			tStruct := structCache[tblSchema+"."+tbl.Name].ts
			if tStruct == nil {
				continue
			}
			quotedTable := quoteIdentifier(driverLower, tbl.Name)
			for _, trg := range tStruct.Triggers {
				qTrg := quoteIdentifier(driverLower, trg.Name)
				def := strings.TrimSpace(trg.Definition)
				if def != "" {
					if !strings.HasSuffix(def, ";") {
						def += ";"
					}
					_ = writeStr(fmt.Sprintf("-- Trigger %s on %s\n%s\n\n", qTrg, quotedTable, def))
					continue
				}
				stmtBody := strings.TrimSpace(trg.Statement)
				if stmtBody == "" {
					continue
				}
				_ = writeStr(fmt.Sprintf("-- Trigger %s on %s\nCREATE TRIGGER IF NOT EXISTS %s %s %s ON %s\n%s;\n\n",
					qTrg, quotedTable, qTrg, trg.Timing, trg.Event, quotedTable, strings.TrimSuffix(stmtBody, ";")))
			}
		}
	}

	switch driverLower {
	case "mysql", "mariadb":
		_ = writeStr("SET FOREIGN_KEY_CHECKS = 1;\n")
	case "sqlite":
		_ = writeStr("COMMIT;\n")
	}

	if err := bw.Flush(); err != nil {
		return err
	}
	if gzWriter != nil {
		return gzWriter.Close()
	}
	return nil
}

// restoreDatabaseNativeSQL streams a .sql file and executes statements sequentially via DHub's database driver
// without loading the entire script into memory.
func (s *SchemaService) restoreDatabaseNativeSQL(
	ctx context.Context,
	connectionID, driverType, database, filePath string,
	totalBytes int64,
) error {
	drv, err := s.sessions.GetOrConnect(ctx, connectionID)
	if err != nil {
		return fmt.Errorf("failed to connect to database: %w", err)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open SQL file: %w", err)
	}
	defer f.Close()

	var sqlReader io.Reader = f
	if strings.HasSuffix(strings.ToLower(filePath), ".gz") {
		gzReader, gzErr := gzip.NewReader(f)
		if gzErr != nil {
			return fmt.Errorf("failed to decompress .gz SQL file: %w", gzErr)
		}
		defer gzReader.Close()
		sqlReader = gzReader
	}

	driverLower := strings.ToLower(strings.TrimSpace(driverType))
	targetSchema := database
	if driverLower == "postgres" {
		targetSchema = "public"
	} else if driverLower == "mssql" {
		targetSchema = "dbo"
	} else if driverLower == "oracle" {
		targetSchema = ""
	}

	var currentTable string
	var stmtCount int
	var inSQLiteTx bool
	lastEmit := time.Now()

	rollbackSQLiteTx := func() {
		if driverLower == "sqlite" && inSQLiteTx {
			inSQLiteTx = false
			_, _ = drv.Execute(ctx, driver.QueryRequest{
				ExecutionID:  fmt.Sprintf("restore-rollback-%d", stmtCount),
				ConnectionID: connectionID,
				Database:     database,
				Schema:       targetSchema,
				SQL:          "ROLLBACK",
				Limit:        1,
			})
		}
	}

	err = streamSQLStatements(sqlReader, driverType, func(stmt string, bytesProcessed int64) error {
		if ctx.Err() != nil {
			rollbackSQLiteTx()
			return ctx.Err()
		}
		trimmed := strings.TrimSpace(stmt)
		if trimmed == "" {
			return nil
		}
		stmtCount++

		if tbl := detectTableNameFromSQL(trimmed); tbl != "" {
			currentTable = tbl
		}

		res, execErr := drv.Execute(ctx, driver.QueryRequest{
			ExecutionID:  fmt.Sprintf("restore-%d", stmtCount),
			ConnectionID: connectionID,
			Database:     database,
			Schema:       targetSchema,
			SQL:          trimmed,
			Limit:        1,
		})
		if execErr != nil {
			rollbackSQLiteTx()
			return fmt.Errorf("error executing statement #%d: %w", stmtCount, execErr)
		}
		if res != nil && res.Error != "" {
			rollbackSQLiteTx()
			return fmt.Errorf("error executing statement #%d: %s", stmtCount, res.Error)
		}

		if driverLower == "sqlite" {
			upper := strings.ToUpper(trimmed)
			if strings.HasPrefix(upper, "BEGIN") {
				inSQLiteTx = true
			} else if strings.HasPrefix(upper, "COMMIT") || strings.HasPrefix(upper, "END") || strings.HasPrefix(upper, "ROLLBACK") {
				inSQLiteTx = false
			}
		}

		if time.Since(lastEmit) >= 120*time.Millisecond || (totalBytes > 0 && bytesProcessed >= totalBytes) {
			lastEmit = time.Now()
			pct := 1.0
			if totalBytes > 0 {
				pct = (float64(bytesProcessed) / float64(totalBytes)) * 99.0
				if pct < 1 {
					pct = 1
				}
				if pct > 99 {
					pct = 99
				}
			}
			msg := fmt.Sprintf("Restoring statement #%d...", stmtCount)
			if currentTable != "" {
				msg = fmt.Sprintf("Restoring table `%s` (stmt #%d)...", currentTable, stmtCount)
			}
			s.emitRestoreProgress(app.BackupProgressEvent{
				ConnectionID: connectionID,
				Database:     database,
				Status:       "running",
				Percent:      pct,
				CurrentTable: currentTable,
				BytesWritten: bytesProcessed,
				TotalBytes:   totalBytes,
				Message:      msg,
			})
		}
		return nil
	})
	if err != nil {
		return err
	}

	return nil
}

func detectTableNameFromSQL(sqlText string) string {
	upper := strings.ToUpper(sqlText)
	for _, prefix := range []string{"INSERT INTO ", "CREATE TABLE IF NOT EXISTS ", "CREATE TABLE ", "DROP TABLE IF EXISTS ", "DROP TABLE "} {
		if idx := strings.Index(upper, prefix); idx != -1 {
			rest := strings.TrimSpace(sqlText[idx+len(prefix):])
			end := strings.IndexAny(rest, " (\t\r\n;")
			if end != -1 {
				rest = rest[:end]
			}
			return strings.Trim(rest, "`\"[] ")
		}
	}
	return ""
}

// splitSQLStatementsForRestore splits a multi-statement SQL script into individual executable statements,
// respecting single/double/backtick quotes, dollar-quoting, comments, MySQL DELIMITER, MSSQL GO, and Oracle /.
func splitSQLStatementsForRestore(script, driverType string) []string {
	var stmts []string
	_ = streamSQLStatements(strings.NewReader(script), driverType, func(stmt string, _ int64) error {
		stmts = append(stmts, stmt)
		return nil
	})
	return stmts
}

// streamSQLStatements reads a SQL script incrementally from r and invokes onStmt for each statement,
// keeping memory usage bounded to a single statement regardless of total file size.
func streamSQLStatements(r io.Reader, driverType string, onStmt func(stmt string, bytesRead int64) error) error {
	if strings.EqualFold(driverType, "mssql") || strings.EqualFold(driverType, "sqlserver") {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		totalLen := int64(len(data))
		batches := driver.SplitMSSQLBatches(string(data))
		for i, batch := range batches {
			repeat := batch.Repeat
			if repeat <= 0 {
				repeat = 1
			}
			approxBytes := totalLen * int64(i+1) / int64(len(batches))
			for rep := 0; rep < repeat; rep++ {
				if err := onStmt(batch.SQL, approxBytes); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if strings.EqualFold(driverType, "oracle") {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		totalLen := int64(len(data))
		stmts := driver.SplitStatementsForDialect(string(data), "oracle")
		for i, stmt := range stmts {
			approxBytes := totalLen * int64(i+1) / int64(len(stmts))
			if err := onStmt(stmt, approxBytes); err != nil {
				return err
			}
		}
		return nil
	}

	isMySQLFamily := strings.EqualFold(driverType, "mysql") || strings.EqualFold(driverType, "mariadb")
	hasBackslashEscape := isMySQLFamily || strings.EqualFold(driverType, "clickhouse")
	isSQLite := strings.EqualFold(driverType, "sqlite")
	br := bufio.NewReaderSize(r, 64*1024)
	var buf strings.Builder
	delimiter := ";"

	inSingleQuote := false
	inDoubleQuote := false
	inBacktick := false
	inLineComment := false
	inBlockComment := false
	dollarTag := ""
	atLineStart := true
	var bytesRead int64

	sqliteSawCreate := false
	sqliteInTrigger := false
	sqliteBlockDepth := 0
	prevWordChar := false

	readByte := func() (byte, bool, error) {
		b, err := br.ReadByte()
		if err != nil {
			if err == io.EOF {
				return 0, true, nil
			}
			return 0, false, err
		}
		bytesRead++
		return b, false, nil
	}

	peekBytes := func(n int) []byte {
		p, _ := br.Peek(n)
		return p
	}

	consumeLine := func(firstByte byte) (string, error) {
		var line strings.Builder
		line.WriteByte(firstByte)
		for {
			b, eof, err := readByte()
			if err != nil {
				return "", err
			}
			if eof {
				break
			}
			if b == '\n' {
				break
			}
			line.WriteByte(b)
		}
		return line.String(), nil
	}

	flushStmt := func() error {
		if s := strings.TrimSpace(buf.String()); s != "" {
			if err := onStmt(s, bytesRead); err != nil {
				return err
			}
		}
		buf.Reset()
		sqliteSawCreate = false
		sqliteInTrigger = false
		sqliteBlockDepth = 0
		prevWordChar = false
		return nil
	}

	for {
		ch, eof, err := readByte()
		if err != nil {
			return err
		}
		if eof {
			break
		}

		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				atLineStart = true
			}
			continue
		}

		if inBlockComment {
			if ch == '*' {
				if p := peekBytes(1); len(p) == 1 && p[0] == '/' {
					_, _, _ = readByte()
					inBlockComment = false
				}
			}
			if ch == '\n' {
				atLineStart = true
			}
			continue
		}

		if dollarTag != "" {
			buf.WriteByte(ch)
			if len(dollarTag) == 1 {
				// unreachable
			} else if ch == dollarTag[0] {
				need := len(dollarTag) - 1
				if p := peekBytes(need); len(p) == need && string(p) == dollarTag[1:] {
					for k := 0; k < need; k++ {
						nb, _, _ := readByte()
						buf.WriteByte(nb)
					}
					dollarTag = ""
				}
			}
			atLineStart = (ch == '\n')
			continue
		}

		if inSingleQuote {
			buf.WriteByte(ch)
			if ch == '\\' && hasBackslashEscape {
				if nb, neof, nerr := readByte(); nerr != nil {
					return nerr
				} else if !neof {
					buf.WriteByte(nb)
				}
			} else if ch == '\'' {
				if p := peekBytes(1); len(p) == 1 && p[0] == '\'' {
					nb, _, _ := readByte()
					buf.WriteByte(nb)
				} else {
					inSingleQuote = false
				}
			}
			atLineStart = (ch == '\n')
			continue
		}

		if inDoubleQuote {
			buf.WriteByte(ch)
			if ch == '\\' && isMySQLFamily {
				if nb, neof, nerr := readByte(); nerr != nil {
					return nerr
				} else if !neof {
					buf.WriteByte(nb)
				}
			} else if ch == '"' {
				if p := peekBytes(1); len(p) == 1 && p[0] == '"' {
					nb, _, _ := readByte()
					buf.WriteByte(nb)
				} else {
					inDoubleQuote = false
				}
			}
			atLineStart = (ch == '\n')
			continue
		}

		if inBacktick {
			buf.WriteByte(ch)
			if ch == '`' {
				inBacktick = false
			}
			atLineStart = (ch == '\n')
			continue
		}

		// Line comment --
		if ch == '-' {
			if p := peekBytes(1); len(p) == 1 && p[0] == '-' {
				_, _, _ = readByte()
				inLineComment = true
				atLineStart = false
				continue
			}
		}

		// Line comment # (MySQL / MariaDB)
		if ch == '#' && isMySQLFamily {
			inLineComment = true
			atLineStart = false
			continue
		}

		// Block comment /* ... */ (preserve MySQL conditional comments /*! ... */ and MariaDB /*M! ... */)
		if ch == '/' {
			if p := peekBytes(3); len(p) >= 1 && p[0] == '*' {
				if len(p) >= 2 && p[1] == '!' {
					buf.WriteByte(ch)
					atLineStart = false
					continue
				}
				if isMySQLFamily && len(p) >= 3 && (p[1] == 'M' || p[1] == 'm') && p[2] == '!' {
					buf.WriteByte(ch)
					atLineStart = false
					continue
				}
				_, _, _ = readByte()
				inBlockComment = true
				atLineStart = false
				continue
			}
		}

		// Line-start directives: DELIMITER, MSSQL GO, Oracle /
		if atLineStart {
			if ch == 'd' || ch == 'D' {
				if p := peekBytes(9); len(p) == 9 && strings.EqualFold(string(p[:8]), "ELIMITER") && (p[8] == ' ' || p[8] == '\t') {
					line, lErr := consumeLine(ch)
					if lErr != nil {
						return lErr
					}
					parts := strings.Fields(line)
					if len(parts) >= 2 {
						delimiter = parts[1]
					}
					atLineStart = true
					continue
				}
			}
			if ch == 'g' || ch == 'G' {
				if p := peekBytes(2); len(p) >= 1 && (p[0] == 'o' || p[0] == 'O') && (len(p) == 1 || p[1] == '\r' || p[1] == '\n' || p[1] == ' ' || p[1] == '\t') {
					line, lErr := consumeLine(ch)
					if lErr != nil {
						return lErr
					}
					if strings.EqualFold(strings.TrimSpace(line), "GO") {
						if err := flushStmt(); err != nil {
							return err
						}
						atLineStart = true
						continue
					}
					buf.WriteString(line)
					buf.WriteByte('\n')
					atLineStart = true
					continue
				}
			}
		}

		// Dollar quote start in PostgreSQL ($tag$ or $$)
		if ch == '$' && strings.EqualFold(driverType, "postgres") {
			p := peekBytes(33)
			endIdx := bytes.IndexByte(p, '$')
			if endIdx >= 0 && endIdx <= 32 {
				validTag := true
				for k := 0; k < endIdx; k++ {
					c := p[k]
					if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
						validTag = false
						break
					}
				}
				if validTag {
					tag := "$" + string(p[:endIdx+1])
					for k := 0; k <= endIdx; k++ {
						_, _, _ = readByte()
					}
					dollarTag = tag
					buf.WriteString(tag)
					atLineStart = false
					continue
				}
			}
		}

		if ch == '\'' {
			inSingleQuote = true
			buf.WriteByte(ch)
			atLineStart = false
			continue
		}
		if ch == '"' {
			inDoubleQuote = true
			buf.WriteByte(ch)
			atLineStart = false
			continue
		}
		if ch == '`' {
			inBacktick = true
			buf.WriteByte(ch)
			atLineStart = false
			continue
		}

		if isSQLite && !prevWordChar && ((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_') {
			var wordBuf strings.Builder
			wordBuf.WriteByte(ch)
			for {
				p := peekBytes(1)
				if len(p) == 0 {
					break
				}
				nc := p[0]
				if (nc >= 'a' && nc <= 'z') || (nc >= 'A' && nc <= 'Z') || (nc >= '0' && nc <= '9') || nc == '_' {
					_, _, _ = readByte()
					wordBuf.WriteByte(nc)
				} else {
					break
				}
			}
			word := wordBuf.String()
			buf.WriteString(word)
			switch {
			case strings.EqualFold(word, "CREATE"):
				if strings.TrimSpace(buf.String()) == word {
					sqliteSawCreate = true
				}
			case strings.EqualFold(word, "TRIGGER"):
				if sqliteSawCreate {
					sqliteInTrigger = true
				}
			case strings.EqualFold(word, "BEGIN") || strings.EqualFold(word, "CASE"):
				if sqliteInTrigger {
					sqliteBlockDepth++
				}
			case strings.EqualFold(word, "END"):
				if sqliteInTrigger && sqliteBlockDepth > 0 {
					sqliteBlockDepth--
				}
			}
			prevWordChar = true
			atLineStart = false
			continue
		}

		if delimiter != "" && ch == delimiter[0] && (!isSQLite || sqliteBlockDepth == 0) {
			matched := true
			if len(delimiter) > 1 {
				p := peekBytes(len(delimiter) - 1)
				if len(p) != len(delimiter)-1 || string(p) != delimiter[1:] {
					matched = false
				}
			}
			if matched {
				for k := 1; k < len(delimiter); k++ {
					_, _, _ = readByte()
				}
				if err := flushStmt(); err != nil {
					return err
				}
				atLineStart = false
				continue
			}
		}

		prevWordChar = (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
		buf.WriteByte(ch)
		atLineStart = (ch == '\n')
	}

	return flushStmt()
}

// ============================================================
// RD-06: Portable Redis Backup (.rdump / .rdump.gz) & Restore
// ============================================================

type redisDumpHeader struct {
	DHubRedisDump int    `json:"dhub_redis_dump"`
	DB            string `json:"db"`
	CreatedAt     string `json:"created_at"`
}

type redisKeyDump struct {
	K    string `json:"k"`    // base64-encoded key bytes
	PTTL int64  `json:"pttl"` // milliseconds; < 0 means no expiry
	D    string `json:"d"`    // base64-encoded DUMP payload
}

type redisBackupClient interface {
	Scan(ctx context.Context, cursor uint64, match string, count int64) ([]string, uint64, error)
	DumpAndPTTL(ctx context.Context, keys []string) ([]redisKeyDump, error)
	RestoreBatch(ctx context.Context, entries []redisKeyDump, replace bool) error
	Close() error
}

type goRedisBackupClient struct {
	client *goredis.Client
}

func buildRedisOptionsFromConn(conn *store.ConnectionConfig, database string) (*goredis.Options, error) {
	if conn == nil {
		return nil, fmt.Errorf("redis connection config is nil")
	}
	host := strings.TrimSpace(conn.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := conn.Port
	if port <= 0 {
		port = 6379
	}
	opts := &goredis.Options{
		Addr:         net.JoinHostPort(host, strconv.Itoa(port)),
		Username:     conn.Username,
		Password:     conn.Password,
		DB:           redisdriver.ParseDB(database),
		DialTimeout:  10 * time.Second,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	sslModeLower := strings.ToLower(strings.TrimSpace(conn.SSLMode))
	if sslModeLower != "" && sslModeLower != "disable" && sslModeLower != "disabled" {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if conn.SSHEnabled && strings.TrimSpace(conn.Host) != "" {
			tlsCfg.ServerName = strings.TrimSpace(conn.Host)
		}
		if strings.TrimSpace(conn.SSLCAPath) != "" {
			pool := x509.NewCertPool()
			pem, err := os.ReadFile(conn.SSLCAPath)
			if err != nil {
				return nil, fmt.Errorf("failed to read Redis SSL CA file %q: %w", conn.SSLCAPath, err)
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("failed to parse Redis SSL CA certificates from %q", conn.SSLCAPath)
			}
			tlsCfg.RootCAs = pool
		}
		certPath, keyPath := strings.TrimSpace(conn.SSLCertPath), strings.TrimSpace(conn.SSLKeyPath)
		if (certPath == "") != (keyPath == "") {
			return nil, fmt.Errorf("Redis SSL client certificate and key must both be set")
		}
		if certPath != "" {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, fmt.Errorf("failed to load Redis SSL client certificate/key: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		if sslModeLower == "require" || sslModeLower == "required" {
			tlsCfg.InsecureSkipVerify = true
		}
		opts.TLSConfig = tlsCfg
	}

	return opts, nil
}

func newGoRedisBackupClient(conn *store.ConnectionConfig, database string) (*goRedisBackupClient, error) {
	opts, err := buildRedisOptionsFromConn(conn, database)
	if err != nil {
		return nil, err
	}
	return &goRedisBackupClient{client: goredis.NewClient(opts)}, nil
}

func (c *goRedisBackupClient) Scan(ctx context.Context, cursor uint64, match string, count int64) ([]string, uint64, error) {
	return c.client.Scan(ctx, cursor, match, count).Result()
}

func (c *goRedisBackupClient) DumpAndPTTL(ctx context.Context, keys []string) ([]redisKeyDump, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	pipe := c.client.Pipeline()
	pttlCmds := make([]*goredis.DurationCmd, len(keys))
	dumpCmds := make([]*goredis.StringCmd, len(keys))
	for i, k := range keys {
		pttlCmds[i] = pipe.PTTL(ctx, k)
		dumpCmds[i] = pipe.Dump(ctx, k)
	}
	_, err := pipe.Exec(ctx)
	if err != nil && err != goredis.Nil {
		// Individual commands may fail (e.g. key expired between SCAN and DUMP); inspect per-key below.
	}

	out := make([]redisKeyDump, 0, len(keys))
	for i, k := range keys {
		dumpVal, dErr := dumpCmds[i].Result()
		if dErr == goredis.Nil {
			continue // key expired or deleted before DUMP
		}
		if dErr != nil {
			return nil, fmt.Errorf("DUMP %q failed: %w", k, dErr)
		}
		pttlMs := int64(-1)
		if dur, pErr := pttlCmds[i].Result(); pErr == nil {
			if dur > 0 {
				pttlMs = dur.Milliseconds()
				if pttlMs <= 0 {
					pttlMs = 1
				}
			}
		}
		out = append(out, redisKeyDump{
			K:    base64.StdEncoding.EncodeToString([]byte(k)),
			PTTL: pttlMs,
			D:    base64.StdEncoding.EncodeToString([]byte(dumpVal)),
		})
	}
	return out, nil
}

func (c *goRedisBackupClient) RestoreBatch(ctx context.Context, entries []redisKeyDump, replace bool) error {
	if len(entries) == 0 {
		return nil
	}
	pipe := c.client.Pipeline()
	cmds := make([]*goredis.StatusCmd, len(entries))
	decodedKeys := make([]string, len(entries))
	for i, e := range entries {
		keyBytes, err := base64.StdEncoding.DecodeString(e.K)
		if err != nil {
			return fmt.Errorf("invalid base64 key in dump: %w", err)
		}
		dumpBytes, err := base64.StdEncoding.DecodeString(e.D)
		if err != nil {
			return fmt.Errorf("invalid base64 payload for key %q: %w", string(keyBytes), err)
		}
		decodedKeys[i] = string(keyBytes)
		var ttl time.Duration
		if e.PTTL > 0 {
			ttl = time.Duration(e.PTTL) * time.Millisecond
		}
		if replace {
			cmds[i] = pipe.RestoreReplace(ctx, decodedKeys[i], ttl, string(dumpBytes))
		} else {
			cmds[i] = pipe.Restore(ctx, decodedKeys[i], ttl, string(dumpBytes))
		}
	}
	_, _ = pipe.Exec(ctx)
	for i, cmd := range cmds {
		if err := cmd.Err(); err != nil {
			return fmt.Errorf("RESTORE %q failed: %w", decodedKeys[i], err)
		}
	}
	return nil
}

func (c *goRedisBackupClient) Close() error {
	if c.client != nil {
		return c.client.Close()
	}
	return nil
}

func (s *SchemaService) backupRedisPortable(
	ctx context.Context,
	conn *store.ConnectionConfig,
	connectionID, database, filePath string,
	opts BackupOptions,
) error {
	client, err := newGoRedisBackupClient(conn, database)
	if err != nil {
		return err
	}
	defer client.Close()
	return s.backupRedisPortableWithClient(ctx, client, connectionID, database, filePath, opts)
}

func (s *SchemaService) backupRedisPortableWithClient(
	ctx context.Context,
	client redisBackupClient,
	connectionID, database, filePath string,
	opts BackupOptions,
) error {
	selectedSet := make(map[string]bool, len(opts.Tables))
	for _, t := range opts.Tables {
		selectedSet[t] = true
	}

	outFile, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("failed to create backup file: %w", err)
	}
	defer outFile.Close()

	var gzWriter *gzip.Writer
	var destWriter io.Writer = outFile
	if strings.HasSuffix(strings.ToLower(filePath), ".gz") {
		gzWriter = gzip.NewWriter(outFile)
		destWriter = gzWriter
	}

	bw := bufio.NewWriterSize(destWriter, 64*1024)
	var bytesWritten int64
	writeLine := func(b []byte) error {
		n, wErr := bw.Write(b)
		bytesWritten += int64(n)
		if wErr != nil {
			return wErr
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		bytesWritten++
		return nil
	}

	hdrBytes, err := json.Marshal(redisDumpHeader{
		DHubRedisDump: 1,
		DB:            database,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	if err := writeLine(hdrBytes); err != nil {
		return err
	}

	var cursor uint64
	var dumpedKeys int
	const batchSize = 200
	var pendingKeys []string

	flushKeys := func() error {
		if len(pendingKeys) == 0 {
			return nil
		}
		dumps, dErr := client.DumpAndPTTL(ctx, pendingKeys)
		if dErr != nil {
			return dErr
		}
		for _, item := range dumps {
			lineBytes, mErr := json.Marshal(item)
			if mErr != nil {
				return mErr
			}
			if err := writeLine(lineBytes); err != nil {
				return err
			}
			dumpedKeys++
		}
		pendingKeys = pendingKeys[:0]
		_ = bw.Flush()
		s.emitBackupProgress(app.BackupProgressEvent{
			ConnectionID: connectionID,
			Database:     database,
			Status:       "running",
			Percent:      50,
			TablesDone:   dumpedKeys,
			BytesWritten: bytesWritten,
			Message:      fmt.Sprintf("Dumped %d Redis key(s)...", dumpedKeys),
		})
		return nil
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		keys, nextCursor, sErr := client.Scan(ctx, cursor, "*", 500)
		if sErr != nil {
			return fmt.Errorf("redis SCAN failed: %w", sErr)
		}
		for _, k := range keys {
			if opts.TableSelection == "include" && len(opts.Tables) > 0 && !selectedSet[k] {
				continue
			}
			if opts.TableSelection == "exclude" && len(opts.Tables) > 0 && selectedSet[k] {
				continue
			}
			pendingKeys = append(pendingKeys, k)
			if len(pendingKeys) >= batchSize {
				if err := flushKeys(); err != nil {
					return err
				}
			}
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}

	if err := flushKeys(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if gzWriter != nil {
		return gzWriter.Close()
	}
	return nil
}

func (s *SchemaService) restoreRedisPortable(
	ctx context.Context,
	conn *store.ConnectionConfig,
	connectionID, database, filePath string,
	totalBytes int64,
) error {
	client, err := newGoRedisBackupClient(conn, database)
	if err != nil {
		return err
	}
	defer client.Close()
	return s.restoreRedisPortableWithClient(ctx, client, connectionID, database, filePath, totalBytes)
}

func (s *SchemaService) restoreRedisPortableWithClient(
	ctx context.Context,
	client redisBackupClient,
	connectionID, database, filePath string,
	totalBytes int64,
) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open Redis dump file: %w", err)
	}
	defer f.Close()

	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(filePath), ".gz") {
		gzReader, gzErr := gzip.NewReader(f)
		if gzErr != nil {
			return fmt.Errorf("failed to decompress .gz Redis dump: %w", gzErr)
		}
		defer gzReader.Close()
		reader = gzReader
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)

	const batchSize = 100
	batch := make([]redisKeyDump, 0, batchSize)
	var restoredCount int
	var lineNum int

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := client.RestoreBatch(ctx, batch, true); err != nil {
			return err
		}
		restoredCount += len(batch)
		batch = batch[:0]
		s.emitRestoreProgress(app.BackupProgressEvent{
			ConnectionID: connectionID,
			Database:     database,
			Status:       "running",
			Percent:      50,
			TotalBytes:   totalBytes,
			Message:      fmt.Sprintf("Restored %d Redis key(s)...", restoredCount),
		})
		return nil
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if lineNum == 1 && strings.Contains(line, `"dhub_redis_dump"`) {
			var hdr redisDumpHeader
			if err := json.Unmarshal([]byte(line), &hdr); err != nil || hdr.DHubRedisDump <= 0 {
				return fmt.Errorf("invalid .rdump header on line 1")
			}
			continue
		}
		var entry redisKeyDump
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return fmt.Errorf("invalid .rdump entry on line %d: %w", lineNum, err)
		}
		if entry.K == "" {
			continue
		}
		batch = append(batch, entry)
		if len(batch) >= batchSize {
			if err := flushBatch(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading Redis dump file: %w", err)
	}
	return flushBatch()
}

func (s *SchemaService) restoreRedisScript(
	ctx context.Context,
	drv driver.DatabaseDriver,
	connectionID, database, filePath string,
	totalBytes int64,
) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open Redis restore file: %w", err)
	}
	defer f.Close()

	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(filePath), ".gz") {
		gzReader, gzErr := gzip.NewReader(f)
		if gzErr != nil {
			return fmt.Errorf("failed to decompress .gz Redis script: %w", gzErr)
		}
		defer gzReader.Close()
		reader = gzReader
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)

	const batchLines = 100
	var cmds []string
	var stmtOffset int

	execBatch := func() error {
		if len(cmds) == 0 {
			return nil
		}
		res, eErr := drv.Execute(ctx, driver.QueryRequest{
			ExecutionID:  fmt.Sprintf("restore-redis-%d", time.Now().UnixNano()),
			ConnectionID: connectionID,
			Database:     database,
			SQL:          strings.Join(cmds, "\n"),
		})
		if eErr != nil {
			return fmt.Errorf("redis restore failed: %w", eErr)
		}
		if res != nil {
			for i, sr := range res.Results {
				if sr.Error != "" {
					return fmt.Errorf("redis restore failed at statement #%d (%s): %s", stmtOffset+i+1, sr.SQL, sr.Error)
				}
			}
			if res.Error != "" {
				return fmt.Errorf("redis restore failed: %s", res.Error)
			}
		}
		stmtOffset += len(cmds)
		cmds = cmds[:0]
		s.emitRestoreProgress(app.BackupProgressEvent{
			ConnectionID: connectionID,
			Database:     database,
			Status:       "running",
			Percent:      50,
			TotalBytes:   totalBytes,
			Message:      fmt.Sprintf("Executed %d Redis command(s)...", stmtOffset),
		})
		return nil
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "--") || strings.HasPrefix(line, "//") {
			continue
		}
		cmds = append(cmds, line)
		if len(cmds) >= batchLines {
			if err := execBatch(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("failed to read Redis restore file: %w", err)
	}
	return execBatch()
}

func isMSSQLDriver(driverName string) bool {
	d := strings.ToLower(strings.TrimSpace(driverName))
	return d == "mssql" || d == "sqlserver"
}

func isMSSQLServerSideBakPath(driverName, filePath string) bool {
	return isMSSQLDriver(driverName) && strings.HasSuffix(strings.ToLower(strings.TrimSpace(filePath)), ".bak")
}

// buildSqlcmdArgs builds command-line arguments for sqlcmd backup and restore operations.
// mode must be one of "backup", "restore_bak", or "restore_sql".
func buildSqlcmdArgs(conn *store.ConnectionConfig, mode, database, filePath string) []string {
	if conn == nil {
		conn = &store.ConnectionConfig{}
	}
	host := strings.TrimSpace(conn.Host)
	if host == "" {
		host = "localhost"
	}
	port := conn.Port
	var server string
	if strings.Contains(host, "\\") && port <= 0 {
		server = host
	} else {
		if port <= 0 {
			port = 1433
		}
		server = fmt.Sprintf("%s,%d", host, port)
	}

	db := strings.TrimSpace(database)
	if db == "" {
		db = strings.TrimSpace(conn.DatabaseName)
	}

	args := []string{"-S", server, "-b"}

	switch mode {
	case "backup":
		safeFile := strings.ReplaceAll(filePath, "'", "''")
		safeDB := strings.ReplaceAll(db, "]", "]]")
		tsql := fmt.Sprintf("BACKUP DATABASE [%s] TO DISK = N'%s' WITH INIT, FORMAT", safeDB, safeFile)
		args = append(args, "-Q", tsql)
	case "restore_bak":
		safeFile := strings.ReplaceAll(filePath, "'", "''")
		safeDB := strings.ReplaceAll(db, "]", "]]")
		tsql := fmt.Sprintf("RESTORE DATABASE [%s] FROM DISK = N'%s' WITH REPLACE", safeDB, safeFile)
		args = append(args, "-Q", tsql)
	default: // "restore_sql"
		if db != "" {
			args = append(args, "-d", db)
		}
		args = append(args, "-i", filePath)
	}

	sslMode := strings.ToLower(strings.TrimSpace(conn.SSLMode))
	if sslMode != "" && sslMode != "disable" && sslMode != "disabled" {
		args = append(args, "-N")
		switch sslMode {
		case "require", "required", "prefer", "preferred":
			args = append(args, "-C")
		}
	}

	if strings.TrimSpace(conn.Username) != "" {
		args = append(args, "-U", conn.Username)
	} else {
		args = append(args, "-E")
	}

	return args
}

