package impact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func routeByName(r *ImpactReport, name string) (RouteImpact, bool) {
	for _, route := range r.Routes {
		if route.Route == name {
			return route, true
		}
	}
	return RouteImpact{}, false
}

// TestRoutesAreRankedByRelevance：間接路由分成「handler 所在的檔案引用了目標檔案」與「只是落在受影響的套件裡」。
// 先前只到套件層級，而且目標自己的套件也算：改任何一個 model / controller 檔案，報告都列出整份路由表
func TestRoutesAreRankedByRelevance(t *testing.T) {
	root := shopProject(t)
	r := mustAnalyze(t, root, "app/models/user.go")

	want := map[string]string{
		"GET /api/users/:id":  ViaDirect,  // 輸出型別宣告在這個檔案
		"GET /api/users":      ViaUses,    // handler 在 controllers/user.go，該檔用到 models.UserResp
		"GET /api/orders/:id": ViaPackage, // handler 在 controllers/order.go，沒有引用 models
		"POST /api/items":     ViaPackage, // 閉包在 routers/items.go
	}
	for name, via := range want {
		route, ok := routeByName(r, name)
		if !ok {
			t.Errorf("%s missing from the report", name)
			continue
		}
		if route.Via != via || route.Direct != (via == ViaDirect) {
			t.Errorf("%s: via = %q direct = %v, want %q", name, route.Via, route.Direct, via)
		}
	}
	uses, _ := routeByName(r, "GET /api/users")
	if strings.Join(uses.Uses, ",") != "UserResp" || !strings.Contains(uses.Reason, "app/controllers/user.go") {
		t.Errorf("uses route = %+v", uses)
	}
	// 關係近的排在前面
	last := -1
	rank := map[string]int{ViaDirect: 0, ViaPossible: 1, ViaUses: 2, ViaPackage: 3}
	for _, route := range r.Routes {
		if rank[route.Via] < last {
			t.Errorf("routes are not ordered by relevance: %+v", r.Routes)
			break
		}
		last = rank[route.Via]
	}

	// 文字報告只列有關的，其餘給數字
	text := FormatReport(r)
	if !strings.Contains(text, "→ GET /api/users  (handler") || !strings.Contains(text, "(1 direct, 1 through files that use this one)") {
		t.Errorf("related routes missing from the text report:\n%s", text)
	}
	if strings.Contains(text, "→ GET /api/orders/:id") || strings.Contains(text, "→ POST /api/items") {
		t.Errorf("package-level routes should be counted, not listed:\n%s", text)
	}
	if !strings.Contains(text, "2 more route(s) have their handler or registration in an affected package") {
		t.Errorf("no count of package-level routes:\n%s", text)
	}

	// 同套件的另一個檔案：helper.go 被 user.go / order.go 使用，但沒有 handler 在那些檔案裡，
	// controllers 的路由都只是套件層級
	h := mustAnalyze(t, root, "app/models/helper.go")
	for _, route := range h.Routes {
		if route.Via != ViaPackage {
			t.Errorf("helper.go: %s is %q, want package", route.Route, route.Via)
		}
	}
}

// TestTargetIsRelativeToRoot：Target 一律是相對於專案根目錄的路徑（先前照輸入原樣，給絕對路徑就是一長串）
func TestTargetIsRelativeToRoot(t *testing.T) {
	root := shopProject(t)
	r, err := Analyze(filepath.Join(root, "app", "models", "user.go"), root)
	if err != nil {
		t.Fatal(err)
	}
	if r.Target != "app/models/user.go" {
		t.Errorf("Target = %q", r.Target)
	}
	t.Chdir(filepath.Join(root, "app", "models"))
	if r, err = Analyze("user.go", root); err != nil || r.Target != "app/models/user.go" {
		t.Errorf("from a subdirectory: Target = %q, err = %v", r.Target, err)
	}
}

// TestStaleManifestIgnoresTestFiles：只改測試檔不算 manifest 過期（先前任何 .go 檔比它新都警告）
func TestStaleManifestIgnoresTestFiles(t *testing.T) {
	root := shopProject(t)
	stale := func() bool {
		for _, w := range mustAnalyze(t, root, "app/models/user.go").Warnings {
			if strings.Contains(w, "older than") {
				return true
			}
		}
		return false
	}
	later := time.Now().Add(2 * time.Hour)
	os.Chtimes(filepath.Join(root, "app", "models", "helper_test.go"), later, later)
	if stale() {
		t.Error("a newer test file should not make the manifest stale")
	}
	os.Chtimes(filepath.Join(root, "app", "models", "order.go"), later, later)
	if !stale() {
		t.Error("a newer source file should make the manifest stale")
	}
}

