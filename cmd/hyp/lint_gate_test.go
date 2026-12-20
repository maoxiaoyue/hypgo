package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lintApp 產生一個 main.go：body 是註冊路由的程式碼（app 為 *hypgo.App）
func lintApp(t *testing.T, body string) {
	t.Helper()
	src := `package main

import (
	"github.com/maoxiaoyue/hypgo"
	hypcontext "github.com/maoxiaoyue/hypgo/pkg/context"
	"github.com/maoxiaoyue/hypgo/pkg/schema"
)

type out struct {
	OK bool ` + "`json:\"ok\"`" + `
}

var _ = schema.Route{}

func h(c *hypcontext.Context) { c.JSON(200, out{OK: true}) }

func main() {
	app := hypgo.New()
` + body + `
	app.Run()
}
`
	if err := os.WriteFile("main.go", []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runLintOut 執行 hyp lint，回傳 stdout 與錯誤
func runLintOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runHyp(t, append([]string{"lint"}, args...)...) })
	return out, err
}

// TestLintDoesNotPassAnEmptyProject：沒有路由可以檢查時不標成通過。
// 先前印「✓ 所有可檢查路由皆已宣告完整 Schema」與 0/0 並 exit 0：main() 漏掉路由註冊的專案，CI gate 照樣是綠的
func TestLintDoesNotPassAnEmptyProject(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)

	// 一條路由都沒有
	lintApp(t, "")
	// 先前只有 --strict 才失敗（它同時讓所有資訊級發現失敗，無法單獨開啟），--json 回 "ok": true
	out, err := runLintOut(t)
	if err == nil {
		t.Error("a project that registered no routes should fail the gate")
	}
	if strings.Contains(out, "✓") || !strings.Contains(out, "沒有註冊任何路由") {
		t.Errorf("an empty project must not be reported as passing:\n%s", out)
	}
	if out, err := runLintOut(t, "--json"); err == nil || !strings.Contains(out, `"kind": "no_routes"`) || !strings.Contains(out, `"ok": false`) {
		t.Errorf("--json should carry a no_routes warning and ok=false: %v\n%s", err, out)
	}

	// 只提供靜態檔案的專案不是「沒有路由」（靜態路由不列在 manifest 的 routes）
	os.MkdirAll("public", 0o755)
	lintApp(t, `	app.Static("/static", "public")`)
	if out, err := runLintOut(t, "--strict"); err != nil || strings.Contains(out, "✓") || !strings.Contains(out, "靜態檔案") {
		t.Errorf("static files only: %v\n%s", err, out)
	}
	lintApp(t, "")
	if out, _ := runLintOut(t, "--quiet"); !strings.Contains(out, "nothing to check") {
		t.Errorf("--quiet: %q", out)
	}

	// 只有忽略清單裡的路由：不是「沒有路由」，--strict 不因此失敗，但也不印 ✓
	lintApp(t, `	app.GET("/health", h)`)
	out, err = runLintOut(t, "--strict")
	if err != nil {
		t.Errorf("ignored routes only: %v", err)
	}
	if strings.Contains(out, "✓") || !strings.Contains(out, "沒有需要檢查的 REST 路由") {
		t.Errorf("ignored routes only:\n%s", out)
	}

	// 有可檢查的路由時照常顯示 ✓。環境裡殘留的 HYPGO_MIGRATE_OUT 不影響：先前專案走進 migrate 那一支，
	// lint 回報「沒有呼叫 server.Start()」，還在殘留的路徑寫出 schema 檔
	leftover := filepath.Join(t.TempDir(), "leftover.json")
	t.Setenv("HYPGO_MIGRATE_OUT", leftover)
	defer func() {
		if _, err := os.Stat(leftover); err == nil {
			t.Error("the leftover HYPGO_MIGRATE_OUT was passed on to the project")
		}
	}()
	lintApp(t, `	app.Schema(schema.Route{Method: "GET", Path: "/api/a", Summary: "a", Output: out{}}).Handle(h)`)
	if out, err := runLintOut(t); err != nil || !strings.Contains(out, "✓") || !strings.Contains(out, "1/1") {
		t.Errorf("a complete project: %v\n%s", err, out)
	}
}

