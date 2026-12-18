package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2026-12-18 五種專案類型整體流程測試找到的問題

// TestNeedsTidy：只有「go.mod 已要求、go.sum 少了相依」才代為執行 go mod tidy。
// 先前一律只印提示：web 專案在 hyp generate controller 之後編不過
func TestNeedsTidy(t *testing.T) {
	if !needsTidy([]byte("hidb.go:15:2: missing go.sum entry for module providing package github.com/redis/go-redis/v9 (imported by …/pkg/hidb)")) {
		t.Error("a missing go.sum entry should run go mod tidy")
	}
	// module 根本沒被 require：tidy 要連網，留給使用者
	for _, out := range []string{"", "missing go.sum entry for go.mod file; to add it:\n\tgo mod download fyne.io/fyne/v2", "no required module provides package github.com/maoxiaoyue/hypgo/pkg/hidb; to add it:\n\tgo get …"} {
		if needsTidy([]byte(out)) {
			t.Errorf("should only print the hint for %q", out)
		}
	}
	if got := indentLines("a\nb\n", "  "); got != "  a\n  b\n" {
		t.Errorf("indentLines = %q", got)
	}
}

// TestWebAndCLITemplates：
//   - web 專案內附 routers.Setup 的 contract 測試骨架（先前沒有任何測試檔）
//   - web 的預設 driver 與 hyp api 相同（先前 web 是 mysql、api 是 postgres）
//   - CLI 的 main.go 不再把 cobra 已經印過的錯誤再印一次
func TestWebAndCLITemplates(t *testing.T) {
	offlineGo(t)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "new", "web", "site"); err != nil {
		t.Fatal(err)
	}
	if err := runHyp(t, "new", "cli", "mytool"); err != nil {
		t.Fatal(err)
	}
	read := func(parts ...string) string {
		data, err := os.ReadFile(filepath.Join(parts...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := read("site", "routers", "router_contract_test.go"); !strings.Contains(got, "func TestSetup_Contracts(t *testing.T)") {
		t.Errorf("web project lacks the contract test skeleton:\n%s", got)
	}
	if got := read("site", "config", "config.yaml"); !strings.Contains(got, "driver: postgres") || !strings.Contains(got, `dsn: "postgres://`) {
		t.Errorf("web config should default to postgres like hyp api:\n%s", got)
	}
	if got := read("mytool", "main.go"); strings.Contains(got, "fmt.Fprintln(os.Stderr, err)") || !strings.Contains(got, "os.Exit(1)") {
		t.Errorf("CLI main.go should exit non-zero without printing the error a second time:\n%s", got)
	}
}
