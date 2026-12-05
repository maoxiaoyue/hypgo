package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maoxiaoyue/hypgo/pkg/manifest"
)

const contextApp = `package main

import (
	"github.com/maoxiaoyue/hypgo"
	hypcontext "github.com/maoxiaoyue/hypgo/pkg/context"
)

func main() {
	app := hypgo.New()
	app.GET("/ping", func(c *hypcontext.Context) {})
	app.Run()
}
`

// TestContextRunsFromSubdirectoryAndPicksFormat：以專案根目錄為準；-o 的副檔名決定格式；
// 內容沒變時不重寫。
// 先前在子目錄執行回 "no Go files"，-o out.json 寫進去的是 YAML，每次都只因 generated_at 重寫檔案
func TestContextRunsFromSubdirectoryAndPicksFormat(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	if err := os.WriteFile("main.go", []byte(contextApp), 0o644); err != nil {
		t.Fatal(err)
	}
	root, _ := os.Getwd()
	os.MkdirAll(filepath.Join("app", "models"), 0o755)
	os.WriteFile(filepath.Join("app", "models", "m.go"), []byte("package models\n"), 0o644)

	t.Chdir(filepath.Join("app", "models"))
	out := filepath.Join(root, "out.json")
	if err := runHyp(t, "context", "-o", out); err != nil {
		t.Fatalf("from a subdirectory: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data)), "{") || !strings.Contains(string(data), "/ping") {
		t.Fatalf("-o out.json should hold the JSON manifest with the project's route:\n%.300s", data)
	}

	// 再跑一次：只有 generated_at 會變，檔案不動
	before, _ := os.Stat(out)
	time.Sleep(1100 * time.Millisecond)
	stdout := captureStdout(t, func() {
		if err := runHyp(t, "context", "-o", out); err != nil {
			t.Fatal(err)
		}
	})
	again, _ := os.ReadFile(out)
	after, _ := os.Stat(out)
	if string(again) != string(data) || !after.ModTime().Equal(before.ModTime()) {
		t.Error("the file was rewritten although only generated_at would change")
	}
	if !strings.Contains(stdout, "unchanged") {
		t.Errorf("output should say the file is unchanged: %q", stdout)
	}

	// 明確的 -f 優先於副檔名；格式不分大小寫
	if err := runHyp(t, "context", "-o", filepath.Join(root, "y.json"), "-f", "YAML"); err != nil {
		t.Fatal(err)
	}
	if y, _ := os.ReadFile(filepath.Join(root, "y.json")); !strings.HasPrefix(string(y), "version:") {
		t.Errorf("-f YAML should win over the .json extension:\n%.100s", y)
	}
}

// TestCollectRejectsNonMainPackage：-p 指到非 main 套件時說明原因。
// 先前照樣去執行 go build -o 產出的非執行檔，Windows 上的錯誤是
// "This version of %1 is not compatible with the version of Windows you're running"
func TestCollectRejectsNonMainPackage(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	os.WriteFile("main.go", []byte(contextApp), 0o644)
	os.MkdirAll(filepath.Join("app", "models"), 0o755)
	os.WriteFile(filepath.Join("app", "models", "m.go"), []byte("package models\n"), 0o644)

	for _, args := range [][]string{
		{"context", "-p", "./app/models"},
		{"lint", "-p", "./app/models"},
		{"migrate", "diff", "-p", "./app/models", "--dry-run"},
	} {
		err := runHyp(t, args...)
		if err == nil || !strings.Contains(err.Error(), "is package models, not a main package") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestContextHintsDoNotNameLintFlags：hyp context 的錯誤訊息不提 --no-refresh（那是 hyp lint 的旗標）
func TestContextHintsDoNotNameLintFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)

	// 到不了 server.Start() 的程式：逾時
	os.WriteFile("main.go", []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n"), 0o644)
	err := runHyp(t, "context", "--timeout", "2s")
	if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), ".hyp/context.yaml") {
		t.Fatalf("timeout: %v", err)
	}
	if strings.Contains(err.Error(), "--no-refresh") {
		t.Errorf("hyp context has no --no-refresh flag:\n%v", err)
	}
	// 同一種情況在 hyp lint 仍然指向它自己的旗標
	if err := runHyp(t, "lint", "--timeout", "2s"); err == nil || !strings.Contains(err.Error(), "use --no-refresh to check that file") {
		t.Errorf("hyp lint should still point at --no-refresh: %v", err)
	}

	// 沒有呼叫 server.Start() 就結束的程式
	os.WriteFile("main.go", []byte("package main\n\nfunc main() {}\n"), 0o644)
	err = runHyp(t, "context")
	if err == nil || !strings.Contains(err.Error(), "without calling server.Start()") ||
		!strings.Contains(err.Error(), ".hyp/context.yaml") || strings.Contains(err.Error(), "--no-refresh") {
		t.Errorf("no Start(): %v", err)
	}
}

// TestContextHelpMatchesBehaviour：說明文字不再寫 go run，也不說它會讀 genctx 寫出的 .hyp/context.yaml
func TestContextHelpMatchesBehaviour(t *testing.T) {
	long := contextCmd.Long
	for _, stale := range []string{"go run <pkg>", "reads the .hyp/context.yaml it writes"} {
		if strings.Contains(long, stale) {
			t.Errorf("help still says %q", stale)
		}
	}
	for _, want := range []string{"builds the project", "project root", "gRPC"} {
		if !strings.Contains(long, want) {
			t.Errorf("help lacks %q", want)
		}
	}
}

// TestSaveIfChanged：除了 generated_at 之外相同時不重寫
func TestSaveIfChanged(t *testing.T) {
	for _, format := range []string{"yaml", "json"} {
		path := filepath.Join(t.TempDir(), "sub", "m."+format)
		m := &manifest.Manifest{Version: "1.0", Framework: "HypGo", GeneratedAt: time.Now()}
		if changed, err := manifest.SaveIfChanged(path, m, format); err != nil || !changed {
			t.Fatalf("%s first write: changed=%v err=%v", format, changed, err)
		}
		first, _ := os.ReadFile(path)

		m.GeneratedAt = m.GeneratedAt.Add(time.Hour)
		if changed, err := manifest.SaveIfChanged(path, m, format); err != nil || changed {
			t.Errorf("%s: only generated_at differs, changed=%v err=%v", format, changed, err)
		}
		if again, _ := os.ReadFile(path); string(again) != string(first) {
			t.Errorf("%s: file was rewritten", format)
		}

		m.Framework = "Other"
		if changed, err := manifest.SaveIfChanged(path, m, format); err != nil || !changed {
			t.Errorf("%s: real change not written, changed=%v err=%v", format, changed, err)
		}
		if got, _ := os.ReadFile(path); !strings.Contains(string(got), "Other") {
			t.Errorf("%s: new content missing", format)
		}
	}
}
