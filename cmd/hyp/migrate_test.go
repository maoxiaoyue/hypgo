package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestResolveMigrateDialect：方言依 --dialect → 設定的 driver → 快照 → postgres 決定。
// 先前沒給 --dialect 一律 postgres：driver 是 mysql 的專案拿到 PostgreSQL 的 SQL，快照也記成 postgres
func TestResolveMigrateDialect(t *testing.T) {
	cases := []struct {
		name                   string
		flag, driver, snapshot string
		ignore                 bool
		want, why, errHas      string
	}{
		{name: "config driver", driver: "mysql", want: "mysql", why: "config/config.yaml"},
		{name: "config driver tidb", driver: "TiDB", want: "mysql"},
		{name: "config wins over the snapshot", driver: "mysql", snapshot: "postgres", want: "mysql"},
		{name: "snapshot when the config says nothing", snapshot: "mysql", want: "mysql", why: "snapshot"},
		{name: "default", want: "postgres", why: "default"},
		{name: "flag", flag: "MySQL", want: "mysql", why: "--dialect"},
		{name: "flag tidb", flag: "tidb", want: "mysql"},
		{name: "flag agrees with the config", flag: "pg", driver: "postgres", want: "postgres"},
		{name: "flag wins over the snapshot", flag: "mysql", snapshot: "postgres", want: "mysql"},
		{name: "flag against the config", flag: "mysql", driver: "postgres", errHas: "Choose one"},
		{name: "flag against the config, ignored", flag: "mysql", driver: "postgres", ignore: true, want: "mysql", why: "ignored"},
		{name: "unknown flag", flag: "oracle", errHas: "unsupported dialect"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, why, err := resolveMigrateDialect(tc.flag, tc.driver, "database.driver in config/config.yaml", tc.snapshot, tc.ignore)
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("err = %v, want %q", err, tc.errHas)
				}
				return
			}
			if err != nil || got != tc.want || !strings.Contains(why, tc.why) {
				t.Errorf("= %q, %q, %v; want %q with %q", got, why, err, tc.want, tc.why)
			}
		})
	}

	// 不符時的錯誤要讓人看得出兩邊各是什麼、有哪些選擇
	_, _, err := resolveMigrateDialect("mysql", "postgres", "database.driver in config/config.yaml", "", false)
	for _, want := range []string{"mysql", "postgres", "config/config.yaml", "drop --dialect", "set database.driver to mysql", "--ignore-config-driver", "nothing was written"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("mismatch error lacks %q:\n%v", want, err)
		}
	}
}

// TestProjectDatabaseDriver：讀專案設定的 database.driver，環境變數優先；認不得的值當成沒設定
func TestProjectDatabaseDriver(t *testing.T) {
	root := airulesProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	if d, _ := projectDatabaseDriver(root); d != "" {
		t.Errorf("no config: driver = %q", d)
	}
	writeGenFile(t, root, "config/config.yaml", "database:\n  driver: mysql\n")
	if d, src := projectDatabaseDriver(root); d != "mysql" || !strings.Contains(src, "config/config.yaml") {
		t.Errorf("= %q, %q", d, src)
	}
	t.Setenv("HYPGO_DATABASE_DRIVER", "postgres")
	if d, src := projectDatabaseDriver(root); d != "postgres" || !strings.Contains(src, "HYPGO_DATABASE_DRIVER") {
		t.Errorf("env should win: %q, %q", d, src)
	}
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeGenFile(t, root, "config/config.yaml", "database:\n  driver: sqlite\n")
	if d, _ := projectDatabaseDriver(root); d != "" {
		t.Errorf("unknown driver should count as unset, got %q", d)
	}
	writeGenFile(t, root, "config/config.yaml", "database:\n  driver: \"\"\n")
	if d, _ := projectDatabaseDriver(root); d != "" {
		t.Errorf("empty driver: %q", d)
	}
}

func migrateUps(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	return files
}

// TestMigrateFollowsConfigDriver：沒給 --dialect 時用設定檔的 driver；給了不同的要回錯。
// 先前 driver: mysql 的專案跑 hyp migrate diff 得到 BIGSERIAL、雙引號、BEGIN/COMMIT，快照記成 postgres
func TestMigrateFollowsConfigDriver(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeWidgetModel(t, "Code string `bun:\"code\"`", true)
	writeGenFile(t, ".", "config/config.yaml", "database:\n  driver: mysql\n")

	// 不符：回錯、不寫檔
	err := runHyp(t, "migrate", "diff", "-d", "postgres")
	if err == nil || !strings.Contains(err.Error(), "Choose one") {
		t.Fatalf("--dialect postgres against driver mysql: %v", err)
	}
	if exists("migrations") || exists(filepath.Join(".hyp", "schema_snapshot.json")) {
		t.Fatal("files were written although the dialect was refused")
	}

	out, err := runHypOutput(t, "migrate", "diff")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Dialect: mysql (database.driver in config/config.yaml)") {
		t.Errorf("the dialect in use is not reported:\n%s", out)
	}
	ups := migrateUps("migrations")
	if len(ups) != 1 {
		t.Fatalf("up files = %v", ups)
	}
	sql, _ := os.ReadFile(ups[0])
	if !strings.Contains(string(sql), "AUTO_INCREMENT") || strings.Contains(string(sql), "BEGIN;") || strings.Contains(string(sql), "SERIAL") {
		t.Errorf("want MySQL SQL, got:\n%s", sql)
	}
	if snap, _ := os.ReadFile(filepath.Join(".hyp", "schema_snapshot.json")); !strings.Contains(string(snap), `"dialect": "mysql"`) {
		t.Errorf("snapshot dialect:\n%s", snap)
	}

	// 明確選擇不照設定
	if err := runHyp(t, "migrate", "diff", "-d", "postgres", "--ignore-config-driver", "-s", "pg.json", "-o", "pgmigs", "--dry-run"); err != nil {
		t.Errorf("--ignore-config-driver: %v", err)
	}
}

