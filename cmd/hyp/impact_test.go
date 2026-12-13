package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maoxiaoyue/hypgo/pkg/impact"
)

// runImpactCmd 執行 hyp impact，回傳 stdout
func runImpactCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	defer func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		resetFlags(rootCmd)
	}()
	rootCmd.SetArgs(append([]string{"impact"}, args...))
	err := rootCmd.Execute()
	return out.String(), err
}

func impactProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		"go.mod":          "module example.com/p\n\ngo 1.24\n",
		"core/core.go":    "package core\n\nfunc Hello() {}\n",
		"svc/svc.go":      "package svc\n\nimport \"example.com/p/core\"\n\nfunc Call() { core.Hello() }\n",
		"svc/svc_test.go": "package svc\n\nimport \"testing\"\n\nfunc TestCall(t *testing.T) {}\n",
		"app/app.go":      "package app\n\nimport _ \"example.com/p/svc\"\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestImpactReportsDependents 迴歸測試：hyp impact 要找得到依賴者。
// 歷史 bug：CLI 以 "." 當根目錄，走訪第一步就被當成隱藏目錄跳過，任何檔案都回報沒有依賴者
func TestImpactReportsDependents(t *testing.T) {
	t.Chdir(impactProject(t))
	out, err := runImpactCmd(t, "core/core.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"→ svc", "uses: Hello", "app (via svc)", "go test ./svc/"} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

// TestImpactFromSubdirectory 迴歸測試：在子目錄執行也以 go.mod 所在目錄為根。
// 歷史 bug：固定用工作目錄當根，套件路徑與依賴全部算錯
func TestImpactFromSubdirectory(t *testing.T) {
	root := impactProject(t)
	t.Chdir(filepath.Join(root, "core"))
	out, err := runImpactCmd(t, "core.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Package: core") || !strings.Contains(out, "→ svc") {
		t.Errorf("report:\n%s", out)
	}
}

// TestImpactFailsOnMissingFile 迴歸測試：打錯路徑要 exit 非零。
// 歷史 bug：回報 LOW 並 exit 0，等於告訴 AI 可以放心改
func TestImpactFailsOnMissingFile(t *testing.T) {
	t.Chdir(impactProject(t))
	if out, err := runImpactCmd(t, "core/nope.go"); err == nil {
		t.Errorf("missing file should fail, got:\n%s", out)
	}
}

func TestImpactJSON(t *testing.T) {
	t.Chdir(impactProject(t))
	out, err := runImpactCmd(t, "-f", "json", "core/core.go")
	if err != nil {
		t.Fatal(err)
	}
	var report impact.ImpactReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, out)
	}
	if report.Package != "core" || len(report.Transitive) != 1 || report.TestCommand != "go test ./svc/" {
		t.Errorf("report = %+v", report)
	}
	if _, err := runImpactCmd(t, "-f", "xml", "core/core.go"); err == nil {
		t.Error("unknown format should fail")
	}
}

// TestImpactSeveralFiles：多個檔案各出一份報告並附合併摘要；JSON 為 {"reports", "summary"}。
// 先前一次只能分析一個檔案（accepts 1 arg(s), received 2）
func TestImpactSeveralFiles(t *testing.T) {
	t.Chdir(impactProject(t))
	out, err := runImpactCmd(t, "core/core.go", "svc/svc.go", "core/core.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Impact Analysis: core/core.go", "Impact Analysis: svc/svc.go", "Combined (2 files)", "Highest risk:", "go test ./svc/"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "Impact Analysis: core/core.go"); n != 1 {
		t.Errorf("a file given twice was analysed %d times", n)
	}

	out, err = runImpactCmd(t, "-f", "JSON", "core/core.go", "svc/svc.go")
	if err != nil {
		t.Fatal(err)
	}
	var multi struct {
		Reports []impact.ImpactReport `json:"reports"`
		Summary impact.Summary        `json:"summary"`
	}
	if jerr := json.Unmarshal([]byte(out), &multi); jerr != nil || len(multi.Reports) != 2 || len(multi.Summary.Files) != 2 {
		t.Errorf("multi-file JSON: %v\n%s", jerr, out)
	}

	// 單一檔案的輸出不變：沒有摘要，JSON 就是報告本身
	if out, _ := runImpactCmd(t, "core/core.go"); strings.Contains(out, "Combined") {
		t.Errorf("a single file should not print a summary:\n%s", out)
	}
	out, _ = runImpactCmd(t, "-f", "json", "core/core.go")
	var single impact.ImpactReport
	if jerr := json.Unmarshal([]byte(out), &single); jerr != nil || single.Target != "core/core.go" {
		t.Errorf("single-file JSON: %v\n%s", jerr, out)
	}
}

// TestImpactFailOn：--fail-on 以風險等級決定結束碼；報告照常印出
func TestImpactFailOn(t *testing.T) {
	t.Chdir(impactProject(t))
	// core 被其他套件依賴而自己沒有測試：MEDIUM；app 沒有人依賴：NONE
	out, err := runImpactCmd(t, "core/core.go")
	if err != nil || !strings.Contains(out, "Risk: MEDIUM") {
		t.Fatalf("fixture changed: %v\n%s", err, out)
	}
	out, err = runImpactCmd(t, "--fail-on", "Medium", "core/core.go")
	if err == nil || !strings.Contains(err.Error(), "core/core.go (MEDIUM)") || !strings.Contains(out, "Risk: MEDIUM") {
		t.Errorf("--fail-on medium: err = %v\n%s", err, out)
	}
	if _, err := runImpactCmd(t, "--fail-on", "low", "core/core.go"); err == nil {
		t.Error("--fail-on low should fail on a MEDIUM file")
	}
	if _, err := runImpactCmd(t, "--fail-on", "high", "core/core.go"); err != nil {
		t.Errorf("--fail-on high on a MEDIUM file: %v", err)
	}
	if _, err := runImpactCmd(t, "--fail-on", "low", "app/app.go"); err != nil {
		t.Errorf("--fail-on low on a NONE file: %v", err)
	}
	// 多個檔案：任何一個達到門檻就失敗，訊息只列達到的那些
	_, err = runImpactCmd(t, "--fail-on", "low", "core/core.go", "app/app.go")
	if err == nil || !strings.Contains(err.Error(), "core/core.go") || strings.Contains(err.Error(), "app/app.go") {
		t.Errorf("multi-file --fail-on: %v", err)
	}
	// 達到門檻的檔案不在第一個也要失敗
	if _, err := runImpactCmd(t, "--fail-on", "low", "app/app.go", "core/core.go"); err == nil {
		t.Error("--fail-on should look at every file, not only the first")
	}
	if _, err := runImpactCmd(t, "--fail-on", "critical", "core/core.go"); err == nil || !strings.Contains(err.Error(), "low, medium or high") {
		t.Errorf("unknown level: %v", err)
	}
}

// TestImpactUsage：沒給檔案時說明用法（先前只有 "accepts 1 arg(s), received 0"）
func TestImpactUsage(t *testing.T) {
	if _, err := runImpactCmd(t); err == nil || !strings.Contains(err.Error(), "hyp impact <file.go>") {
		t.Errorf("err = %v", err)
	}
}
