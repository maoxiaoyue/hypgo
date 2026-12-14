package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maoxiaoyue/hypgo/pkg/impact"
	"github.com/maoxiaoyue/hypgo/pkg/migrate"
)

// 2026-12-14 問題清單（problem_20261214.md）的迴歸測試

// TestSnapshotNameDiff：換方言重設基準時以名稱列出表與欄位的增減。
// 先前方言不同就整段略過：被吸收進基準的變更完全沒有提示
func TestSnapshotNameDiff(t *testing.T) {
	old := &migrate.Snapshot{Dialect: "postgres", Tables: map[string]migrate.TableSchema{
		"widgets": {Name: "widgets", Columns: []migrate.ColumnSchema{{Name: "id"}, {Name: "note"}}},
		"gone":    {Name: "gone"},
	}}
	now := []migrate.TableSchema{
		{Name: "widgets", Columns: []migrate.ColumnSchema{{Name: "id"}, {Name: "sku"}}},
		{Name: "orders"},
	}
	got := strings.Join(snapshotNameDiff(old, now), "; ")
	want := "add column widgets.sku; add table orders; drop column widgets.note; drop table gone"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if d := snapshotNameDiff(old, []migrate.TableSchema{old.Tables["widgets"], old.Tables["gone"]}); len(d) != 0 {
		t.Errorf("no change expected: %v", d)
	}
}