// TestSummarize：多個檔案的報告合併成一份摘要
func TestSummarize(t *testing.T) {
	root := shopProject(t)
	user := mustAnalyze(t, root, "app/models/user.go")
	ctrl := mustAnalyze(t, root, "app/controllers/order.go")
	s := Summarize([]*ImpactReport{ctrl, user})

	if !RiskAtLeast(s.Risk, user.Risk) || !RiskAtLeast(s.Risk, ctrl.Risk) {
		t.Errorf("summary risk %s is below a file's (%s, %s)", s.Risk, user.Risk, ctrl.Risk)
	}
	if len(s.Files) != 2 || riskRank(s.Files[0].Risk) < riskRank(s.Files[1].Risk) {
		t.Errorf("files should be ordered by risk: %+v", s.Files)
	}
	via := map[string]string{}
	for _, route := range s.Routes {
		if via[route.Route] != "" {
			t.Errorf("%s listed twice", route.Route)
		}
		via[route.Route] = route.Via
	}
	// order.go 直接宣告 GET /api/orders/:id 的 handler；user.go 那份報告裡它只是套件層級：取關係最近的
	if via["GET /api/orders/:id"] != ViaDirect || via["GET /api/users/:id"] != ViaDirect {
		t.Errorf("the nearest relation should win: %v", via)
	}
	for route, v := range via {
		if v == ViaPackage {
			t.Errorf("%s is package-level and should only be counted", route)
		}
	}
	if s.PackageRoutes == 0 || !s.RoutesKnown {
		t.Errorf("package routes = %d, known = %v", s.PackageRoutes, s.RoutesKnown)
	}
	// 測試指令合併、去重，且排在 NextSteps 最前面
	if !strings.HasPrefix(s.TestCommand, "go test ") || strings.Count(s.TestCommand, "./app/models/") != 1 {
		t.Errorf("test command = %q", s.TestCommand)
	}
	if len(s.NextSteps) == 0 || s.NextSteps[0] != s.TestCommand {
		t.Errorf("next steps = %v", s.NextSteps)
	}
	for _, step := range s.NextSteps[1:] {
		if strings.HasPrefix(step, "go test ") {
			t.Errorf("per-file test command left in next steps: %v", s.NextSteps)
		}
	}
	text := FormatSummary(s)
	for _, want := range []string{"Combined (2 files)", "Highest risk: " + s.Risk, "app/models/user.go", "more route(s) are only in affected packages"} {
		if !strings.Contains(text, want) {
			t.Errorf("summary lacks %q:\n%s", want, text)
		}
	}
}

func TestRiskAtLeast(t *testing.T) {
	for _, tc := range []struct {
		risk, threshold string
		want            bool
	}{
		{"HIGH", "high", true}, {"MEDIUM", "HIGH", false}, {"medium", "Medium", true}, {"LOW", "medium", false},
		{"NONE", "low", false}, {"LOW", "low", true}, {"HIGH", "low", true}, {"HIGH", "", false}, {"weird", "low", false},
	} {
		if got := RiskAtLeast(tc.risk, tc.threshold); got != tc.want {
			t.Errorf("RiskAtLeast(%q, %q) = %v", tc.risk, tc.threshold, got)
		}
	}
}

// TestSamePackageHandlerUsesTarget：handler 與目標檔案在同一個套件時，以「handler 所在的檔案有沒有用到目標的宣告」區分
func TestSamePackageHandlerUsesTarget(t *testing.T) {
	root := shopProject(t)
	writeFile(t, root, "app/controllers/shared.go", "package controllers\n\nfunc shared() {}\n")
	writeFile(t, root, "app/controllers/order.go", "package controllers\n\ntype OrderController struct{}\n\nfunc (c *OrderController) Get(ctx any) { shared() }\n")
	future := time.Now().Add(3 * time.Hour)
	os.Chtimes(filepath.Join(root, ".hyp", "context.yaml"), future, future)

	r := mustAnalyze(t, root, "app/controllers/shared.go")
	order, _ := routeByName(r, "GET /api/orders/:id")
	if order.Via != ViaUses || strings.Join(order.Uses, ",") != "shared" {
		t.Errorf("the handler in order.go calls shared(): %+v", order)
	}
	if users, _ := routeByName(r, "GET /api/users"); users.Via != ViaPackage {
		t.Errorf("the handler in user.go does not use shared.go: %+v", users)
	}
}

