package lintdeep

import (
	"strings"
	"testing"
)

// 2026-12-19 問題清單 B2–B4 的迴歸測試（夾具 testdata/third）。
func analyzeThird(t *testing.T) *Report {
	t.Helper()
	rep, err := Analyze("testdata/third", ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.LoadErrors) > 0 {
		t.Fatalf("fixture should compile: %v", rep.LoadErrors)
	}
	return rep
}

// 工廠函式：只有一個 return 才解析。
// 先前只看最後一個 return：if 分支裡回傳的才是實際的 handler 時被報成 input_mismatch；
// 閉包先存進變數的綁定器看不到，後面的 handler 被報成 no_bindinput
func TestFactoryWithSeveralReturnsIsSkipped(t *testing.T) {
	rep := analyzeThird(t)
	kinds, skipped := findingKinds(rep), skippedRoutes(rep)
	for _, route := range []string{"POST /pick", "POST /pick-first", "POST /bind-var", "POST /loop"} {
		if kinds[route] != "" || skipped[route] == "" {
			t.Errorf("%s: want skipped, got finding %q, skipped %q", route, kinds[route], skipped[route])
		}
	}
	if !strings.Contains(skipped["POST /bind-var"], "工廠函式") {
		t.Errorf("/bind-var: the reason should name the factory: %q", skipped["POST /bind-var"])
	}
	if k, s := kinds["POST /nested"], skipped["POST /nested"]; k != "" || s != "" {
		t.Errorf("/nested has one return (the other is inside the closure): finding %q, skipped %q", k, s)
	}
	// 回傳具名函式的工廠解析得出來：沒有綁定就是沒有綁定
	if kinds["POST /named"] != KindNoBindInput {
		t.Errorf("/named: want %s, got finding %q, skipped %q", KindNoBindInput, kinds["POST /named"], skipped["POST /named"])
	}
	if rep.Unverified != 1 {
		t.Errorf("Unverified = %d, want 1 (GET /bind-var-get)", rep.Unverified)
	}
}

// 每個 handler 各自記錄看過的 helper。
// 先前共用：Handle(mw, viaShared) 兩者都呼叫 shared，viaShared 那一次不再標記追不到的呼叫，被報成 no_bindinput
func TestSharedHelperStillSkipsTheLastHandler(t *testing.T) {
	rep := analyzeThird(t)
	kinds, skipped := findingKinds(rep), skippedRoutes(rep)
	if kinds["POST /shared"] != "" || skipped["POST /shared"] == "" {
		t.Errorf("/shared: want skipped, got finding %q, skipped %q", kinds["POST /shared"], skipped["POST /shared"])
	}
}

// 前面的 handler 有追不到的呼叫時，no_bindinput 的訊息要說明可能是誤報；沒有時不加
func TestNoBindInputMentionsUntraceableEarlierHandler(t *testing.T) {
	rep := analyzeThird(t)
	msgs := map[string]string{}
	for _, f := range rep.Findings {
		msgs[f.Route] = f.Message
	}
	if m := msgs["POST /hook-first"]; !strings.Contains(m, "前面的 handler") {
		t.Errorf("/hook-first: message should mention the earlier handler: %q", m)
	}
	if m := msgs["POST /named"]; m == "" || strings.Contains(m, "前面的 handler") {
		t.Errorf("/named: nothing untraceable before it: %q", m)
	}
}