// TestMigrateSnapshotDialectSwitchAndDryRunExit：
//   - 換方言的 snapshot 說明方言切換並列出未產生 migration 的變更
//   - --dry-run 在真正執行會被拒絕時回非零（先前一律 exit 0，無法當成 CI 檢查）
func TestMigrateSnapshotDialectSwitchAndDryRunExit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	t.Setenv("HYPGO_DATABASE_DRIVER", "")
	writeWidgetModel(t, "Code string `bun:\"code\"`\n\tNote string `bun:\"note\"`", true)
	if err := runHyp(t, "migrate", "diff"); err != nil {
		t.Fatal(err)
	}

	// 刪欄位：dry run 印出 SQL，但沒有 --allow-destructive 時回錯
	writeWidgetModel(t, "Code string `bun:\"code\"`", true)
	out, err := runHypOutput(t, "migrate", "diff", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "--allow-destructive") {
		t.Errorf("a dry run of a refused migration should fail and name the flag: %v", err)
	}
	if !strings.Contains(out, "-- up") {
		t.Errorf("the dry run should still print the SQL:\n%s", out)
	}
	if err := runHyp(t, "migrate", "diff", "--dry-run", "--allow-destructive"); err != nil {
		t.Errorf("with the flag the dry run passes: %v", err)
	}

	// 換方言重設基準
	t.Setenv("HYPGO_DATABASE_DRIVER", "mysql")
	out, err = runHypOutput(t, "migrate", "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dialect changes from postgres to mysql", "drop column widgets.note", "Snapshot saved"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestCollectBaseEnv：執行專案收集路由 / model 時不繼承其他收集模式的變數。
// 先前殘留的 HYPGO_MIGRATE_OUT 讓 hyp context / hyp lint 走進 migrate 那一支而失敗
func TestCollectBaseEnv(t *testing.T) {
	got := collectBaseEnv([]string{"PATH=/bin", "HYPGO_MIGRATE_OUT=/tmp/x", "hypgo_manifest_out=y", "HYPGO_MIGRATE_DIALECT=mysql", "HYPGO_DATABASE_DRIVER=mysql"})
	if strings.Join(got, ",") != "PATH=/bin,HYPGO_DATABASE_DRIVER=mysql" {
		t.Errorf("got %v", got)
	}
}

// TestWatchIgnored：hyp run --ignore。名稱比對路徑上任何一段，帶斜線的當成從專案根目錄起算的路徑
func TestWatchIgnored(t *testing.T) {
	ignore := []string{"public", "./web/dist/", "report.html"}
	for path, want := range map[string]bool{
		"public/report.html":                      true,
		filepath.Join("app", "public", "a.html"):  true,
		filepath.Join("web", "dist", "i.html"):    true,
		filepath.Join("web", "src", "i.html"):     false,
		filepath.Join("x", "web", "dist", "i.go"): false,
		filepath.Join("out", "report.html"):       true,
		"main.go":                                 false,
		"publicity.go":                            false,
	} {
		if got := watchIgnored(path, ignore); got != want {
			t.Errorf("watchIgnored(%q) = %v, want %v", path, got, want)
		}
	}
	if watchIgnored("public/a.html", nil) {
		t.Error("nothing is ignored without --ignore")
	}
	wd, _ := os.Getwd()
	if !watchIgnored(filepath.Join(wd, "web", "dist", "a.html"), ignore) {
		t.Error("absolute paths are taken relative to the working directory")
	}

	// isWatchedFile 套用 --ignore
	runIgnore = []string{"public"}
	t.Cleanup(func() { runIgnore = nil })
	if isWatchedFile(filepath.Join("public", "report.html")) || !isWatchedFile(filepath.Join("views", "index.html")) {
		t.Error("isWatchedFile should honour --ignore")
	}
}

// TestGenerateControllerOnlyNeedsWhatItUses：沿用既有的 model / service 時只要求生成的程式碼真的引用的名稱。
// 先前還要求 model 本體型別、New<Name>Service、Err<Name>NotFound
func TestGenerateControllerOnlyNeedsWhatItUses(t *testing.T) {
	root := genProject(t, "x")
	// 本體型別叫 OrderEntity，沒有 Order
	writeGenFile(t, root, "app/models/order.go", "package models\n\ntype (\n\tOrderEntity struct{}\n\tCreateOrderReq struct{}\n\tUpdateOrderReq struct{}\n\tOrderResp struct{}\n\tOrderListResp struct{}\n)\n")
	// service 沒有 NewOrderService 與 ErrOrderNotFound
	writeGenFile(t, root, "app/services/order_service.go", "package services\n\ntype OrderService struct{}\n\nvar ErrOrderInvalid, ErrOrderNotImplemented, ErrOrderInternal int\n")
	// 已有呼叫 Setup(r) 的測試：完成訊息要把它列進要改的地方
	writeGenFile(t, root, "routers/router_contract_test.go", "package routers\n\n// Setup(r)\n")

	var err error
	out := captureStdout(t, func() { err = runHyp(t, "generate", "controller", "order") })
	if err != nil {
		t.Fatalf("names the generated code never uses were required: %v", err)
	}
	if !strings.Contains(out, "four places") || !strings.Contains(out, "routers/router_contract_test.go") {
		t.Errorf("the completion message should list the test that calls Setup:\n%s", out)
	}

	// 沒有那個測試時仍是三處
	root = genProject(t, "y")
	out = captureStdout(t, func() { err = runHyp(t, "generate", "controller", "item") })
	if err != nil || !strings.Contains(out, "three places") || strings.Contains(out, "router_contract_test") {
		t.Errorf("without the test: %v\n%s", err, out)
	}
}

// TestGenerateIgnoresIndirectRequire：間接依賴不代表專案類型。
// 先前 go.mod 有 "google.golang.org/grpc // indirect" 的 API 專案可以生成 proto
func TestGenerateIgnoresIndirectRequire(t *testing.T) {
	genProject(t, "x", "google.golang.org/grpc v1.60.0 // indirect")
	if err := runHyp(t, "generate", "proto", "widget"); err == nil || !strings.Contains(err.Error(), "does not require") {
		t.Errorf("an indirect require is not a gRPC project: %v", err)
	}
}

// TestCommentTogglesStopAtModuleRoot：chkcomment 找 .hyp/comment.yaml 到 module 根目錄為止，與 hyp generate 相同。
// 先前繼續往上：monorepo 上層開了 ai_comment 時，剛生成的程式碼就不符合 chkcomment
func TestCommentTogglesStopAtModuleRoot(t *testing.T) {
	mono := t.TempDir()
	writeGenFile(t, mono, ".hyp/comment.yaml", "ai_comment: true\n")
	writeGenFile(t, mono, "svc1/go.mod", "module svc1\n\ngo 1.24\n")
	writeGenFile(t, mono, "svc1/app/models/widget.go", "package models\n")
	writeGenFile(t, mono, "lib/x.go", "package lib\n")

	inner := commentTogglesFor(filepath.Join(mono, "svc1", "app", "models", "widget.go"), map[string]commentToggleSet{})
	if inner.cfg == nil || inner.cfg.AIComment {
		t.Errorf("the module's own settings apply (defaults when it has no .hyp): %+v", inner.cfg)
	}
	// 不在任何 module 裡的檔案仍往上找
	outer := commentTogglesFor(filepath.Join(mono, "lib", "x.go"), map[string]commentToggleSet{})
	if outer.cfg == nil || !outer.cfg.AIComment {
		t.Errorf("outside a module the nearest .hyp still applies: %+v", outer.cfg)
	}
}

// TestImpactSkipsDeletedFiles：git diff 列出的已刪除檔案略過並回報，其餘照常分析。
// 先前整個命令中止，其他檔案也沒有報告
func TestImpactSkipsDeletedFiles(t *testing.T) {
	t.Chdir(impactProject(t))
	out, err := runImpactCmd(t, "core/core.go", "core/gone.go")
	if err != nil {
		t.Fatalf("a deleted file stopped the whole run: %v", err)
	}
	for _, want := range []string{"Impact Analysis: core/core.go", "Combined (1 file)", "core/gone.go (not found"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	out, _ = runImpactCmd(t, "-f", "json", "core/core.go", "core/gone.go")
	var multi struct {
		Reports []impact.ImpactReport `json:"reports"`
		Summary impact.Summary        `json:"summary"`
	}
	if jerr := json.Unmarshal([]byte(out), &multi); jerr != nil || len(multi.Reports) != 1 || len(multi.Summary.Skipped) != 1 {
		t.Errorf("JSON with a skipped file: %v\n%s", jerr, out)
	}

	// 全部都不存在、或只給一個不存在的檔案：仍是錯誤
	if _, err := runImpactCmd(t, "core/gone.go", "core/gone2.go"); err == nil {
		t.Error("nothing to analyse should fail")
	}
	if _, err := runImpactCmd(t, "core/gone.go"); err == nil {
		t.Error("a single missing file should fail")
	}
}

// TestImpactSummaryFlag：--summary 讓單一檔案也輸出 {reports, summary}，形狀不隨檔案數改變
func TestImpactSummaryFlag(t *testing.T) {
	t.Chdir(impactProject(t))
	out, err := runImpactCmd(t, "--summary", "-f", "json", "core/core.go")
	if err != nil {
		t.Fatal(err)
	}
	var multi struct {
		Reports []impact.ImpactReport `json:"reports"`
		Summary *impact.Summary       `json:"summary"`
	}
	if jerr := json.Unmarshal([]byte(out), &multi); jerr != nil || len(multi.Reports) != 1 || multi.Summary == nil {
		t.Errorf("--summary JSON: %v\n%s", jerr, out)
	}
	if out, _ := runImpactCmd(t, "--summary", "core/core.go"); !strings.Contains(out, "Combined (1 file)") {
		t.Errorf("--summary text:\n%s", out)
	}
}