// TestSummarizeRiskAndOrder：摘要取最高的風險等級，檔案依風險由高到低
func TestSummarizeRiskAndOrder(t *testing.T) {
	s := Summarize([]*ImpactReport{
		{Target: "a.go", Risk: "LOW"}, {Target: "b.go", Risk: "HIGH"}, {Target: "c.go", Risk: "NONE"}, {Target: "d.go", Risk: "MEDIUM"},
	})
	if s.Risk != "HIGH" {
		t.Errorf("risk = %s, want HIGH", s.Risk)
	}
	var order []string
	for _, f := range s.Files {
		order = append(order, f.Target)
	}
	if got := strings.Join(order, ","); got != "b.go,d.go,a.go,c.go" {
		t.Errorf("files = %s", got)
	}
}

// TestRoutesThroughSamePackageFile：目標只被同套件的另一個檔案使用時，引用那個檔案的 handler 也算與目標有關。
// 先前只看直接引用目標的檔案：services/hash.go 只被 services/user.go 呼叫，users 的路由全部
// 降成 package，文字報告只給數字
func TestRoutesThroughSamePackageFile(t *testing.T) {
	root := shopProject(t)
	writeFile(t, root, "app/services/hash.go", "package services\n\nfunc HashID(id int) int { return id }\n")
	writeFile(t, root, "app/services/user.go", "package services\n\nimport \"example.com/project/app/models\"\n\nfunc FindUser(id int) *models.User { return &models.User{ID: HashID(id)} }\n\nfunc Unrelated() {}\n\ntype Repo struct{}\n\nfunc (r *Repo) Find(id int) int { return HashID(id) }\n")
	// removed.go 只用到 Repo 型別：用到 hash.go 的是它的方法，算在 receiver 的型別上
	writeFile(t, root, "app/controllers/removed.go", "package controllers\n\nimport \"example.com/project/app/services\"\n\nfunc Removed(ctx any) { _ = services.Repo{} }\n")
	// order.go 直接用到 hash.go，也用到 services/user.go
	writeFile(t, root, "app/controllers/order.go", "package controllers\n\nimport \"example.com/project/app/services\"\n\ntype OrderController struct{}\n\nfunc (c *OrderController) Get(ctx any) { _ = services.FindUser(services.HashID(1)) }\n")
	// stats.go 只用到 services/user.go 裡與 hash.go 無關的宣告
	writeFile(t, root, "app/controllers/stats.go", "package controllers\n\nimport \"example.com/project/app/services\"\n\nfunc Stats(ctx any) { services.Unrelated() }\n")
	future := time.Now().Add(3 * time.Hour)
	os.Chtimes(filepath.Join(root, ".hyp", "context.yaml"), future, future)

	r := mustAnalyze(t, root, "app/services/hash.go")
	get, ok := routeByName(r, "GET /api/users/:id")
	if !ok || get.Via != ViaUses || get.Through != "app/services/user.go" || strings.Join(get.Uses, ",") != "FindUser" {
		t.Errorf("controllers/user.go uses FindUser from services/user.go, which uses hash.go: %+v", get)
	}
	if !strings.Contains(get.Reason, "from app/services/user.go (which uses this file)") {
		t.Errorf("reason should name the file in between: %s", get.Reason)
	}
	// 以宣告為單位：只用到 services/user.go 裡與 hash.go 無關的宣告不算
	if stats, ok := routeByName(r, "GET /admin/stats"); !ok || stats.Via != ViaPackage {
		t.Errorf("controllers.Stats only calls Unrelated(), which does not use hash.go: %+v", stats)
	}
	if removed, _ := routeByName(r, "GET /api/removed"); removed.Via != ViaUses || strings.Join(removed.Uses, ",") != "Repo" {
		t.Errorf("Repo.Find uses hash.go, so files that use Repo count: %+v", removed)
	}
	// 直接引用目標的檔案維持直接的說明
	if order, _ := routeByName(r, "GET /api/orders/:id"); order.Via != ViaUses || order.Through != "" || strings.Join(order.Uses, ",") != "HashID" {
		t.Errorf("order.go refers to hash.go directly: %+v", order)
	}

	// 直接引用目標的檔案不標成間接
	r = mustAnalyze(t, root, "app/services/user.go")
	if get, _ := routeByName(r, "GET /api/users/:id"); get.Via != ViaUses || get.Through != "" {
		t.Errorf("a file that refers to the target directly is not 'through' anything: %+v", get)
	}
}