// TestLintNoSchemaExemption：router.NoSchema 宣告的路由不回報、不算進覆蓋率，理由出現在 --json 的 exempt；
// 對不上的宣告是資訊級。先前沒有任何方式排除一條刻意不寫 Schema 的路由
func TestLintNoSchemaExemption(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	routes := `	app.Schema(schema.Route{Method: "GET", Path: "/api/a", Summary: "a", Output: out{}}).Handle(h)
	app.POST("/webhooks/stripe", h)
`
	lintApp(t, routes)
	if _, err := runLintOut(t); err == nil {
		t.Fatal("a route without a Schema should fail")
	}

	lintApp(t, routes+`	app.NoSchema("post", "/webhooks/stripe", "body is verified by Stripe's signature")
	app.NoSchema("GET", "/gone", "left behind")
`)
	out, err := runLintOut(t, "--json")
	if err != nil {
		t.Fatalf("exempt route should pass: %v\n%s", err, out)
	}
	var res lintResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		t.Fatalf("--json did not print one JSON object: %v\n%s", jerr, out)
	}
	if res.Coverage != "1/1" || !res.OK || res.Source != "project" {
		t.Errorf("result = %+v", res)
	}
	if len(res.Exempt) != 1 || res.Exempt[0].Route != "POST /webhooks/stripe" || !strings.Contains(res.Exempt[0].Reason, "Stripe") {
		t.Errorf("exempt = %+v", res.Exempt)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Kind != "stale_no_schema" || res.Warnings[0].Level != "info" || res.Warnings[0].Route != "GET /gone" {
		t.Errorf("warnings = %+v", res.Warnings)
	}
	// 資訊級：--strict 才失敗
	if _, err := runLintOut(t, "--strict"); err == nil {
		t.Error("--strict should fail on the stale NoSchema declaration")
	}
}

// TestLintJSON：--json 只印一個 JSON 物件，失敗時結束碼照舊
func TestLintJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	lintApp(t, `	app.Schema(schema.Route{Method: "GET", Path: "/api/a", Output: out{}}).Handle(h)
	app.GET("/api/b", h)
`)
	out, err := runLintOut(t, "--json", "--deep")
	if err == nil || !strings.Contains(err.Error(), "1 issue(s)") {
		t.Errorf("err = %v", err)
	}
	var res lintResult
	if jerr := json.Unmarshal([]byte(out), &res); jerr != nil {
		t.Fatalf("stdout is not a single JSON object: %v\n%s", jerr, out)
	}
	if res.OK || res.Failures != 1 || res.Total != 2 || res.WithSchema != 1 || res.Routes != 2 {
		t.Errorf("result = %+v", res)
	}
	levels := map[string]string{}
	for _, w := range res.Warnings {
		levels[w.Kind] = w.Level
	}
	if levels["no_schema"] != "warning" || levels["missing_summary"] != "info" {
		t.Errorf("levels = %v", levels)
	}
	if res.Deep == nil || res.Deep.Findings == nil || res.Deep.LoadErrors == nil {
		t.Errorf("--deep result missing or has null lists: %+v", res.Deep)
	}

	// --quiet：警告與資訊級分開數（先前合成 "N warning(s)"，與結尾的 "N issue(s)" 對不上）
	if out, _ := runLintOut(t, "--quiet"); !strings.Contains(out, "(1 warning(s), 1 info)") {
		t.Errorf("--quiet: %q", out)
	}
}

// TestLintFileModeChecks：讀檔時拒絕 -p / --timeout，檔案比原始碼舊時警告；不在 module 內時直接說明
func TestLintFileModeChecks(t *testing.T) {
	root := airulesProject(t)
	os.MkdirAll(".hyp", 0o755)
	file := filepath.Join(".hyp", "context.yaml")
	os.WriteFile(file, []byte("routes:\n  - {method: GET, path: /a}\nlint:\n  total: 1\n  with_schema: 1\n  coverage: 1/1\n"), 0o644)

	for _, args := range [][]string{{"--no-refresh", "-p", "./cmd"}, {"--no-refresh", "--timeout", "1s"}, {"-f", file, "-p", "./cmd"}} {
		if _, err := runLintOut(t, args...); err == nil || !strings.Contains(err.Error(), "only applies when hyp lint runs the project") {
			t.Errorf("%v: %v", args, err)
		}
	}

	// manifest 比 .go 檔舊：警告，結束碼不變
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(file, old, old)
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	var err error
	stderr := captureStderr(t, func() { _, err = runLintOut(t, "--no-refresh") })
	if err != nil {
		t.Errorf("a stale manifest only warns: %v", err)
	}
	if !strings.Contains(stderr, "is older than main.go") {
		t.Errorf("no staleness warning: %q", stderr)
	}
	// 沒有比它新的原始碼：不警告
	now := time.Now().Add(time.Hour)
	os.Chtimes(file, now, now)
	if stderr := captureStderr(t, func() { runLintOut(t, "--no-refresh") }); strings.Contains(stderr, "older than") {
		t.Errorf("unexpected warning: %q", stderr)
	}

	// 不在 Go module 內
	t.Chdir(t.TempDir())
	if _, err := runLintOut(t); err == nil || !strings.Contains(err.Error(), "no go.mod") {
		t.Errorf("outside a module: %v", err)
	}
}

// TestLintHelpListsEveryKind：說明文字列出所有會出現的檢查項目（先前缺 missing_dive / invalid_validate_tag / config_warning）
func TestLintHelpListsEveryKind(t *testing.T) {
	for _, kind := range []string{"no_schema", "missing_input", "missing_output", "missing_summary", "unregistered_schema",
		"missing_dive", "invalid_validate_tag", "config_warning", "stale_no_schema", "NoSchema", "--json"} {
		if !strings.Contains(lintCmd.Long, kind) {
			t.Errorf("hyp lint --help does not mention %s", kind)
		}
	}
}