// TestMigrateDryRunAndSubdirectory：--dry-run 印出 SQL、不寫檔也不動快照；
// 在子目錄執行時以專案根目錄為準（先前回 "no Go files"）
func TestMigrateDryRunAndSubdirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeWidgetModel(t, "Code string `bun:\"code\"`", true)

	out, err := runHypOutput(t, "migrate", "diff", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-- up", `CREATE TABLE "widgets"`, "-- down", `DROP TABLE "widgets"`, "no files were written"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
	if exists("migrations") || exists(filepath.Join(".hyp", "schema_snapshot.json")) {
		t.Fatal("--dry-run wrote files")
	}

	root, _ := os.Getwd()
	os.MkdirAll("sub", 0o755)
	t.Chdir("sub")
	if err := runHyp(t, "migrate", "diff"); err != nil {
		t.Fatalf("from a subdirectory: %v", err)
	}
	if len(migrateUps(filepath.Join(root, "migrations"))) != 1 || !exists(filepath.Join(root, ".hyp", "schema_snapshot.json")) {
		t.Error("the migration and snapshot should be written under the project root")
	}
	if exists("migrations") || exists(".hyp") {
		t.Error("files were written in the subdirectory")
	}
}

// TestMigrateGatesTogetherAndNullableUnique：破壞性與有風險的變更一次回報；
// 新增的可空欄位上的 UNIQUE 不算有風險。
// 先前分兩輪才報完，而在既有的 model 加一個 bun:",unique" 欄位就要 --allow-risky
func TestMigrateGatesTogetherAndNullableUnique(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeWidgetModel(t, "Code string `bun:\"code\"`\n\tNote string `bun:\"note\"`", true)
	if err := runHyp(t, "migrate", "diff"); err != nil {
		t.Fatal(err)
	}

	// 新增可空的 unique 欄位：不需要任何旗標
	writeWidgetModel(t, "Code string `bun:\"code\"`\n\tNote string `bun:\"note\"`\n\tSKU string `bun:\"sku,unique\"`", true)
	if err := runHyp(t, "migrate", "diff"); err != nil {
		t.Fatalf("a UNIQUE on a new nullable column was refused: %v", err)
	}

	// 刪欄位（破壞性）+ 既有欄位加 UNIQUE（有風險）：一次列出兩類與兩個旗標
	writeWidgetModel(t, "Code string `bun:\"code,unique\"`\n\tSKU string `bun:\"sku,unique\"`", true)
	err := runHyp(t, "migrate", "diff")
	if err == nil {
		t.Fatal("want a refusal")
	}
	for _, want := range []string{"drops column widgets.note", "UNIQUE constraint on widgets (code)", "--allow-destructive --allow-risky"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n%v", want, err)
		}
	}
	if len(migrateUps("migrations")) != 2 {
		t.Error("a refused migration wrote files")
	}
	// 只給一個旗標：仍被擋，而且只要求還缺的那一個
	err = runHyp(t, "migrate", "diff", "--allow-destructive")
	if err == nil || !strings.Contains(err.Error(), "re-run with --allow-risky") {
		t.Errorf("with --allow-destructive only: %v", err)
	}
	if err := runHyp(t, "migrate", "diff", "--allow-destructive", "--allow-risky"); err != nil {
		t.Fatal(err)
	}
}

// TestMigrateSnapshotWarnsAboutPendingChanges：重設基準時列出還沒產生 migration 的變更。
// 先前只印 Snapshot saved，之後 diff 回報沒有變更，那些變更不會再有 SQL
func TestMigrateSnapshotWarnsAboutPendingChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeWidgetModel(t, "Code string `bun:\"code\"`", true)
	out, err := runHypOutput(t, "migrate", "snapshot")
	if err != nil || strings.Contains(out, "Warning") {
		t.Fatalf("first snapshot: %v\n%s", err, out)
	}
	writeWidgetModel(t, "Code string `bun:\"code\"`\n\tNote string `bun:\"note\"`", true)
	out, err = runHypOutput(t, "migrate", "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Warning: 1 change(s)", "ADD COLUMN widgets.note", "Snapshot saved"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestMigrateStopsAProgramThatNeverStarts：main() 到不了 server.Start() 的程式在 --timeout 後被停止。
// 先前是沒有逾時的 go run：gRPC 專案或先阻塞的 main 讓 hyp migrate 永遠不結束
func TestMigrateStopsAProgramThatNeverStarts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	os.WriteFile("main.go", []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n"), 0o644)
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- runHyp(t, "migrate", "diff", "--timeout", "2s") }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "still running after 2s") || !strings.Contains(err.Error(), "WriteSchemaFile") {
			t.Errorf("err = %v", err)
		}
	case <-time.After(3 * time.Minute):
		t.Fatalf("hyp migrate diff did not return (%s)", time.Since(start))
	}
}
